package console

import (
	"fmt"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// openTerminal returns the two ends of a pseudo-terminal: what is written to
// keyboard is typed at tty.
func openTerminal(t *testing.T) (keyboard, tty *os.File) {
	t.Helper()
	keyboard, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminals here: %v", err)
	}
	t.Cleanup(func() { _ = keyboard.Close() })
	fd := int(keyboard.Fd())
	if err = unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	tty, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tty.Close() })
	return keyboard, tty
}

func typeKeys(t *testing.T, keyboard *os.File, keys string) {
	t.Helper()
	if _, err := keyboard.WriteString(keys); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond) // for the terminal to take them in
}

func TestDiscardDropsWhatWasTypedBeforeTheQuestion(t *testing.T) {
	for name, early := range map[string]string{
		"nothing":          "",
		"a whole line":     "y\n",
		"several lines":    "y\nyes\ny\n",
		"no Enter yet":     "y",
		"a line and a bit": "hello\ny",
	} {
		t.Run(name, func(t *testing.T) {
			keyboard, tty := openTerminal(t)
			l := lease(t, newFileInput(tty), t.Context())
			typeKeys(t, keyboard, early)
			if !l.Discard() {
				t.Error("reported an interrupt")
			}
			typeKeys(t, keyboard, "n\n")
			if got := readSome(t, l); got != "n\n" {
				t.Errorf("the question was answered with %q, want what was typed after it", got)
			}
		})
	}
}

func TestDiscardReportsCtrlC(t *testing.T) {
	keyboard, tty := openTerminal(t)
	in := newFileInput(tty)
	defer in.unbuffer()() // where Ctrl+C is a key, not a signal
	l := lease(t, in, t.Context())
	typeKeys(t, keyboard, "y\x03")
	if l.Discard() {
		t.Error("Ctrl+C went unnoticed")
	}
}
