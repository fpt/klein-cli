package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fpt/klein-cli/internal/config"
	"github.com/fpt/klein-cli/internal/infra"
	"github.com/fpt/klein-cli/pkg/message"
)

// A worker without a shell has only these tools to look up a dependency's API.
func TestPackageSourcesAreReadableAndNothingMore(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	const lib = ".cargo/registry/src/idx/oxc-0.158.0/lib.rs"
	for path, text := range map[string]string{lib: "pub struct JSStr;", ".cargo/credentials.toml": "private", ".ssh/id": "private"} {
		p := filepath.Join(home, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tools := buildAgentTools(AgentOptions{
		Settings: config.GetDefaultSettings(), WorkingDir: work, FsRepo: infra.NewOSFilesystemRepository(),
	}, nil, "", "").all
	call := func(name string, args message.ToolArgumentValues) message.ToolResult {
		t.Helper()
		res, err := tools.CallTool(t.Context(), message.ToolName(name), args)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	for _, root := range []string{"~", home} {
		file, dir := root+"/"+lib, filepath.Dir(root+"/"+lib)
		for name, args := range map[string]message.ToolArgumentValues{
			"Read": {"file_path": file},
			"LS":   {"path": dir},
			"Glob": {"pattern": "*.rs", "path": dir},
			"Grep": {"pattern": "JSStr", "path": dir},
		} {
			if res := call(name, args); res.Error != "" || !strings.Contains(res.Text, "JSStr") && !strings.Contains(res.Text, "lib.rs") {
				t.Errorf("%s %v = %q, error %q", name, args, res.Text, res.Error)
			}
		}
		for name, args := range map[string]message.ToolArgumentValues{
			"Write": {"file_path": file, "path": file, "content": "changed"},
			"Edit":  {"file_path": file, "old_string": "JSStr", "new_string": "changed"},
			"Read":  {"file_path": root + "/.cargo/credentials.toml"},
			"LS":    {"path": root + "/.ssh"},
			"Grep":  {"pattern": "private", "path": root},
		} {
			if res := call(name, args); !strings.Contains(res.Error, "allowed director") {
				t.Errorf("%s %v was not refused: %q, error %q", name, args, res.Text, res.Error)
			}
		}
	}
	// Nor by way of a link in the working directory.
	link := filepath.Join(work, "vendored")
	if err := os.Symlink(filepath.Dir(filepath.Join(home, lib)), link); err != nil {
		t.Fatal(err)
	}
	call("Read", message.ToolArgumentValues{"file_path": "vendored/lib.rs"})
	call("Edit", message.ToolArgumentValues{"file_path": "vendored/lib.rs", "old_string": "JSStr", "new_string": "changed"})
	call("Write", message.ToolArgumentValues{"file_path": "vendored/new.rs", "path": "vendored/new.rs", "content": "x"})
	if got, _ := os.ReadFile(filepath.Join(home, lib)); string(got) != "pub struct JSStr;" {
		t.Errorf("the package was changed: %s", got)
	}
	if _, err := os.Stat(filepath.Join(link, "new.rs")); err == nil {
		t.Error("a file was added to the package")
	}
}
