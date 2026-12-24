package tool

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/message"
)

// argPattern is the argument both search tools take: a glob for Glob, a regex
// for Grep.
const argPattern = "pattern"

// The three shapes a Grep result can take. They are a contract, not a hint:
// whichever of rg or grep ends up running, the same output_mode has to come
// back as the same shape.
const (
	outputModeContent          = "content"
	outputModeFilesWithMatches = "files_with_matches"
	outputModeCount            = "count"
)

// The Grep arguments named more than once: declared here, then honored or
// refused by each branch.
const (
	argOutputMode = "output_mode"
	argGlob       = "glob"
	argType       = "type"
	argMultiline  = "multiline"
)

// lineArgs are the arguments that ask to see the matching lines themselves: a
// context window around each match, or the line numbers to cite them by. They
// only mean anything in content mode — rg and grep both accept them next to -l
// and then print nothing but paths.
//
// So a caller that passes one and leaves output_mode at its default gets the
// opposite of what it asked for, and gets it silently. In a bare path list
// "the symbol is defined in this file" and "this file merely mentions it" are
// the same answer, which is how a review run once concluded that a function
// defined 253 lines above the call site did not exist: it asked six times for
// `-A`/`-B` around the name, was handed the same lone path every time, and read
// that as the call site it already knew about.
//
// Passing one therefore selects content mode when no mode was named, and is
// refused when the named mode cannot carry it. Same doctrine as
// grepCannotExpress: answering a narrower question than the one asked, without
// saying so, is the failure mode this file exists to close.
var lineArgs = []string{"-A", "-B", "-C", "-n"}

// SearchToolManager provides Glob and Grep tools
type SearchToolManager struct {
	tools              map[message.ToolName]message.Tool
	workingDir         string
	allowedDirectories []string
}

// SearchConfig configures a SearchToolManager.
type SearchConfig struct {
	WorkingDir string
	// AllowedDirectories bounds where a search may look, exactly as the
	// filesystem tools' allowlist bounds where a file may be read. Empty means
	// the working directory alone — searching is a read, and a read tool that
	// answers about any path on the machine is a hole whether or not the caller
	// remembered to configure one.
	AllowedDirectories []string
}

// NewSearchToolManager creates a search tool manager rooted at cfg.WorkingDir.
func NewSearchToolManager(cfg SearchConfig) domain.ToolManager {
	absWorkingDir, err := filepath.Abs(cfg.WorkingDir)
	if err != nil {
		absWorkingDir = cfg.WorkingDir
	}
	// Resolved once, here, so every path this manager hands to `rg`/`grep`/`find`
	// names where the workspace actually is — including the bare working
	// directory, which is what an omitted `path` argument searches.
	absWorkingDir = resolveSymlinks(absWorkingDir)
	m := &SearchToolManager{
		tools:              make(map[message.ToolName]message.Tool),
		workingDir:         absWorkingDir,
		allowedDirectories: ensureWorkingDirectoryInAllowedList(cfg.AllowedDirectories, absWorkingDir),
	}
	m.register()
	return m
}

// GetTool returns a registered search tool by name.
func (m *SearchToolManager) GetTool(name message.ToolName) (message.Tool, bool) {
	return m.tools[name], m.tools[name] != nil
}

// GetTools returns all registered search tools.
func (m *SearchToolManager) GetTools() map[message.ToolName]message.Tool { return m.tools }

// RegisterTool registers a search tool.
func (m *SearchToolManager) RegisterTool(name message.ToolName, desc message.ToolDescription, args []message.ToolArgument, handler func(ctx context.Context, args message.ToolArgumentValues) (message.ToolResult, error)) {
	m.tools[name] = &searchTool{name: name, description: desc, arguments: args, handler: handler}
}

