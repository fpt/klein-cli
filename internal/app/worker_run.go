package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/manifoldco/promptui"

	"github.com/fpt/klein-cli/internal/config"
	"github.com/fpt/klein-cli/internal/permission"
	"github.com/fpt/klein-cli/internal/skill"
	"github.com/fpt/klein-cli/internal/tool"
	"github.com/fpt/klein-cli/pkg/agent/state"
)

// maxKeptRuns bounds how many worker runs can still be resumed. One with
// unreviewed changes is kept regardless.
const maxKeptRuns = 8

// settleTime bounds the wait for an interrupted worker's last write.
const settleTime = 2 * time.Second

// sandboxReadOnly is the codex.sandbox_mode under which the director itself
// cannot write.
const sandboxReadOnly = "read-only"

// workerRun is one worker conversation, kept so the director can review what it
// changed and continue it.
type workerRun struct {
	def     *skill.Definition
	state   *state.MessageState
	files   *tool.FileSystemToolManager
	changes *tool.ChangeSet
	id      string
	busy    bool // guarded by worker.mu, as is writing
	writing bool
}

// workerGrant is what the director permits one Task call beyond reading.
type workerGrant struct {
	writePaths []string // as the director wrote them
	mcpTools   []string
	writes     []tool.WriteGrant
	bash       bool
}

func (g workerGrant) empty() bool { return len(g.writePaths) == 0 && len(g.mcpTools) == 0 && !g.bash }

func (g workerGrant) String() string {
	var parts []string
	if len(g.writePaths) > 0 {
		parts = append(parts, "change files: "+strings.Join(g.writePaths, ", "))
	}
	if len(g.mcpTools) > 0 {
		parts = append(parts, "use MCP tools: "+strings.Join(g.mcpTools, ", "))
	}
	if g.bash {
		parts = append(parts, "run commands in a sandbox")
	}
	return strings.Join(parts, "; ")
}

func parseWorkerGrant(workingDir string, req tool.TaskRequest) (workerGrant, error) {
	writes, err := tool.ParseWriteGrants(workingDir, req.WritePaths)
	if err != nil {
		return workerGrant{}, err //nolint:wrapcheck // already names the argument
	}
	for _, m := range req.MCPTools {
		if server, name, ok := strings.Cut(m, ":"); !ok || server == "" || name == "" {
			return workerGrant{}, fmt.Errorf("mcp_tools entry %q: want \"server:tool\" or \"server:*\"", m)
		}
	}
	return workerGrant{writePaths: req.WritePaths, mcpTools: req.MCPTools, writes: writes, bash: req.Bash}, nil
}

// begin claims a run for one Task call: the one named by resume, or a new one
// made by fresh. Only one run may write at a time, and not while another's
// changes are unreviewed: otherwise two workers' edits to one file could not be
// told apart, or undone separately.
func (w *worker) begin(resume string, writes bool, fresh func(id string) *workerRun) (*workerRun, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var run *workerRun
	if resume != "" {
		var err error
		if run, err = w.idle(resume); err != nil {
			return nil, err
		}
	}
	if writes {
		for _, other := range w.runs {
			switch {
			case other == run:
			case other.writing:
				return nil, fmt.Errorf("%s is changing files now; wait for its report", other.id)
			case !other.changes.Empty():
				return nil, fmt.Errorf("%s has unreviewed changes (%s); close them with TaskResolve first",
					other.id, describeChanges(other.changes.Changes()))
			}
		}
	}
	if run == nil {
		run = fresh(w.nextID())
		w.runs = append(w.runs, run)
	}
	run.busy, run.writing = true, writes
	w.forget()
	return run, nil
}

func (w *worker) end(run *workerRun) {
	w.mu.Lock()
	defer w.mu.Unlock()
	run.busy, run.writing = false, false
}

// idle finds a run that is not running. The caller holds mu.
func (w *worker) idle(id string) (*workerRun, error) {
	i := slices.IndexFunc(w.runs, func(r *workerRun) bool { return r.id == id })
	if i < 0 {
		return nil, fmt.Errorf("no run %q (only the last %d are kept)", id, maxKeptRuns)
	}
	if w.runs[i].busy {
		return nil, fmt.Errorf("%s is still running", id)
	}
	return w.runs[i], nil
}

