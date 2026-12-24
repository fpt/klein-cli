package tool

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/message"
)

// workerReadTools are the built-in tools a worker may always call. Everything
// not listed is denied, so a tool added to klein later stays out of a worker's
// reach until someone decides otherwise.
var workerReadTools = map[message.ToolName]bool{
	"Read": true, "LS": true, "Glob": true, "Grep": true,
	"WebFetch": true, "WebFetchBlock": true, "WebSearch": true,
	"ReadSkill": true, "MemorySearch": true, "MemoryGet": true,
}

// workerWriteTools are the built-in tools a write grant opens up.
var workerWriteTools = map[message.ToolName]bool{"Write": true, "Edit": true, "MultiEdit": true}

const bashToolName = "Bash"

// WorkerPolicy says what one worker run may do beyond reading.
type WorkerPolicy struct {
	// Denies, when set, vetoes a call a grant would allow (the user's own deny
	// rules). args are the spellings a rule may use for the call's target.
	Denies func(toolName string, args ...string) bool
	// Bash runs the worker's commands, and must confine them itself: a command
	// cannot be checked by reading it. nil withholds the tool.
	Bash domain.ToolManager
	// Changes records the files a granted write changes.
	Changes *ChangeSet
	// WorkingDir is what relative paths resolve against.
	WorkingDir string
	// Writes are the files the worker may change; none makes it read-only.
	Writes []WriteGrant
	// MCPTools are MCP tools allowed although they do not declare themselves
	// read-only, as "server:tool" or "server:*".
	MCPTools []string
}

// mcpOrigin is what the guard needs to know about an MCP tool. A built-in tool
// does not implement it, which is how the two are told apart — by the tool
// itself, not its name, so an MCP tool called "Read" is still judged as MCP.
type mcpOrigin interface {
	ServerName() string
	IsReadOnly() bool
}

// MCPToolNames returns the names of the tools in m that come from MCP servers.
func MCPToolNames(m domain.ToolManager) []string {
	var names []string
	for name, t := range m.GetTools() {
		if _, ok := t.(mcpOrigin); ok {
			names = append(names, string(name))
		}
	}
	slices.Sort(names)
	return names
}

// WorkerGuard is the tool view of a worker: a subagent on another LLM, working
// for a director that has to permit anything beyond reading.
//
// Tools outside the policy are both hidden and refused. Hiding saves the worker
// their schemas; refusing is the boundary, since a model can call a name it was
// never shown.
type WorkerGuard struct {
	inner  domain.ToolManager
	files  *FileSystemToolManager
	policy WorkerPolicy
	denied []string // guarded by mu, as is untracked
	// untracked are the MCP tools called that may have changed something.
	untracked []string
	mu        sync.Mutex
}

var _ domain.ToolManager = (*WorkerGuard)(nil)

// NewWorkerGuard wraps inner. files is the worker's own filesystem manager and
// takes over the tools it shares a name with: read-before-write is tracked per
// manager, and a file the worker read must not count as read by its director.
func NewWorkerGuard(inner domain.ToolManager, files *FileSystemToolManager, policy WorkerPolicy) *WorkerGuard {
	return &WorkerGuard{inner: inner, files: files, policy: policy}
}

// GetTools returns the tools the policy allows.
func (g *WorkerGuard) GetTools() map[message.ToolName]message.Tool {
	out := make(map[message.ToolName]message.Tool)
	for name, t := range g.inner.GetTools() {
		if g.permits(name, t) {
			out[name] = t
		}
	}
	return out
}

// GetTool looks a tool up among the allowed ones.
func (g *WorkerGuard) GetTool(name message.ToolName) (message.Tool, bool) {
	t, ok := domain.LookupTool(g.inner, name)
	if !ok || !g.permits(name, t) {
		return nil, false
	}
	return t, true
}

// CallTool runs an allowed tool, and refuses and records any other.
func (g *WorkerGuard) CallTool(
	ctx context.Context, name message.ToolName, args message.ToolArgumentValues,
) (message.ToolResult, error) {
	t, ok := domain.LookupTool(g.inner, name)
	if !ok {
		return message.NewToolResultError(fmt.Sprintf("tool '%s' not found", name)), nil
	}
	if !g.permits(name, t) {
		return g.deny(string(name)), nil
	}
	if m, isMCP := t.(mcpOrigin); isMCP {
		if !m.IsReadOnly() {
			g.note(&g.untracked, m.ServerName()+":"+string(name))
		}
	} else {
		if name == bashToolName {
			return g.bash(ctx, args)
		}
		if workerWriteTools[name] {
			return g.write(ctx, name, args)
		}
		if _, own := g.files.GetTools()[name]; own {
			return g.files.CallTool(ctx, name, args) //nolint:wrapcheck // a pass-through wrapper adds nothing to the error
		}
	}
	return g.inner.CallTool(ctx, name, args) //nolint:wrapcheck // as above
}

// RegisterTool is not supported: the guard is a view.
func (g *WorkerGuard) RegisterTool(
	message.ToolName, message.ToolDescription, []message.ToolArgument,
	func(context.Context, message.ToolArgumentValues) (message.ToolResult, error),
) {
	panic("WorkerGuard does not support RegisterTool; register on the underlying manager")
}

// Denied returns the calls refused so far, in order and without repeats.
func (g *WorkerGuard) Denied() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.denied)
}

// UntrackedMCPCalls returns the MCP tools called that do not declare themselves
// read-only, as "server:tool": whatever they changed is in no change set.
func (g *WorkerGuard) UntrackedMCPCalls() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.untracked)
}

func (g *WorkerGuard) note(list *[]string, what string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !slices.Contains(*list, what) {
		*list = append(*list, what)
	}
}

