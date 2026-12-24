package app

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/manifoldco/promptui"

	"github.com/fpt/klein-cli/internal/permission"
	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/message"
)

// pendingCall is a ReAct waiting on one tool call. As in the real one, resuming
// runs the call unless it was cancelled first.
type pendingCall struct {
	domain.ReAct
	call               message.Message
	cancelled, resumed bool
}

func (p *pendingCall) CancelPendingToolCall() { p.cancelled = true }
func (p *pendingCall) Resume(context.Context) (message.Message, error) {
	p.resumed = true
	return message.NewChatMessage(message.MessageTypeAssistant, "done"), nil
}

func TestApprovalRunsTheCallOnlyOnAnExplicitYes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, choice string
		promptErr    error
		runs, ends   bool
	}{
		{name: "yes", choice: choiceYes, runs: true},
		{name: "always", choice: choiceAlways, runs: true},
		{name: "no", choice: choiceNo},
		{name: "unknown answer", choice: "Maybe"},
		{name: "ctrl-c", promptErr: promptui.ErrInterrupt, ends: true},
		{name: "ctrl-c with yes highlighted", choice: choiceYes, promptErr: promptui.ErrInterrupt, ends: true},
		{name: "end of input", promptErr: promptui.ErrEOF, ends: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := &Agent{out: io.Discard, workingDir: t.TempDir(), permRules: &permission.RuleSet{}}
			call := &pendingCall{}
			_, err := a.applyApprovalChoice(context.Background(), call, toolWrite, "a.txt", tc.choice, tc.promptErr)
			if ran := call.resumed && !call.cancelled; ran != tc.runs {
				t.Errorf("call ran = %v, want %v", ran, tc.runs)
			}
			if ended := errors.Is(err, errCancelledAtPrompt); ended != tc.ends || call.resumed == tc.ends {
				t.Errorf("turn ended = %v (resumed = %v), want %v", ended, call.resumed, tc.ends)
			}
		})
	}
}
