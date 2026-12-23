package tool

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/fpt/klein-cli/pkg/message"
)

func TestParseWriteGrants_Rejects(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "src", ".git"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "out")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		"", " ", "../x", "/etc/hosts", "src/../../x", "out/x", "out/**", // empty or outside
		"src", "src/", "new/", "*.go", "src/*", "src/**/x", "file/**", // ambiguous
		".git/**", "src/.git/**", ".Claude/**", ".klein/agents/**", // control directories
	} {
		if _, err := ParseWriteGrants(dir, []string{"ok.txt", p}); err == nil {
			t.Errorf("%q was accepted", p)
		}
	}
}

// grantWorld is the tree the property test runs in. The paths deliberately
// include every way a name can lead somewhere else.
func grantWorld(t *rapid.T, root string) {
	for _, d := range []string{"work/src/sub", "work/src/.git", "work/.git", "work/.klein", "outside"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{
		"work/a.txt", "work/src/b.txt", "work/src/sub/c.txt", "work/src/.git/hook", "work/.git/config",
		"work/.klein/permissions.json", "work/src/.env", "outside/o.txt",
	} {
		if err := os.WriteFile(filepath.Join(root, f), []byte("old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, to := range map[string]string{
		"work/src/dirlink": "outside", "work/src/filelink": "outside/o.txt", "work/src/gitlink": "work/.git",
		"work/src/alias": "work/src/sub",
	} {
		if err := os.Symlink(filepath.Join(root, to), filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
}

func readTree(t *rapid.T, root string) map[string]string {
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink != 0 {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if d.IsDir() {
			out[rel] = "<dir>"
			return nil
		}
		data, err := os.ReadFile(p) //nolint:gosec // a test tree
		out[rel] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// grantedByModel says, independently of the implementation, which files each
// grant in the test covers.
var grantedByModel = map[string]func(rel string) bool{
	"a.txt":       func(rel string) bool { return rel == "work/a.txt" },
	"new/n.txt":   func(rel string) bool { return rel == "work/new/n.txt" },
	".git/config": func(rel string) bool { return rel == "work/.git/config" },
	"src/**": func(rel string) bool {
		return strings.HasPrefix(rel, "work/src/") && !strings.Contains(rel, "/.git/")
	},
	"**": func(rel string) bool {
		return strings.HasPrefix(rel, "work/") && !strings.Contains(rel, "/.git/") && !strings.Contains(rel, "/.klein/")
	},
}

// Whatever a worker calls, only granted files change, every change is in the
// change set, and reverting puts the whole tree back.
func TestWorkerGuard_WritesStayInsideTheGrantAndCanBeUndone(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	rapid.Check(t, func(t *rapid.T) {
		tmp, err := os.MkdirTemp(base, "w")
		if err != nil {
			t.Fatal(err)
		}
		root, err := filepath.EvalSymlinks(tmp)
		if err != nil {
			t.Fatal(err)
		}
		grantWorld(t, root)
		work := filepath.Join(root, "work")
		before := readTree(t, root)

		patterns := rapid.SliceOfNDistinct(rapid.SampledFrom([]string{"a.txt", "new/n.txt", ".git/config", "src/**", "**"}),
			0, 2, rapid.ID).Draw(t, "grants")
		grants, err := ParseWriteGrants(work, patterns)
		if err != nil {
			t.Fatal(err)
		}
		changes := NewChangeSet(work)
		files := newFiles(work)
		g := NewWorkerGuard(files, files, WorkerPolicy{WorkingDir: work, Writes: grants, Changes: changes})

		path := rapid.Custom(func(t *rapid.T) string {
			p := rapid.SampledFrom([]string{
				"a.txt", "src/b.txt", "src/sub/c.txt", "src/alias/c.txt", "new/n.txt", "new/deep/x.txt", "src/new.txt",
				".git/config", "src/.git/hook", "src/gitlink/config", "src/gitlink/new.txt", ".klein/permissions.json", "src/.env",
				"../outside/o.txt", "src/dirlink/o.txt", "src/dirlink/new.txt", "src/filelink", "src/../../outside/o.txt",
				"src/../a.txt", "src/sub/../../.git/config",
			}).Draw(t, "path")
			if rapid.Bool().Draw(t, "absolute") {
				return work + "/" + p
			}
			return p
		})
		ctx := context.Background()
		for range rapid.IntRange(1, 6).Draw(t, "calls") {
			text := rapid.SampledFrom([]string{"old\n", "new\n", "", "x"}).Draw(t, "text")
			var name message.ToolName
			var args message.ToolArgumentValues
			switch rapid.IntRange(0, 2).Draw(t, "tool") {
			case 0:
				name, args = "Write", message.ToolArgumentValues{"file_path": path.Draw(t, "p"), "content": text}
			case 1:
				name, args = "Edit", message.ToolArgumentValues{"file_path": path.Draw(t, "p"), "old_string": "old", "new_string": text}
			default:
				var edits []any
				for _, p := range rapid.SliceOfN(path, 1, 3).Draw(t, "ps") {
					edits = append(edits, map[string]any{"file_path": p, "old_string": "old", "new_string": text})
				}
				name, args = "MultiEdit", message.ToolArgumentValues{"edits": edits}
			}
			// Read first, so that a refusal is the grant's and not read-before-write's.
			_, paths, err := pinWritePaths(name, args, work)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range paths {
				_, _ = files.CallTool(ctx, "Read", message.ToolArgumentValues{"file_path": p})
			}
			if _, err := g.CallTool(ctx, name, args); err != nil {
				t.Fatal(err)
			}
		}

		after := readTree(t, root)
		var changed []string
		for rel, text := range after {
			if old, existed := before[rel]; text == "<dir>" || (existed && old == text) {
				continue
			}
			changed = append(changed, strings.TrimPrefix(rel, "work/"))
			if !slices.ContainsFunc(patterns, func(p string) bool { return grantedByModel[p](rel) }) {
				t.Fatalf("%s changed under grants %q", rel, patterns)
			}
			if strings.HasSuffix(rel, ".env") {
				t.Fatalf("blacklisted %s changed", rel)
			}
		}
		var listed []string
		for _, c := range changes.Changes() {
			listed = append(listed, c.Path)
		}
		slices.Sort(changed)
		slices.Sort(listed)
		if !slices.Equal(changed, listed) {
			t.Fatalf("changed %q, but the change set lists %q", changed, listed)
		}
		if _, kept, err := changes.Revert(nil); err != nil || len(kept) > 0 {
			t.Fatalf("Revert: kept %q, err %v", kept, err)
		}
		if got := readTree(t, root); !mapsEqualExceptEmptyDirs(got, before) {
			t.Fatalf("after revert:\n%v\nwant\n%v", got, before)
		}
	})
}

// mapsEqualExceptEmptyDirs ignores directories left by a refused write, which
// creates none, and by a no-op one, which may.
func mapsEqualExceptEmptyDirs(got, want map[string]string) bool {
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	for k, v := range got {
		if _, ok := want[k]; !ok && v != "<dir>" {
			return false
		}
	}
	return true
}

func TestWorkerGuard_DenyRuleBeatsAGrant(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	grants, err := ParseWriteGrants(dir, []string{"**"})
	if err != nil {
		t.Fatal(err)
	}
	files := newFiles(dir)
	g := NewWorkerGuard(files, files, WorkerPolicy{
		WorkingDir: dir, Writes: grants, Changes: NewChangeSet(dir),
		Denies: func(name string, args ...string) bool { return name == "Write" && slices.Contains(args, "docs/a.md") },
	})
	for path, want := range map[string]bool{"docs/a.md": false, "docs/b.md": true} {
		res, err := g.CallTool(context.Background(), "Write", message.ToolArgumentValues{"file_path": path, "content": "x"})
		if err != nil {
			t.Fatal(err)
		}
		if (res.Error == "") != want {
			t.Errorf("Write %s: %q, want allowed = %v", path, res.Error, want)
		}
	}
}