// CallTool executes a registered search tool.
func (m *SearchToolManager) CallTool(ctx context.Context, name message.ToolName, args message.ToolArgumentValues) (message.ToolResult, error) {
	t, ok := m.tools[name]
	if !ok {
		return message.NewToolResultError(fmt.Sprintf("tool %s not found", name)), nil
	}
	return t.Handler()(ctx, args)
}

func (m *SearchToolManager) register() {
	// Glob tool: fast file listing by pattern
	m.RegisterTool("Glob", "Find files by glob pattern (e.g., **/*.go)",
		[]message.ToolArgument{
			{Name: argPattern, Description: "Glob pattern to match", Required: true, Type: "string"},
			{Name: "path", Description: "Base directory (optional)", Required: false, Type: "string"},
		}, m.handleGlob)

	// Grep tool: ripgrep-style content search
	m.RegisterTool("Grep", "Search file contents using ripgrep-compatible flags. Returns matching file paths only; to see the matching lines pass output_mode=content (implied by -A/-B/-C/-n), which numbers every line it prints",
		[]message.ToolArgument{
			{Name: argPattern, Description: "Regex pattern to search", Required: true, Type: "string"},
			{Name: "path", Description: "File/dir to search (optional)", Required: false, Type: "string"},
			{Name: argGlob, Description: "Glob filter (--glob); a basename without ripgrep", Required: false, Type: "string"},
			{Name: argOutputMode, Description: "content|files_with_matches|count (default: files_with_matches)", Required: false, Type: "string"},
			{Name: "-B", Description: "Lines before; selects content mode", Required: false, Type: "number"},
			{Name: "-A", Description: "Lines after; selects content mode", Required: false, Type: "number"},
			{Name: "-C", Description: "Lines before/after; selects content mode", Required: false, Type: "number"},
			{Name: "-n", Description: "Selects content mode, which always numbers lines", Required: false, Type: argTypeBoolean},
			{Name: "-i", Description: "Case-insensitive", Required: false, Type: argTypeBoolean},
			{Name: argType, Description: "File type (rg --type); requires ripgrep", Required: false, Type: "string"},
			{Name: "head_limit", Description: "Limit lines/entries", Required: false, Type: "number"},
			{Name: argMultiline, Description: "Dot matches newlines; requires ripgrep", Required: false, Type: argTypeBoolean},
		}, m.handleGrep)
}

// resolve path relative to working dir
// resolvePath turns a caller's path into an absolute one inside the allowlist,
// or refuses it.
//
// The refusal is the point. Glob and Grep hand this path to `rg`/`find`, which
// will happily answer about anywhere on the machine — so without the check they
// read outside the boundary the filesystem tools enforce, and report what they
// found. That gap is only cosmetic while klein's own loop is the caller; once
// these tools are offered to an app-server (see internal/agentbackend/workspace.go)
// it is a remote caller reading arbitrary paths.
//
// Cleaning before checking is what makes `..` a non-escape: filepath.Abs cleans,
// so "../../etc" is resolved and then measured against the allowlist rather than
// being matched as a prefix that happens to start inside it.
func (m *SearchToolManager) resolvePath(p string) (string, error) {
	if p == "" {
		return m.workingDir, nil
	}
	resolved := expandHome(p)
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(m.workingDir, resolved)
	}
	resolved, err := filepath.Abs(resolved)
	if err != nil {
		return "", fmt.Errorf("resolving %s: %w", p, err)
	}
	if !pathWithinAllowedDirectories(resolved, m.allowedDirectories) {
		return "", fmt.Errorf("path %s is outside the allowed directories", p)
	}
	// Hand back the resolved location, not the name it was reached by, so the
	// search runs on exactly what was checked. Passing the symlink instead would
	// leave `rg`/`grep` to resolve it again, and a check that validates one path
	// while the command opens another is not a check.
	return resolveSymlinks(resolved), nil
}

