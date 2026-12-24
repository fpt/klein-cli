package react

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/agent/events"
	pkgLogger "github.com/fpt/klein-cli/pkg/logger"
	"github.com/fpt/klein-cli/pkg/message"
	"github.com/pkg/errors"
)

// allSubAgentDispatch reports whether every call in the batch is a sub-agent
// dispatcher (Task). Such tools are safe to parallelize
// because each one spawns its own isolated ReAct/state/tool-manager. Other
// tool combinations stay sequential to avoid races on shared state
// (TodoWrite, Write to the same path, sequential Bash commands, etc.).
func allSubAgentDispatch(calls []*message.ToolCallMessage) bool {
	for _, c := range calls {
		name := string(c.ToolName())
		if name != "Task" {
			return false
		}
	}
	return true
}

var ErrWaitingForApproval = errors.New("waiting for user approval for tool call")

// ErrTokenBudgetExceeded is returned when the cumulative token usage of a run
// crosses the budget set via SetTokenBudget. State up to that point is intact,
// so callers can salvage partial results (e.g. review comments already added).
var ErrTokenBudgetExceeded = errors.New("token budget exceeded")

// ReAct is a simple ReAct implementation that uses LLM and tools
// It handles tool calls and manages the message state
//
// This implementation is designed to be simple and straightforward,
// focusing on the core functionality of ReAct with LLM and tools.

type ReAct struct {
	llmClient        domain.LLM
	state            domain.State
	toolManager      domain.ToolManager
	situation        domain.Situation
	maxIterations    int                 // configurable loop limit
	eventEmitter     events.EventEmitter // emitter for agent events
	thinkingChan     chan string         // channel for streaming thinking chunks
	midLine          atomic.Bool         // whether streamed output left the cursor after some text
	status           domain.AgentStatus
	currentIteration int // current iteration count
	pendingToolCall  message.Message
	usedTokens       int                // cumulative TotalTokens across LLM calls this run
	runUsage         message.TokenUsage // the run's usage, summed over its LLM calls
	runCalls         int                // LLM calls made this run
	tokenBudget      int                // 0 = unlimited; exceeded → ErrTokenBudgetExceeded

	// toolResultTransform is an optional hook applied to every tool result
	// before it is stored in the conversation state. Intended for tool result
	// budgeting: large results can be offloaded to disk and replaced with a
	// stub so they don't consume the full context window.
	// If nil, results are stored verbatim.
	toolResultTransform func(toolUseID, toolName, content string) string

	// bashWhitelist holds the commands that don't require user approval.
	// Set via SetBashWhitelist from the user's settings; when empty a
	// conservative built-in default is used.
	bashWhitelist []string

	// skipApproval auto-approves tool calls that would otherwise pause for
	// the parent's approval workflow. Set this for background subagents
	// (declared `background: true`) where the caller has decided that the
	// agent's declared tool list constitutes consent. Never set this on the
	// top-level interactive agent.
	skipApproval bool

	// approvalQueue holds the tool calls of a turn that contains at least one
	// call needing approval, not yet run. Such a turn runs its calls one at a
	// time, pausing before each call that needs approval; the head is the call
	// pendingToolCall names while paused. See drainApprovalQueue.
	approvalQueue []*message.ToolCallMessage
	// headApproved is set by Resume when the paused head was approved, so the
	// next drain runs it instead of pausing on it again.
	headApproved bool
}

// SetSkipApproval toggles auto-approval of every tool call. Intended for
// background subagents — see ReAct.skipApproval.
func (r *ReAct) SetSkipApproval(b bool) { r.skipApproval = b }

// Ensure ReAct implements domain.ReAct interface
var _ domain.ReAct = (*ReAct)(nil)

// component logger for agent messages in ReAct
var reactLogger = pkgLogger.NewComponentLogger("react")

func NewReAct(llmClient domain.LLM, toolManager domain.ToolManager, sharedState domain.State, situation domain.Situation, maxIterations int) (*ReAct, events.EventEmitter) {
	eventEmitter := events.NewSimpleEventEmitter()
	reactClient := &ReAct{
		llmClient:     llmClient,
		toolManager:   toolManager,
		state:         sharedState,
		situation:     situation,
		maxIterations: maxIterations,
		eventEmitter:  eventEmitter,
	}
	return reactClient, eventEmitter
}