// forget drops the oldest runs nobody needs. The caller holds mu.
func (w *worker) forget() {
	for i := 0; len(w.runs) > maxKeptRuns && i < len(w.runs); {
		if r := w.runs[i]; r.busy || !r.changes.Empty() {
			i++
			continue
		}
		w.runs = slices.Delete(w.runs, i, i+1)
	}
}

// diff backs TaskDiff.
func (w *worker) diff(id, path string, offset int) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	run, err := w.idle(id)
	if err != nil {
		return "", err
	}
	if run.changes.Empty() {
		return id + " has no unreviewed changes.", nil
	}
	page, next, err := run.changes.Diff(path, max(offset, 0))
	if err != nil {
		return "", err //nolint:wrapcheck // names the file
	}
	if next > 0 {
		page += fmt.Sprintf("\n[klein] More follows. Continue with offset: %d", next)
	}
	return page, nil
}

// resolve backs TaskResolve.
func (w *worker) resolve(id string, accept bool, paths []string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	run, err := w.idle(id)
	if err != nil {
		return "", err
	}
	if run.changes.Empty() {
		return id + " has no unreviewed changes.", nil
	}
	var b strings.Builder
	if accept {
		accepted, err := run.changes.Accept(paths)
		if err != nil {
			return "", err //nolint:wrapcheck // names the files
		}
		fmt.Fprintf(&b, "Accepted: %s.", strings.Join(accepted, ", "))
	} else {
		reverted, kept, err := run.changes.Revert(paths)
		if err != nil {
			return "", err //nolint:wrapcheck // names the file
		}
		if len(reverted) > 0 {
			fmt.Fprintf(&b, "Reverted: %s.", strings.Join(reverted, ", "))
		}
		if len(kept) > 0 {
			fmt.Fprintf(&b, " Left alone, because they changed after the worker's last write: %s. "+
				"Edit them yourself, then accept them.", strings.Join(kept, ", "))
		}
	}
	if left := run.changes.Changes(); len(left) > 0 {
		fmt.Fprintf(&b, " Still unreviewed: %s.", describeChanges(left))
	}
	return strings.TrimSpace(b.String()), nil
}

// settle waits up to limit for a writing run to end. A turn that is interrupted
// cancels its workers without waiting for them.
func (w *worker) settle(limit time.Duration) {
	const poll = 10 * time.Millisecond
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(poll) {
		w.mu.Lock()
		writing := slices.ContainsFunc(w.runs, func(r *workerRun) bool { return r.writing })
		w.mu.Unlock()
		if !writing {
			return
		}
	}
}

// unreviewed describes every open change set, one line per run.
func (w *worker) unreviewed() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, r := range w.runs {
		if !r.changes.Empty() {
			out = append(out, r.id+": "+describeChanges(r.changes.Changes()))
		}
	}
	return out
}

func describeChanges(changes []tool.FileChange) string {
	parts := make([]string, len(changes))
	for i, c := range changes {
		parts[i] = c.String()
	}
	return strings.Join(parts, ", ")
}

// newWorkerRun starts an empty conversation for def.
func (a *Agent) newWorkerRun(id string, def *skill.Definition) *workerRun {
	return &workerRun{
		id: id, def: def, state: state.NewMessageState(),
		// The worker's own manager, kept with the conversation: what it has read
		// is what it may edit after a resume.
		files: tool.NewFileSystemToolManager(
			a.fsRepo, agentFileSystemConfig(a.workingDir, a.memoryDir, a.worker.dir), a.workingDir,
		),
		changes: tool.NewChangeSet(a.workingDir),
	}
}

// dispatchWorker answers a Task call that waits for its result.
func (a *Agent) dispatchWorker(ctx context.Context, def *skill.Definition, req tool.TaskRequest) (string, error) {
	grant, err := parseWorkerGrant(a.workingDir, req)
	if err != nil {
		return "", err
	}
	run, err := a.worker.begin(req.Resume, len(grant.writes) > 0, func(id string) *workerRun {
		return a.newWorkerRun(id, def)
	})
	if err != nil {
		return "", err
	}
	defer a.worker.end(run)
	if err := a.approveGrant(ctx, run.id, grant); err != nil {
		return "", err
	}
	return a.runSubagent(ctx, run.def, req.Prompt, subagentOptions{
		Writer: a.OutWriter(), run: run, grant: grant,
	})
}

