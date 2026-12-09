package react

import (
	"context"

	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/agent/events"
	pkgLogger "github.com/fpt/klein-cli/pkg/logger"
	"github.com/fpt/klein-cli/pkg/message"
)

// toolCallsOf returns the tool calls a model response asks for: the one call,
// or a batch's calls, or none.
func toolCallsOf(resp message.Message) []*message.ToolCallMessage {
	switch r := resp.(type) {
	case *message.ToolCallMessage:
		return []*message.ToolCallMessage{r}
	case *message.ToolCallBatchMessage:
		return r.Calls()
	}
	return nil
}

// requiresApproval reports whether a call must wait for the user's decision:
// the file-writing tools, a Bash command not on the allowlist, and a tool
// that says so itself (an MCP tool, from its server's policy and annotations).
func (r *ReAct) requiresApproval(call *message.ToolCallMessage) bool {
	switch call.ToolName() {
	case "Write", "Edit", "MultiEdit":
		return true
	case "Bash":
		return r.bashCommandRequiresApproval(call)
	}
	if r.toolManager == nil {
		return false
	}
	// Looked up in the full catalog, not the exposed view: a deferred tool is
	// callable by name before ToolSearch has loaded it, and must be gated
	// then too.
	if t, ok := domain.LookupTool(r.toolManager, call.ToolName()); ok {
		if a, ok := t.(domain.ApprovalRequirer); ok {
			return a.RequiresApproval()
		}
	}
	return false
}

// drainApprovalQueue runs the queued calls of a turn in order. Before a call
// that needs approval it stops, names the call as pending and returns
// ErrWaitingForApproval; Resume (approved) or CancelPendingToolCall (declined)
// then picks up where it stopped. Every call gets a result in the history,
// in the order the calls were made.
func (r *ReAct) drainApprovalQueue(ctx context.Context) error {
	for len(r.approvalQueue) > 0 {
		select {
		case <-ctx.Done():
			reactLogger.InfoWithIntention(pkgLogger.IntentionCancel, "Operation cancelled by user during tool execution. History preserved.")
			return ctx.Err()
		default:
		}

		call := r.approvalQueue[0]
		if !r.headApproved && r.requiresApproval(call) {
			r.pendingToolCall = call
			r.status = domain.AgentStatusWaitingForApproval
			return ErrWaitingForApproval
		}
		r.headApproved = false
		r.approvalQueue = r.approvalQueue[1:]

		r.eventEmitter.EmitEvent(events.EventTypeToolCallStart, events.ToolCallStartData{
			ToolName:  string(call.ToolName()),
			Arguments: message.SummarizeToolArgs(call.ToolArguments()),
		})
		msg, err := r.handleToolCall(ctx, call)
		if err != nil {
			return err
		}
		r.printTruncatedToolResult(msg)
		r.state.AddMessage(msg)
	}
	r.pendingToolCall = nil
	return nil
}
