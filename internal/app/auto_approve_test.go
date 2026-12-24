package app

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/fpt/klein-cli/internal/config"
	"github.com/fpt/klein-cli/internal/permission"
	"github.com/fpt/klein-cli/internal/tool"
	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/message"
)

func (p *pendingCall) GetPendingToolCall() message.Message { return p.call }

func newAutoAgent(out io.Writer, approval string) *Agent {
	settings := config.GetDefaultSettings()
	settings.MCP.Servers = []domain.MCPServerConfig{{Name: "docs", Enabled: true, Approval: approval}}
	return &Agent{
		out: out, workingDir: "/work", settings: settings, allToolManagers: tool.NewCompositeToolManager(newDocsTools()), interactive: true,
		sessionRules: &permission.RuleSet{}, permRules: &permission.RuleSet{Rules: []permission.PermissionRule{
			{Tool: toolBash, Pattern: "git push *", Behavior: permission.RuleDeny},
			{Tool: toolMultiEdit, Pattern: "secret/**", Behavior: permission.RuleDeny},
		}},
		autoApprove: permission.NewAutoApprove(false),
	}
}

func TestAutoApprove_NativeCalls(t *testing.T) {
	t.Parallel()
	const auto, declined, prompt = "(auto-approve)", "deny rule", ""
	edit := func(p string) any { return map[string]any{"file_path": p} }
	for name, tc := range map[string]struct {
		args     message.ToolArgumentValues
		tool     string
		approval string
		on, off  string
	}{
		"pull request":      {tool: toolBash, args: message.ToolArgumentValues{"command": "gh pr create"}, on: auto, off: prompt},
		"file":              {tool: toolWrite, args: message.ToolArgumentValues{"file_path": "a"}, on: auto, off: prompt},
		"denied":            {tool: toolBash, args: message.ToolArgumentValues{"command": "git push x"}, on: declined, off: declined},
		"denied in a chain": {tool: toolBash, args: message.ToolArgumentValues{"command": "ls && git push x"}, on: prompt, off: prompt},
		"second file denied": {
			tool: toolMultiEdit, args: message.ToolArgumentValues{"edits": []any{edit("a"), edit("secret/b")}}, on: prompt, off: prompt,
		},
		"MCP tool":          {tool: "save_docs", on: auto, off: prompt},
		"MCP server to ask": {tool: "save_docs", approval: domain.MCPApprovalAlways, on: prompt, off: prompt},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out strings.Builder
			a := newAutoAgent(&out, tc.approval)
			for _, step := range []struct{ command, want string }{{"on", tc.on}, {"on", tc.on}, {"off", tc.off}} {
				handleAutoApproveCommand(a, step.command)
				if step.want == prompt { // not run: it would open one
					if a.autoApproves(tc.tool, tc.args) {
						t.Errorf("%s: approved without asking", step.command)
					}
					continue
				}
				out.Reset()
				call := &pendingCall{call: message.NewToolCallMessage(message.ToolName(tc.tool), tc.args)}
				if _, err := a.handleApprovalWorkflow(context.Background(), call); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(out.String(), step.want) || call.cancelled != (step.want == declined) {
					t.Errorf("%s: cancelled = %v, output %q, want %q", step.command, call.cancelled, out.String(), step.want)
				}
			}
		})
	}
}

func TestAutoApprove_WorkerGrants(t *testing.T) {
	t.Parallel()
	write, save := workerGrant{writePaths: []string{"src/**"}, bash: true}, workerGrant{mcpTools: []string{"docs:save_docs"}}
	for name, tc := range map[string]struct {
		setup func(*Agent)
		grant workerGrant
		asks  bool
	}{
		"write and commands": {grant: write},
		"MCP tool":           {grant: save},
		"unknown server":     {grant: workerGrant{mcpTools: []string{"other:*"}}, asks: true},
		"server to ask":      {grant: save, asks: true, setup: func(a *Agent) { a.settings.MCP.Servers[0].Approval = domain.MCPApprovalAlways }},
		"mode off":           {grant: write, asks: true, setup: func(a *Agent) { a.autoApprove.Set(false) }},
		"read-only codex": {grant: workerGrant{writes: writesIn(t, "a")}, asks: true, setup: func(a *Agent) {
			a.settings.LLM.Backend, a.settings.Codex.SandboxMode = config.BackendCodex, sandboxReadOnly
			a.codexBackend = &scriptedDirector{}
		}},
	} {
		a := newAutoAgent(io.Discard, "")
		a.autoApprove.Set(true)
		if tc.setup != nil {
			tc.setup(a)
		}
		asked := false
		a.confirm = func(context.Context, io.Writer, string) (bool, error) { asked = true; return false, nil }
		tc.grant.writePaths = append(tc.grant.writePaths, "x")
		if err := a.approveGrant(context.Background(), "worker-1", tc.grant); asked != tc.asks || (err != nil) != tc.asks {
			t.Errorf("%s: asked = %v, err = %v, want asked = %v", name, asked, err, tc.asks)
		}
	}
}

func writesIn(t *testing.T, path string) []tool.WriteGrant {
	t.Helper()
	writes, err := tool.ParseWriteGrants(t.TempDir(), []string{path})
	if err != nil {
		t.Fatal(err)
	}
	return writes
}

func TestAutoApprove_PromptShowsIt(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	a := newAutoAgent(&out, "")
	for _, tc := range []struct{ command, prompt, says string }{
		{"status", promptNormal, "is off"},
		{"on", promptAuto, "is on"},
		{"nonsense", promptAuto, "Usage"},
		{"", promptAuto, "is on"},
		{"off", promptNormal, "is off"},
	} {
		out.Reset()
		if handleSlashCommand("/auto-approve "+tc.command, a) {
			t.Error("the command ended the session")
		}
		if a.inputPrompt() != tc.prompt || !strings.Contains(out.String(), tc.says) {
			t.Errorf("%q: prompt %q, output %q", tc.command, a.inputPrompt(), out.String())
		}
	}
}
