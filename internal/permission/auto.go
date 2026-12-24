package permission

import (
	"path/filepath"
	"strings"
	"sync/atomic"
)

// AutoApprove is a session's auto-approve switch: while it is on, klein answers
// for the user where it would have asked about routine work. It is consulted
// when a request arrives, so changing it leaves a question already asked alone.
// A nil AutoApprove is off.
type AutoApprove struct{ on atomic.Bool }

// NewAutoApprove returns a switch in the given position.
func NewAutoApprove(on bool) *AutoApprove {
	a := &AutoApprove{}
	a.on.Store(on)
	return a
}

// On reports whether routine requests are approved without asking.
func (a *AutoApprove) On() bool { return a != nil && a.on.Load() }

// Set turns the switch.
func (a *AutoApprove) Set(on bool) { a.on.Store(on) }

// The built-in tools that ask before they run.
const (
	bashTool      = "Bash"
	writeTool     = "Write"
	editTool      = "Edit"
	multiEditTool = "MultiEdit"
)

// AllowsCall reports whether a call to one of klein's own tools may run unasked.
// It may not when a deny rule covers it, or might: the user is then asked, as
// they are with the switch off.
func (a *AutoApprove) AllowsCall(workingDir, tool string, args map[string]any, rules ...*RuleSet) bool {
	if !a.On() {
		return false
	}
	switch tool {
	case bashTool:
		command, _ := args["command"].(string)
		command = strings.TrimSpace(command)
		return command != "" && !bashMayBeDenied(command, rules)
	case writeTool, editTool, multiEditTool:
		paths, ok := editedPaths(tool, args)
		if !ok {
			return false
		}
		for _, p := range paths {
			if denied(rules, tool, spellings(workingDir, p)...) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// AllowsMCP reports whether an MCP tool may run unasked. The caller has
// established that its server is one the user configured and did not set to
// always ask. An empty tool means the request does not name it.
func (a *AutoApprove) AllowsMCP(tool string, rules ...*RuleSet) bool {
	if !a.On() {
		return false
	}
	if tool != "" {
		return !denied(rules, tool, "")
	}
	// Any rule that denies something other than a built-in tool could mean this
	// one.
	return !anyDeny(rules, func(r PermissionRule) bool {
		switch r.Tool {
		case bashTool, writeTool, editTool, multiEditTool:
			return false
		}
		return true
	})
}

// bashMayBeDenied reports whether a deny rule covers command, or could cover a
// part of it: rules match from the start of the line, so with one in force a
// line that runs several commands cannot be judged.
func bashMayBeDenied(command string, rules []*RuleSet) bool {
	if denied(rules, bashTool, command) {
		return true
	}
	return strings.ContainsAny(command, ";&|\n\r`$<>(){}") &&
		anyDeny(rules, func(r PermissionRule) bool { return r.Tool == bashTool || r.Tool == AnyTool })
}

func denied(rules []*RuleSet, tool string, args ...string) bool {
	for _, rs := range rules {
		for _, arg := range args {
			if behavior, matched := rs.Check(tool, arg); matched && behavior == RuleDeny {
				return true
			}
		}
	}
	return false
}

func anyDeny(rules []*RuleSet, match func(PermissionRule) bool) bool {
	for _, rs := range rules {
		if rs == nil {
			continue
		}
		for _, r := range rs.Rules {
			if r.Behavior == RuleDeny && match(r) {
				return true
			}
		}
	}
	return false
}

// editedPaths returns every file a file-changing call names, or false if any of
// them cannot be read.
func editedPaths(tool string, args map[string]any) ([]string, bool) {
	if tool != multiEditTool {
		path, _ := args["file_path"].(string)
		return []string{path}, path != ""
	}
	edits, _ := args["edits"].([]any)
	paths := make([]string, 0, len(edits))
	for _, e := range edits {
		edit, _ := e.(map[string]any)
		path, _ := edit["file_path"].(string)
		if path == "" {
			return nil, false
		}
		paths = append(paths, path)
	}
	return paths, len(paths) > 0
}

// spellings returns the ways a rule may have written path.
func spellings(workingDir, path string) []string {
	out := []string{path, filepath.Clean(path)}
	root, err := filepath.Abs(workingDir)
	if err != nil {
		return out
	}
	abs := path
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(root, abs)
	}
	out = append(out, filepath.Clean(abs))
	if rel, err := filepath.Rel(root, abs); err == nil {
		out = append(out, rel)
	}
	return out
}
