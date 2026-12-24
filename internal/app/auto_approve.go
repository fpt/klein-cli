package app

import (
	"fmt"
	"io"
	"strings"

	"github.com/fpt/klein-cli/internal/config"
	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/message"
)

const (
	cmdAutoApprove = "auto-approve"
	promptNormal   = "> "
	promptAuto     = "[auto-approve] > "
)

// autoApproves reports whether the session's auto-approve mode covers a call.
func (a *Agent) autoApproves(name string, args message.ToolArgumentValues) bool {
	if !a.autoApprove.On() {
		return false
	}
	if a.allToolManagers != nil {
		if t, ok := domain.LookupTool(a.allToolManagers, message.ToolName(name)); ok {
			if t, ok := t.(interface{ ServerName() string }); ok {
				return a.mayAutoApproveMCP(t.ServerName()) &&
					a.autoApprove.AllowsMCP(name, a.sessionRules, a.permRules)
			}
		}
	}
	return a.autoApprove.AllowsCall(a.workingDir, name, args, a.sessionRules, a.permRules)
}

// autoApprovesGrant reports whether the mode covers what a director permits a
// worker. The deny rules are not consulted here: the worker's guard applies them
// to each call, whoever approved the grant.
func (a *Agent) autoApprovesGrant(grant workerGrant) bool {
	if !a.autoApprove.On() {
		return false
	}
	for _, m := range grant.mcpTools {
		if server, _, _ := strings.Cut(m, ":"); !a.mayAutoApproveMCP(server) {
			return false
		}
	}
	return true
}

func (a *Agent) mayAutoApproveMCP(server string) bool {
	return a.settings != nil && domain.MayAutoApproveMCP(a.settings.MCP.Servers, server)
}

// inputPrompt is the REPL's prompt, which shows the mode while it is on.
func (a *Agent) inputPrompt() string {
	if a.autoApprove.On() {
		return promptAuto
	}
	return promptNormal
}

// handleAutoApproveCommand implements /auto-approve on|off|status.
func handleAutoApproveCommand(a *Agent, args string) {
	out := a.OutWriter()
	switch strings.TrimSpace(args) {
	case "on":
		a.autoApprove.Set(true)
	case "off":
		a.autoApprove.Set(false)
	case "", "status":
	default:
		fmt.Fprintln(out, "Usage: /auto-approve on|off|status")
		return
	}
	a.describeAutoApprove(out)
}

// describeAutoApprove says whether the mode is on and what that means here.
func (a *Agent) describeAutoApprove(out io.Writer) {
	if !a.autoApprove.On() {
		fmt.Fprintln(out, "Auto-approve is off.")
		return
	}
	fmt.Fprintln(out, "Auto-approve is on for this session.")
	if a.codexBackend == nil || a.settings.OffersWorkspaceTools() {
		fmt.Fprintln(out, "  Commands and file edits run without asking. Commands are not sandboxed.")
	} else if a.settings.LLM.Backend == config.BackendCodex {
		describeCodexAccess(out, a.settings.Codex)
	}
	fmt.Fprintln(out, "  Deny rules, and MCP servers set to approval = \"always\", still apply.")
}

func describeCodexAccess(out io.Writer, codex config.CodexSettings) {
	switch codex.SandboxMode {
	case "", "workspace-write":
		access := "the network and this repository's .git"
		if n := codex.SandboxWorkspaceWrite.NetworkAccess; n != nil && !*n {
			access = "this repository's .git, but not the network (your settings turn it off)"
		}
		fmt.Fprintf(out, "  Codex's sandbox can now reach %s.\n", access)
	default:
		fmt.Fprintf(out, "  Codex's sandbox stays %s.\n", codex.SandboxMode)
	}
	fmt.Fprintln(out, "  Codex still asks before anything outside its sandbox.")
}
