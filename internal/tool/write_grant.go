package tool

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// grantTreeSuffix marks a grant covering everything below a directory.
const grantTreeSuffix = "**"

// controlDirs decide what agents may do or what runs on the user's behalf
// (permission rules, agent definitions, hooks). A tree grant never reaches
// into one; a file there has to be named.
var controlDirs = []string{".git", ".klein", ".claude", ".agents", ".codex"}

// WriteGrant permits writing one file, or any file below a directory.
type WriteGrant struct {
	path string // absolute, symlinks resolved
	tree bool
}

// ParseWriteGrants turns write_paths into grants. Each entry is a file or
// "dir/**", relative to workingDir, and must lie inside it. Anything ambiguous
// is an error: a grant that means less than its author thought wastes a run,
// and one that means more is worse.
func ParseWriteGrants(workingDir string, patterns []string) ([]WriteGrant, error) {
	root, err := filepath.Abs(workingDir)
	if err != nil {
		return nil, fmt.Errorf("resolving the working directory: %w", err)
	}
	grants := make([]WriteGrant, 0, len(patterns))
	for _, p := range patterns {
		g, err := parseWriteGrant(root, strings.TrimSpace(p))
		if err != nil {
			return nil, fmt.Errorf("write_paths entry %q: %w", p, err)
		}
		grants = append(grants, g)
	}
	return grants, nil
}

func parseWriteGrant(root, pattern string) (WriteGrant, error) {
	if pattern == "" {
		return WriteGrant{}, errors.New("is empty")
	}
	dir, tree := cutTreeSuffix(pattern)
	if strings.ContainsAny(dir, "*?[") {
		return WriteGrant{}, errors.New("the only wildcard is a trailing /**")
	}
	path := resolveSymlinks(absIn(root, dir))
	if !pathWithinAllowedDirectories(path, []string{root}) {
		return WriteGrant{}, errors.New("is outside the working directory")
	}
	info, err := os.Stat(path)
	isDir := err == nil && info.IsDir()
	switch {
	case !tree && (isDir || strings.HasSuffix(pattern, "/")):
		return WriteGrant{}, fmt.Errorf("is a directory; use %q", strings.TrimSuffix(pattern, "/")+"/"+grantTreeSuffix)
	case tree && err == nil && !isDir:
		return WriteGrant{}, errors.New("is a file, not a directory")
	case tree && inControlDir(root, path):
		return WriteGrant{}, errors.New("is a control directory; name the exact file")
	}
	return WriteGrant{path: path, tree: tree}, nil
}

// cutTreeSuffix splits "dir/**" into dir and true; another pattern is itself.
func cutTreeSuffix(pattern string) (path string, tree bool) {
	if pattern == grantTreeSuffix {
		return ".", true
	}
	if dir, ok := strings.CutSuffix(pattern, "/"+grantTreeSuffix); ok && dir != "" {
		return dir, true
	}
	return pattern, false
}

// grantsCover reports whether any grant permits writing absPath.
func grantsCover(grants []WriteGrant, root, absPath string) bool {
	// The place the path leads to, not its spelling: a link inside a granted
	// directory may point anywhere.
	path := resolveSymlinks(absPath)
	return slices.ContainsFunc(grants, func(g WriteGrant) bool {
		if !g.tree {
			return path == g.path
		}
		return path != g.path && pathWithinAllowedDirectories(path, []string{g.path}) && !inControlDir(root, path)
	})
}

// inControlDir reports whether path, below root, passes through a control
// directory. Case is ignored because the common macOS filesystem ignores it.
func inControlDir(root, path string) bool {
	rel, err := filepath.Rel(resolveSymlinks(root), path)
	if err != nil {
		return true
	}
	for part := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		if slices.ContainsFunc(controlDirs, func(d string) bool { return strings.EqualFold(d, part) }) {
			return true
		}
	}
	return false
}

// absIn resolves path against root, as the filesystem tools do.
func absIn(root, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(root, path)
}