// SetToolResultTransform sets an optional transform applied to every tool
// result before it is stored in conversation state. Pass nil to disable.
func (r *ReAct) SetToolResultTransform(fn func(toolUseID, toolName, content string) string) {
	r.toolResultTransform = fn
}

// SetBashWhitelist sets the list of command prefixes that do not require user
// approval. Pass the user's configured whitelist (settings.Bash.WhitelistedCommands);
// when empty a conservative built-in default is used.
func (r *ReAct) SetBashWhitelist(whitelist []string) {
	r.bashWhitelist = whitelist
}

// GetLastMessage returns the last message in the conversation without exposing state
func (r *ReAct) GetLastMessage() message.Message {
	return r.state.GetLastMessage()
}

// ClearHistory clears the conversation history without exposing state
func (r *ReAct) ClearHistory() {
	r.state.Clear()
}

// GetConversationSummary returns a summary of the recent conversation for context
// This helps with action selection by providing conversational context
func (r *ReAct) GetConversationSummary() string {
	messages := r.state.GetMessages()
	if len(messages) == 0 {
		return "This is the start of a new conversation."
	}

	// Build a summary of recent user-assistant exchanges
	var summary strings.Builder
	summary.WriteString("Recent conversation:\n")

	// Get the last few messages to provide context
	start := 0
	if len(messages) > 6 { // Keep last 6 messages for context
		start = len(messages) - 6
	}

	for i := start; i < len(messages); i++ {
		msg := messages[i]
		switch msg.Type() {
		case message.MessageTypeUser:
			summary.WriteString(fmt.Sprintf("User: %s\n", msg.Content()))
		case message.MessageTypeAssistant:
			// Only include assistant responses, not tool calls/results
			if len(msg.Content()) > 0 && !strings.Contains(msg.Content(), "Tool result:") {
				content := msg.Content()
				if len(content) > 100 {
					content = content[:100] + "..."
				}
				summary.WriteString(fmt.Sprintf("Assistant: %s\n", content))
			}
		}
	}

	return summary.String()
}

// chatWithThinkingIfSupported uses thinking if the LLM client supports it
func (r *ReAct) chatWithThinkingIfSupported(ctx context.Context, messages []message.Message, thinkingChan chan<- string) (message.Message, error) {
	return r.llmClient.Chat(ctx, messages, true, thinkingChan)
}

// chatWithToolChoice uses tool choice control if the LLM client supports it
func (r *ReAct) chatWithToolChoice(ctx context.Context, messages []message.Message, toolChoice domain.ToolChoice, thinkingChan chan<- string) (message.Message, error) {
	// Check if the client supports tool calling with tool choice
	if toolClient, ok := r.llmClient.(domain.ToolCallingLLM); ok {
		return toolClient.ChatWithToolChoice(ctx, messages, toolChoice, true, thinkingChan)
	}

	// If the client doesn't support tool choice, fall back to regular chat
	// This ensures compatibility with non-tool-calling clients
	return r.llmClient.Chat(ctx, messages, true, thinkingChan)
}

// annotateAndLogUsage attaches token usage (when available) to the response message
// and prints a concise usage line for quick visibility.
func (r *ReAct) annotateAndLogUsage(resp message.Message) {
	// Only log usage for assistant/reasoning messages to avoid repeating the
	// same usage for tool call placeholders (no new model tokens consumed yet).
	switch resp.Type() {
	case message.MessageTypeToolCall, message.MessageTypeToolCallBatch:
		return
	}

	// Get token usage if available
	if usageProvider, ok := r.llmClient.(domain.TokenUsageProvider); ok {
		if usage, ok2 := usageProvider.LastTokenUsage(); ok2 {
			// Attach to message for persistence in state
			resp.SetTokenUsage(usage.InputTokens, usage.OutputTokens, usage.TotalTokens)
			// Note: Token and context display moved to context display below input prompt
		}
	}
}

