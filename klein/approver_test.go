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

// prompt is an approval on screen, waiting for keys.
type prompt struct {
	screen *bytes.Buffer // written only while the prompt is not
	gate   *console.Gate
	in     *console.Input
	keys   io.Writer
	answer chan bool
}

// ask starts an approval and returns once its question is on screen.
func ask(t *testing.T, ctx context.Context) *prompt { //nolint:revive // t first reads better here
	t.Helper()
	r, w := io.Pipe()
	t.Cleanup(func() { _ = w.Close() })
	p := &prompt{screen: &bytes.Buffer{}, in: console.NewInput(r), keys: w, answer: make(chan bool, 1)}
	p.gate = console.NewGate(p.screen)
	asked := make(chan struct{}, 2)
	approver := terminalApprover{backend: "codex", gate: p.gate, in: p.in, out: writerFunc(func(b []byte) (int, error) {
		defer func() { asked <- struct{}{} }()
		return p.screen.Write(b)
	})}
	go func() { p.answer <- approver.Approve(ctx, agentserver.ApprovalRequest{Summary: "cargo test"}) }()
	select {
	case <-asked:
	case <-time.After(5 * time.Second):
		t.Fatal("no prompt")
	}
	return p
}

func (p *prompt) verdict(t *testing.T) bool {
	t.Helper()
	select {
	case v := <-p.answer:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("the prompt never ended")
		return false
	}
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
			p := ask(t, t.Context())
			fmt.Fprint(p.gate, "subagent chatter")
			if got := p.screen.String(); !strings.HasSuffix(got, "Approve? [y/N] ") {
				t.Errorf("prompt is not last on screen: %q", got)
			}
			fmt.Fprint(p.keys, tc.typed)
			if got := p.verdict(t); got != tc.want {
				t.Errorf("answered %q: approved = %v, want %v", tc.typed, got, tc.want)
			}
			if got := p.screen.String(); !strings.HasSuffix(got, "subagent chatter") {
				t.Errorf("held output was not written after the answer: %q", got)
			}
		})
	}
}

// Whatever takes the question away, it is a no, output flows again, and what is
// typed next goes to the REPL.
func TestDismissedApprovalDeclinesAndLeavesTheKeyboard(t *testing.T) {
	for name, dismiss := range map[string]func(p *prompt, withdraw func()){
		"turn ended": func(p *prompt, _ func()) { p.gate.EndTurn() },
		"withdrawn":  func(_ *prompt, withdraw func()) { withdraw() },
	} {
		t.Run(name, func(t *testing.T) {
			ctx, withdraw := context.WithCancel(t.Context())
			defer withdraw()
			p := ask(t, ctx)
			dismiss(p, withdraw)
			if p.verdict(t) {
				t.Error("a dismissed question was approved")
			}
			fmt.Fprint(p.gate, "next turn")
			if got := p.screen.String(); !strings.HasSuffix(got, "next turn") {
				t.Errorf("output is still held: %q", got)
			}
			go fmt.Fprint(p.keys, "y\n")
			b := make([]byte, 10)
			if n, err := p.in.Read(b); err != nil || string(b[:n]) != "y\n" {
				t.Errorf("the REPL read %q, %v", b[:n], err)
			}
		})
	}
}

// A question queued behind another may be withdrawn before its turn comes, and
// then there is nothing left to ask.
func TestWithdrawnApprovalIsNotAsked(t *testing.T) {
	var screen bytes.Buffer
	gate := console.NewGate(&screen)
	ctx, withdraw := context.WithCancel(t.Context())
	withdraw()
	approver := terminalApprover{backend: "codex", gate: gate, in: console.NewInput(strings.NewReader("y\n")), out: &screen}
	if approver.Approve(ctx, agentserver.ApprovalRequest{Summary: "make"}) {
		t.Error("a withdrawn request was approved")
	}
	fmt.Fprint(gate, "output")
	if got := screen.String(); got != "output" {
		t.Errorf("screen shows %q, want only the output that followed", got)
	}
}

func TestApprovalNeedsAFinishedLine(t *testing.T) {
	var screen bytes.Buffer
	approver := terminalApprover{
		backend: "codex", gate: console.NewGate(&screen), in: console.NewInput(strings.NewReader("y")), out: &screen,
	}
	if approver.Approve(t.Context(), agentserver.ApprovalRequest{Summary: "make"}) {
		t.Error("approved by input that ended before Enter")
	}
}

// One read of the terminal can bring the answer and the next message together.
func TestApprovalLeavesWhatFollowsTheAnswer(t *testing.T) {
	p := ask(t, t.Context())
	fmt.Fprint(p.keys, "y\nnext message\n")
	if !p.verdict(t) {
		t.Error("not approved")
	}
	go fmt.Fprint(p.keys, "too late\n") // so that a loss fails instead of hanging
	b := make([]byte, 100)
	if n, err := p.in.Read(b); err != nil || string(b[:n]) != "next message\n" {
		t.Errorf("the REPL read %q, %v", b[:n], err)
	}
}
