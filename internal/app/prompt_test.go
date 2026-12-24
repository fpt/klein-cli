package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/manifoldco/promptui"

	"github.com/fpt/klein-cli/internal/console"
	"github.com/fpt/klein-cli/pkg/message"
)

func TestAskHoldsOutputAndOtherPrompts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var screen strings.Builder
		gate := console.NewGate(&screen)
		a := &Agent{out: gate}
		answer := make(chan struct{})
		for range 2 {
			go func() {
				_ = a.ask(t.Context(), func(_ context.Context, w io.Writer) error {
					fmt.Fprint(w, "question ")
					<-answer
					return nil
				})
			}()
		}
		synctest.Wait()
		fmt.Fprint(gate, "worker ")
		if got := screen.String(); got != "question " {
			t.Errorf("while the first question waits, the screen shows %q", got)
		}
		answer <- struct{}{}
		synctest.Wait()
		if got := screen.String(); got != "question worker question " {
			t.Errorf("after one answer, the screen shows %q", got)
		}
		answer <- struct{}{}
	})
}

// An answer that comes in as the turn ends is not one.
func TestAskIsWithdrawnWithItsTurn(t *testing.T) {
	t.Parallel()
	for name, out := range map[string]io.Writer{"gate": console.NewGate(io.Discard), "plain writer": io.Discard} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := &Agent{out: out}
			ctx, cancel := context.WithCancel(t.Context())
			err := a.ask(ctx, func(ctx context.Context, _ io.Writer) error {
				cancel()
				<-ctx.Done()
				return nil
			})
			if !errors.Is(err, errPromptWithdrawn) {
				t.Errorf("err = %v, want %v", err, errPromptWithdrawn)
			}
		})
	}
}

// The menu reads Ctrl+C as a key, so the prompt has to end the turn: the model
// must get no further request, nor any later call of the same turn run.
func TestCtrlCAtAQuestionEndsTheTurn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		ends bool
	}{
		"ctrl-c":       {promptui.ErrInterrupt, true},
		"end of input": {promptui.ErrEOF, false},
		"answered":     {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := &responsesServer{steps: []responsesStep{{Text: "done"}}}
			director := &scriptedDirector{}
			a := newDirectedAgent(t, srv, t.TempDir(), director)
			a.interactive = true
			a.settings.Codex.SandboxMode = sandboxReadOnly // so that a grant needs a yes
			a.confirm = func(context.Context, io.Writer, string) (bool, error) { return tc.err == nil, tc.err }
			director.script = func(call callFunc) {
				call("Task", task("write", message.ToolArgumentValues{"write_paths": []any{"a.txt"}}))
			}
			resp, err := a.Invoke(t.Context(), "go", "code")
			if got := errors.Is(err, errCancelledAtPrompt); got != tc.ends || (resp == nil) != tc.ends {
				t.Errorf("Invoke = %v, %v; want the turn cancelled = %v", resp, err, tc.ends)
			}
		})
	}
}

// A background agent's question belongs to no turn, so it must not end the one
// that happens to be running.
func TestCtrlCEndsOnlyItsOwnTurn(t *testing.T) {
	t.Parallel()
	director := &scriptedDirector{}
	a := newDirectedAgent(t, &responsesServer{}, t.TempDir(), director)
	director.script = func(callFunc) {
		_ = a.ask(context.Background(), func(context.Context, io.Writer) error { return promptui.ErrInterrupt })
	}
	if _, err := a.Invoke(t.Context(), "go", "code"); err != nil {
		t.Errorf("the running turn ended: %v", err)
	}
}

// Ctrl+C ends the turn in klein's own loop too, where the question is a tool call.
func TestCtrlCAtAQuestionStopsTheLoop(t *testing.T) {
	t.Parallel()
	srv := &responsesServer{steps: []responsesStep{
		{Tool: "AskUserQuestion", Args: map[string]any{"question": "which?"}}, {Text: "carried on"},
	}}
	a := newDirectedAgent(t, srv, t.TempDir(), nil)
	a.codexBackend = nil
	a.llmClient = <-a.worker.slots
	a.SetInteractiveInputHandler(func(ctx context.Context, _ string, _ []string) (string, error) {
		return "", a.ask(ctx, func(context.Context, io.Writer) error { return promptui.ErrInterrupt })
	})
	if _, err := a.Invoke(t.Context(), "go", "code"); !errors.Is(err, errCancelledAtPrompt) {
		t.Errorf("err = %v, want %v", err, errCancelledAtPrompt)
	}
	if n := len(srv.bodies); n != 1 {
		t.Errorf("the model got %d requests, want 1", n)
	}
	for _, m := range a.sharedState.GetMessages() {
		if m.Type() == message.MessageTypeAssistant && strings.Contains(m.Content(), "carried on") {
			t.Error("the turn went on")
		}
	}
}

// A worker that streams while a question is up is heard only after the answer,
// whatever that is, and then in full and without cursor movements, which would
// land on whatever line is current by then.
func TestWorkerStreamWaitsForTheAnswer(t *testing.T) {
	t.Parallel()
	const question = "Approve? [y/N] "
	for name, answer := range map[string]error{
		"yes": nil, "no": errGrantDeclined, "ctrl-c": promptui.ErrInterrupt,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			srv := &responsesServer{steps: []responsesStep{
				{Text: "Let me look.", Tool: "Read", Args: map[string]any{"file_path": "a.txt"}}, {Text: "It says x."},
			}}
			var screen strings.Builder
			director := &scriptedDirector{}
			a := newDirectedAgent(t, srv, dir, director)
			a.out = console.NewGate(&screen)
			director.script = func(call callFunc) {
				ctx, done, err := a.withinTurn(t.Context())
				if err != nil {
					t.Error(err)
					return
				}
				defer done()
				got := a.ask(ctx, func(_ context.Context, w io.Writer) error {
					before := screen.Len()
					fmt.Fprint(w, question)
					wantText(t, "report", call("Task", task("look", nil)), "It says x.")
					if shown := screen.String()[before:]; shown != question {
						t.Errorf("while asking, the screen shows %q", shown)
					}
					return answer
				})
				if !errors.Is(got, answer) {
					t.Errorf("answer = %v, want %v", got, answer)
				}
			}
			_, err := a.Invoke(t.Context(), "go", "code")
			if cancelled := errors.Is(err, errCancelledAtPrompt); cancelled != (name == "ctrl-c") {
				t.Errorf("Invoke: %v", err)
			}
			_, after, _ := strings.Cut(screen.String(), question)
			for _, want := range []string{"Let me look.\n", "] Read map", "It says x.\n"} {
				if strings.Count(after, want) != 1 {
					t.Errorf("after the answer, %q is not there once:\n%q", want, after)
				}
			}
			for _, bad := range []string{`{"file_path"`, "\r"} {
				if strings.Contains(after, bad) {
					t.Errorf("after the answer, the screen has %q:\n%q", bad, after)
				}
			}
		})
	}
}
