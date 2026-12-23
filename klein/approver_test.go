package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/fpt/klein-cli/internal/console"
	"github.com/fpt/klein-cli/pkg/agentserver"
)

// askInBackground starts an approval and returns once its prompt is on screen.
func askInBackground(t *testing.T, gate *console.Gate, screen *bytes.Buffer) (io.Writer, <-chan bool) {
	t.Helper()
	in, keys := io.Pipe()
	prompted := make(chan struct{})
	approver := terminalApprover{backend: "codex", gate: gate, in: in, out: writerFunc(func(p []byte) (int, error) {
		defer close(prompted)
		return screen.Write(p)
	})}
	answer := make(chan bool, 1)
	go func() {
		answer <- approver.Approve(context.Background(), agentserver.ApprovalRequest{Summary: "cargo test"})
	}()
	select {
	case <-prompted:
	case <-time.After(5 * time.Second):
		t.Fatal("no prompt")
	}
	return keys, answer
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// The prompt has to stay the last thing on screen while a subagent streams.
func TestApprovalPromptIsNotBuriedByStreamingOutput(t *testing.T) {
	for _, tc := range []struct {
		typed string
		want  bool
	}{{"y\n", true}, {"yes\r\n", true}, {"\n", false}, {"n\n", false}} {
		t.Run(strings.TrimSpace(tc.typed), func(t *testing.T) {
			var screen bytes.Buffer
			gate := console.NewGate(&screen)
			keys, answer := askInBackground(t, gate, &screen)

			fmt.Fprint(gate, "subagent chatter")
			if got := screen.String(); !strings.HasSuffix(got, "Approve? [y/N] ") {
				t.Errorf("prompt is not last on screen: %q", got)
			}
			fmt.Fprint(keys, tc.typed)
			if got := <-answer; got != tc.want {
				t.Errorf("answered %q: approved = %v, want %v", tc.typed, got, tc.want)
			}
			if got := screen.String(); !strings.HasSuffix(got, "subagent chatter") {
				t.Errorf("held output was not written after the answer: %q", got)
			}
		})
	}
}

// Ctrl+C at the prompt ends the turn but cannot interrupt the read. What is
// typed next is meant for the REPL, and must not approve the abandoned command.
func TestApprovalAnsweredAfterItsTurnIsDeclined(t *testing.T) {
	var screen bytes.Buffer
	gate := console.NewGate(&screen)
	keys, answer := askInBackground(t, gate, &screen)
	gate.EndTurn()
	fmt.Fprint(gate, "next turn")
	if got := screen.String(); !strings.HasSuffix(got, "next turn") {
		t.Errorf("output still held after the turn ended: %q", got)
	}
	fmt.Fprint(keys, "y\n")
	if <-answer {
		t.Error("a line typed after the turn ended approved the command")
	}
}

// A question queued behind another may be withdrawn before its turn comes, and
// then there is nothing left to ask.
func TestWithdrawnApprovalIsNotAsked(t *testing.T) {
	var screen bytes.Buffer
	gate := console.NewGate(&screen)
	ctx, withdraw := context.WithCancel(context.Background())
	withdraw()
	approver := terminalApprover{backend: "codex", gate: gate, in: strings.NewReader("y\n"), out: &screen}
	if approver.Approve(ctx, agentserver.ApprovalRequest{Summary: "make"}) {
		t.Error("a withdrawn request was approved")
	}
	fmt.Fprint(gate, "output")
	if got := screen.String(); got != "output" {
		t.Errorf("screen shows %q, want only the output that followed", got)
	}
}
