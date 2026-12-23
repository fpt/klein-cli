package console

import (
	"bytes"
	"context"
	"io"
	"os"
	"sync"
	"time"

	"golang.org/x/term"
)

// Input shares one input among everything that reads it: the REPL's line editor
// and the prompts that interrupt it.
//
// A read of a terminal cannot be called off. A prompt that is dismissed while
// waiting for a key leaves its read behind, and that read takes the next thing
// typed, whoever it was meant for. So nobody reads the terminal directly. Input
// does, one read at a time and only when somebody wants it, and what a read
// brings in belongs to whoever is asking by then.
//
// Input itself is the reader for the owner that is there all along, the REPL. A
// prompt takes a Lease, and while it lasts Input's own Read waits.
type Input struct {
	r io.Reader
	// unbuffer puts the terminal in a mode where typed keys can be read before
	// Enter, and returns the way back. Nil when the input is not a terminal.
	unbuffer func() (restore func())

	mu      sync.Mutex
	changed chan struct{} // closed and replaced whenever anything below changes
	buf     []byte        // read, and not yet asked for
	err     error         // what ended the last read, once buf is used up
	reading bool
	lease   *Lease // nil: Input's own reader has it
}

// Stdin is the process's standard input. Code that prompts must read it through
// here and never through os.Stdin.
var Stdin = sync.OnceValue(func() *Input { return newFileInput(os.Stdin) })

// newFileInput returns an Input over f, which may be a terminal.
func newFileInput(f *os.File) *Input {
	in := NewInput(f)
	if fd := int(f.Fd()); term.IsTerminal(fd) { //nolint:gosec // a descriptor fits an int
		in.unbuffer = func() func() {
			state, err := term.MakeRaw(fd)
			if err != nil {
				return func() {}
			}
			return func() { _ = term.Restore(fd, state) }
		}
	}
	return in
}

// NewInput returns an Input over r, which it treats as not being a terminal.
func NewInput(r io.Reader) *Input {
	return &Input{r: r, changed: make(chan struct{})}
}

// Read implements io.Reader for the owner without a lease.
func (in *Input) Read(p []byte) (int, error) { return in.read(context.Background(), nil, p) }

// Close does nothing: the input outlives its readers.
func (*Input) Close() error { return nil }

// Lease is a turn at the input. Its reads end with io.EOF once it is over.
type Lease struct {
	in     *Input
	ctx    context.Context //nolint:containedctx // Read has no other way to be told
	cancel context.CancelFunc
}

// Lease takes the input for as long as ctx lasts or until Close, waiting for
// any other lease to end first. It fails only when ctx ends before that.
func (in *Input) Lease(ctx context.Context) (*Lease, error) {
	ctx, cancel := context.WithCancel(ctx)
	l := &Lease{in: in, ctx: ctx, cancel: cancel}
	in.mu.Lock()
	defer in.mu.Unlock()
	for in.lease != nil && ctx.Err() == nil {
		in.wait(ctx)
	}
	if err := ctx.Err(); err != nil {
		cancel()
		return nil, err //nolint:wrapcheck // the caller's own context
	}
	in.lease = l
	in.notify()
	return l, nil
}

// answerEnds are the keys that finish an answer: Enter, either way a terminal
// sends it, and Ctrl+C.
const answerEnds = "\r\n\x03"

// Read implements io.Reader. One call never goes past the end of an answer.
// Prompts read through buffers of their own, which would otherwise take in what
// was typed after the answer and be thrown away with it.
func (l *Lease) Read(p []byte) (int, error) { return l.in.read(l.ctx, l, p) }

// Close hands the input back. Anything it did not read is left for the next.
func (l *Lease) Close() error {
	l.cancel()
	l.in.mu.Lock()
	defer l.in.mu.Unlock()
	if l.in.lease == l {
		l.in.lease = nil
		l.in.notify()
	}
	return nil
}

// quiet is how long the terminal must bring nothing for Discard to take it that
// everything typed so far has arrived.
const quiet = 20 * time.Millisecond

// keyInterrupt is Ctrl+C as a key, which is what it is while unbuffered.
const keyInterrupt = 0x03

// Discard drops everything typed before now, so that it cannot answer a
// question that was not on screen yet. That includes a line still missing its
// Enter. It reports false when Ctrl+C was among what it dropped.
//
// Input that is not a terminal is left alone: a script's answers are always
// there before the question.
func (l *Lease) Discard() bool {
	in := l.in
	if in.unbuffer == nil {
		return true
	}
	defer in.unbuffer()()

	in.mu.Lock()
	defer in.mu.Unlock()
	interrupted := false
	for {
		interrupted = interrupted || bytes.IndexByte(in.buf, keyInterrupt) >= 0
		in.buf = nil
		if in.err != nil || l.ctx.Err() != nil {
			break
		}
		in.fill()
		ctx, cancel := context.WithTimeout(l.ctx, quiet)
		in.wait(ctx)
		cancel()
		if len(in.buf) == 0 {
			break // the read goes on, and brings the answer
		}
	}
	return !interrupted
}

// read serves owner, which is nil for the reader without a lease.
func (in *Input) read(ctx context.Context, owner *Lease, p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	for {
		switch {
		case ctx.Err() != nil:
			return 0, io.EOF
		case in.lease != owner:
		case len(in.buf) > 0:
			next := in.buf
			if owner != nil {
				if end := bytes.IndexAny(next, answerEnds); end >= 0 {
					next = next[:end+1]
				}
			}
			n := copy(p, next)
			in.buf = in.buf[n:]
			return n, nil
		case in.err != nil:
			err := in.err
			in.err = nil
			return 0, err
		default:
			in.fill()
		}
		in.wait(ctx)
	}
}

// fill starts a read unless one is under way. The caller holds mu.
func (in *Input) fill() {
	if in.reading {
		return
	}
	in.reading = true
	go func() {
		b := make([]byte, 4096)
		n, err := in.r.Read(b)
		in.mu.Lock()
		defer in.mu.Unlock()
		in.reading = false
		in.buf = append(in.buf, b[:n]...)
		in.err = err
		in.notify()
	}()
}

// wait gives up mu until something changes or ctx ends.
func (in *Input) wait(ctx context.Context) {
	changed := in.changed
	in.mu.Unlock()
	defer in.mu.Lock()
	select {
	case <-changed:
	case <-ctx.Done():
	}
}

// notify wakes every wait. The caller holds mu.
func (in *Input) notify() {
	close(in.changed)
	in.changed = make(chan struct{})
}
