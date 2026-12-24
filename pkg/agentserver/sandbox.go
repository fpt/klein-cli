package agentserver

import (
	"maps"
	"slices"
)

// threadSandbox is a thread's sandbox as the server first reported it, and
// whether a turn has added to it since.
type threadSandbox struct {
	base    map[string]any
	widened bool
}

// turnSandbox returns the sandbox policy to start a turn with, or nil to leave
// the thread's as it is, and whether that policy adds to the thread's own. A
// policy sent with one turn stays for the ones after it, so taking access away
// again means sending the original.
func (r *Runner) turnSandbox(s *threadSandbox) (policy map[string]any, widened bool) {
	if r.cfg.SandboxAccess == nil || s == nil {
		return nil, false
	}
	access := r.cfg.SandboxAccess()
	want := access.Network || len(access.WritableRoots) > 0
	if !want && !s.widened {
		return nil, false
	}
	if s.base["type"] != "workspaceWrite" {
		if want && r.cfg.Logger != nil && s.base["type"] != "dangerFullAccess" {
			r.cfg.Logger.Warn("the backend's sandbox is not workspace-write, so it stays as it is", "sandbox", s.base["type"])
		}
		return nil, false
	}
	policy = maps.Clone(s.base)
	if access.Network {
		policy["networkAccess"] = true
	}
	if len(access.WritableRoots) > 0 {
		base, _ := s.base["writableRoots"].([]any)
		roots := slices.Clone(base)
		for _, root := range access.WritableRoots {
			if !slices.Contains(roots, any(root)) {
				roots = append(roots, root)
			}
		}
		policy["writableRoots"] = roots
	}
	return policy, want
}
