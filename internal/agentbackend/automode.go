package agentbackend

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/fpt/klein-cli/internal/config"
	"github.com/fpt/klein-cli/internal/permission"
	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/agentserver"
	pkgLogger "github.com/fpt/klein-cli/pkg/logger"
)

// autoApproval applies the session's auto-approve switch to a backend.
//
// The backend's own commands and file changes are not among what it answers.
// Codex asks about those mostly to leave its sandbox, and the request does not
// say so. Its sandbox is widened instead (see sandboxAccess), so that it has
// less to ask about.
//
// A nil autoApproval is always off.
type autoApproval struct {
	mode       *permission.AutoApprove
	rules      *permission.RuleSet
	settings   *config.Settings
	logger     *pkgLogger.Logger
	workingDir string
}

func newAutoApproval(opts RunnerOptions, settings *config.Settings, workingDir string) *autoApproval {
	if opts.AutoApprove == nil {
		return nil
	}
	return &autoApproval{
		mode: opts.AutoApprove, rules: permission.LoadForProject(workingDir),
		settings: settings, logger: opts.Logger, workingDir: workingDir,
	}
}

func (a *autoApproval) log(what string) {
	if a.logger != nil {
		a.logger.InfoWithIntention(pkgLogger.IntentionTool, "auto-approved", "request", what)
	}
}

// allowsCall reports whether the backend may call one of klein's tools unasked.
func (a *autoApproval) allowsCall(name string, args map[string]any) bool {
	if a == nil || !a.mode.AllowsCall(a.workingDir, name, args, a.rules) {
		return false
	}
	a.log(name)
	return true
}

// approver returns next with the switch in front of it for MCP tools, or next
// itself when there is no switch or nobody to ask.
func (a *autoApproval) approver(next agentserver.Approver) agentserver.Approver {
	if a == nil || next == nil {
		return next
	}
	return autoMCPApprover{auto: a, next: next}
}

type autoMCPApprover struct {
	auto *autoApproval
	next agentserver.Approver
}

func (m autoMCPApprover) Approve(ctx context.Context, req agentserver.ApprovalRequest) bool {
	if req.Kind == agentserver.ApprovalMCPTool &&
		domain.MayAutoApproveMCP(m.auto.settings.MCP.Servers, req.Server) &&
		m.auto.mode.AllowsMCP("", m.auto.rules) {
		m.auto.log("a tool of the MCP server " + req.Server)
		return true
	}
	return m.next.Approve(ctx, req)
}

// sandboxAccess returns what codex's sandbox is opened to while the switch is
// on: the network and the repository's git directory, which git, gh and package
// managers need. It is nil when there is nothing to open.
func (a *autoApproval) sandboxAccess() func() agentserver.SandboxAccess {
	if a == nil || a.settings.LLM.Backend != config.BackendCodex {
		return nil
	}
	network := a.settings.Codex.SandboxWorkspaceWrite.NetworkAccess
	// Resolved before the first turn and kept: the sandbox can write to the git
	// directory from then on, and must not be able to point this elsewhere.
	gitDir := sync.OnceValue(func() string { return gitDirectory(a.workingDir) })
	return func() agentserver.SandboxAccess {
		dir := gitDir()
		if !a.mode.On() {
			return agentserver.SandboxAccess{}
		}
		// An explicit "no network" in the settings stands.
		access := agentserver.SandboxAccess{Network: network == nil || *network}
		if dir != "" {
			access.WritableRoots = []string{dir}
		}
		return access
	}
}

// gitDirectory returns the git directory of the repository dir is in, or "" if
// it is not in one. For a linked worktree it is the main repository's, which
// holds what a commit writes.
func gitDirectory(dir string) string {
	cmd := exec.Command("git", "rev-parse", "--git-common-dir")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	path := strings.TrimRight(string(out), "\r\n")
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	return abs
}
