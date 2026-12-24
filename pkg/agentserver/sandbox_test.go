package agentserver

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// sentSandboxes runs one turn per step on a thread whose sandbox is base, and
// returns the policy each turn was started with.
func sentSandboxes(t *testing.T, base string, steps ...SandboxAccess) []string {
	t.Helper()
	server := newFakeServer(0)
	server.threadStartResult = `{"thread":{"id":"thread_new"},"sandbox":` + base + `}`
	runner := runnerOn(t, server, time.Second)
	var access SandboxAccess
	runner.cfg.SandboxAccess = func() SandboxAccess { return access }

	id, err := runner.startThread(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	runner.started[id] = true
	for _, access = range steps {
		// The fake never ends a turn, so stop waiting once it has started.
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		_, _, _ = runner.RunTurn(ctx, id, "hi", "", nil)
		cancel()
	}
	var sent []string
	for _, r := range server.requests() {
		if r["method"] != "turn/start" {
			continue
		}
		params, _ := r["params"].(map[string]any)
		policy, ok := params["sandboxPolicy"].(map[string]any)
		if !ok {
			sent = append(sent, "")
			continue
		}
		sent = append(sent, fmt.Sprintf("%v %v %v %v",
			policy["type"], policy["writableRoots"], policy["networkAccess"], policy["excludeSlashTmp"]))
	}
	return sent
}

func TestTurnSandbox(t *testing.T) {
	t.Parallel()
	const workspace = `{"type":"workspaceWrite","writableRoots":["/cache"],"networkAccess":false,"excludeSlashTmp":true}`
	open := SandboxAccess{WritableRoots: []string{"/repo/.git", "/cache"}, Network: true}
	none := SandboxAccess{}
	const opened, original = "workspaceWrite [/cache /repo/.git] true true", "workspaceWrite [/cache] false true"
	for name, tc := range map[string]struct {
		base  string
		steps []SandboxAccess
		want  []string
	}{
		"never opened":            {workspace, []SandboxAccess{none, none}, []string{"", ""}},
		"opened, then taken back": {workspace, []SandboxAccess{none, open, none, none}, []string{"", opened, original, ""}},
		"read-only stays":         {`{"type":"readOnly"}`, []SandboxAccess{open}, []string{""}},
		"full access stays":       {`{"type":"dangerFullAccess"}`, []SandboxAccess{open}, []string{""}},
		"not reported":            {`null`, []SandboxAccess{open}, []string{""}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := sentSandboxes(t, tc.base, tc.steps...); fmt.Sprintf("%q", got) != fmt.Sprintf("%q", tc.want) {
				t.Errorf("sent %q, want %q", got, tc.want)
			}
		})
	}
}

// A start that fails may have been applied all the same, so the thread has to
// be given its own sandbox back.
func TestTurnSandbox_TakenBackAfterAFailedStart(t *testing.T) {
	t.Parallel()
	server := newFakeServer(time.Hour)
	server.threadStartResult = `{"thread":{"id":"thread_new"},"sandbox":{"type":"workspaceWrite"}}`
	runner := runnerOn(t, server, 10*time.Millisecond)
	access := SandboxAccess{Network: true}
	runner.cfg.SandboxAccess = func() SandboxAccess { return access }
	id, err := runner.startThread(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	runner.started[id] = true
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, _, err := runner.RunTurn(ctx, id, "hi", "", nil); err == nil {
		t.Fatal("the turn started")
	}
	access = SandboxAccess{}
	if policy, widened := runner.turnSandbox(runner.sandboxes[id]); policy == nil || widened || policy["networkAccess"] != nil {
		t.Errorf("next turn's policy = %v (widened %v), want the original", policy, widened)
	}
}
