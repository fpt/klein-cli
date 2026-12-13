package app

import (
	"fmt"
	"strings"

	"github.com/fpt/klein-cli/pkg/agent/domain"
	pkgLogger "github.com/fpt/klein-cli/pkg/logger"
	"github.com/fpt/klein-cli/pkg/message"
)

// Package-level logger for iteration advisor operations
var iterationAdvisorLogger = pkgLogger.NewComponentLogger("iteration-advisor")

// IterationAdvisor injects situational context messages during ReAct iterations.
// Handles behavioral nudges (iteration limits, tool result guidance) and
// runtime state from tool managers (web cache, todo counts, edit failures) so that
// tool descriptions stay static and Anthropic prompt caching can hit.
type IterationAdvisor struct {
	toolState    domain.ToolStateProvider // optional; nil if no state tracking needed
	routingHint  string                   // injected once at iteration 0 by SkillsRouter
	deferredHint string                   // ToolSearch catalog; injected once at iteration 0
	taskState    func() string            // the run's own task list, rendered; nil = none
}

// NewIterationAdvisor creates a new IterationAdvisor.
// Pass a ToolStateProvider (e.g. CompositeToolManager) to include dynamic tool state
// in situation messages; pass nil to disable state injection.
func NewIterationAdvisor(toolState domain.ToolStateProvider) *IterationAdvisor {
	return &IterationAdvisor{toolState: toolState}
}

// WithRoutingHint attaches a one-shot routing hint (from SkillsRouter) that is
// injected into the situation message on iteration 0 only.
func (a *IterationAdvisor) WithRoutingHint(hint string) *IterationAdvisor {
	a.routingHint = hint
	return a
}

// WithDeferredHint attaches the ToolSearch catalog (deferred tool names),
// injected into the situation message on iteration 0 only.
func (a *IterationAdvisor) WithDeferredHint(hint string) *IterationAdvisor {
	a.deferredHint = hint
	return a
}

// WithTaskState attaches the run's task list. It is rendered on every
// iteration, so the model sees the current list without reading it back, and
// a session with no list (render returns "") pays nothing. Each run passes its
// own: a subagent's list is not its parent's.
func (a *IterationAdvisor) WithTaskState(render func() string) *IterationAdvisor {
	a.taskState = render
	return a
}

func (a *IterationAdvisor) renderTaskState() string {
	if a.taskState == nil {
		return ""
	}
	return a.taskState()
}

func (a *IterationAdvisor) InjectMessage(state domain.State, curIter, iterLimit int) {
	// Shortcut for last iteration message
	if curIter >= iterLimit-1 {
		systemMessage := fmt.Sprintf("IMPORTANT: This is iteration %d/%d. Conclude your response based on the knowledge so far.",
			curIter, iterLimit)
		// The list matters most here: the final answer should report which
		// tasks are done and which are not.
		if s := a.renderTaskState(); s != "" {
			systemMessage += "\n" + s
		}
		state.AddMessage(message.NewSituationSystemMessage(systemMessage))
		return
	}

	var messages []string

	// Inject routing hint on the first iteration only (before any tool calls have been made).
	if curIter == 0 && a.routingHint != "" {
		messages = append(messages, a.routingHint)
	}

	// Announce loadable (deferred) tools on the first iteration so the model
	// knows what it can pull in via ToolSearch.
	if curIter == 0 && a.deferredHint != "" {
		messages = append(messages, a.deferredHint)
	}

	// Include dynamic tool state (web cache entries, todo counts, edit failures) if available.
	// This keeps the information ephemeral (removed each iteration) and out of
	// tool descriptions, so Anthropic can cache the stable tool list.
	if a.toolState != nil {
		if s := a.toolState.GetToolState(); s != "" {
			messages = append(messages, s)
		}
	}
	if s := a.renderTaskState(); s != "" {
		messages = append(messages, s)
	}

	// if the last message is a tool response, we prepend a special system message
	if lastMsg := state.GetLastMessage(); lastMsg != nil && lastMsg.Type() == message.MessageTypeToolResult {
		iterationAdvisorLogger.DebugWithIntention(pkgLogger.IntentionTool, "Found tool result, prepending system message")

		if len(lastMsg.Images()) > 0 {
			messages = append(messages, "You received a tool result with visual content (images). IMPORTANT: You must analyze the images and provide a comprehensive visual analysis based on what you can see in the images. Focus on the user's original request and describe the visual content thoroughly. Do not call additional tools - provide your final analysis based on the visual information.")
		} else {
			messages = append(messages, "You received a tool result. Treat it as evidence: does it confirm or contradict what you expected? If it contradicts your assumption, revise your approach instead of repeating the same call. Then decide the next step toward the user's original request — gather what is still unverified, or conclude if the evidence is now sufficient.")

			content := lastMsg.Content()
			if strings.Contains(content, "All validation checks passed") || strings.Contains(content, "Code compiles successfully") {
				messages = append(messages, "Validation indicates success. If the user's request appears fully satisfied, provide a final concise response now and avoid further tool calls.")
			}
		}
	}

	if len(messages) > 0 {
		systemMessage := strings.Join(messages, "\n")
		state.AddMessage(message.NewSituationSystemMessage(systemMessage))
	}
}
