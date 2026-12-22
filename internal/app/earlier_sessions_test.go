package app

import (
	"os"
	"testing"

	"github.com/fpt/klein-cli/internal/config"
)

// TestHasEarlierSessions decides whether the Claude Code history import is
// offered: only on a clean start, never once the project has klein history.
func TestHasEarlierSessions(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // DefaultUserConfig roots ~/.klein here
	uc, err := config.DefaultUserConfig()
	if err != nil {
		t.Fatal(err)
	}
	a := newTestAgent(t)
	a.workingDir = t.TempDir()

	fresh, err := uc.NewProjectSessionFile(a.workingDir)
	if err != nil {
		t.Fatal(err)
	}
	a.sessionFilePath = fresh // not on disk until the first save
	if a.HasEarlierSessions() {
		t.Fatal("clean start reported earlier sessions")
	}

	// The current session's own file is not an earlier session.
	if err := os.WriteFile(fresh, []byte(`{"messages":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if a.HasEarlierSessions() {
		t.Error("the current session counted as an earlier one")
	}

	// Any other session file means the project already has klein history.
	a.sessionFilePath = fresh + ".next.json"
	if !a.HasEarlierSessions() {
		t.Error("an earlier session was not found")
	}
}
