package console

import (
	"bufio"
	"context"
	"errors"
	"io"
	"testing"
	"testing/synctest"
)

// typed is an input that brings one chunk per read, like a terminal.
type typed chan string

func (c typed) Read(p []byte) (int, error) {
	s, ok := <-c
	if !ok {
		return 0, io.EOF
	}
	return copy(p, s), nil
}

func readSome(t *testing.T, r io.Reader) string {
	t.Helper()
	p := make([]byte, 100)
	n, err := r.Read(p)
	if err != nil {
		t.Errorf("read: %v", err)
	}
	return string(p[:n])
}

func lease(t *testing.T, in *Input, ctx context.Context) *Lease { //nolint:revive // t first reads better here
	t.Helper()
	l, err := in.Lease(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// This is #190: the read a dismissed prompt left behind took the next message.
func TestInputGivesWhatADismissedPromptWaitedForToTheNextReader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		keys := make(typed)
		in := NewInput(keys)
		ctx, dismiss := context.WithCancel(t.Context())
		l := lease(t, in, ctx)
		var err error
		go func() { _, err = l.Read(make([]byte, 10)) }()
		synctest.Wait()

		dismiss()
		synctest.Wait()
		if !errors.Is(err, io.EOF) {
			t.Errorf("the dismissed prompt's read ended with %v, want EOF", err)
		}
		_ = l.Close()
		go func() { keys <- "next message" }()
		if got := readSome(t, in); got != "next message" {
			t.Errorf("next reader got %q", got)
		}
	})
}

// readline may go on reading during a turn, and must not take a prompt's answer.
func TestInputLeaseGoesBeforeTheReaderWithoutOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		keys := make(typed)
		in := NewInput(keys)
		var line string
		go func() { line = readSome(t, in) }()
		synctest.Wait()

		l := lease(t, in, t.Context())
		go func() { keys <- "y"; keys <- "later" }()
		if got := readSome(t, l); got != "y" {
			t.Errorf("the prompt got %q", got)
		}
		if line != "" {
			t.Errorf("the line editor took %q from the prompt", line)
		}
		_ = l.Close()
		synctest.Wait()
		if line != "later" {
			t.Errorf("after the prompt, the line editor got %q", line)
		}
	})
}

func TestInputLeasesAreExclusive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in := NewInput(make(typed))
		first := lease(t, in, t.Context())
		ctx, cancel := context.WithCancel(t.Context())
		var second, third *Lease
		var err error
		go func() { second, err = in.Lease(ctx) }()
		synctest.Wait()
		cancel()
		synctest.Wait()
		if second != nil || err == nil {
			t.Error("a lease cancelled while waiting was granted")
		}
		go func() { third, _ = in.Lease(t.Context()) }()
		synctest.Wait()
		if third != nil {
			t.Error("two leases at once")
		}
		_ = first.Close()
		synctest.Wait()
		if third == nil {
			t.Error("the lease was not passed on")
		}
	})
}

func TestInputDeliversEverythingBeforeTheEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		keys := make(typed)
		in := NewInput(keys)
		go func() { keys <- "abc"; close(keys) }()
		p := make([]byte, 2)
		var got string
		for {
			n, err := in.Read(p)
			got += string(p[:n])
			if err != nil {
				break
			}
		}
		if got != "abc" {
			t.Errorf("got %q", got)
		}
	})
}

// Answers piped to klein are always there first, and are still answers.
func TestDiscardKeepsScriptedInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		keys := make(typed, 1)
		keys <- "y\n"
		l := lease(t, NewInput(keys), t.Context())
		if !l.Discard() {
			t.Error("reported an interrupt")
		}
		if got := readSome(t, l); got != "y\n" {
			t.Errorf("got %q", got)
		}
	})
}

func TestLeaseReadStopsAtTheEndOfAnAnswer(t *testing.T) {
	for _, answer := range []string{"y\n", "\r", "\x03"} {
		synctest.Test(t, func(t *testing.T) {
			keys := make(typed, 1)
			keys <- answer + "next"
			in := NewInput(keys)
			l := lease(t, in, t.Context())
			if _, err := bufio.NewReader(l).ReadString(answer[len(answer)-1]); err != nil {
				t.Error(err)
			}
			_ = l.Close()
			close(keys)
			if got := readSome(t, in); got != "next" {
				t.Errorf("after %q the next reader got %q", answer, got)
			}
		})
	}
}