// A missing pattern spells out that nothing was searched. A bare "required"
// reads to a model like a search that found nothing, which is how a malformed
// call turns into a confident claim that a symbol does not exist.
const (
	errGlobPatternRequired = "pattern parameter is required: the call was malformed and no files were listed. " +
		"This is not a result of zero matches -- retry with pattern as a top-level argument."
	errGrepPatternRequired = "pattern parameter is required: the call was malformed and no search ran. " +
		"This is not a result of zero matches -- retry with pattern as a top-level argument."
)

// handleGlob tries rg --files with --glob when available; falls back to find
func (m *SearchToolManager) handleGlob(ctx context.Context, args message.ToolArgumentValues) (message.ToolResult, error) {
	pattern, ok := args[argPattern].(string)
	if !ok {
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

	if files, ok := globWithRipgrep(ctx, pattern, base); ok {
		return message.NewToolResultText(files), nil
	}
	return globWithFind(ctx, pattern, base)
}

// globWithRipgrep lists the files under base matching pattern. ok is false when
// rg is absent or fails, which is the caller's signal to fall back to find.
func globWithRipgrep(ctx context.Context, pattern, base string) (string, bool) {
	if _, err := exec.LookPath("rg"); err != nil {
		return "", false
	}
	cmd := exec.CommandContext(ctx, "rg", "--files", "--glob", pattern)
	cmd.Dir = base
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", false
	}

	files := strings.Split(strings.TrimSpace(string(out)), "\n")
	// Portable: alphabetic sort
	sort.Strings(files)
	var b strings.Builder
	for _, f := range files {
		if f == "" {
			continue
		}
		b.WriteString(f)
		b.WriteString("\n")
	}
	return strings.TrimSuffix(b.String(), "\n"), true
}

// globWithFind is the portable fallback: find by -name when the pattern has a
// basename. Best-effort — it does not match ** semantics fully.
func globWithFind(ctx context.Context, pattern, base string) (message.ToolResult, error) {
	findArgs := []string{"-type", "f"}
	if strings.Contains(pattern, "/") {
		// find supports -name on basename; use -name with last segment
		segs := strings.Split(pattern, "/")
		findArgs = append(findArgs, "-name", segs[len(segs)-1])
	} else {
		findArgs = append(findArgs, "-name", pattern)
	}
	findCallArgs := append([]string{base}, findArgs...)
	cmd := exec.CommandContext(ctx, "find", findCallArgs...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return message.NewToolResultError(fmt.Sprintf("find failed: %v\nOutput: %s", err, string(out))), nil
	}
	return message.NewToolResultText(strings.TrimSpace(string(out))), nil
}

// handleGrep executes ripgrep when available; falls back to grep
func (m *SearchToolManager) handleGrep(ctx context.Context, args message.ToolArgumentValues) (message.ToolResult, error) {
	pattern, ok := args[argPattern].(string)
	if !ok {
		return message.NewToolResultError(errGrepPatternRequired), nil
	}

	base := m.workingDir
	if p, ok := args["path"].(string); ok && p != "" {
		rp, err := m.resolvePath(p)
		if err != nil {
			return message.NewToolResultError(fmt.Sprintf("failed to resolve path: %v", err)), nil
		}
		base = rp
	}

	outputMode, err := resolveOutputMode(args)
	if err != nil {
		return message.NewToolResultError(err.Error()), nil
	}

	req := grepRequest{args: args, pattern: pattern, base: base, outputMode: outputMode}
	if _, err := exec.LookPath("rg"); err == nil {
		return runRipgrep(ctx, req)
	}
	return runGrep(ctx, req)
}

