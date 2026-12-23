package tool

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/pmezard/go-difflib/difflib"
)

const (
	// diffPageLines and diffPageRunes bound one page of a change set's diff.
	diffPageLines = 400
	diffPageRunes = 16_000
	// diffLineRunes bounds one line of it, so a minified file cannot fill a page.
	diffLineRunes = 1000
	diffContext   = 3
)

// ChangeSet remembers what files looked like before a worker changed them, so
// the change can be reviewed and undone. It does not depend on git: a working
// directory under temp usually has none.
type ChangeSet struct {
	files map[string]*changedFile
	root  string
	mu    sync.Mutex
}

type changedFile struct {
	newDirs []string // directories the change created, deepest first
	before  []byte
	after   contentID // as the worker left it
	seen    contentID // the content whose diff has been shown
	seenTo  int       // how many lines of that diff have been shown, from the top
	mode    fs.FileMode
	existed bool
}

// contentID identifies a file's content; the zero value is a missing file.
type contentID struct {
	sum    [sha256.Size]byte
	exists bool
}

// FileChange summarizes one changed file.
type FileChange struct {
	Path           string // relative to the working directory
	Added, Removed int
	New            bool
}

func (c FileChange) String() string {
	kind := ""
	if c.New {
		kind = "new, "
	}
	return fmt.Sprintf("%s (%s+%d -%d)", c.Path, kind, c.Added, c.Removed)
}

// NewChangeSet returns an empty change set for files below root.
func NewChangeSet(root string) *ChangeSet {
	abs, err := filepath.Abs(root)
	if err != nil {
		abs = root
	}
	return &ChangeSet{root: resolveSymlinks(abs), files: make(map[string]*changedFile)}
}

// Record runs write, which may change paths (absolute, symlinks resolved), and keeps their earlier
// contents. A path write left alone is not recorded.
func (c *ChangeSet) Record(paths []string, write func() error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	added := make([]string, 0, len(paths))
	for _, path := range paths {
		if _, tracked := c.files[path]; tracked {
			continue
		}
		f, err := snapshot(path)
		if err != nil {
			for _, p := range added {
				delete(c.files, p)
			}
			return fmt.Errorf("saving %s before the change: %w", path, err)
		}
		c.files[path] = f
		added = append(added, path)
	}

	writeErr := write()

	for _, path := range paths {
		f := c.files[path]
		if f == nil {
			continue // listed twice and already dropped
		}
		_, now, err := readContent(path)
		if err != nil {
			continue // keep it tracked: the state is unknown, so let someone look
		}
		f.after = now
		if now == f.original() {
			delete(c.files, path)
		}
	}
	return writeErr
}

// Empty reports whether nothing is waiting for review.
func (c *ChangeSet) Empty() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.files) == 0
}

// Changes lists the changed files in path order.
func (c *ChangeSet) Changes() []FileChange {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]FileChange, 0, len(c.files))
	for _, path := range c.sorted() {
		f := c.files[path]
		change := FileChange{Path: c.rel(path), New: !f.existed}
		if data, _, err := readContent(path); err == nil {
			change.Added, change.Removed = countChanges(f.before, data)
		}
		out = append(out, change)
	}
	return out
}

// Diff renders one page of the diff of path, or of every file when path is
// empty, starting at line offset. next is where the following page starts, or 0
// at the end. Showing a file's whole diff is what makes it acceptable.
func (c *ChangeSet) Diff(path string, offset int) (page string, next int, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	paths, err := c.pick(nonEmpty(path))
	if err != nil {
		return "", 0, err
	}

	var b strings.Builder
	line, shown, runes := 0, 0, 0
	for _, p := range paths {
		f := c.files[p]
		data, id, readErr := readContent(p)
		if readErr != nil {
			return "", 0, fmt.Errorf("reading %s: %w", c.rel(p), readErr)
		}
		if f.seen != id {
			f.seen, f.seenTo = id, 0
		}
		for i, text := range unifiedDiff(c.rel(p), f, data, id) {
			line++
			if line <= offset {
				continue
			}
			text = clipLine(text)
			if n := len([]rune(text)); shown > 0 && (shown >= diffPageLines || runes+n > diffPageRunes) {
				return b.String(), line - 1, nil
			}
			shown++
			runes += len([]rune(text))
			b.WriteString(text)
			if i == f.seenTo {
				f.seenTo++
			}
		}
	}
	return b.String(), 0, nil
}

// Accept keeps the changes to paths (all when empty). It refuses, changing
// nothing, if any of them has not been shown in full as it is now.
func (c *ChangeSet) Accept(paths []string) ([]string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	picked, err := c.pick(paths)
	if err != nil {
		return nil, err
	}
	var unread []string
	for _, p := range picked {
		f := c.files[p]
		data, id, readErr := readContent(p)
		if readErr != nil || f.seen != id || f.seenTo < len(unifiedDiff(c.rel(p), f, data, id)) {
			unread = append(unread, c.rel(p))
		}
	}
	if len(unread) > 0 {
		return nil, fmt.Errorf("read the whole current diff with TaskDiff first: %s", strings.Join(unread, ", "))
	}
	out := make([]string, 0, len(picked))
	for _, p := range picked {
		delete(c.files, p)
		out = append(out, c.rel(p))
	}
	return out, nil
}

