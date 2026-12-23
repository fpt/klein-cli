package tool

import (
	"context"
	"fmt"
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

// WorkerPolicy says what one worker run may do beyond reading.
type WorkerPolicy struct {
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

// WorkerGuard is the tool view of a worker: a subagent on another LLM, working
// for a director that has to permit anything beyond reading.
//
// Tools outside the policy are both hidden and refused. Hiding saves the worker
// their schemas; refusing is the boundary, since a model can call a name it was
// never shown.
type WorkerGuard struct {
	inner  domain.ToolManager
	files  domain.ToolManager
	policy WorkerPolicy
	denied []string // guarded by mu
	mu     sync.Mutex
}

var _ domain.ToolManager = (*WorkerGuard)(nil)

// NewWorkerGuard wraps inner. files is the worker's own filesystem manager and
// takes over the tools it shares a name with: read-before-write is tracked per
// manager, and a file the worker read must not count as read by its director.
func NewWorkerGuard(inner, files domain.ToolManager, policy WorkerPolicy) *WorkerGuard {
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
	if _, isMCP := t.(mcpOrigin); !isMCP {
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
		return m.IsReadOnly() || matchesMCPTool(g.policy.MCPTools, m.ServerName(), string(name))
	}
	return workerReadTools[name]
}

// deny refuses a call in words the worker can act on: finish without it, and
// leave the decision to the director.
func (g *WorkerGuard) deny(what string) message.ToolResult {
	g.mu.Lock()
	if !slices.Contains(g.denied, what) {
		g.denied = append(g.denied, what)
	}
	g.mu.Unlock()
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
