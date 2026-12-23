// Package console arbitrates the terminal between output that streams from many
// goroutines and prompts that need the user's eyes on them.
package console

import (
	"bytes"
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
	turn int // bumped by EndTurn; a hold belongs to the turn it began in
	kept bytes.Buffer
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

// Hold keeps output back until release is called. Holds are exclusive: a second
// caller waits, so two prompts never share the screen. ok is false when the turn
// ended while waiting, and then there is no longer anything to ask about.
//
// release reports whether the hold was still in force. False means EndTurn got
// there first and whatever the user has typed since was not an answer.
func (g *Gate) Hold() (release func() bool, ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	turn := g.turn
	for g.held && g.turn == turn {
		g.free.Wait()
	}
	if g.turn != turn {
		return nil, false
	}
	g.held = true
	var once sync.Once
	return func() bool {
		inForce := false
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			if inForce = g.turn == turn; inForce {
				g.open()
			}
		})
		return inForce
	}, true
}

// EndTurn opens the gate whoever holds it, and dismisses those waiting to. A
// prompt blocked on the terminal cannot be interrupted, so without this a turn
// cancelled at the prompt would leave the session's output held for good.
func (g *Gate) EndTurn() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.turn++
	g.open()
}

// open writes out what was kept. The caller holds mu.
func (g *Gate) open() {
	g.held = false
	if g.kept.Len() > 0 {
		_, _ = g.w.Write(g.kept.Bytes())
		g.kept = bytes.Buffer{} // not Reset: a long hold's buffer need not live on
	}
	g.free.Broadcast()
}