// Revert restores paths (all when empty) to what they were. A file changed by
// someone else since is left alone, stays in the set and is returned in kept.
func (c *ChangeSet) Revert(paths []string) (reverted, kept []string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	picked, err := c.pick(paths)
	if err != nil {
		return nil, nil, err
	}
	for _, p := range picked {
		f := c.files[p]
		if _, now, readErr := readContent(p); readErr != nil || now != f.after {
			kept = append(kept, c.rel(p))
			continue
		}
		if restoreErr := f.restore(p); restoreErr != nil {
			return reverted, kept, fmt.Errorf("restoring %s: %w", c.rel(p), restoreErr)
		}
		delete(c.files, p)
		reverted = append(reverted, c.rel(p))
	}
	return reverted, kept, nil
}

// pick resolves the named paths to tracked files, or all of them for none.
func (c *ChangeSet) pick(paths []string) ([]string, error) {
	if len(paths) == 0 {
		return c.sorted(), nil
	}
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		abs := resolveSymlinks(absIn(c.root, p))
		if _, ok := c.files[abs]; !ok {
			return nil, fmt.Errorf("%s has no unreviewed change", p)
		}
		if !slices.Contains(out, abs) {
			out = append(out, abs)
		}
	}
	return out, nil
}

func (c *ChangeSet) sorted() []string {
	out := make([]string, 0, len(c.files))
	for p := range c.files {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

func (c *ChangeSet) rel(path string) string {
	if rel, err := filepath.Rel(c.root, path); err == nil {
		return filepath.ToSlash(rel)
	}
	return path
}

func (f *changedFile) original() contentID {
	if !f.existed {
		return contentID{}
	}
	return contentID{sum: sha256.Sum256(f.before), exists: true}
}

func (f *changedFile) restore(path string) error {
	if f.existed {
		return os.WriteFile(path, f.before, f.mode) //nolint:wrapcheck // the caller names the file
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err //nolint:wrapcheck // as above
	}
	for _, dir := range f.newDirs {
		_ = os.Remove(dir) // fails, as it should, when something else is in it
	}
	return nil
}

func snapshot(path string) (*changedFile, error) {
	data, id, err := readContent(path)
	if err != nil {
		return nil, err
	}
	f := &changedFile{before: data, existed: id.exists, mode: 0o644}
	if id.exists {
		info, err := os.Stat(path)
		if err != nil {
			return nil, err //nolint:wrapcheck // the caller names the file
		}
		f.mode = info.Mode().Perm()
		return f, nil
	}
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(dir); err == nil || dir == filepath.Dir(dir) {
			return f, nil
		}
		f.newDirs = append(f.newDirs, dir)
	}
}

// readContent reads path; a missing file is the zero contentID, not an error.
func readContent(path string) ([]byte, contentID, error) {
	data, err := os.ReadFile(path) //nolint:gosec // only paths the guard has checked get here
	if errors.Is(err, fs.ErrNotExist) {
		return nil, contentID{}, nil
	}
	if err != nil {
		return nil, contentID{}, err //nolint:wrapcheck // the caller names the file
	}
	return data, contentID{sum: sha256.Sum256(data), exists: true}, nil
}

// unifiedDiff returns the diff's lines, each ending in a newline. It is never
// empty, so an empty new file or an undone change still has something to show.
func unifiedDiff(name string, f *changedFile, now []byte, id contentID) []string {
	from, to := "a/"+name, "b/"+name
	if !f.existed {
		from = "/dev/null"
	}
	if !id.exists {
		to = "/dev/null"
	}
	text, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A: diffLines(f.before), B: diffLines(now), FromFile: from, ToFile: to, Context: diffContext,
	})
	if err != nil || text == "" {
		return []string{fmt.Sprintf("--- %s\n", from), fmt.Sprintf("+++ %s\n", to), "(no line changes)\n"}
	}
	return strings.SplitAfter(strings.TrimSuffix(text, "\n"), "\n")
}

// diffLines splits data into lines, marking a missing final newline: otherwise
// adding or dropping one would be a change the diff does not show.
func diffLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	lines := strings.SplitAfter(string(data), "\n")
	last := len(lines) - 1
	if lines[last] == "" {
		return lines[:last]
	}
	lines[last] += "\n\\ No newline at end of file\n"
	return lines
}

func countChanges(before, after []byte) (added, removed int) {
	for _, op := range difflib.NewMatcher(diffLines(before), diffLines(after)).GetOpCodes() {
		if op.Tag != 'e' {
			removed += op.I2 - op.I1
			added += op.J2 - op.J1
		}
	}
	return added, removed
}

func clipLine(line string) string {
	runes := []rune(strings.TrimSuffix(line, "\n"))
	if len(runes) <= diffLineRunes {
		return string(runes) + "\n"
	}
	return fmt.Sprintf("%s… [%d more characters on this line]\n", string(runes[:diffLineRunes]), len(runes)-diffLineRunes)
}

func nonEmpty(path string) []string {
	if path == "" {
		return nil
	}
	return []string{path}
}
