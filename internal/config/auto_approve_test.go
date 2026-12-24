package config

import (
	"os"
	"path/filepath"
	"testing"
)

// Only the user turns auto-approve on: a settings file that a project brings
// along cannot.
func TestLoadSettings_AutoApproveIsNotTheProjects(t *testing.T) {
	project, home := t.TempDir(), t.TempDir()
	t.Chdir(project)
	t.Setenv("HOME", home)
	write := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("[agent]\nauto_approve = true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	load := func(path string) bool {
		t.Helper()
		s, err := LoadSettings(path)
		if err != nil {
			t.Fatal(err)
		}
		return s.Agent.AutoApprove
	}
	write(filepath.Join(home, ".klein", "settings.toml"))
	if !load("") {
		t.Error("the user's own setting was ignored")
	}
	inProject := filepath.Join(".agents", "settings.toml")
	write(inProject)
	if load("") {
		t.Error("the project turned it on")
	}
	if !load(inProject) {
		t.Error("ignored in a file named with --settings")
	}
}