// accumulateUsage adds the most recent call's TotalTokens to the run's
// running total for the token budget. Called once per LLM response —
// including tool-call responses, which annotateAndLogUsage skips for display
// but which still consume tokens.
func (r *ReAct) accumulateUsage() {
	if usageProvider, ok := r.llmClient.(domain.TokenUsageProvider); ok {
		if usage, ok2 := usageProvider.LastTokenUsage(); ok2 {
			r.usedTokens += usage.TotalTokens
			r.runUsage.InputTokens += usage.InputTokens
			r.runUsage.OutputTokens += usage.OutputTokens
			r.runUsage.TotalTokens += usage.TotalTokens
			r.runUsage.CachedTokens += usage.CachedTokens
			r.runUsage.CacheCreationTokens += usage.CacheCreationTokens
			r.runCalls++
		}
	}
}

// RunUsage returns the token usage summed over every LLM call of this run
// (including resumes after approval), and the number of calls.
func (r *ReAct) RunUsage() (message.TokenUsage, int) {
	return r.runUsage, r.runCalls
}

// SetTokenBudget caps the cumulative token usage (TotalTokens summed over all
// LLM calls) of a run; 0 disables the cap. When the budget is crossed the loop
// stops before the next LLM call and returns ErrTokenBudgetExceeded.
func (r *ReAct) SetTokenBudget(budget int) { r.tokenBudget = budget }

// Run processes input using the configured maxIterations.
// Optional images are base64-encoded strings attached to the user message for vision-capable models.
func (r *ReAct) Run(ctx context.Context, input string, images ...string) (message.Message, error) {
	// Create internal thinking channel to convert string chunks to ThinkingChunk events
	// The goroutine ranges over its own copy: Close clears the field, and reading
	// nil there would leave it blocked forever.
	thinking := make(chan string, 10)
	r.thinkingChan = thinking
	go func() {
		for chunk := range thinking {
			// Only emit non-empty chunks - empty strings were used for end signaling
			if chunk != "" {
				r.midLine.Store(true)
				r.eventEmitter.EmitEvent(events.EventTypeThinkingChunk, events.ThinkingChunkData{
					Content: chunk,
				})
			}
		}
	}()

	// Add user message to state (enriched with todos if available)
	var userMessage message.Message
	if len(images) > 0 {
		userMessage = message.NewChatMessageWithImages(message.MessageTypeUser, input, images)
	} else {
		userMessage = message.NewChatMessage(message.MessageTypeUser, input)
	}
	r.state.AddMessage(userMessage)

	r.status = domain.AgentStatusRunning
	msg, err := r.runInternal(ctx)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to run internal processing")
	}

	return msg, nil
}

// Resume processes input using the configured maxIterations
func (r *ReAct) Resume(ctx context.Context) (message.Message, error) {
	r.status = domain.AgentStatusRunning

	if len(r.approvalQueue) > 0 {
		// Still pending means approved: CancelPendingToolCall clears it.
		r.headApproved = r.pendingToolCall != nil
		r.pendingToolCall = nil
		if err := r.drainApprovalQueue(ctx); err != nil {
			return nil, err
		}
	}

	msg, err := r.runInternal(ctx)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to run internal processing")
	}

	return msg, nil
}

// Close reclaims the thinking-channel drainer goroutine started by Run. It is
// safe to call multiple times and safe to call when Run was never invoked
// (nil channel), so callers can defer it immediately after construction.
func (r *ReAct) Close() {
	if r.thinkingChan == nil {
		return
	}
	close(r.thinkingChan)
	r.thinkingChan = nil
}

func (r *ReAct) GetStatus() domain.AgentStatus {
	return r.status
}

func (r *ReAct) GetPendingToolCall() message.Message {
	return r.pendingToolCall
}

func (r *ReAct) CancelPendingToolCall() {
	if r.pendingToolCall != nil {
		if toolCall, ok := r.pendingToolCall.(*message.ToolCallMessage); ok {
			// Create a declined tool result message to complete the tool call/result pair
			declinedResult := message.NewToolResultMessage(
				toolCall.ID(),
				"",
				"Operation cancelled by user",
			)

			// Add the declined result to state to complete the pair
			r.state.AddMessage(declinedResult)
		}
		// The declined call leaves the queue; the rest of its turn still runs
		// (each call asked about in turn) when the caller resumes.
		if len(r.approvalQueue) > 0 && r.approvalQueue[0] == r.pendingToolCall {
			r.approvalQueue = r.approvalQueue[1:]
		}

		r.pendingToolCall = nil
	}
	r.headApproved = false
	r.status = domain.AgentStatusRunning
}

