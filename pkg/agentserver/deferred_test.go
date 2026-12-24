package agentserver

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/pmenglund/codex-sdk-go/rpc"
)

// endlessTools never finishes a call until its context ends.
type endlessTools struct{ started, ended chan struct{} }

func newEndlessTools() endlessTools {
	return endlessTools{started: make(chan struct{}, 100), ended: make(chan struct{}, 100)}
}

func (endlessTools) Specs() []ToolSpec { return nil }
func (b endlessTools) Call(ctx context.Context, _ string, _ map[string]any) (string, error) {
	b.started <- struct{}{}
	<-ctx.Done()
	b.ended <- struct{}{}
	return "", ctx.Err()
}

type askedApprover chan ApprovalRequest

func (a askedApprover) Approve(_ context.Context, req ApprovalRequest) bool { a <- req; return true }

// backend is the app-server's end of a connection to a deferringHandler.
type backend struct {
	t       *testing.T
	w       io.Writer
	replies chan string
	client  *rpc.Client
}

func newBackend(t *testing.T, h *toolHandler) *backend {
	t.Helper()
	r, w := io.Pipe()
	tr := &lineTransport{in: bufio.NewReader(r), replies: make(chan string, 200)}
	b := &backend{t: t, w: w, replies: tr.replies}
	b.client = rpc.NewClient(tr, rpc.ClientOptions{RequestHandler: deferringHandler{h}})
	t.Cleanup(func() { _ = w.Close(); _ = b.client.Close() })
	return b
}

func (b *backend) send(line string) {
	b.t.Helper()
	if _, err := fmt.Fprintln(b.w, line); err != nil {
		b.t.Fatal(err)
	}
}

func (b *backend) callTool(id int) {
	b.send(fmt.Sprintf(`{"id":%d,"method":"item/tool/call","params":`+
		`{"threadId":"t","turnId":"u","callId":"c%d","tool":"Task","arguments":{}}}`, id, id))
}

func within[T any](t *testing.T, c <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

// Every approval must get through however many tool calls are still running.
func TestApprovalsGetThroughWhileToolsRun(t *testing.T) {
	t.Parallel()
	for method, params := range map[string]string{
		"item/commandExecution/requestApproval": `{"threadId":"t","turnId":"u","itemId":"i","startedAtMs":0,"command":"make"}`,
		"item/fileChange/requestApproval":       `{"threadId":"t","turnId":"u","itemId":"i","startedAtMs":0}`,
		"execCommandApproval":                   execParams,
		"applyPatchApproval":                    patchParams,
		"mcpServer/elicitation/request":         mcpToolParams,
	} {
		asked := make(askedApprover, 1)
		b := newBackend(t, &toolHandler{tools: newEndlessTools(), approver: asked})
		for id := range 20 {
			b.callTool(id)
		}
		b.send(fmt.Sprintf(`{"id":100,"method":%q,"params":%s}`, method, params))
		within(t, asked, method+" to reach the approver")
		if got := within(t, b.replies, method+" reply"); !strings.Contains(got, `"id":100`) {
			t.Errorf("%s: replied %s", method, got)
		}
	}
}

// An approver that is slow to answer must not hold up tool calls either.
func TestToolsRunWhileApprovalsWait(t *testing.T) {
	t.Parallel()
	b := newBackend(t, &toolHandler{approver: make(askedApprover)}) // nobody receives: every question waits
	for id := range 10 {
		b.send(fmt.Sprintf(`{"id":%d,"method":"execCommandApproval","params":%s}`, id, execParams))
	}
	b.callTool(100)
	if got := within(t, b.replies, "the tool's reply"); !strings.Contains(got, `"id":100`) {
		t.Errorf("replied %s", got)
	}
}

func TestWithdrawnRequestIsCancelledAndNotAnswered(t *testing.T) {
	t.Parallel()
	tools := newEndlessTools()
	b := newBackend(t, &toolHandler{tools: tools})
	b.callTool(1)
	b.callTool(2)
	// A request withdrawn before it starts is never run at all.
	within(t, tools.started, "the first call to start")
	within(t, tools.started, "the second call to start")
	b.send(`{"method":"serverRequest/resolved","params":{"threadId":"t","requestId":1}}`)
	within(t, tools.ended, "the withdrawn call to stop")
	select {
	case got := <-b.replies:
		t.Errorf("answered a withdrawn request: %s", got)
	case <-tools.ended:
		t.Error("withdrawing one request cancelled another")
	case <-time.After(50 * time.Millisecond):
	}

	_ = b.client.Close()
	within(t, tools.ended, "the other call to stop with the connection")
}

func TestTooManyOutstandingRequestsAreRefused(t *testing.T) {
	t.Parallel()
	const limit, extra = 64, 3 // the SDK's default limit
	b := newBackend(t, &toolHandler{tools: newEndlessTools()})
	for id := range limit + extra {
		b.callTool(id)
	}
	for range extra {
		if got := within(t, b.replies, "a refusal"); !strings.Contains(got, fmt.Sprint(rpc.ServerRequestBusyCode)) {
			t.Errorf("replied %s", got)
		}
	}
}
