package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"testing"

	"github.com/fpt/klein-cli/internal/console"
	"github.com/fpt/klein-cli/internal/permission"
)

// A prompt abandoned with Ctrl+C never lets go of the gate itself, so the end of
// the turn has to, or the REPL would go on in silence.
func TestInvokeLeavesTheOutputGateOpen(t *testing.T) {
	var screen bytes.Buffer
	gate := console.NewGate(&screen)
	a := newTestAgent(t)
	a.out = gate
	if _, _, ok := gate.Hold(t.Context()); !ok {
		t.Fatal("could not hold the gate")
	}
	fmt.Fprint(gate, "held")
	if screen.Len() != 0 {
		t.Fatalf("gate was not held: %q", screen.String())
	}
	if _, err := a.Invoke(context.Background(), "hello", "code"); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(screen.Bytes(), []byte("held")) {
		t.Errorf("output is still held after the turn: %q", screen.String())
	}
}

func TestApproveGrantHoldsOutputWhileAsking(t *testing.T) {
	var screen bytes.Buffer
	gate := console.NewGate(&screen)
	a := &Agent{interactive: true, sessionRules: &permission.RuleSet{}, permRules: &permission.RuleSet{}, out: gate}
	a.confirm = func(context.Context, io.Writer, string) (bool, error) {
		fmt.Fprint(gate, "another worker")
		if screen.Len() != 0 {
			t.Errorf("wrote %q over the question", screen.String())
		}
		return true, nil
	}
	if err := a.approveGrant(context.Background(), "worker-1", workerGrant{bash: true}); err != nil {
		t.Fatal(err)
	}
	if got := screen.String(); got != "another worker" {
		t.Errorf("after the answer, wrote %q", got)
	}
}
