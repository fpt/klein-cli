package app

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/fpt/klein-cli/internal/config"
	"github.com/fpt/klein-cli/internal/permission"
	"github.com/fpt/klein-cli/internal/skill"
	"github.com/fpt/klein-cli/internal/tool"
	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/agent/events"
	"github.com/fpt/klein-cli/pkg/message"
)

// scriptedDirector runs script as its turn, giving it the tools klein offered.
type scriptedDirector struct {
	script func(call callFunc)
	tools  []domain.ToolManager
}

type callFunc func(name string, args message.ToolArgumentValues) message.ToolResult

func (d *scriptedDirector) EnsureBackendProcess(
	_ context.Context, _ string, tools ...domain.ToolManager,
) (domain.BackendRunner, func(), error) {
	d.tools = tools
	return d, func() {}, nil
}

func (d *scriptedDirector) RunTurn(
	_ context.Context, _, _, _ string, _ func(events.EventType, any),
) (string, string, error) {
	d.script(func(name string, args message.ToolArgumentValues) message.ToolResult {
		for _, m := range d.tools {
			if _, ok := m.GetTools()[message.ToolName(name)]; ok {
				res, _ := m.CallTool(context.Background(), message.ToolName(name), args)
				return res
			}
		}
		return message.NewToolResultError("not offered: " + name)
	})
	return "thread-1", "done", nil
}

func writeStep(path, text string) responsesStep {
	return responsesStep{Tool: "Write", Args: map[string]any{"file_path": path, "content": text}}
}

func task(prompt string, extra message.ToolArgumentValues) message.ToolArgumentValues {
	args := message.ToolArgumentValues{"subagent_type": "general-purpose", "prompt": prompt}
	for k, v := range extra {
		args[k] = v
	}
	return args
}

func runDirector(t *testing.T, srv *responsesServer, dir string, setup func(*Agent), script func(call callFunc)) *Agent {
	t.Helper()
	a := newDirectedAgent(t, srv, dir, &scriptedDirector{script: script})
	a.worker.settings.ReportMaxChars = 0
	if setup != nil {
		setup(a)
	}
	if _, err := a.Invoke(context.Background(), "go", "code"); err != nil {
		t.Fatal(err)
	}
	return a
}

func wantText(t *testing.T, what string, res message.ToolResult, parts ...string) {
	t.Helper()
	if res.Error != "" {
		t.Errorf("%s failed: %s", what, res.Error)
	}
	for _, p := range parts {
		if !strings.Contains(res.Text, p) {
			t.Errorf("%s lacks %q:\n%s", what, p, res.Text)
		}
	}
}

func wantError(t *testing.T, what string, res message.ToolResult, part string) {
	t.Helper()
	if !strings.Contains(res.Error, part) {
		t.Errorf("%s: error %q (text %q), want %q", what, res.Error, res.Text, part)
	}
}

func fileIs(t *testing.T, path, want string) {
	t.Helper()
	if data, _ := os.ReadFile(path); string(data) != want { //nolint:gosec // a test file
		t.Errorf("%s = %q, want %q", filepath.Base(path), data, want)
	}
}

func TestWorkerRun_GrantReviewResume(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.txt"), filepath.Join(dir, "b.txt")
	srv := &responsesServer{steps: []responsesStep{
		writeStep("a.txt", "first\n"), writeStep("b.txt", "no\n"), {Text: "wrote a"}, // worker-1
		writeStep("a.txt", "second\n"), {Text: "fixed a"}, // worker-1 resumed
		writeStep("b.txt", "bee\n"), {Text: "wrote b"}, // worker-2
	}}
	runDirector(t, srv, dir, nil, func(call callFunc) {
		first := call("Task", task("write a", message.ToolArgumentValues{"write_paths": []any{"a.txt"}}))
		wantText(t, "first run", first, "wrote a", "worker-1", "Unreviewed changes: a.txt (new, +1 -0)", "Denied: Write b.txt")
		fileIs(t, b, "")

		wantError(t, "accept unread", call("TaskResolve", message.ToolArgumentValues{"run_id": "worker-1", "decision": "accept"}), "TaskDiff")
		wantError(t, "second writer", call("Task", task("write b", message.ToolArgumentValues{"write_paths": []any{"b.txt"}})),
			"worker-1 has unreviewed changes")
		if n := len(srv.bodies); n != 3 {
			t.Errorf("a refused task reached the model (%d requests)", n)
		}

		wantText(t, "diff", call("TaskDiff", message.ToolArgumentValues{"run_id": "worker-1"}), "+first")
		resumed := call("Task", message.ToolArgumentValues{
			"resume": "worker-1", "prompt": "say second", "write_paths": []any{"a.txt"},
		})
		wantText(t, "resumed run", resumed, "fixed a", "worker-1", "a.txt (new, +1 -0)")
		if strings.Contains(resumed.Text, "Denied") {
			t.Errorf("an earlier denial is reported again:\n%s", resumed.Text)
		}
		if !strings.Contains(srv.bodies[3], "write a") || !strings.Contains(srv.bodies[3], "say second") {
			t.Error("the resumed run lost its conversation")
		}
		wantError(t, "accept stale", call("TaskResolve", message.ToolArgumentValues{"run_id": "worker-1", "decision": "accept"}), "a.txt")
		wantText(t, "new diff", call("TaskDiff", message.ToolArgumentValues{"run_id": "worker-1"}), "+second")
		wantText(t, "accept", call("TaskResolve", message.ToolArgumentValues{"run_id": "worker-1", "decision": "accept"}), "Accepted: a.txt")

		wantText(t, "next writer", call("Task", task("write b", message.ToolArgumentValues{"write_paths": []any{"b.txt"}})), "worker-2")
		fileIs(t, b, "bee\n")
		wantText(t, "revert", call("TaskResolve", message.ToolArgumentValues{"run_id": "worker-2", "decision": "revert"}), "Reverted: b.txt")
	})
	fileIs(t, a, "second\n")
	if _, err := os.Stat(b); !os.IsNotExist(err) {
		t.Error("b.txt survived its revert")
	}
}

