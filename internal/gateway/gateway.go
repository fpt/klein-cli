package gateway

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"connectrpc.com/connect"
	agentv1 "github.com/fpt/klein-cli/internal/gen/agentv1"
	"github.com/fpt/klein-cli/internal/gen/agentv1/agentv1connect"
	pkgLogger "github.com/fpt/klein-cli/pkg/logger"
)

// Gateway is the main orchestrator for the `klein claw` gateway.
type Gateway struct {
	config    *GatewayConfig
	bus       *MessageBus
	sessions  *SessionManager
	memory    *MemoryManager
	scheduler *Scheduler
	adapters  map[string]Adapter
	client    agentv1connect.AgentServiceClient
	logger    *pkgLogger.Logger
}

// NewGateway creates a gateway connected to the klein agent via Connect RPC.
func NewGateway(cfg *GatewayConfig, logger *pkgLogger.Logger) (*Gateway, error) {
	client := agentv1connect.NewAgentServiceClient(http.DefaultClient, cfg.AgentAddr)

	bus := NewMessageBus(64)
	sessions := NewSessionManager(client, cfg, logger)
	memory := NewMemoryManager(cfg.Memory)

	if err := memory.EnsureDirectories(); err != nil {
		logger.Warn("Failed to create memory directories", "error", err)
	}

	gw := &Gateway{
		config:   cfg,
		bus:      bus,
		sessions: sessions,
		memory:   memory,
		adapters: make(map[string]Adapter),
		client:   client,
		logger:   logger.WithComponent("gateway"),
	}

	// Initialize Discord adapter if configured
	if cfg.Discord.Token != "" {
		discord, err := NewDiscordAdapter(bus, cfg.Discord, logger)
		if err != nil {
			return nil, fmt.Errorf("failed to create discord adapter: %w", err)
		}
		gw.adapters["discord"] = discord
	}

	gw.scheduler = NewScheduler(append([]ScheduleConfig(nil), cfg.Schedules...), bus, logger)
	// Watch the dynamic schedule store the agent's Schedule* tools write to, so
	// chat-created schedules start/stop without a gateway restart.
	if cfg.SchedulesFile != "" {
		gw.scheduler.SetStorePath(cfg.SchedulesFile)
	}

	return gw, nil
}

// Run starts all adapters and processes messages. Blocks until ctx is cancelled.
func (gw *Gateway) Run(ctx context.Context) error {
	// Start adapters
	for name, a := range gw.adapters {
		gw.logger.Info("Starting adapter", "adapter", name)
		go func(n string, ad Adapter) {
			if err := ad.Start(ctx); err != nil {
				gw.logger.Error("Adapter failed", "adapter", n, "error", err)
			}
		}(name, a)
	}

	// Start scheduler (config Schedules + the dynamic store file).
	go gw.scheduler.Start(ctx)

	// Start outbound dispatcher
	go gw.dispatchOutbound(ctx)

	gw.logger.Info("Gateway running, processing messages")
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case msg := <-gw.bus.Inbound:
			go gw.handleInbound(ctx, msg)
		}
	}
}

