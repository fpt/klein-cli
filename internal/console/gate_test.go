package console

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
)

func TestGateKeepsOutputInOrderWhileHeld(t *testing.T) {
	var out bytes.Buffer
	g := NewGate(&out)
	fmt.Fprint(g, "a")
	_, release, ok := g.Hold(t.Context())
	if !ok {
		t.Fatal("hold on an open gate was refused")
	}
	fmt.Fprint(g, "b")
	fmt.Fprint(g, "c")
	if got := out.String(); got != "a" {
		t.Fatalf("while held, wrote %q, want %q", got, "a")
	}
	if !release() {
		t.Error("release reported the hold was no longer in force")
	}
	fmt.Fprint(g, "d")
	if got := out.String(); got != "abcd" {
		t.Errorf("after release, wrote %q, want %q", got, "abcd")
	}
}

func TestGateHoldsAreExclusive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := NewGate(&bytes.Buffer{})
		_, first, _ := g.Hold(t.Context())
		second := false
		go func() {
			_, release, ok := g.Hold(t.Context())
			second = ok
			release()
		}()
		synctest.Wait()
		if second {
			t.Fatal("second hold began while the first was in force")
		}
		first()
		synctest.Wait()
		if !second {
			t.Error("second hold never began")
		}
	})
}

func TestGateEndTurnOpensAndDismisses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		g := NewGate(&out)
		asking, stale, _ := g.Hold(t.Context())
		fmt.Fprint(g, "kept")
		dismissed := false
		go func() {
			_, _, ok := g.Hold(t.Context())
			dismissed = !ok
		}()
		synctest.Wait()

		g.EndTurn()
		synctest.Wait()
		if got := out.String(); got != "kept" {
			t.Errorf("after EndTurn, wrote %q, want %q", got, "kept")
		}
		if asking.Err() == nil {
			t.Error("the prompt on screen outlived its turn")
		}
		if !dismissed {
			t.Error("a waiting hold outlived its turn")
		}

		// The old prompt returning late must not open the next turn's hold.
		_, next, _ := g.Hold(t.Context())
		if stale() {
			t.Error("a hold from an ended turn reported itself in force")
		}
		fmt.Fprint(g, "+more")
		if got := out.String(); got != "kept" {
			t.Errorf("stale release opened the gate: wrote %q", got)
		}
		next()
	})
}

func TestGateLosesNothingUnderConcurrency(t *testing.T) {
	var out bytes.Buffer
	g := NewGate(&out)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				fmt.Fprint(g, "x")
			}
		})
		wg.Go(func() {
			for range 50 {
				if _, release, ok := g.Hold(t.Context()); ok {
					release()
				}
			}
		})
	}
	wg.Wait()
	if got := strings.Count(out.String(), "x"); got != 1600 {
		t.Errorf("wrote %d of 1600", got)
	}
}

// Withdrawing one request must not disturb the prompt that is up for another.
func TestGateDropsAWithdrawnHoldFromTheQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := NewGate(&bytes.Buffer{})
		asking, release, _ := g.Hold(t.Context())
		ctx, withdraw := context.WithCancel(t.Context())
		refused := false
		go func() {
			_, _, ok := g.Hold(ctx)
			refused = !ok
		}()
		synctest.Wait()
		withdraw()
		synctest.Wait()
		if !refused {
			t.Error("a withdrawn request is still waiting")
		}
		if asking.Err() != nil || !release() {
			t.Error("the prompt on screen was dismissed too")
		}
	})
}