func TestWorkerRun_AGrantIsNotRemembered(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	srv := &responsesServer{steps: []responsesStep{{Text: "ok"}, writeStep("a.txt", "x"), {Text: "could not"}}}
	runDirector(t, srv, dir, nil, func(call callFunc) {
		call("Task", task("look", message.ToolArgumentValues{"write_paths": []any{"a.txt"}}))
		wantText(t, "resume", call("Task", task("now write", message.ToolArgumentValues{"resume": "worker-1"})),
			"No files changed", "Denied: Write")
	})
	fileIs(t, filepath.Join(dir, "a.txt"), "")
}

func TestWorkerRun_RefusedBeforeItStarts(t *testing.T) {
	t.Parallel()
	srv := &responsesServer{steps: []responsesStep{{Text: "ran"}}}
	runDirector(t, srv, t.TempDir(), nil, func(call callFunc) {
		for want, args := range map[string]message.ToolArgumentValues{
			"outside the working directory": {"write_paths": []any{"../x"}},
			"array of strings":              {"write_paths": "a.txt"},
			"has no tool that changes":      {"write_paths": []any{"a.txt"}, "subagent_type": "explore"},
			"server:tool":                   {"mcp_tools": []any{"save"}},
			"no run \"worker-9\"":           {"resume": "worker-9"},
		} {
			wantError(t, want, call("Task", task("x", args)), want)
		}
	})
	if len(srv.bodies) != 0 {
		t.Errorf("%d requests reached the model", len(srv.bodies))
	}
}

// Under a read-only sandbox the director cannot write, so neither can it let a
// worker, unless the user agrees.
func TestWorkerRun_ReadOnlyDirectorMustAsk(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, want          string
		interactive, answer bool
	}{
		{"headless", "no one to ask", false, true},
		{"declined", "declined", true, false},
		{"approved", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			srv := &responsesServer{steps: []responsesStep{writeStep("a.txt", "x"), {Text: "done"}}}
			var asked []string
			setup := func(a *Agent) {
				a.settings.Codex.SandboxMode = sandboxReadOnly
				a.interactive = tc.interactive
				a.confirm = func(_ context.Context, _ io.Writer, q string) (bool, error) {
					asked = append(asked, q)
					return tc.answer, nil
				}
			}
			runDirector(t, srv, dir, setup, func(call callFunc) {
				res := call("Task", task("x", message.ToolArgumentValues{"write_paths": []any{"a.txt"}}))
				if tc.want != "" {
					wantError(t, tc.name, res, tc.want)
					return
				}
				wantText(t, tc.name, res, "Unreviewed changes: a.txt")
			})
			if tc.interactive && (len(asked) != 1 || !strings.Contains(asked[0], "a.txt")) {
				t.Errorf("asked %q, want one question naming the file", asked)
			}
			if got := len(srv.bodies) > 0; got != (tc.want == "") {
				t.Errorf("worker ran = %v", got)
			}
		})
	}
}

// klein's own loop asks before a Write, so handing the write to a worker has to
// ask too, unless a rule already allows it.
func TestApproveGrant_NativeDirector(t *testing.T) {
	t.Parallel()
	allow := func(patterns ...string) *permission.RuleSet {
		rs := &permission.RuleSet{}
		for _, p := range patterns {
			rs.Rules = append(rs.Rules, permission.PermissionRule{Tool: permission.AnyTool, Pattern: p, Behavior: permission.RuleAllow})
		}
		return rs
	}
	for name, tc := range map[string]struct {
		rules *permission.RuleSet
		grant workerGrant
		asks  bool
	}{
		"nothing granted": {allow(), workerGrant{}, false},
		"write":           {allow(), workerGrant{writePaths: []string{"src/**"}}, true},
		"allowed write":   {allow("src/**"), workerGrant{writePaths: []string{"src/**"}}, false},
		"partly allowed":  {allow("src/**"), workerGrant{writePaths: []string{"src/**", "a"}}, true},
		"mcp":             {allow("src/**"), workerGrant{mcpTools: []string{"cad:save"}}, true},
	} {
		asked := false
		a := &Agent{
			interactive: true, sessionRules: &permission.RuleSet{}, permRules: tc.rules, out: io.Discard,
			confirm: func(context.Context, io.Writer, string) (bool, error) { asked = true; return false, nil },
		}
		err := a.approveGrant(context.Background(), "worker-1", tc.grant)
		if asked != tc.asks || (err != nil) != tc.asks {
			t.Errorf("%s: asked = %v, err = %v, want asked = %v", name, asked, err, tc.asks)
		}
	}
}