func (gw *Gateway) handleInbound(ctx context.Context, msg InboundMessage) {
	// Handle commands
	if strings.HasPrefix(msg.Text, "!") {
		gw.handleCommand(ctx, msg)
		return
	}

	// "/<skill> args" runs that skill for this one message (a one-shot slash
	// command); the session's persistent skill is left unchanged. When there is
	// no leading slash command, cmdSkill is "" and userText == msg.Text.
	cmdSkill, userText := parseSlashCommand(msg.Text)

	// Embedded /list: reply with the available skills; do not invoke the agent.
	if strings.EqualFold(cmdSkill, "list") {
		gw.bus.Outbound <- OutboundMessage{
			ChannelType: msg.ChannelType,
			ChannelID:   msg.ChannelID,
			Text:        gw.skillListText(ctx),
			ReplyToID:   msg.ReplyToID,
		}
		return
	}

	key := SessionKey{
		ChannelType: msg.ChannelType,
		ChannelID:   msg.ChannelID,
		PeerID:      msg.PeerID,
	}

	session, err := gw.sessions.GetOrCreateSession(ctx, key)
	if err != nil {
		gw.logger.Error("Failed to get session", "error", err, "peer", msg.PeerName)
		return
	}

	// Serialize invocations for this peer: the agent session/state is not safe
	// for concurrent use, so back-to-back messages must run one at a time.
	release := session.LockInvoke()
	defer release()

	// Send typing indicator
	if a, ok := gw.adapters[msg.ChannelType]; ok {
		_ = a.SendTyping(ctx, msg.ChannelID)
	}

	// Inject session log file path if available
	enrichedText := userText
	if gw.config.SessionsDir != "" {
		sessionFile := gw.sessionFilePath(key)
		if _, err := os.Stat(sessionFile); err == nil {
			enrichedText = fmt.Sprintf("[SESSION LOG: %s]\n", sessionFile) + enrichedText
		}
	}

	// "Now" for this message: the scheduler stamps fire time in the job's own
	// timezone; adapter messages are shown in the host's local zone.
	now := msg.Timestamp
	if now.IsZero() {
		now = time.Now()
	}
	isScheduled := strings.HasPrefix(msg.PeerID, "scheduler:")
	if !isScheduled {
		now = now.Local()
	}

	// Inject memory context
	if memoryPrompt := gw.memory.BuildMemoryPrompt(); memoryPrompt != "" {
		enrichedText = memoryPrompt + enrichedText
	}

	// Context injection differs by origin:
	//   - Scheduler-originated runs get a [SCHEDULED RUN] preamble telling the
	//     model this is an automated job (no user present) so it executes the
	//     task and outputs the deliverable instead of conversing or trying to
	//     (re)register the schedule.
	//   - User messages get the [SCHEDULING CONTEXT] channel block so the
	//     Schedule* tools can target replies back to this channel.
	if isScheduled {
		name := strings.TrimPrefix(msg.PeerID, "scheduler:")
		enrichedText = scheduledRunPreamble(name, msg.ChannelType, msg.ChannelID, now) + enrichedText
	} else if msg.ChannelID != "" {
		enrichedText = fmt.Sprintf("[SCHEDULING CONTEXT] channel_type=%s channel_id=%s\n", msg.ChannelType, msg.ChannelID) + enrichedText
	}

	// The model has no clock of its own. Without this it infers "today" from
	// the newest daily note in the memory context — which drifted the nightly
	// memory job a day behind for every night it missed, permanently.
	enrichedText = currentTimeLine(now) + enrichedText

	// Resolve the skill: per-message override (used by scheduled jobs to
	// run under a non-default skill like "market-narratives") falls back to
	// the session's persistent skill.
	skill := session.Skill
	if msg.Skill != "" {
		skill = msg.Skill
	}
	if cmdSkill != "" {
		skill = cmdSkill
	}

	// Invoke agent via Connect RPC streaming
	stream, err := gw.client.Invoke(ctx, connect.NewRequest(&agentv1.InvokeRequest{
		SessionId:      session.AgentSessionID,
		Scenario:       skill,
		UserInput:      enrichedText,
		EnableThinking: true,
		Images:         msg.Images,
	}))
	if err != nil {
		gw.logger.Error("Failed to invoke agent", "error", err)
		gw.sendError(msg, "Sorry, I encountered an error connecting to the agent.")
		return
	}
	defer stream.Close()

	// Consume stream, extract final response
	var responseText string
	for stream.Receive() {
		event := stream.Msg()
		switch e := event.Event.(type) {
		case *agentv1.InvokeEvent_Final:
			responseText = e.Final.Text
		case *agentv1.InvokeEvent_Status:
			// Refresh typing indicator on tool calls
			if e.Status.State == agentv1.InvokeState_RUN_TOOL {
				if a, ok := gw.adapters[msg.ChannelType]; ok {
					_ = a.SendTyping(ctx, msg.ChannelID)
				}
			}
		case *agentv1.InvokeEvent_Error:
			// A slash command for a non-existent skill fails before any model
			// call ("skill not found"); fall back to the skill list instead of a
			// raw error (no AI response was generated).
			if cmdSkill != "" && strings.Contains(strings.ToLower(e.Error), "not found") {
				responseText = fmt.Sprintf("Unknown command `/%s`.\n\n%s", cmdSkill, gw.skillListText(ctx))
			} else {
				responseText = fmt.Sprintf("Error: %s", e.Error)
			}
		}
	}
	if err := stream.Err(); err != nil {
		gw.logger.Error("Stream error", "error", err)
		gw.sendError(msg, "Sorry, I encountered an error processing your request.")
		return
	}

	if responseText != "" {
		// Record scheduled-run outputs to the daily run log in the memory
		// directory (runs/YYYY-MM-DD.md) so later jobs — e.g. a nightly
		// memory-extraction cron — can read what earlier jobs produced via
		// MemoryGet/MemorySearch and distill findings into memory. Logged for
		// silent runs too.
		if schedName, ok := strings.CutPrefix(msg.PeerID, "scheduler:"); ok {
			// Log under the fire time (the date the prompt was told is
			// "today"), not completion time: a 23:45 run finishing after
			// midnight still belongs to the day it reviewed.
			if err := gw.memory.AppendRunLog(now, schedName, msg.Skill, responseText); err != nil {
				gw.logger.Warn("Failed to append run log", "schedule", schedName, "error", err)
			}
		}

		if msg.Silent {
			// Scheduled silent runs (e.g. periodic data collection) only
			// post a short preview to the operator log; the full response
			// lives in the run log above.
			preview := responseText
			if len(preview) > 160 {
				preview = preview[:160] + "…"
			}
			gw.logger.Info("Silent run completed", "peer", msg.PeerName, "preview", preview)
		} else {
			gw.bus.Outbound <- OutboundMessage{
				ChannelType: msg.ChannelType,
				ChannelID:   msg.ChannelID,
				Text:        responseText,
				ReplyToID:   msg.ReplyToID,
			}
		}
	}
}