// runInternal processes input using the configured maxIterations
func (r *ReAct) runInternal(ctx context.Context) (message.Message, error) {
	for ; r.currentIteration < r.maxIterations; r.currentIteration++ {
		// Check for context cancellation (e.g., Ctrl+C)
		select {
		case <-ctx.Done():
			// Context was cancelled; log and bubble up cancellation without adding messages
			reactLogger.InfoWithIntention(pkgLogger.IntentionCancel, "Operation cancelled by user. History preserved.")
			return nil, ctx.Err()
		default:
			// Continue with normal execution
		}

		// Enforce the run-level token budget before spending on another call.
		if r.tokenBudget > 0 && r.usedTokens >= r.tokenBudget {
			reactLogger.InfoWithIntention(pkgLogger.IntentionCancel, "Token budget exceeded; stopping run",
				"used", r.usedTokens, "budget", r.tokenBudget)
			return nil, fmt.Errorf("used %d of %d budgeted tokens: %w", r.usedTokens, r.tokenBudget, ErrTokenBudgetExceeded)
		}

		// Remove any previous situation messages to avoid context contamination
		if removedCount := r.state.RemoveMessagesBySource(message.MessageSourceSituation); removedCount > 0 {
			reactLogger.DebugWithIntention(pkgLogger.IntentionDebug, "Removed previous situation messages", "count", removedCount)
		}

		r.situation.InjectMessage(r.state, r.currentIteration, r.maxIterations)

		// Apply mandatory cleanup (remove images, situation messages) every iteration
		if err := r.state.CleanupMandatory(); err != nil {
			return nil, fmt.Errorf("failed to perform mandatory cleanup: %w", err)
		}

		// Apply compaction only if the backend doesn't handle it server-side.
		// Backends like OpenAI Responses API (truncation: "auto") manage overflow
		// on the server, so client-side compaction is unnecessary.
		if ssc, ok := r.llmClient.(domain.ServerSideCompactionLLM); !ok || !ssc.SupportsServerSideCompaction() {
			maxTokensEstimate := r.estimateContextWindow()
			const compactionThreshold = 70.0 // 70% threshold
			if _, err := r.state.CompactIfNeeded(ctx, r.llmClient, maxTokensEstimate, compactionThreshold); err != nil {
				return nil, fmt.Errorf("failed to compact messages when needed: %w", err)
			}
		}
		messages := r.state.GetMessages()

		// Use tool calling if available, otherwise fall back to thinking/regular chat
		var resp message.Message
		var err error

		// Check if we have tools available and should use tool calling
		chatCtx := message.WithTextStream(ctx, func(text string) {
			r.midLine.Store(true)
			r.eventEmitter.EmitEvent(events.EventTypeTextChunk, events.TextChunkData{Content: text})
		})
		if r.toolManager != nil && len(r.toolManager.GetTools()) > 0 {
			// Use tool choice auto to let the LLM decide when to use tools
			resp, err = r.chatWithToolChoice(chatCtx, messages, domain.ToolChoice{Type: domain.ToolChoiceAuto}, r.thinkingChan)
		} else {
			// Fall back to thinking if supported, otherwise regular chat
			resp, err = r.chatWithThinkingIfSupported(chatCtx, messages, r.thinkingChan)
		}

		// What follows, an error included, starts on a line of its own.
		if r.midLine.Swap(false) {
			r.eventEmitter.EmitEvent(events.EventTypeTextChunk, events.TextChunkData{Content: "\n"})
		}
		if err != nil {
			// Check if the error is due to context cancellation
			if ctx.Err() == context.Canceled {
				reactLogger.InfoWithIntention(pkgLogger.IntentionCancel, "Operation cancelled by user during LLM call. History preserved.")
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("failed to get response from LLM client: %w", err)
		}

		// Annotate and log token usage when available
		r.annotateAndLogUsage(resp)
		// Accumulate usage for the run-level token budget (every LLM call).
		r.accumulateUsage()

		// A turn with any call that needs the user's approval — a single call
		// or a batch — runs its calls one at a time, pausing before each such
		// call. Every other turn takes the usual path (a batch of subagent
		// dispatches still runs in parallel).
		if !r.skipApproval {
			if calls := toolCallsOf(resp); len(calls) > 0 && slices.ContainsFunc(calls, r.requiresApproval) {
				// Record the turn's calls first, as the batch path does: the
				// results follow in the same order, and a call that is paused
				// on, then declined, is already in the history its declined
				// result answers.
				for _, call := range calls {
					r.state.AddMessage(call)
				}
				r.approvalQueue = calls
				r.headApproved = false
				if err := r.drainApprovalQueue(ctx); err != nil {
					return nil, err
				}
				continue
			}
		}

		done, err := r.processResponse(ctx, r.currentIteration, resp)
		if err != nil {
			return nil, err
		}
		if done {
			r.status = domain.AgentStatusCompleted
			return resp, nil
		}
	}

	// TBD: If it exhausted with tool calls, we might want to drop it to prevent Anthropic's error.
	return nil, fmt.Errorf("exceeded maximum loop limit (%d) without a valid response", r.maxIterations)
}

// processResponse processes input using the configured maxIterations
func (r *ReAct) processResponse(ctx context.Context, currentIter int, resp message.Message) (bool, error) {
	var done bool

	switch resp := resp.(type) {
	case *message.ChatMessage:
		// Add assistant response to state
		r.state.AddMessage(resp)
		// Check if this is reasoning (intermediate thinking) vs final answer
		if resp.Type() == message.MessageTypeReasoning {
			// Continue the ReAct loop for reasoning messages
			// (Debug logging removed for cleaner output - flow continues automatically)
		} else {
			// Return for final answers (MessageTypeAssistant)
			// (Debug logging removed for cleaner output - final answer reached)
			r.emitEventWithIteration(events.EventTypeResponse, events.ResponseData{
				Message: resp,
			}, currentIter, r.maxIterations)
			done = true
		}

	case *message.ToolCallMessage:
		// Record the tool call message in state
		r.state.AddMessage(resp)
		toolCall := resp

		// Check for cancellation before tool execution
		select {
		case <-ctx.Done():
			reactLogger.InfoWithIntention(pkgLogger.IntentionCancel, "Operation cancelled by user during tool execution. History preserved.")
			return done, ctx.Err()
		default:
		}

		// Emit tool call start event
		r.eventEmitter.EmitEvent(events.EventTypeToolCallStart, events.ToolCallStartData{
			ToolName:  string(toolCall.ToolName()),
			Arguments: message.SummarizeToolArgs(toolCall.ToolArguments()),
			CallID:    "", // Could add call ID if needed
		})
		msg, err := r.handleToolCall(ctx, toolCall)
		if err != nil {
			return done, fmt.Errorf("failed to handle tool call: %w", err)
		}

		// Show truncated tool result
		r.printTruncatedToolResult(msg)

		// Add tool result to state
		r.state.AddMessage(msg)

		// Continue to next iteration to process the tool result

	case *message.ToolCallBatchMessage:
		// Execute multiple tools within a single model turn to reduce loops.
		//
		// Sub-agent dispatchers (Task) are inherently isolated
		// — each spawns its own ReAct loop, state, and tool manager — so
		// when the entire batch consists of such calls we run them in
		// parallel goroutines. This is what lets a docs-for-ai/search-docs-
		// style command fan out to N repo-searcher subagents and finish in
		// max(t_i) wall clock rather than sum(t_i). Mixed batches stay
		// sequential to avoid races on TodoWrite/Bash/Write/etc.
		batch := resp
		calls := batch.Calls()

		// Pre-add tool-call messages so transcript ordering matches the
		// model's emit order (results are appended in the same order after
		// execution).
		for _, call := range calls {
			r.state.AddMessage(call)
		}

		if len(calls) > 1 && allSubAgentDispatch(calls) {
			results := make([]message.Message, len(calls))
			errs := make([]error, len(calls))
			var wg sync.WaitGroup
			for i, call := range calls {
				select {
				case <-ctx.Done():
					reactLogger.InfoWithIntention(pkgLogger.IntentionCancel, "Operation cancelled by user during batch tool execution. History preserved.")
					return done, ctx.Err()
				default:
				}
				// Emit start events synchronously from the main goroutine
				// so handlers don't race on the event emitter.
				r.eventEmitter.EmitEvent(events.EventTypeToolCallStart, events.ToolCallStartData{
					ToolName:  string(call.ToolName()),
					Arguments: message.SummarizeToolArgs(call.ToolArguments()),
				})
				wg.Add(1)
				go func(idx int, c *message.ToolCallMessage) {
					defer wg.Done()
					msg, err := r.handleToolCall(ctx, c)
					results[idx] = msg
					errs[idx] = err
				}(i, call)
			}
			wg.Wait()
			for i, msg := range results {
				if errs[i] != nil {
					return done, fmt.Errorf("failed to handle tool call (batch, parallel): %w", errs[i])
				}
				r.printTruncatedToolResult(msg)
				r.state.AddMessage(msg)
			}
		} else {
			for _, call := range calls {
				select {
				case <-ctx.Done():
					reactLogger.InfoWithIntention(pkgLogger.IntentionCancel, "Operation cancelled by user during batch tool execution. History preserved.")
					return done, ctx.Err()
				default:
				}
				r.eventEmitter.EmitEvent(events.EventTypeToolCallStart, events.ToolCallStartData{
					ToolName:  string(call.ToolName()),
					Arguments: message.SummarizeToolArgs(call.ToolArguments()),
				})
				msg, err := r.handleToolCall(ctx, call)
				if err != nil {
					return done, fmt.Errorf("failed to handle tool call (batch): %w", err)
				}
				r.printTruncatedToolResult(msg)
				r.state.AddMessage(msg)
			}
		}
		// After executing the batch, continue the loop to let the model consume results
	default:
		return done, fmt.Errorf("unexpected response type: %T", resp)
	}

	return done, nil
}

func (r *ReAct) handleToolCall(ctx context.Context, toolCall *message.ToolCallMessage) (message.Message, error) {
	id := toolCall.ID()
	toolName := toolCall.ToolName()
	toolArgs := toolCall.ToolArguments()

	// Execute tool and get structured result
	toolResult, err := r.toolManager.CallTool(ctx, toolName, toolArgs)
	if err != nil {
		// Don't return an error - create a tool result message with the error instead
		// This allows the agent to continue and let the LLM see the error message
		return message.NewToolResultMessage(id, "", fmt.Sprintf("Tool execution failed: %v", err)), nil
	}

	// Apply tool result budget transform (offloads large results to disk).
	// Errors and image results are always stored verbatim; only plain-text
	// success results are eligible for offloading.
	resultText := toolResult.Text
	if toolResult.Error == "" && len(toolResult.Images) == 0 && r.toolResultTransform != nil {
		resultText = r.toolResultTransform(id, string(toolName), resultText)
	}

	// Handle structured tool result
	var resp message.Message
	if len(toolResult.Images) > 0 {
		resp = message.NewToolResultMessageWithImages(id, toolResult.Text, toolResult.Images, toolResult.Error)
	} else if toolResult.Error != "" {
		resp = message.NewToolResultMessage(id, "", toolResult.Error)
	} else {
		resp = message.NewToolResultMessage(id, resultText, "")
	}

	return resp, nil
}

// printTruncatedToolResult emits tool result events
func (r *ReAct) printTruncatedToolResult(msg message.Message) {
	content := strings.TrimRight(msg.Content(), "\n")
	isError := strings.HasPrefix(content, "Error:")

	// Emit tool result event
	r.eventEmitter.EmitEvent(events.EventTypeToolResult, events.ToolResultData{
		ToolName: "", // Tool name would need to be tracked separately
		CallID:   "", // Call ID would need to be tracked separately
		Content:  content,
		IsError:  isError,
	})
}

// emitEventWithIteration emits an event with iteration context
func (r *ReAct) emitEventWithIteration(eventType events.EventType, data interface{}, currentIteration, maxIterations int) {
	event := events.AgentEvent{
		Type:      eventType,
		Timestamp: time.Now(),
		Data:      data,
		Iteration: &events.IterationInfo{
			Current: currentIteration,
			Maximum: maxIterations,
		},
	}

	for _, handler := range r.eventEmitter.(*events.SimpleEventEmitter).GetHandlers() {
		handler(event)
	}
}

// estimateContextWindow estimates the context window size based on common model patterns
func (r *ReAct) estimateContextWindow() int {
	// What the user configured wins over any guess.
	if c, ok := r.llmClient.(domain.ConfiguredContextWindow); ok {
		if tokens := c.ConfiguredContextTokens(); tokens > 0 {
			return tokens
		}
	}

	// This is a conservative estimation based on common model types
	// In the future, this should be replaced with dynamic model capability detection

	// Try to get client type information if possible
	clientType := fmt.Sprintf("%T", r.llmClient)

	switch {
	case strings.Contains(clientType, "anthropic"):
		return 200000 // Claude models typically have 200k+ context windows
	case strings.Contains(clientType, "openai"):
		return 128000 // GPT-5.6 models have 128k context windows
	case strings.Contains(clientType, "gemini"):
		return 1000000 // Gemini models have very large context windows (1M+)
	default:
		return 100000 // Conservative fallback for unknown models
	}
}

// bashCommandRequiresApproval checks if a bash command requires user approval.
func (r *ReAct) bashCommandRequiresApproval(toolCall *message.ToolCallMessage) bool {
	args := toolCall.ToolArguments()

	// Only the Bash tool carries a shell command.
	if string(toolCall.ToolName()) != "Bash" {
		return false
	}

	command, _ := args["command"].(string)
	command = strings.TrimSpace(command)
	if command == "" {
		return false
	}

	// Commands containing shell metacharacters (chaining, piping, redirection,
	// backgrounding) can smuggle a non-whitelisted command past a prefix match
	// (e.g. "git diff; rm -rf ~"). Always require approval for these.
	if containsShellChaining(command) {
		return true
	}

	return r.isCommandNotWhitelisted(command)
}

// shellChainingChars are metacharacters that combine or redirect commands and
// therefore defeat simple prefix-based whitelisting.
var shellChainingChars = []string{";", "&&", "||", "|", "\n", "&", ">", "<", "`", "$("}

// containsShellChaining reports whether a command uses shell constructs that can
// chain, redirect, or substitute additional commands.
func containsShellChaining(command string) bool {
	for _, c := range shellChainingChars {
		if strings.Contains(command, c) {
			return true
		}
	}
	return false
}

// defaultBashWhitelist mirrors config.GetDefaultSettings().Bash.WhitelistedCommands
// and is used only when no whitelist has been wired via SetBashWhitelist.
var defaultBashWhitelist = []string{
	"go build", "go test", "go run", "go mod tidy", "go fmt", "go vet",
	"git status", "git log", "git diff",
	"ls", "pwd", "cat", "head", "tail", "grep", "find", "echo", "which",
	"make", "npm install", "npm run", "npm test",
}

// isCommandNotWhitelisted checks whether a command is absent from the configured
// whitelist (settings.Bash.WhitelistedCommands), falling back to a conservative
// built-in default. A whitelisted prefix must be followed by end-of-string or
// whitespace so "lsof" does not match the "ls" entry.
func (r *ReAct) isCommandNotWhitelisted(command string) bool {
	whitelist := r.bashWhitelist
	if len(whitelist) == 0 {
		whitelist = defaultBashWhitelist
	}

	command = strings.TrimSpace(command)

	for _, whitelisted := range whitelist {
		if !strings.HasPrefix(command, whitelisted) {
			continue
		}
		// Complete match, or the next character must be whitespace.
		if len(command) == len(whitelisted) {
			return false
		}
		if nextChar := command[len(whitelisted)]; nextChar == ' ' || nextChar == '\t' {
			return false
		}
	}

	// Command not in whitelist, requires approval
	return true
}
