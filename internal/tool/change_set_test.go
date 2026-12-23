package tool

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeVia(t *testing.T, c *ChangeSet, path, text string) {
	t.Helper()
	if err := c.Record([]string{path}, func() error {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return err
		}
		return os.WriteFile(path, []byte(text), 0o600)
	}); err != nil {
		t.Fatal(err)
	}
}

func changeDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func readAll(t *testing.T, c *ChangeSet, path string) string {
	t.Helper()
	var b strings.Builder
	for offset := 0; ; {
		page, next, err := c.Diff(path, offset)
		if err != nil {
			t.Fatal(err)
		}
		b.WriteString(page)
		if next == 0 {
			return b.String()
		}
		if next <= offset {
			t.Fatalf("paging does not advance: %d after %d", next, offset)
		}
		offset = next
	}
}

func TestChangeSet_AcceptNeedsTheWholeCurrentDiff(t *testing.T) {
	t.Parallel()
	dir := changeDir(t)
	big, small := filepath.Join(dir, "big"), filepath.Join(dir, "small")
	c := NewChangeSet(dir)
	writeVia(t, c, big, strings.Repeat("line\n", 3*diffPageLines))
	writeVia(t, c, small, "one\n")

	refused := func(when string) {
		t.Helper()
		if got, err := c.Accept(nil); err == nil {
			t.Fatalf("%s: accepted %q", when, got)
		}
		if len(c.Changes()) != 2 {
			t.Fatalf("%s: a refused accept dropped something", when)
		}
	}
	refused("before any diff")
	if _, next, err := c.Diff("", 0); err != nil || next == 0 {
		t.Fatalf("want a first page: next=%d err=%v", next, err)
	}
	refused("after the first page")
	if _, _, err := c.Diff("", 2*diffPageLines); err != nil {
		t.Fatal(err)
	}
	refused("with a page skipped")
	diff := readAll(t, c, "")
	if n := strings.Count(diff, "+line\n"); n != 3*diffPageLines {
		t.Fatalf("the pages hold %d of %d lines", n, 3*diffPageLines)
	}
	writeVia(t, c, small, "two\n")
	refused("after a later change")
	if !strings.Contains(readAll(t, c, "small"), "+two") {
		t.Fatal("the diff is stale")
	}
	if got, err := c.Accept(nil); err != nil || !slices.Equal(got, []string{"big", "small"}) {
		t.Fatalf("Accept = %q, %v", got, err)
	}
	if !c.Empty() {
		t.Error("accepted changes are still open")
	}
}

func TestChangeSet_RevertRestoresAndRespectsLaterEdits(t *testing.T) {
	t.Parallel()
	dir := changeDir(t)
	script, theirs, created := filepath.Join(dir, "run.sh"), filepath.Join(dir, "b"), filepath.Join(dir, "x", "y", "n")
	if err := os.WriteFile(script, []byte("old"), 0o700); err != nil { //nolint:gosec // the mode is the point
		t.Fatal(err)
	}
	c := NewChangeSet(dir)
	writeVia(t, c, script, "new")
	writeVia(t, c, script, "newer")
	writeVia(t, c, theirs, "worker's")
	writeVia(t, c, created, "n")
	if err := os.WriteFile(theirs, []byte("director's"), 0o600); err != nil {
		t.Fatal(err)
	}

	reverted, kept, err := c.Revert(nil)
	if err != nil || !slices.Equal(reverted, []string{"run.sh", "x/y/n"}) || !slices.Equal(kept, []string{"b"}) {
		t.Fatalf("Revert = %q, %q, %v", reverted, kept, err)
	}
	if data, _ := os.ReadFile(script); string(data) != "old" { //nolint:gosec // a test file
		t.Errorf("run.sh = %q", data)
	}
	if info, _ := os.Stat(script); info.Mode().Perm() != 0o700 {
		t.Errorf("run.sh mode = %v", info.Mode())
	}
	if data, _ := os.ReadFile(theirs); string(data) != "director's" { //nolint:gosec // a test file
		t.Errorf("a later edit was lost: %q", data)
	}
	if _, err := os.Stat(filepath.Join(dir, "x")); !os.IsNotExist(err) {
		t.Error("directories the change created are still there")
	}
	if got := c.Changes(); len(got) != 1 || got[0].Path != "b" {
		t.Errorf("still open: %v", got)
	}
}

func TestChangeSet_ShowsAMissingFinalNewline(t *testing.T) {
	t.Parallel()
	dir := changeDir(t)
	path := filepath.Join(dir, "a")
	if err := os.WriteFile(path, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := NewChangeSet(dir)
	writeVia(t, c, path, "x")
	if diff := readAll(t, c, ""); !strings.Contains(diff, "-x\n+x\n\\ No newline") {
		t.Errorf("diff:\n%s", diff)
	}
}
