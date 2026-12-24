package tool

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/fpt/klein-cli/pkg/message"
)

// gitDir is left out of every listing. Other hidden files are not: .github and
// the like are part of a project, and a listing without them says they are not
// there.
const gitDir = ".git"

// handleGlob lists the files matching a pattern, with ripgrep when there is one
// for its .gitignore support. Which of the two ran must not show in what a
// pattern means or in how a path is written.
func (m *SearchToolManager) handleGlob(ctx context.Context, args message.ToolArgumentValues) (message.ToolResult, error) {
	pattern, ok := args[argPattern].(string)
	if !ok || pattern == "" {
		return message.NewToolResultError(errGlobPatternRequired), nil
	}
	base := m.workingDir
	if p, ok := args["path"].(string); ok && p != "" {
		rp, err := m.resolvePath(p)
		if err != nil {
			return message.NewToolResultError(fmt.Sprintf("failed to resolve path: %v", err)), nil
		}
		base = rp
	}
	if info, err := os.Stat(base); err != nil || !info.IsDir() {
		return message.NewToolResultError(fmt.Sprintf("%s is not a directory", base)), nil
	}

	relative, err := relativePattern(pattern, base)
	if err != nil {
		return message.NewToolResultError(err.Error()), nil
	}
	list := walkFiles
	if _, err := exec.LookPath("rg"); err == nil {
		list = ripgrepFiles
	}
	files, err := list(ctx, base, relative)
	if err != nil {
		return message.NewToolResultError(fmt.Sprintf("listing files failed: %v", err)), nil
	}
	if len(files) == 0 {
		return message.NewToolResultText("No files match " + pattern), nil
	}
	for i, f := range files {
		files[i] = m.displayPath(filepath.Join(base, filepath.FromSlash(f)))
	}
	slices.Sort(files)
	return message.NewToolResultText(strings.Join(files, "\n")), nil
}

// displayPath writes a path the way the other tools take it: relative to the
// working directory, or in full when it is not in there.
func (m *SearchToolManager) displayPath(path string) string {
	if rel, err := filepath.Rel(m.workingDir, path); err == nil && filepath.IsLocal(rel) {
		return rel
	}
	return path
}

// relativePattern returns pattern as one relative to base. What cannot match
// anything below base is refused, since listing nothing would say that the files
// do not exist.
func relativePattern(pattern, base string) (string, error) {
	p, here := strings.CutPrefix(filepath.ToSlash(pattern), "./")
	if filepath.IsAbs(pattern) {
		p, here = strings.CutPrefix(p, strings.TrimSuffix(filepath.ToSlash(base), "/")+"/")
		if !here {
			return "", fmt.Errorf("pattern %s is not below %s: pass its directory as path", pattern, base)
		}
	}
	if slices.Contains(strings.Split(p, "/"), "..") || strings.HasPrefix(p, "~/") {
		return "", fmt.Errorf("pattern %s leaves the directory: pass the directory as path", pattern)
	}
	if strings.HasPrefix(p, "!") {
		return "", fmt.Errorf("pattern %s is an exclusion: name the files to list instead", pattern)
	}
	if here {
		p = "/" + p // so that a lone name is not looked for at every depth
	}
	return p, nil
}

func ripgrepFiles(ctx context.Context, base, pattern string) ([]string, error) {
	text, err := runSearchIn(ctx, base, "rg", "--files", "--hidden", "--glob", pattern, "--glob", "!"+gitDir)
	if err != nil {
		return nil, err
	}
	return strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' }), nil
}

// walkFiles is ripgrepFiles without ripgrep. It knows nothing of .gitignore.
func walkFiles(ctx context.Context, base, pattern string) ([]string, error) {
	re, err := globRegexp(pattern)
	if err != nil {
		return nil, err
	}
	var files []string
	err = filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err() //nolint:wrapcheck // the caller's own context
		}
		if d == nil {
			return err // base itself
		}
		if d.Name() == gitDir && path != base {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		// A directory that cannot be read is passed over, as ripgrep does.
		if err != nil || !d.Type().IsRegular() {
			return nil //nolint:nilerr // see above
		}
		rel, err := filepath.Rel(base, path)
		if err != nil {
			return err //nolint:wrapcheck // cannot happen: path is below base
		}
		if rel = filepath.ToSlash(rel); re.MatchString(rel) {
			files = append(files, rel)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walking %s: %w", base, err)
	}
	return files, nil
}

var errUnclosed = errors.New("unclosed bracket or brace")

// globRegexp translates a glob, with the meaning ripgrep's --glob gives it, to an
// expression over slash-separated relative paths. A pattern without a slash
// matches a name at any depth; one with a slash starts at the top.
func globRegexp(glob string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString(`(?s)^`)
	if !strings.Contains(glob, "/") {
		b.WriteString(`(?:.*/)?`)
	}
	rest := strings.TrimPrefix(glob, "/")
	braces := 0
	for atStart := true; rest != ""; {
		if atStart && strings.HasPrefix(rest, "**/") {
			b.WriteString(`(?:.*/)?`)
			rest = rest[len("**/"):]
			continue
		}
		if atStart && rest == "**" {
			b.WriteString(`.+`)
			break
		}
		c := rest[0]
		rest = rest[1:]
		atStart = c == '/'
		switch {
		case c == '*':
			b.WriteString(`[^/]*`)
		case c == '?':
			b.WriteString(`[^/]`)
		case c == '[':
			class, after, err := globClass(rest)
			if err != nil {
				return nil, fmt.Errorf("pattern %s: %w", glob, err)
			}
			b.WriteString(class)
			rest = after
		case c == '{':
			braces++
			b.WriteString(`(?:`)
		case c == '}' && braces > 0:
			braces--
			b.WriteString(`)`)
		case c == ',' && braces > 0:
			b.WriteString(`|`)
		case c == '\\' && rest != "":
			c, rest = rest[0], rest[1:]
			b.WriteString(regexp.QuoteMeta(string([]byte{c})))
		case c < 0x80: //nolint:mnd // ASCII; the bytes of other characters go through as they are
			b.WriteString(regexp.QuoteMeta(string(rune(c))))
		default:
			b.WriteByte(c)
		}
	}
	if braces > 0 {
		return nil, fmt.Errorf("pattern %s: %w", glob, errUnclosed)
	}
	re, err := regexp.Compile(b.String() + `$`)
	if err != nil {
		return nil, fmt.Errorf("pattern %s: %w", glob, err)
	}
	return re, nil
}

// globClass translates the character class whose `[` precedes s, and returns
// what follows it.
func globClass(s string) (class, after string, err error) {
	negated := strings.HasPrefix(s, "!") || strings.HasPrefix(s, "^")
	if negated {
		s = s[1:]
	}
	// A ] that comes first is a member, not the end.
	end := -1
	if s != "" {
		end = strings.IndexByte(s[1:], ']') + 1
	}
	if end < 1 {
		return "", "", errUnclosed
	}
	members := strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`, `^`, `\^`).Replace(s[:end])
	if negated {
		return `[^/` + members + `]`, s[end+1:], nil
	}
	return `[` + members + `]`, s[end+1:], nil
}
