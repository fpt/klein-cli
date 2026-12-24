package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/fpt/klein-cli/internal/console"
	"github.com/fpt/klein-cli/pkg/agentserver"
)

// streamingWorker is a Task tool that writes through the gate until released.
type streamingWorker struct {
	gate             *console.Gate
	started, release chan struct{}
}

func (streamingWorker) Specs() []agentserver.ToolSpec { return nil }
func (w streamingWorker) Call(ctx context.Context, _ string, _ map[string]any) (string, error) {
	close(w.started)
	for {
		fmt.Fprint(w.gate, "worker text ")
		select {
		case <-w.release:
			return "report", nil
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
}

// overlapServer is an app-server that calls Task and, before that returns, asks
// to run an MCP tool. It sends the client's answer to answers.
func overlapServer(t *testing.T, workerStarted <-chan struct{}, answers chan<- string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		send := func(line string) { fmt.Fprintln(conn, line) }
		const task, elicitation = "900", "901"
		open := 2 // requests to the client without an answer
		in := bufio.NewReader(conn)
		for {
			line, err := in.ReadString('\n')
			if err != nil {
				return
			}
			var m struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			_ = json.Unmarshal([]byte(line), &m)
			result := "{}"
			switch {
			case m.Method == "initialize":
				result = `{"userAgent":"x","codexHome":"/tmp","platformFamily":"unix","platformOs":"linux"}`
			case m.Method == "thread/start":
				result = `{"thread":{"id":"t"}}`
			case m.Method == "turn/start":
				result = `{"turn":{"id":"u","status":"inProgress","items":[]}}`
			case m.Method == "" && string(m.ID) == elicitation:
				answers <- line
			}
			if m.Method != "" && m.ID != nil {
				send(fmt.Sprintf(`{"id":%s,"result":%s}`, m.ID, result))
			}
			switch {
			case m.Method == "turn/start":
				send(`{"id":` + task + `,"method":"item/tool/call","params":` +
					`{"threadId":"t","turnId":"u","callId":"c","tool":"Task","arguments":{}}}`)
				<-workerStarted
				send(`{"id":` + elicitation + `,"method":"mcpServer/elicitation/request","params":{"threadId":"t",` +
					`"turnId":"u","serverName":"notes","mode":"form","message":"Allow publish_note?",` +
					`"requestedSchema":{"type":"object","properties":{}},"_meta":{"codex_approval_kind":"mcp_tool_call"}}}`)
			case m.Method == "turn/interrupt":
				send(`{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"u","status":"interrupted","items":[]}}}`)
			case m.Method == "":
				if open--; open == 0 {
					send(`{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"u","status":"completed","items":[]}}}`)
				}
			}
		}
	}()
	return ln.Addr().String()
}

// A real codex tends to finish a worker's task before it calls an MCP tool, so
// this overlap is played by a script.
func TestMCPApprovalWhileAWorkerStreams(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ keys, action string }{
		"yes": {"y\n", "accept"}, "no": {"n\n", "decline"}, "cancelled": {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			screen := &strings.Builder{} // written by the gate, or by the prompt that holds it
			gate := console.NewGate(screen)
			keyboard, keys := io.Pipe()
			defer keys.Close()
			atPrompt := make(chan struct{}, 4)
			approver := terminalApprover{backend: "codex", gate: gate, in: console.NewInput(keyboard),
				out: writerFunc(func(b []byte) (int, error) {
					defer func() { atPrompt <- struct{}{} }()
					return screen.Write(b)
				})}
			worker := streamingWorker{gate: gate, started: make(chan struct{}), release: make(chan struct{})}
			answers := make(chan string, 1)
			runner, err := agentserver.NewRunner(t.Context(), agentserver.Config{
				Address: overlapServer(t, worker.started, answers), Tools: worker, Approver: approver,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer runner.Close()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ended := make(chan error, 1)
			go func() {
				_, _, err := runner.RunTurn(ctx, "", "", "go", nil)
				ended <- err
			}()
			receive(t, atPrompt, "the prompt")
			time.Sleep(20 * time.Millisecond) // the worker keeps writing
			if shown := screen.String(); !strings.HasSuffix(shown, "Approve? [y/N] ") {
				t.Errorf("the question is not last on screen: %q", shown)
			}
			if tc.keys == "" {
				cancel()
				if err := receive(t, ended, "the turn to end"); err == nil {
					t.Error("a cancelled turn succeeded")
				}
				select {
				case got := <-answers:
					if strings.Contains(got, `"accept"`) {
						t.Errorf("cancelling approved the call: %s", got)
					}
				default:
				}
				return
			}
			fmt.Fprint(keys, tc.keys)
			if got := receive(t, answers, "the answer"); !strings.Contains(got, `"action":"`+tc.action+`"`) {
				t.Errorf("answered %s, want %s", got, tc.action)
			}
			close(worker.release)
			if err := receive(t, ended, "the turn to end"); err != nil {
				t.Error(err)
			}
			gate.EndTurn()
			if _, after, _ := strings.Cut(screen.String(), "[y/N] "); !strings.Contains(after, "worker text") {
				t.Errorf("what the worker wrote meanwhile is lost: %q", after)
			}
		})
	}
}

func receive[T any](t *testing.T, c <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}
