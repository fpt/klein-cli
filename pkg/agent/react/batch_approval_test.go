package react

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/agent/state"
	"github.com/fpt/klein-cli/pkg/message"
)

// approvalHarness is a ReAct whose model makes one tool-calling turn (calls)
// and then answers "done", over tools where every name in gated needs
// approval. It records which tools actually ran.
type approvalHarness struct {
	r     *ReAct
	st    *state.MessageState
	ran   []string
	turns int
}

func newApprovalHarness(t *testing.T, gated []string, calls ...*message.ToolCallMessage) *approvalHarness {
	t.Helper()
	h := &approvalHarness{st: state.NewMessageState()}
	tools := map[message.ToolName]message.Tool{"Read": &stubTool{name: "Read"}}
	for _, g := range gated {
		tools[message.ToolName(g)] = &approvalTool{stubTool: stubTool{name: g}, requires: true}
	}
	tm := &mockToolManager{
		getToolsFunc: func() map[message.ToolName]message.Tool { return tools },
		callToolFunc: func(_ context.Context, name message.ToolName, _ message.ToolArgumentValues) (message.ToolResult, error) {
			h.ran = append(h.ran, string(name))
			return message.ToolResult{Text: "ok"}, nil
		},
	}
	llm := &mockLLM{
		chatWithToolChoiceFunc: func(context.Context, []message.Message, domain.ToolChoice) (message.Message, error) {
			h.turns++
			if h.turns == 1 {
				if len(calls) == 1 {
					return calls[0], nil
				}
				return message.NewToolCallBatch(calls), nil
			}
			return message.NewChatMessage(message.MessageTypeAssistant, "done"), nil
		},
	}
	h.r, _ = NewReAct(llm, tm, h.st, noopSituation{}, 5)
	t.Cleanup(h.r.Close)
	return h
}

func call(name string) *message.ToolCallMessage {
	return message.NewToolCallMessage(message.ToolName(name), message.ToolArgumentValues{})
}

// pendingName is the name of the call the loop is paused on.
func (h *approvalHarness) pendingName() string {
	if c, ok := h.r.GetPendingToolCall().(*message.ToolCallMessage); ok {
		return string(c.ToolName())
	}
	return ""
}

// transcript summarizes the tool calls and results in the history, in order.
func (h *approvalHarness) transcript() []string {
	var out []string
	for _, m := range h.st.GetMessages() {
		switch v := m.(type) {
		case *message.ToolCallMessage:
			out = append(out, "call:"+string(v.ToolName()))
		case *message.ToolResultMessage:
			if v.Error != "" {
				out = append(out, "declined")
			} else {
				out = append(out, "result")
			}
		}
	}
	return out
}

func mustWait(t *testing.T, err error, step string) {
	t.Helper()
	if !errors.Is(err, ErrWaitingForApproval) {
		t.Fatalf("%s: err = %v, want ErrWaitingForApproval", step, err)
	}
}

// The reproduction from #171: a batch of two calls that each need approval
// must pause before each, not run both unasked.
func TestBatchPausesBeforeEachGatedCall(t *testing.T) {
	h := newApprovalHarness(t, []string{"mcp_delete"}, call("mcp_delete"), call("mcp_delete"))

	_, err := h.r.Run(context.Background(), "go")
	mustWait(t, err, "run")
	if len(h.ran) != 0 {
		t.Fatalf("ran %v before any approval", h.ran)
	}
	_, err = h.r.Resume(context.Background()) // approve the first
	mustWait(t, err, "after first approval")
	if fmt.Sprint(h.ran) != "[mcp_delete]" {
		t.Fatalf("after one approval ran %v", h.ran)
	}
	if _, err := h.r.Resume(context.Background()); err != nil { // approve the second
		t.Fatalf("after second approval: %v", err)
	}
	if fmt.Sprint(h.ran) != "[mcp_delete mcp_delete]" {
		t.Errorf("ran %v", h.ran)
	}
	want := "[call:mcp_delete call:mcp_delete result result]"
	if got := fmt.Sprint(h.transcript()); got != want {
		t.Errorf("transcript %s, want %s", got, want)
	}
}

// Ungated calls ahead of a gated one run; the loop pauses at the gated one.
// Declining it records a declined result, and the rest of the turn goes on.
func TestBatchMixedDeclineThenContinue(t *testing.T) {
	h := newApprovalHarness(t, []string{"Write"}, call("Read"), call("Write"), call("Read"))

	_, err := h.r.Run(context.Background(), "go")
	mustWait(t, err, "run")
	if fmt.Sprint(h.ran) != "[Read]" || h.pendingName() != "Write" {
		t.Fatalf("ran %v, pending %q", h.ran, h.pendingName())
	}
	h.r.CancelPendingToolCall()
	if _, err := h.r.Resume(context.Background()); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if fmt.Sprint(h.ran) != "[Read Read]" {
		t.Errorf("ran %v, want the declined Write skipped", h.ran)
	}
	want := "[call:Read call:Write call:Read result declined result]"
	if got := fmt.Sprint(h.transcript()); got != want {
		t.Errorf("transcript %s, want %s", got, want)
	}
}

// A declined single call is in the history its declined result answers.
// (Before, the call was only recorded on approval, so declining left a result
// with no call — which Anthropic rejects.)
func TestDeclinedSingleCallKeepsItsCall(t *testing.T) {
	h := newApprovalHarness(t, []string{"Write"}, call("Write"))

	_, err := h.r.Run(context.Background(), "go")
	mustWait(t, err, "run")
	h.r.CancelPendingToolCall()
	if _, err := h.r.Resume(context.Background()); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if len(h.ran) != 0 {
		t.Errorf("declined call ran: %v", h.ran)
	}
	if got := fmt.Sprint(h.transcript()); got != "[call:Write declined]" {
		t.Errorf("transcript %s", got)
	}
}

// lookupManager hides a tool from GetTools (deferred, not yet loaded) while
// GetTool still finds it, as DeferredToolManager does.
type lookupManager struct {
	*mockToolManager
	hidden message.Tool
}

func (l lookupManager) GetTool(name message.ToolName) (message.Tool, bool) {
	if name == l.hidden.Name() {
		return l.hidden, true
	}
	t, ok := l.GetTools()[name]
	return t, ok
}

// A deferred tool called by name before ToolSearch loaded it is still gated.
func TestDeferredGatedToolIsStillGated(t *testing.T) {
	hidden := &approvalTool{stubTool: stubTool{name: "mcp_delete"}, requires: true}
	ran := false
	tm := lookupManager{
		mockToolManager: &mockToolManager{
			getToolsFunc: func() map[message.ToolName]message.Tool {
				return map[message.ToolName]message.Tool{"Read": &stubTool{name: "Read"}}
			},
			callToolFunc: func(context.Context, message.ToolName, message.ToolArgumentValues) (message.ToolResult, error) {
				ran = true
				return message.ToolResult{Text: "ok"}, nil
			},
		},
		hidden: hidden,
	}
	llm := &mockLLM{chatWithToolChoiceFunc: func(context.Context, []message.Message, domain.ToolChoice) (message.Message, error) {
		return call("mcp_delete"), nil
	}}
	r, _ := NewReAct(llm, tm, state.NewMessageState(), noopSituation{}, 5)
	defer r.Close()
	_, err := r.Run(context.Background(), "go")
	mustWait(t, err, "run")
	if ran {
		t.Error("deferred gated tool ran without approval")
	}
}
