package tool

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/fpt/klein-cli/pkg/message"
)

var globTree = []string{
	".git/config", ".git/hooks/x.rs", ".github/workflows/ci.yml", ".env.example", "Cargo.toml", "main.rs",
	"src/main.rs", "src/vm/vm.rs", "src/vm/mod.rs", "src/a[1].rs", "src/研究.md", "src/Cargo.toml",
	"target/debug/out.rs", "doc/src/notes.rs", "web/app.ts", "web/app.tsx", "web/app.css",
	"odd/new\nline",
}

// Every pattern has to mean the same whichever way the files are listed.
func TestGlob(t *testing.T) { //nolint:paralleltest // t.Setenv
	dir := t.TempDir()
	for _, f := range globTree {
		path := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	real := resolveSymlinks(dir)

	for _, tc := range []struct{ pattern, path, want string }{
		// These listed the whole tree, or files elsewhere with the same name.
		{".circleci/**", "", ""},
		{"docs/*", "", ""},
		{"**/PULL_REQUEST_TEMPLATE*", "", ""},
		{"src/**/*.rs", "", "src/a[1].rs src/main.rs src/vm/mod.rs src/vm/vm.rs"},
		{"web/*.toml", "", ""},

		{".github/**", "", ".github/workflows/ci.yml"},
		{"**/*.yml", "", ".github/workflows/ci.yml"},
		{".git/**", "", ""},
		{"Cargo.toml", "", "Cargo.toml src/Cargo.toml"},
		{"/Cargo.toml", "src", "ERROR"},
		{"./Cargo.*", "", "Cargo.toml"},
		{"src/*", "", "src/Cargo.toml src/a[1].rs src/main.rs src/研究.md"},
		{"src/**", "", "src/Cargo.toml src/a[1].rs src/main.rs src/vm/mod.rs src/vm/vm.rs src/研究.md"},
		{"**/vm/*.rs", "", "src/vm/mod.rs src/vm/vm.rs"},
		{"**/src/**/m*.rs", "", "src/main.rs src/vm/mod.rs"},
		{"*.{ts,tsx}", "", "web/app.ts web/app.tsx"},
		{"{web,src}/*.{css,md}", "", "src/研究.md web/app.css"},
		{"app.ts?", "", "web/app.tsx"},
		{"[vm]*.rs", "src/vm", "src/vm/mod.rs src/vm/vm.rs"},
		{"[!v]*.rs", "src/vm", "src/vm/mod.rs"},
		{"src/a[[]1[]].rs", "", "src/a[1].rs"},
		{`src/a\[1\].rs`, "", "src/a[1].rs"},
		{"研*.md", "", "src/研究.md"},
		{"src", "", ""},
		{"odd/new?line", "", "odd/new\nline"},
		{real + "/src/*.md", "", "src/研究.md"},
		{real + "/*.toml", "", "Cargo.toml"},

		{"*.rs", "main.rs", "ERROR"},
		{"/etc/*", "", "ERROR"},
		{"../*", "src", "ERROR"},
		{"~/src/*", "", "ERROR"},
		{"!*.rs", "", "ERROR"},
		{"*.{rs", "", "ERROR"},
		{"[a", "", "ERROR"},
		{"", "", "ERROR"},
	} {
		for _, tool := range []string{"rg", "none"} {
			t.Run(tool+" "+tc.pattern, func(t *testing.T) {
				if tool == "none" {
					t.Setenv("PATH", t.TempDir())
				} else if _, err := exec.LookPath(tool); err != nil {
					t.Skip("ripgrep is not installed")
				}
				m := NewSearchToolManager(SearchConfig{WorkingDir: dir})
				res, err := m.CallTool(t.Context(), "Glob",
					message.ToolArgumentValues{"pattern": tc.pattern, "path": tc.path})
				if err != nil {
					t.Fatal(err)
				}
				got, want := strings.Split(res.Text, "\n"), strings.Fields(tc.want)
				switch {
				case tc.want == "ERROR":
					if res.Error == "" {
						t.Errorf("got %q, want an error", res.Text)
					}
				case res.Error != "":
					t.Errorf("failed: %s", res.Error)
				case tc.want == "":
					if res.Text != "No files match "+tc.pattern {
						t.Errorf("got %q, want no match", res.Text)
					}
				case !slices.Equal(got, want):
					t.Errorf("got  %q\nwant %q", got, want)
				}
			})
		}
	}
}
