package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fpt/klein-cli/internal/config"
	"github.com/fpt/klein-cli/internal/infra"
	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/agent/events"
	pkgLogger "github.com/fpt/klein-cli/pkg/logger"
	"github.com/fpt/klein-cli/pkg/message"
)

// responsesServer is an OpenAI-compatible model server that plays a script, one
// step per request. A step is a function call, with Text said before it, or final
// text when Tool is "".
type responsesServer struct {
	// started, when set, is closed by the first request, which then waits until
	// the client goes away or release is closed.
	started chan struct{}
	release chan struct{}
	steps   []responsesStep
	bodies  []string
	mu      sync.Mutex
}

type responsesStep struct {
	Tool string
	Args map[string]any
	Text string
}

func (s *responsesServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	n := len(s.bodies)
	s.bodies = append(s.bodies, string(body))
	s.mu.Unlock()
	if s.started != nil {
		close(s.started)
		select {
		case <-r.Context().Done():
		case <-s.release:
		}
		return
	}
	step := s.steps[min(n, len(s.steps)-1)]
	item := map[string]any{
		"id": fmt.Sprintf("msg_%d", n), "type": "message", "role": "assistant", "status": "completed",
		"content": []any{map[string]any{"type": "output_text", "text": step.Text, "annotations": []any{}}},
	}
	if step.Tool != "" {
		args, _ := json.Marshal(step.Args)
		item = map[string]any{
			"id": fmt.Sprintf("fc_%d", n), "type": "function_call", "status": "completed",
			"call_id": fmt.Sprintf("call_%d", n), "name": step.Tool, "arguments": string(args),
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	emit := func(kind string, fields map[string]any) {
		fields["type"] = kind
		data, _ := json.Marshal(fields)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, data)
	}
	if step.Text != "" {
		emit("response.output_text.delta", map[string]any{"item_id": item["id"], "delta": step.Text})
	}
	if step.Tool != "" {
		emit("response.function_call_arguments.delta", map[string]any{"item_id": item["id"], "delta": item["arguments"]})
	}
	emit("response.output_item.done", map[string]any{"output_index": 0, "item": item})
	emit("response.completed", map[string]any{"response": map[string]any{
		"id": "resp", "object": "response", "status": "completed", "output": []any{item},
		"usage": map[string]any{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2},
	}})
}

// taskingBackend is a director: each turn calls Task and returns its result.
type taskingBackend struct {
	// abandon returns from the turn without waiting for the call, the way
	// codex does when a turn is interrupted.
	abandon <-chan struct{}
	done    chan struct{}
	prompt  string
	result  message.ToolResult
	tools   []domain.ToolManager
}

func (b *taskingBackend) EnsureBackendProcess(
	_ context.Context, _ string, tools ...domain.ToolManager,
) (domain.BackendRunner, func(), error) {
	b.tools = tools
	return b, func() {}, nil
}

func (b *taskingBackend) RunTurn(
	_ context.Context, _, _, _ string, _ func(events.EventType, any),
) (string, string, error) {
	b.done = make(chan struct{})
	go func() {
		defer close(b.done)
		// A background context: a backend's call arrives on the connection's.
		b.result, _ = b.tools[0].CallTool(context.Background(), "Task",
			message.ToolArgumentValues{"subagent_type": "general-purpose", "prompt": b.prompt})
	}()
	if b.abandon != nil {
		<-b.abandon
		return "", "", errors.New("interrupted")
	}
	<-b.done
	return "thread-1", "done", nil
}

func newDirectedAgent(t *testing.T, srv *responsesServer, dir string, backend domain.AgentBackend) *Agent {
	t.Helper()
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	settings := config.GetDefaultSettings()
	settings.LLM = config.LLMSettings{Backend: config.BackendCodex}
	settings.Profiles = map[string]config.LLMSettings{
		"local": {Backend: "openai", Model: "local-model", BaseURL: ts.URL, ContextWindow: 32768},
	}
	settings.Subagent = config.SubagentSettings{Profile: "local", ReportMaxChars: 200}
	if err := config.ValidateSettings(settings); err != nil {
		t.Fatal(err)
	}
	a, cleanup, err := NewAgentWithOptions(context.Background(), AgentOptions{
		Settings: settings, WorkingDir: dir, Logger: pkgLogger.NewDefaultLogger(), Out: io.Discard,
		FsRepo: infra.NewOSFilesystemRepository(), AgentBackend: backend,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	return a
}

func TestWorker_DirectorGetsTheReportAndNotTheFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.txt")
	const fileText = "a long file the director should not have to read"
	if err := os.WriteFile(path, []byte(fileText), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := &responsesServer{steps: []responsesStep{
		{Tool: "Read", Args: map[string]any{"file_path": path}},
		{Tool: "Write", Args: map[string]any{"file_path": path, "content": "overwritten"}},
		{Text: "The answer is 42 (notes.txt:1)."},
	}}
	backend := &taskingBackend{prompt: "what is in the notes?"}
	a := newDirectedAgent(t, srv, dir, backend)
	if _, err := a.Invoke(context.Background(), "go", "code"); err != nil {
		t.Fatal(err)
	}

	got := backend.result
	if got.Error != "" {
		t.Fatalf("Task failed: %s", got.Error)
	}
	for _, want := range []string{"The answer is 42", "[klein] worker-1 ran on local-model", "Denied: Write"} {
		if !strings.Contains(got.Text, want) {
			t.Errorf("report lacks %q:\n%s", want, got.Text)
		}
	}
	if strings.Contains(got.Text, fileText) {
		t.Errorf("the file's contents reached the director:\n%s", got.Text)
	}
	// The worker did see them, or the assertion above proves nothing.
	if len(srv.bodies) != 3 || !strings.Contains(srv.bodies[1], fileText) {
		t.Fatalf("the worker never received the file (%d requests)", len(srv.bodies))
	}
	if strings.Contains(srv.bodies[0], `"name":"Write"`) || strings.Contains(srv.bodies[0], `"name":"Bash"`) {
		t.Error("the worker was offered a tool that writes")
	}
	if data, _ := os.ReadFile(path); string(data) != fileText { //nolint:gosec // a test file
		t.Errorf("the worker changed the file: %q", data)
	}
}

func TestWorker_LongReportIsCutAndSaved(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("報告", 300)
	backend := &taskingBackend{prompt: "x"}
	a := newDirectedAgent(t, &responsesServer{steps: []responsesStep{{Text: long}}}, t.TempDir(), backend)
	if _, err := a.Invoke(context.Background(), "go", "code"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(backend.result.Text, "[Report cut at 200 of 600 characters; full text: ") {
		t.Fatalf("no cut notice: %q", backend.result.Text)
	}
	saved, err := os.ReadFile(filepath.Join(a.worker.dir, "worker-1-report.md"))
	if err != nil || string(saved) != long {
		t.Errorf("saved report is wrong: err=%v, %d bytes", err, len(saved))
	}
}

// Interrupting the turn must stop the worker, whose call runs on a context that
// knows nothing of the turn.
func TestWorker_StopsWhenTheTurnEnds(t *testing.T) {
	t.Parallel()
	srv := &responsesServer{started: make(chan struct{}), release: make(chan struct{})}
	defer close(srv.release) // so a failure here does not hang the server's Close
	backend := &taskingBackend{prompt: "x", abandon: srv.started}
	a := newDirectedAgent(t, srv, t.TempDir(), backend)
	if _, err := a.Invoke(context.Background(), "go", "code"); err == nil {
		t.Fatal("expected the interrupted turn to fail")
	}
	select {
	case <-backend.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the worker outlived its turn")
	}
	if backend.result.Error == "" {
		t.Error("an abandoned task reported success")
	}
	// And nothing can be delegated between turns.
	res, _ := backend.tools[0].CallTool(context.Background(), "Task",
		message.ToolArgumentValues{"subagent_type": "explore", "prompt": "x"})
	if !strings.Contains(res.Error, errNoTurn.Error()) {
		t.Errorf("Task between turns: %q", res.Error)
	}
}

// Two runs at once must not share a client: it keeps state between calls.
func TestWorker_ParallelRunsHaveTheirOwnClients(t *testing.T) {
	t.Parallel()
	const parallel = 3
	settings := config.GetDefaultSettings()
	settings.Profiles = map[string]config.LLMSettings{"local": {Backend: "openai", Model: "m", BaseURL: "http://localhost:1"}}
	settings.Subagent = config.SubagentSettings{Profile: "local", MaxParallel: parallel}
	w, cleanup, err := newWorker(settings, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	seen := map[domain.LLM]bool{}
	for range parallel {
		llm, release, err := w.acquire(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		seen[llm] = true
	}
	if len(seen) != parallel {
		t.Errorf("%d runs share %d clients", parallel, len(seen))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, _, err := w.acquire(ctx); err == nil {
		t.Error("one more run than allowed got a client")
	}
}

func TestDirectorTools_OnlyWithAWorker(t *testing.T) {
	t.Parallel()
	backend := &taskingBackend{}
	settings := config.GetDefaultSettings()
	settings.LLM = config.LLMSettings{Backend: config.BackendCodex}
	_, cleanup, err := NewAgentWithOptions(context.Background(), AgentOptions{
		Settings: settings, WorkingDir: t.TempDir(), Logger: pkgLogger.NewDefaultLogger(), Out: io.Discard,
		FsRepo: infra.NewOSFilesystemRepository(), AgentBackend: backend,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if len(backend.tools) != 0 {
		t.Error("Task was offered with no model to run it")
	}
}