func (gw *Gateway) handleCommand(ctx context.Context, msg InboundMessage) {
	parts := strings.Fields(msg.Text)
	cmd := strings.TrimPrefix(parts[0], "!")

	key := SessionKey{
		ChannelType: msg.ChannelType,
		ChannelID:   msg.ChannelID,
		PeerID:      msg.PeerID,
	}

	var response string
	switch cmd {
	case "clear":
		_ = gw.sessions.ClearSession(ctx, key)
		response = "Conversation cleared. Starting fresh."
	case "skill":
		if len(parts) > 1 {
			session, err := gw.sessions.GetOrCreateSession(ctx, key)
			if err == nil {
				session.mu.Lock()
				session.Skill = parts[1]
				session.mu.Unlock()
				response = fmt.Sprintf("Switched to skill: %s", parts[1])
			} else {
				response = fmt.Sprintf("Error: %v", err)
			}
		} else {
			response = "Usage: !skill <name>\nAvailable: code, respond, claw"
		}
	case "memory":
		mem, _ := gw.memory.GetMemoryContext()
		if mem == "" {
			response = "No memory stored yet."
		} else {
			if len(mem) > 1800 {
				mem = mem[:1800] + "\n...(truncated)"
			}
			response = fmt.Sprintf("**Current Memory:**\n\n%s", mem)
		}
	case "help":
		response = "**Available commands:**\n" +
			"`!clear` — Clear conversation\n" +
			"`!skill <name>` — Switch the session's default skill\n" +
			"`!memory` — Show stored memory\n" +
			"`!help` — Show this help\n" +
			"`/list` — List available skills\n" +
			"`/<skill> [args]` — Run a skill once for this message (e.g. `/research-stock 7203`)"
	default:
		response = fmt.Sprintf("Unknown command: !%s. Use !help for available commands.", cmd)
	}

	gw.bus.Outbound <- OutboundMessage{
		ChannelType: msg.ChannelType,
		ChannelID:   msg.ChannelID,
		Text:        response,
		ReplyToID:   msg.ReplyToID,
	}
}

func (gw *Gateway) dispatchOutbound(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case msg := <-gw.bus.Outbound:
			if a, ok := gw.adapters[msg.ChannelType]; ok {
				if err := a.Send(ctx, msg); err != nil {
					gw.logger.Error("Failed to send outbound message", "error", err)
				}
			}
		}
	}
}

func (gw *Gateway) sendError(orig InboundMessage, text string) {
	gw.bus.Outbound <- OutboundMessage{
		ChannelType: orig.ChannelType,
		ChannelID:   orig.ChannelID,
		Text:        text,
		ReplyToID:   orig.ReplyToID,
	}
}