// resolveOutputMode decides which of the three shapes a Grep call asked for,
// from the mode it named and the flags it passed.
func resolveOutputMode(args message.ToolArgumentValues) (string, error) {
	outputMode := outputModeFilesWithMatches
	named := false
	if om, ok := args[argOutputMode].(string); ok && om != "" {
		outputMode, named = om, true
	}
	switch outputMode {
	case outputModeContent, outputModeFilesWithMatches, outputModeCount:
	default:
		// Refused rather than quietly treated as the default: output_mode
		// decides the *shape* of the result, so a caller that asked for one
		// shape and silently got another has no way to notice.
		return "", fmt.Errorf(
			"unknown output_mode %q: expected %s, %s or %s",
			outputMode, outputModeContent, outputModeFilesWithMatches, outputModeCount)
	}

	// A caller asking to see lines has named the shape it wants, whether or not
	// it also spelled out output_mode. Honor that where the mode was left to the
	// default; refuse where it contradicts an explicit one — silently choosing
	// either side of that contradiction is how the caller ends up reading an
	// answer to a question it did not ask.
	if flag, ok := lineArg(args); ok && outputMode != outputModeContent {
		if named {
			return "", fmt.Errorf(
				"%s prints matching lines and output_mode %s returns %s: ask for output_mode %s, or drop %s",
				flag, outputMode, shapeOf(outputMode), outputModeContent, flag)
		}
		outputMode = outputModeContent
	}
	return outputMode, nil
}

// lineArg names the first of lineArgs the caller passed, if any. A context
// window arrives as a number and -n as a bool; anything else is the argument
// not being passed at all, which is what sharedFlags reads too.
func lineArg(args message.ToolArgumentValues) (string, bool) {
	for _, name := range lineArgs {
		switch v := args[name].(type) {
		case float64:
			return name, true
		case bool:
			if v {
				return name, true
			}
		}
	}
	return "", false
}

// shapeOf says what a mode comes back as, for an error that has to explain why
// the caller's flag has nowhere to go.
func shapeOf(outputMode string) string {
	if outputMode == outputModeCount {
		return "per-file match counts"
	}
	return "file paths"
}

// grepRequest is one validated Grep call: the caller's arguments, the pattern,
// the path it resolved to, and the shape it asked for.
type grepRequest struct {
	args       message.ToolArgumentValues
	pattern    string
	base       string
	outputMode string
}

// runRipgrep is the branch taken where ripgrep is installed.
func runRipgrep(ctx context.Context, req grepRequest) (message.ToolResult, error) {
	rgArgs := append(ripgrepFlags(req), req.pattern, req.base)
	text, err := runSearch(ctx, "rg", rgArgs...)
	if err != nil {
		return message.NewToolResultError(err.Error()), nil
	}
	return message.NewToolResultText(strings.TrimRight(headLimit(text, req.args), "\n")), nil
}

// runGrep is the fallback branch, taken where ripgrep is not installed.
//
// Every argument rg honors has to be honored here too, or refused. The same
// Grep call must not come back in a different shape depending on whether
// ripgrep happens to be installed on the machine klein runs on — that is a
// contract with a model, which asks for files_with_matches and would otherwise
// be handed whole files.
func runGrep(ctx context.Context, req grepRequest) (message.ToolResult, error) {
	if err := grepCannotExpress(req.args); err != nil {
		return message.NewToolResultError(err.Error()), nil
	}
	grepArgs, err := grepFlags(req)
	if err != nil {
		return message.NewToolResultError(err.Error()), nil
	}
	text, err := runSearch(ctx, "grep", append(grepArgs, "-E", req.pattern, req.base)...)
	if err != nil {
		return message.NewToolResultError(err.Error()), nil
	}
	if req.outputMode == outputModeCount {
		// grep -r -c reports every file it walked, matches or not; rg -c lists
		// only the files that matched. Same shape, or the count mode means two
		// different things on two machines.
		text = dropZeroCounts(text)
	}
	return message.NewToolResultText(strings.TrimRight(headLimit(text, req.args), "\n")), nil
}

