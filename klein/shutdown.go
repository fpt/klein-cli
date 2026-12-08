package main

import (
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/pprof"
	"syscall"
	"time"
)

// clawShutdownTimeout bounds graceful shutdown after the first SIGINT/SIGTERM.
// Teardown (Discord session close, MCP server stop, in-flight agent turns) has
// no deadline of its own, so without this a single stuck step hangs the process.
const clawShutdownTimeout = 15 * time.Second

// installShutdownHandler starts graceful shutdown on the first SIGINT/SIGTERM
// and guarantees the process still exits:
//
//   - After the first signal it calls cancel and stops intercepting signals,
//     so a second Ctrl-C gets Go's default handling and kills the process.
//     (Previously signal.Notify stayed registered and every later Ctrl-C was
//     silently swallowed.)
//   - If shutdown has not finished within timeout, it writes every goroutine's
//     stack to dump — so the stuck step is visible — and exits with status 1.
//
// SIGQUIT (Ctrl-\) is deliberately left alone: Go's default already dumps all
// goroutines and exits, which is the tool for diagnosing a hang at any time.
func installShutdownHandler(cancel func(), timeout time.Duration, dump io.Writer, exit func(int), logf func(string, ...any)) {
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		sig := <-sigCh
		signal.Stop(sigCh)
		logf("Received %v, shutting down (press Ctrl-C again to force quit)", sig)
		cancel()
		forceExitAfter(timeout, dump, exit)
	}()
}

// forceExitAfter dumps goroutines and exits if the process is still alive after
// timeout. It returns only if exit returns (tests).
func forceExitAfter(timeout time.Duration, dump io.Writer, exit func(int)) {
	time.Sleep(timeout)
	fmt.Fprintf(dump, "\nklein claw: shutdown did not finish within %s; goroutine dump follows\n\n", timeout)
	_ = pprof.Lookup("goroutine").WriteTo(dump, 2)
	exit(1)
}