// skillListText asks the agent for its loaded skills and formats them as a
// Discord-friendly list. Used by the embedded /list command and as the
// fallback when a slash command names a skill that does not exist.
func (gw *Gateway) skillListText(ctx context.Context) string {
	resp, err := gw.client.ListScenarios(ctx, connect.NewRequest(&agentv1.ListScenariosRequest{}))
	if err != nil {
		gw.logger.Warn("ListScenarios failed", "error", err)
		return "Sorry, I couldn't list the available skills right now."
	}
	var b strings.Builder
	b.WriteString("**Available skills** (run with `/<name>`):\n")
	for _, s := range resp.Msg.Scenarios {
		if s.Description != "" {
			fmt.Fprintf(&b, "- `/%s` — %s\n", s.Name, s.Description)
		} else {
			fmt.Fprintf(&b, "- `/%s`\n", s.Name)
		}
	}
	b.WriteString("- `/list` — show this list")
	return b.String()
}

// scheduledRunPreamble builds the context block prepended to scheduler-originated
// prompts. Without it the model treats the stored prompt as a live user message —
// e.g. a prompt phrased "毎朝8時に…送ってください" reads like a request to set UP
// a schedule, so the model tries to register one and asks a user (who isn't
// there) for channel info instead of producing the briefing.
//
// now is the fire time in the schedule's timezone; the preamble pins "today" to
// its date so date-relative prompts ("今日の runs/ ログ") resolve correctly.
func scheduledRunPreamble(name, channelType, channelID string, now time.Time) string {
	return fmt.Sprintf(`[SCHEDULED RUN name=%q channel_type=%s channel_id=%s]
This is an automated, recurring scheduled task firing now — it is NOT a user
speaking, and no user is present to reply. Execute the task below and output the
final deliverable directly; your response is posted automatically to the channel
above. Do not ask questions or wait for a reply. Do not create, modify, or offer
to register any schedule — this schedule already exists and just fired. If the
task text reads like a scheduling request ("every morning at 8, send…"), that
phrasing describes THIS schedule: perform the underlying work now (e.g. produce
today's briefing).
Today is %s. Wherever the task says "today" (今日), it means this date — never
infer the date from the newest daily note or run log you can see.

`, name, channelType, channelID, now.Format("2006-01-02 (Monday)"))
}

// currentTimeLine is the clock header prepended to every agent prompt.
func currentTimeLine(now time.Time) string {
	zone := now.Format("MST")
	if loc := now.Location().String(); loc != "Local" && loc != zone {
		zone += ", " + loc
	}
	return fmt.Sprintf("[CURRENT TIME] %s (%s, %s)\n", now.Format("2006-01-02 15:04"), now.Format("Monday"), zone)
}

// slashCommandRe matches a leading "/<name>" where name starts with a letter
// and contains letters, digits, hyphens, or underscores. The (?s) flag lets the
// trailing arguments span newlines (multi-line messages).
var slashCommandRe = regexp.MustCompile(`(?s)^/([a-zA-Z][a-zA-Z0-9_-]*)\s*(.*)$`)

// parseSlashCommand splits "/<skill> args" into (skill, args). When the text is
// not a slash command it returns ("", text) unchanged. When args are empty a
// short placeholder is returned so the agent still receives a non-empty user
// turn (the skill's own prompt drives behavior).
func parseSlashCommand(text string) (skill, userText string) {
	m := slashCommandRe.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return "", text
	}
	name := m[1]
	args := strings.TrimSpace(m[2])
	if args == "" {
		args = fmt.Sprintf("Run the /%s command.", name)
	}
	return name, args
}

var gwNonAlphanumericRe = regexp.MustCompile(`[^a-zA-Z0-9]+`)

// sessionFilePath computes the session persistence file path for a given key.
// Must match the sanitization logic in internal/connectrpc/server.go.
func (gw *Gateway) sessionFilePath(key SessionKey) string {
	safe := gwNonAlphanumericRe.ReplaceAllString(key.PersistenceKeyString(), "_")
	if len(safe) > 128 {
		safe = safe[:128]
	}
	return filepath.Join(gw.config.SessionsDir, safe+".json")
}

// Close shuts down all adapters.
func (gw *Gateway) Close() error {
	for _, a := range gw.adapters {
		_ = a.Stop()
	}
	return nil
}