// runSearch executes rg or grep and hands back what it printed.
//
// Output(), never CombinedOutput(): a file grep or rg cannot read produces a
// "Permission denied" line on stderr, and folding that into the result puts it
// in a files_with_matches path list where a caller reads it as a path.
//
// Exit 1 is "no matches", which is an empty answer rather than a failure. Exit
// 2 is "something went wrong" — but grep also returns it when it searched
// successfully and merely could not open some file along the way, so it comes
// with the matches it did find. Discarding those would put one unreadable file
// anywhere under the workspace between the caller and every result on a host
// without ripgrep, while the same call on an rg host answered normally: the
// host-dependent divergence this file exists to close, one layer down. Anything
// that printed matches is treated as an answer, which is what rg does with the
// same unreadable file — it warns on stderr and exits 0.
func runSearch(ctx context.Context, name string, cmdArgs ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, cmdArgs...).Output()
	if err == nil {
		return string(out), nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && (exit.ExitCode() == 1 || len(out) > 0) {
		return string(out), nil
	}
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		return "", fmt.Errorf("%s failed: %w\n%s", name, err, strings.TrimSpace(string(exit.Stderr)))
	}
	return "", fmt.Errorf("%s failed: %w", name, err)
}

// outputModeFlags are the flags that decide a result's shape: the mode's own
// flag, plus -H where a path prefix is part of that shape. rg and grep spell
// all of them the same way, which is what makes the two branches agreeable at
// all — everything else about them differs.
//
// -H is pinned rather than left to the default because the defaults disagree:
// rg prints the path only when more than one file is searched, grep -r prints
// it always. Without it, `Grep` on a single file comes back as `1` on one host
// and `file:1` on the other — exactly the call a model makes to follow up a
// files_with_matches search. dropZeroCounts reads that prefix too.
//
// -n is pinned for the same reason and one more: neither tool numbers lines
// when its output is a pipe, and a matching line with no line number is a fact
// the caller cannot cite, follow up with a ranged Read, or hang a review
// comment on. It is the cheapest half of a content result.
func outputModeFlags(outputMode string) []string {
	switch outputMode {
	case outputModeFilesWithMatches:
		// A path list is nothing but paths; there is no prefix to pin.
		return []string{"-l"}
	case outputModeCount:
		return []string{"-c", "-H"}
	}
	// content: both tools print the matching lines by default.
	return []string{"-H", "-n"}
}

// sharedFlags are the arguments rg and grep spell identically.
//
// -n is absent on purpose: content mode pins it, and the other two shapes have
// no line to number. It survives as an argument only to select content mode.
func sharedFlags(args message.ToolArgumentValues) []string {
	var flags []string
	for _, name := range []string{"-B", "-A", "-C"} {
		if v, ok := args[name].(float64); ok {
			flags = append(flags, name, strconv.Itoa(int(v)))
		}
	}
	if v, ok := args["-i"].(bool); ok && v {
		flags = append(flags, "-i")
	}
	return flags
}

func ripgrepFlags(req grepRequest) []string {
	flags := outputModeFlags(req.outputMode)
	flags = append(flags, sharedFlags(req.args)...)
	if v, ok := req.args[argType].(string); ok && v != "" {
		flags = append(flags, "--type", v)
	}
	if v, ok := req.args[argGlob].(string); ok && v != "" {
		flags = append(flags, "--glob", v)
	}
	if v, ok := req.args[argMultiline].(bool); ok && v {
		flags = append(flags, "-U", "--multiline-dotall")
	}
	return flags
}

func grepFlags(req grepRequest) ([]string, error) {
	// -r, never -R: GNU grep's -R is --dereference-recursive, so it walks out of
	// the workspace through any directory symlink inside it — past a boundary
	// that was checked on the way in. -r matches what rg and find already do by
	// default, which is not to follow.
	flags := append([]string{"-r"}, outputModeFlags(req.outputMode)...)
	if v, ok := req.args[argGlob].(string); ok && v != "" {
		globFlags, err := grepGlobFlags(v)
		if err != nil {
			return nil, err
		}
		flags = append(flags, globFlags...)
	}
	return append(flags, sharedFlags(req.args)...), nil
}