// An app-server working through klein's own Write is asked about each one, so a
// grant there needs the user too, whatever the sandbox mode.
func TestApproveGrant_WorkspaceToolsDirector(t *testing.T) {
	t.Parallel()
	for address, asks := range map[string]bool{"host:1": true, "": false} {
		settings := config.GetDefaultSettings()
		settings.LLM.Backend = config.BackendAppServer
		settings.AppServer.Address = address
		asked := false
		a := &Agent{
			interactive: true, sessionRules: &permission.RuleSet{}, permRules: &permission.RuleSet{}, out: io.Discard,
			settings: settings, codexBackend: &scriptedDirector{},
			confirm: func(context.Context, io.Writer, string) (bool, error) { asked = true; return true, nil },
		}
		if err := a.approveGrant(context.Background(), "worker-1", workerGrant{bash: true}); err != nil {
			t.Fatal(err)
		}
		if asked != asks {
			t.Errorf("address %q: asked = %v, want %v", address, asked, asks)
		}
	}
}

func TestWorkerRun_Bash(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" {
		t.Skip("CI machines may lack bubblewrap; internal/sandbox covers Linux")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	bash := func(command string) responsesStep {
		return responsesStep{Tool: "Bash", Args: map[string]any{"command": command}}
	}
	srv := &responsesServer{steps: []responsesStep{
		bash("cat a.txt | tr a-z A-Z; echo x > a.txt"), bash("git push"),
		{Text: "ran"},
		bash("echo again"),
		{Text: "could not"},
	}}
	setup := func(a *Agent) {
		a.permRules = &permission.RuleSet{Rules: []permission.PermissionRule{
			{Tool: toolBash, Pattern: "git push*", Behavior: permission.RuleDeny},
		}}
	}
	a := runDirector(t, srv, dir, setup, func(call callFunc) {
		wantText(t, "with bash", call("Task", task("x", message.ToolArgumentValues{
			"bash": true, "write_paths": []any{"a.txt"},
		})), "No files changed", `Denied: Bash "git push"`)
		if !strings.Contains(srv.bodies[1], "HELLO") || !strings.Contains(srv.bodies[1], "not permitted") {
			t.Errorf("the command's output did not reach the worker:\n%s", srv.bodies[1])
		}
		wantText(t, "resumed without", call("Task", message.ToolArgumentValues{"prompt": "x", "resume": "worker-1"}), "Denied: Bash")
	})
	fileIs(t, filepath.Join(dir, "a.txt"), "hello")
	scratch := a.worker.scratch
	if scratch == "" {
		t.Fatal("no scratch directory was made")
	}
	a.worker.removeScratch()
	if _, err := os.Stat(scratch); !os.IsNotExist(err) {
		t.Errorf("%s was left behind", scratch)
	}
}

func TestWorker_KeepsRunsThatNeedReview(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	srv := &responsesServer{steps: []responsesStep{writeStep("a.txt", "x"), {Text: "ok"}}}
	out := &strings.Builder{}
	a := runDirector(t, srv, dir, func(a *Agent) { a.out = out }, func(call callFunc) {
		call("Task", task("write", message.ToolArgumentValues{"write_paths": []any{"a.txt"}}))
		for range maxKeptRuns + 3 {
			wantText(t, "read-only run", call("Task", task("look", nil)), "No files changed")
		}
		wantText(t, "diff of the oldest", call("TaskDiff", message.ToolArgumentValues{"run_id": "worker-1"}), "+x")
		wantError(t, "diff of a forgotten run", call("TaskDiff", message.ToolArgumentValues{"run_id": "worker-2"}), "no run")
	})
	if n := len(a.worker.runs); n != maxKeptRuns {
		t.Errorf("%d runs kept", n)
	}
	if !strings.Contains(out.String(), "Unreviewed worker changes — worker-1: a.txt (new, +1 -0)") {
		t.Errorf("the user was not told:\n%s", out)
	}
}

var taskRequestWithGrant = tool.TaskRequest{SubagentType: "x", Prompt: "x", WritePaths: []string{"a"}}

// Without a worker the arguments must not be ignored: a caller would believe a
// limit is in force.
func TestDispatchTask_GrantNeedsAWorker(t *testing.T) {
	t.Parallel()
	a := &Agent{definitions: skill.DefinitionMap{}}
	res, err := a.DispatchTask(context.Background(), taskRequestWithGrant)
	if err == nil || !strings.Contains(err.Error(), "subagent.profile") {
		t.Errorf("DispatchTask = %q, %v", res, err)
	}
}
