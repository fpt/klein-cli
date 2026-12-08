package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestForceExitAfterDumpsGoroutinesAndExits(t *testing.T) {
	var buf bytes.Buffer
	code := -1
	forceExitAfter(10*time.Millisecond, &buf, func(c int) { code = c })

	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	out := buf.String()
	if !strings.Contains(out, "shutdown did not finish within 10ms") {
		t.Errorf("missing timeout notice:\n%s", out)
	}
	// The dump must name this very function's goroutine — proof it is a real
	// all-goroutine stack dump, which is what diagnoses a hung teardown.
	if !strings.Contains(out, "TestForceExitAfterDumpsGoroutinesAndExits") {
		t.Errorf("goroutine dump does not include the test goroutine:\n%.2000s", out)
	}
}

// shutdownHelperEnv switches the test binary into a child process that installs
// the handler with a cancel that never lets shutdown finish — the observed hang.
const shutdownHelperEnv = "KLEIN_SHUTDOWN_HELPER"

func TestShutdownHelperProcess(t *testing.T) {
	if os.Getenv(shutdownHelperEnv) == "" {
		t.Skip("helper process only")
	}
	installShutdownHandler(func() { fmt.Println("cancelled") }, time.Hour, os.Stderr, os.Exit,
		func(format string, args ...any) { fmt.Printf(format+"\n", args...) })
	fmt.Println("ready")
	select {} // a teardown that never completes
}

// TestSecondInterruptKillsStuckShutdown reproduces the reported bug: the first
// Ctrl-C starts a shutdown that hangs, and before the fix every later Ctrl-C was
// swallowed. Now the second SIGINT must terminate the process.
func TestSecondInterruptKillsStuckShutdown(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns a subprocess")
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestShutdownHelperProcess$")
	cmd.Env = append(os.Environ(), shutdownHelperEnv+"=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill() //nolint:errcheck

	lines := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	waitLine := func(want string) {
		t.Helper()
		deadline := time.After(10 * time.Second)
		for {
			select {
			case l, ok := <-lines:
				if !ok {
					t.Fatalf("helper exited before printing %q", want)
				}
				if strings.Contains(l, want) {
					return
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %q", want)
			}
		}
	}

	waitLine("ready")
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	waitLine("cancelled") // first signal: graceful shutdown started (and hangs)

	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("helper exited cleanly (%v); want killed by SIGINT", err)
		}
		if ws, ok := ee.Sys().(syscall.WaitStatus); !ok || !ws.Signaled() || ws.Signal() != syscall.SIGINT {
			t.Errorf("helper exit = %v; want killed by SIGINT", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("second SIGINT did not terminate a process stuck in shutdown")
	}
}
