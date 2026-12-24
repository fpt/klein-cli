// Package console arbitrates the terminal between output that streams from many
// goroutines and prompts that need the user's eyes on them.
package console

import (
	"bytes"
	"context"
	"io"
	"sync"
)

// Gate is a writer that can be held while a prompt waits for its answer. Writes
// made meanwhile are kept, in order, and written out when the hold ends, so a
// subagent streaming in parallel cannot scroll the question out of sight.
//
// Whoever holds the gate writes the prompt itself to the underlying writer.
type Gate struct {
	w io.Writer

	mu   sync.Mutex
	free *sync.Cond // signaled when held or turn changes
	held bool
	// dismiss ends the prompt the gate is held for.
	dismiss context.CancelFunc
	turn    int // bumped by EndTurn; a hold belongs to the turn it began in
	kept    bytes.Buffer
}

// NewGate returns an open gate in front of w.
func NewGate(w io.Writer) *Gate {
	g := &Gate{w: w}
	g.free = sync.NewCond(&g.mu)
	return g
}

// Write passes p on, or keeps it while the gate is held.
func (g *Gate) Write(p []byte) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held {
		return g.kept.Write(p) //nolint:wrapcheck // bytes.Buffer.Write never fails
	}
	return g.w.Write(p) //nolint:wrapcheck // a writer in front of a writer adds nothing to say
}

// Terminal is the writer behind the gate, for the prompt that holds it.
func (g *Gate) Terminal() io.Writer { return g.w }

// Hold keeps output back until release is called. Holds are exclusive: a second
// caller waits, so two prompts never share the screen. ok is false when there is
// no longer anything to ask about, because ctx or the turn ended while waiting.
//
// asking ends with ctx or the turn, and then the prompt must be taken down.
// release reports whether it was still wanted. False means that whatever the
// user has typed since was not an answer.
func (g *Gate) Hold(ctx context.Context) (asking context.Context, release func() bool, ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	turn := g.turn
	defer context.AfterFunc(ctx, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.free.Broadcast()
	})()
	for g.held && g.turn == turn && ctx.Err() == nil {
		g.free.Wait()
	}
	if g.turn != turn || ctx.Err() != nil {
		return nil, nil, false
	}
	asking, cancel := context.WithCancel(ctx)
	g.held, g.dismiss = true, cancel
	var once sync.Once
	return asking, func() bool {
		wanted := false
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			wanted = asking.Err() == nil
			cancel()
			if g.turn == turn {
				g.open()
			}
		})
		return wanted
	}, true
}

// EndTurn opens the gate and dismisses every prompt, shown or waiting. The turn
// that asked is over, so no answer can matter any more.
func (g *Gate) EndTurn() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.turn++
	if g.dismiss != nil {
		g.dismiss()
	}
	g.open()
}

// open writes out what was kept. The caller holds mu.
func (g *Gate) open() {
	g.held, g.dismiss = false, nil
	if g.kept.Len() > 0 {
		_, _ = g.w.Write(g.kept.Bytes())
		g.kept = bytes.Buffer{} // not Reset: a long hold's buffer need not live on
	}
	g.free.Broadcast()
}
