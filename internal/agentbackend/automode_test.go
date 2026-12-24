package agentbackend

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/fpt/klein-cli/internal/config"
	"github.com/fpt/klein-cli/internal/permission"
	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/agentserver"
)

func newTestAuto(t *testing.T, on bool) *autoApproval {
	t.Helper()
	settings := config.GetDefaultSettings()
	settings.LLM.Backend = config.BackendCodex
	settings.MCP.Servers = []domain.MCPServerConfig{
		{Name: "github", Enabled: true},
		{Name: "careful", Enabled: true, Approval: domain.MCPApprovalAlways},
		{Name: "disabled"},
	}
	return &autoApproval{
		mode: permission.NewAutoApprove(on), rules: &permission.RuleSet{}, settings: settings, workingDir: t.TempDir(),
	}
}

func TestAutoMode_BackendRequests(t *testing.T) {
	t.Parallel()
	auto := newTestAuto(t, true)
	mcp := func(server string) agentserver.ApprovalRequest {
		return agentserver.ApprovalRequest{Kind: agentserver.ApprovalMCPTool, Server: server}
	}
	for name, tc := range map[string]struct {
		req  agentserver.ApprovalRequest
		asks bool
	}{
		"configured server":    {mcp("github"), false},
		"server that must ask": {mcp("careful"), true},
		"disabled server":      {mcp("disabled"), true},
		"server klein lacks":   {mcp("codex_apps"), true},
		"command":              {cmdReq("gh pr create"), true},
		"command, more access": {cmdReq(), true},
		"file change":          {agentserver.ApprovalRequest{Kind: agentserver.ApprovalFileChange}, true},
	} {
		for _, on := range []bool{true, false, true} { // off, then on again
			auto.mode.Set(on)
			asked := false
			next := recordingApprover(func(agentserver.ApprovalRequest) bool { asked = true; return false })
			got := auto.approver(next).Approve(context.Background(), tc.req)
			if want := tc.asks || !on; asked != want || got == want {
				t.Errorf("%s, on = %v: asked = %v, approved = %v, want asked = %v", name, on, asked, got, want)
			}
		}
	}
	if auto.approver(nil) != nil {
		t.Error("a headless backend was given an approver")
	}
}

// klein's own tools, called by a backend: two pull requests in a session go
// through at once, and a denied one still asks.
func TestAutoMode_HostedTools(t *testing.T) {
	t.Parallel()
	auto := newTestAuto(t, true)
	auto.rules.Rules = []permission.PermissionRule{{Tool: toolBash, Pattern: "git push *", Behavior: permission.RuleDeny}}
	var mu sync.Mutex
	asked := 0
	no := recordingApprover(func(agentserver.ApprovalRequest) bool { mu.Lock(); defer mu.Unlock(); asked++; return false })
	inner := &recordingTools{}
	tools := withApproval(inner, no, auto)
	call := func(command string) error {
		_, err := tools.Call(context.Background(), toolBash, map[string]any{argCommandKey: command})
		return err
	}
	for _, title := range []string{"one", "two"} {
		if err := call("gh pr create --title " + title); err != nil || asked != 0 {
			t.Errorf("pull request %s: err = %v, asked %d times", title, err, asked)
		}
	}
	if err := call("git push --force"); err == nil || asked != 1 {
		t.Errorf("denied command: err = %v, asked %d times", err, asked)
	}
	auto.mode.Set(false)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { _ = call("gh pr create") })
	}
	wg.Wait()
	if asked != 5 {
		t.Errorf("asked %d times with the mode off, want 5", asked)
	}
}

func TestAutoMode_SandboxAccess(t *testing.T) {
	t.Parallel()
	auto := newTestAuto(t, false)
	dir, err := filepath.EvalSymlinks(auto.workingDir)
	if err != nil {
		t.Fatal(err)
	}
	auto.workingDir = dir
	if out, err := exec.Command("git", "init", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	access := auto.sandboxAccess()
	if got := access(); got.Network || len(got.WritableRoots) > 0 {
		t.Errorf("mode off: %+v", got)
	}
	auto.mode.Set(true)
	if got := access(); !got.Network || !slices.Equal(got.WritableRoots, []string{filepath.Join(dir, ".git")}) {
		t.Errorf("mode on: %+v", got)
	}
	no := false
	auto.settings.Codex.SandboxWorkspaceWrite.NetworkAccess = &no
	if got := auto.sandboxAccess()(); got.Network {
		t.Error("opened the network against the settings")
	}
	auto.settings.LLM.Backend = config.BackendAppServer
	if auto.sandboxAccess() != nil {
		t.Error("another app-server was offered codex's sandbox access")
	}
}