// WithheldMCPTools lists the MCP tools the policy keeps from the worker, as
// "server:tool", so it can name the one it needs instead of guessing.
func (g *WorkerGuard) WithheldMCPTools() []string {
	var out []string
	for name, t := range g.inner.GetTools() {
		if m, ok := t.(mcpOrigin); ok && !g.permits(name, t) {
			out = append(out, m.ServerName()+":"+string(name))
		}
	}
	sort.Strings(out)
	return out
}

func (g *WorkerGuard) permits(name message.ToolName, t message.Tool) bool {
	if m, ok := t.(mcpOrigin); ok {
		return m.IsReadOnly() ||
			(matchesMCPTool(g.policy.MCPTools, m.ServerName(), string(name)) && !g.vetoed(string(name), ""))
	}
	return workerReadTools[name] || (workerWriteTools[name] && len(g.policy.Writes) > 0) ||
		(name == bashToolName && g.policy.Bash != nil)
}

func (g *WorkerGuard) vetoed(toolName string, args ...string) bool {
	return g.policy.Denies != nil && g.policy.Denies(toolName, args...)
}

// CanWrite reports whether the worker has a tool to use a write grant with.
func (g *WorkerGuard) CanWrite() bool {
	for name := range g.GetTools() {
		if workerWriteTools[name] {
			return true
		}
	}
	return false
}

// CanRunCommands reports whether the worker has a tool to use a Bash grant with.
func (g *WorkerGuard) CanRunCommands() bool {
	_, ok := g.GetTools()[bashToolName]
	return ok
}

func (g *WorkerGuard) bash(ctx context.Context, args message.ToolArgumentValues) (message.ToolResult, error) {
	command, _ := args["command"].(string)
	if g.vetoed(bashToolName, command) {
		return g.deny(fmt.Sprintf("%s %q", bashToolName, command)), nil
	}
	return g.policy.Bash.CallTool(ctx, bashToolName, args) //nolint:wrapcheck // a pass-through wrapper adds nothing
}

// write runs a file-changing tool if every file it names is granted.
func (g *WorkerGuard) write(
	ctx context.Context, name message.ToolName, args message.ToolArgumentValues,
) (message.ToolResult, error) {
	args, paths, err := pinWritePaths(name, args, g.policy.WorkingDir)
	if err != nil {
		return message.NewToolResultError(err.Error()), nil
	}
	targets := make([]string, 0, len(paths))
	for _, path := range paths {
		if !g.mayWrite(string(name), path) {
			return g.deny(string(name) + " " + g.display(path)), nil
		}
		targets = append(targets, resolveSymlinks(path))
	}
	var res message.ToolResult
	err = g.policy.Changes.Record(targets, func() error {
		if ctx.Err() != nil {
			return fmt.Errorf("%s: %w", name, ctx.Err())
		}
		var callErr error
		res, callErr = g.files.CallTool(ctx, name, args)
		return callErr
	})
	if err != nil {
		return message.NewToolResultError(err.Error()), nil
	}
	return res, nil
}

func (g *WorkerGuard) mayWrite(toolName, path string) bool {
	if !grantsCover(g.policy.Writes, g.policy.WorkingDir, path) || g.files.isFileBlacklisted(path) != nil {
		return false
	}
	return !g.vetoed(toolName, path, resolveSymlinks(path), g.display(path))
}

func (g *WorkerGuard) display(path string) string {
	if rel, err := filepath.Rel(g.policy.WorkingDir, path); err == nil {
		return filepath.ToSlash(rel)
	}
	return path
}

// pinWritePaths returns args with every file path made absolute, and those
// paths. The tool then opens exactly what was checked, and arguments the check
// cannot read are refused rather than left to the tool's own reading of them.
func pinWritePaths(
	name message.ToolName, args message.ToolArgumentValues, workingDir string,
) (message.ToolArgumentValues, []string, error) {
	const key = "file_path"
	pin := func(m map[string]any) (map[string]any, string, error) {
		path, ok := m[key].(string)
		if !ok || path == "" {
			return nil, "", fmt.Errorf("%s: %s is required", name, key)
		}
		out := maps.Clone(m)
		out[key] = absIn(workingDir, path)
		return out, absIn(workingDir, path), nil
	}
	if name != "MultiEdit" {
		out, path, err := pin(args)
		return out, []string{path}, err
	}
	edits, ok := args["edits"].([]any)
	if !ok || len(edits) == 0 {
		return nil, nil, errors.New("MultiEdit: edits must be a non-empty array of objects")
	}
	pinned, paths := make([]any, len(edits)), make([]string, len(edits))
	for i, e := range edits {
		edit, ok := e.(map[string]any)
		if !ok {
			return nil, nil, errors.New("MultiEdit: each edit must be an object")
		}
		var err error
		if pinned[i], paths[i], err = pin(edit); err != nil {
			return nil, nil, err
		}
	}
	return message.ToolArgumentValues{"edits": pinned}, paths, nil
}

// deny refuses a call in words the worker can act on: finish without it, and
// leave the decision to the director.
func (g *WorkerGuard) deny(what string) message.ToolResult {
	g.note(&g.denied, what)
	return message.NewToolResultError(what + " is not permitted for this task. Do not retry it. " +
		"Finish what you can without it, and say in your report what you needed it for.")
}

// matchesMCPTool reports whether patterns ("server:tool", "server:*") cover a tool.
func matchesMCPTool(patterns []string, server, name string) bool {
	return slices.ContainsFunc(patterns, func(p string) bool {
		s, t, ok := strings.Cut(p, ":")
		return ok && s == server && (t == "*" || t == name)
	})
}