// errGrantDeclined is what the director hears when the user says no.
var errGrantDeclined = errors.New("the user declined these permissions; do not ask for the same ones again")

// approveGrant checks a grant against what the director may do itself, so that
// delegating is never a way around the user.
func (a *Agent) approveGrant(ctx context.Context, id string, grant workerGrant) error {
	if grant.empty() {
		return nil
	}
	if a.planMode != nil && *a.planMode == tool.PlanModeActive {
		return errors.New("write_paths, mcp_tools and bash are not available while planning")
	}
	ask := a.interactive && !a.grantPreapproved(grant) && !a.autoApprovesGrant(grant)
	// An app-server using klein's own workspace tools is asked about each one, so
	// it is treated as klein's own loop is.
	if a.codexBackend != nil && !a.settings.OffersWorkspaceTools() {
		// It runs commands and klein's MCP tools without asking, so only writing
		// counts.
		ask = len(grant.writes) > 0 && a.settings.Codex.SandboxMode == sandboxReadOnly
		if ask && !a.interactive {
			return errors.New("codex.sandbox_mode is read-only and there is no one to ask, so no task may change files")
		}
	}
	if ask {
		a.confirmMu.Lock()
		defer a.confirmMu.Unlock()
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("asking about %s: %w", id, err)
		}
		var yes bool
		err := a.ask(ctx, func(ctx context.Context, w io.Writer) error {
			var err error
			yes, err = a.confirm(ctx, w, fmt.Sprintf("Allow %s to %s?", id, grant))
			return err
		})
		if errors.Is(err, errPromptWithdrawn) {
			return fmt.Errorf("asking about %s: %w", id, err)
		}
		if err != nil || !yes {
			return errGrantDeclined
		}
		return nil
	}
	fmt.Fprintf(a.OutWriter(), "  [%s] may %s\n", id, grant)
	return nil
}

// grantPreapproved reports whether the user's rules already allow all of grant.
func (a *Agent) grantPreapproved(grant workerGrant) bool {
	allowed := func(name, arg string) bool {
		behavior, matched := a.sessionRules.Check(name, arg)
		if !matched {
			behavior, matched = a.permRules.Check(name, arg)
		}
		return matched && behavior == permission.RuleAllow
	}
	if grant.bash && !allowed(toolBash, "") {
		return false
	}
	for _, p := range grant.writePaths {
		if !allowed(toolWrite, p) || !allowed(toolEdit, p) {
			return false
		}
	}
	for _, m := range grant.mcpTools {
		if _, name, _ := strings.Cut(m, ":"); !allowed(name, "") {
			return false
		}
	}
	return true
}

// deniedByRules reports whether the user's deny rules cover a call. args are
// the spellings of its target; a rule matching any of them counts.
func (a *Agent) deniedByRules(name string, args ...string) bool {
	for _, rules := range []*permission.RuleSet{a.sessionRules, a.permRules} {
		for _, arg := range args {
			if behavior, matched := rules.Check(name, arg); matched && behavior == permission.RuleDeny {
				return true
			}
		}
	}
	return false
}

// confirmOnTerminal asks a yes/no question. Anything but an explicit yes is no.
func confirmOnTerminal(ctx context.Context, w io.Writer, question string) (bool, error) {
	if !stdinIsInteractive() {
		return false, nil
	}
	fmt.Fprintf(w, "\n%s\n", question)
	_, answer, err := runApproval(ctx, promptui.Select{Label: "Proceed?", Items: []string{"No", "Yes"}})
	return err == nil && answer == "Yes", err
}

// noticeUnreviewed tells the user which worker changes a turn left open: they
// are on disk, and nobody has vouched for them.
func (a *Agent) noticeUnreviewed() {
	if a.worker == nil {
		return
	}
	a.worker.settle(settleTime)
	for _, line := range a.worker.unreviewed() {
		fmt.Fprintf(a.OutWriter(), "Unreviewed worker changes — %s\n", line)
	}
}

// workerMaxIterations lets a worker run as long as the session's own loop.
func workerMaxIterations(settings *config.Settings, requested int) int {
	return max(requested, settings.Agent.MaxIterations)
}