// grepCannotExpress names the arguments the fallback has no way to honor.
// Refused rather than ignored: silently answering a narrower question than the
// one asked is how the two branches drifted apart in the first place.
func grepCannotExpress(args message.ToolArgumentValues) error {
	if v, ok := args[argType].(string); ok && v != "" {
		return errors.New("type requires ripgrep, which is not installed; filter with glob instead")
	}
	if v, ok := args[argMultiline].(bool); ok && v {
		return errors.New("multiline requires ripgrep, which is not installed")
	}
	return nil
}

// grepGlobFlags maps rg's --glob onto grep's --include/--exclude, or says it
// cannot.
//
// Both flags are portable to the grep klein actually shells out to on the
// platforms it ships for: GNU grep has them, and so does macOS's BSD grep
// ("GNU compatible", 2.6.0-FreeBSD) — measured, not assumed, since its own
// usage line does not list them. On a grep that truly lacked them the search
// would fail loudly with "unrecognized option" rather than answer wrongly.
//
// A leading `!` is ripgrep's exclusion, and grep's --exclude means exactly the
// same thing — passing it to --include would ask for files *named* `!foo` and
// answer with nothing. The two tools do part company on directory components:
// grep matches these patterns against the file name alone, so only a basename
// glob survives the translation. A pattern with a directory component would
// silently match nothing, and an empty result reads to a model as "not there" —
// a wrong answer is worse than a refused one. A leading `**/` is the common
// spelling of "anywhere", and means exactly what grep's recursive walk already
// does.
func grepGlobFlags(glob string) ([]string, error) {
	flag := "--include"
	pattern := glob
	if strings.HasPrefix(pattern, "!") {
		flag = "--exclude"
		pattern = pattern[1:]
	}
	for strings.HasPrefix(pattern, "**/") {
		pattern = strings.TrimPrefix(pattern, "**/")
	}
	if pattern == "" || strings.Contains(pattern, "/") {
		return nil, fmt.Errorf(
			"glob %q has a directory component, which requires ripgrep; use a basename pattern such as %q",
			glob, "*"+filepath.Ext(glob))
	}
	// grep does not brace-expand, and hands `*.{go,txt}` to fnmatch as a
	// literal — which matches nothing at all. Same argument as the directory
	// component: an empty result reads to a model as "not there".
	if strings.ContainsAny(pattern, "{}") {
		return nil, fmt.Errorf("glob %q is a brace list, which requires ripgrep; search one pattern at a time", glob)
	}
	return []string{flag, pattern}, nil
}

// dropZeroCounts removes grep -c's `path:0` lines for files that did not match.
func dropZeroCounts(text string) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	kept := lines[:0]
	for _, line := range lines {
		if line == "" || strings.HasSuffix(line, ":0") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// headLimit trims the result to the caller's head_limit lines, if any.
func headLimit(text string, args message.ToolArgumentValues) string {
	v, ok := args["head_limit"].(float64)
	if !ok || int(v) <= 0 {
		return text
	}
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) <= int(v) {
		return text
	}
	return strings.Join(lines[:int(v)], "\n")
}

type searchTool struct {
	name        message.ToolName
	description message.ToolDescription
	arguments   []message.ToolArgument
	handler     func(ctx context.Context, args message.ToolArgumentValues) (message.ToolResult, error)
}

func (t *searchTool) RawName() message.ToolName            { return t.name }
func (t *searchTool) Name() message.ToolName               { return t.name }
func (t *searchTool) Description() message.ToolDescription { return t.description }
func (t *searchTool) Arguments() []message.ToolArgument    { return t.arguments }
func (t *searchTool) Handler() func(ctx context.Context, args message.ToolArgumentValues) (message.ToolResult, error) {
	return t.handler
}
