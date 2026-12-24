package app

import (
	"context"
	_ "embed" // director.md
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/fpt/klein-cli/internal/config"
	"github.com/fpt/klein-cli/internal/sandbox"
	"github.com/fpt/klein-cli/internal/skill"
	"github.com/fpt/klein-cli/internal/tool"
	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/client"
)

// worker is the second LLM subagents run on when subagent.profile is set. The
// session's own backend is then the director: it hands work over and gets a
// short report back. See doc/director_worker_design.md.
type worker struct {
	// slots holds one client per run allowed at once. A client keeps state
	// between its calls, so two conversations must not use one together.
	slots chan domain.LLM
	model string
	// dir holds what is too long to keep inline: tool results in a worker's
	// conversation, and reports in the director's.
	dir      string
	settings config.SubagentSettings
	sandbox  *tool.BashToolManager // made on first use; guarded by sandboxMu
	scratch  string                // what sandboxed commands may write to; likewise
	runs     []*workerRun          // oldest first; guarded by mu
	seq      int                   // guarded by mu
	mu       sync.Mutex

	sandboxMu sync.Mutex
}

// newWorker builds the worker settings ask for, or returns nil when subagents
// run on the session's LLM. dir is used when non-empty; otherwise (one-shot
// mode, which has no project directory) a temporary one is made, and the
// returned cleanup removes it.
func newWorker(settings *config.Settings, dir string) (*worker, func(), error) {
	noop := func() {}
	if settings == nil {
		return nil, noop, nil
	}
	profile, ok := settings.SubagentLLM()
	if !ok {
		return nil, noop, nil
	}
	model := ""
	slots := make(chan domain.LLM, settings.Subagent.Parallel())
	for range cap(slots) {
		c, err := client.NewLLMClient(profile)
		if err != nil {
			return nil, noop, fmt.Errorf("subagent profile %q: %w", settings.Subagent.Profile, err)
		}
		slots <- c
		model = c.ModelID()
	}
	cleanup := noop
	if dir == "" {
		tmp, err := os.MkdirTemp("", "klein-worker-")
		if err != nil {
			return nil, noop, fmt.Errorf("creating the worker's directory: %w", err)
		}
		dir, cleanup = tmp, func() { _ = os.RemoveAll(tmp) }
	}
	w := &worker{
		slots: slots, model: model, dir: dir, settings: settings.Subagent,
	}
	return w, func() { w.removeScratch(); cleanup() }, nil
}

// shell returns the workers' Bash. Its commands can read the working directory
// but change nothing outside a scratch directory, so a run's change set stays a
// complete account of what it did. The scratch directory lasts as long as the
// session, because it holds the build caches.
func (w *worker) shell(ctx context.Context, workingDir string) (domain.ToolManager, error) {
	w.sandboxMu.Lock()
	defer w.sandboxMu.Unlock()
	if w.sandbox != nil {
		return w.sandbox, nil
	}
	if w.scratch == "" {
		dir, err := os.MkdirTemp("", "klein-sandbox-")
		if err != nil {
			return nil, fmt.Errorf("creating the sandbox's directory: %w", err)
		}
		w.scratch = dir
	}
	box, err := sandbox.New(ctx, workingDir, w.scratch, w.dir)
	if err != nil {
		return nil, fmt.Errorf("a worker cannot run commands here: %w", err)
	}
	w.sandbox = tool.NewBashToolManager(tool.BashConfig{WorkingDir: workingDir, Run: box.Run})
	return w.sandbox, nil
}

func (w *worker) removeScratch() {
	w.sandboxMu.Lock()
	defer w.sandboxMu.Unlock()
	if w.scratch != "" {
		_ = os.RemoveAll(w.scratch)
	}
}

// nextID names a new run. The caller holds mu.
func (w *worker) nextID() string {
	w.seq++
	return fmt.Sprintf("worker-%d", w.seq)
}

// acquire waits for a free client and returns it with its release.
func (w *worker) acquire(ctx context.Context) (domain.LLM, func(), error) {
	select {
	case llm := <-w.slots:
		return llm, func() { w.slots <- llm }, nil
	case <-ctx.Done():
		return nil, nil, fmt.Errorf("waiting for a free worker: %w", ctx.Err())
	}
}

// maxWithheldListed bounds how many withheld MCP tools the worker is told about.
const maxWithheldListed = 40

// workerInstructions follows a definition's own prompt, which was written for a
// subagent with the session's tools and may promise more than a worker has.
const workerInstructions = "# Working for a director\n\n" +
	"Another agent gives you tasks and reads only your final message. This section " +
	"overrides anything above that conflicts with it.\n\n" +
	"- You can read, search and fetch, also with the MCP tools you are given. Each task ends with what else you may do. If it needs a " +
	"file changed that you may not change, describe that change exactly (file, " +
	"line, new text) instead of attempting it.\n" +
	"- Keep the final message short: the answer first, then the evidence as `file:line`. Do " +
	"not paste file contents beyond the lines that matter.\n" +
	"- Say what you did not check. Do not present a guess as a finding."

// workerPermissions ends each task. It is part of the task rather than the
// instructions because a resumed run may be permitted something else.
func workerPermissions(guard *tool.WorkerGuard, grant workerGrant) string {
	var b strings.Builder
	b.WriteString("[Permissions for this task, replacing any earlier ones]\n")
	if len(grant.writePaths) > 0 {
		fmt.Fprintf(&b, "Files you may change: %s", strings.Join(grant.writePaths, ", "))
	} else {
		b.WriteString("Files you may change: none")
	}
	if grant.bash {
		b.WriteString("\nCommands: Bash works, without network access. It cannot change files outside $TMPDIR; " +
			"use Write and Edit for the files above. A failure to write elsewhere, to connect, or to open " +
			"a port is the sandbox's doing and not a finding about the code")
	} else {
		b.WriteString("\nCommands: none")
	}
	if withheld := guard.WithheldMCPTools(); len(withheld) > 0 {
		more := ""
		if n := len(withheld) - maxWithheldListed; n > 0 {
			withheld, more = withheld[:maxWithheldListed], fmt.Sprintf(" and %d more", n)
		}
		fmt.Fprintf(&b, "\nTools that exist but are not permitted; if you need one, name it in your report: %s%s",
			strings.Join(withheld, ", "), more)
	}
	return b.String()
}

// report is what the director receives: the worker's text, bounded, and klein's
// own account of the run. The account is klein's because the worker's version
// of what it did is a claim, not a record.
func (w *worker) report(run *workerRun, text string, guard *tool.WorkerGuard) string {
	text = strings.TrimSpace(text)
	if text == "" {
		text = "(the worker returned no text)"
	}
	if limit, runes := w.settings.ReportLimit(), []rune(text); len(runes) > limit {
		cut := fmt.Sprintf("[Report cut at %d of %d characters", limit, len(runes))
		path := filepath.Join(w.dir, run.id+"-report.md")
		if err := w.save(path, text); err == nil {
			cut += "; full text: " + path
		}
		text = string(runes[:limit]) + "\n" + cut + "]"
	}
	return text + "\n\n---\n" + w.footer(run, guard)
}

func (w *worker) footer(run *workerRun, guard *tool.WorkerGuard) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[klein] %s ran on %s. ", run.id, w.model)
	if changes := run.changes.Changes(); len(changes) > 0 {
		fmt.Fprintf(&b, "Unreviewed changes: %s. Read them with TaskDiff, then close them with TaskResolve, "+
			"or send corrections with resume.", describeChanges(changes))
	} else {
		b.WriteString("No files changed.")
	}
	if used := guard.UntrackedMCPCalls(); len(used) > 0 {
		fmt.Fprintf(&b, "\nAlso called, with effects klein cannot show or undo: %s", strings.Join(used, "; "))
	}
	if denied := guard.Denied(); len(denied) > 0 {
		fmt.Fprintf(&b, "\nDenied: %s", strings.Join(denied, "; "))
	}
	return b.String()
}

func (w *worker) save(path, text string) error {
	if err := os.MkdirAll(w.dir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", w.dir, err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		return fmt.Errorf("saving the report: %w", err)
	}
	return nil
}

// errNoTurn refuses a delegation that arrives when no turn is running.
var errNoTurn = errors.New("the turn that asked for this has ended")

// beginTurn marks a whole-agent backend's turn as running and returns its end,
// which cancels whatever the turn delegated.
//
// This is needed because a backend's tool call arrives on the connection's
// context, which outlives the turn: on Ctrl+C the backend stops waiting for the
// call, but nothing would tell the worker answering it.
func (a *Agent) beginTurn(ctx context.Context) (end func()) {
	turn, cancel := context.WithCancel(ctx)
	a.turnMu.Lock()
	a.turnCtx = turn
	a.turnMu.Unlock()
	return cancel
}

// withinTurn derives a context that ends with ctx or the current turn,
// whichever is first.
func (a *Agent) withinTurn(ctx context.Context) (context.Context, func(), error) {
	a.turnMu.Lock()
	turn := a.turnCtx
	a.turnMu.Unlock()
	if turn == nil || turn.Err() != nil {
		return nil, nil, errNoTurn
	}
	ctx, cancel := context.WithCancel(context.WithValue(ctx, endTurnKey{}, turn.Value(endTurnKey{})))
	stop := context.AfterFunc(turn, cancel)
	return ctx, func() { stop(); cancel() }, nil
}

// directorPrompt teaches a session to work through its workers.
//
//go:embed director.md
var directorPrompt string

// directs reports whether a turn run with def can hand work to a worker. There
// is no role for it: configuring a worker is what makes the session a director.
func (a *Agent) directs(def *skill.Definition) bool {
	if a.worker == nil || a.cannotDelegate {
		return false
	}
	for _, limit := range [][]string{a.toolSandbox(), def.Tools} {
		if len(limit) > 0 && !slices.Contains(limit, tool.DirectorToolNames[0]) {
			return false
		}
	}
	return true
}

// sessionPrompt is what def tells the session's model, with how to direct
// workers when it has any.
func (a *Agent) sessionPrompt(def *skill.Definition) string {
	prompt := def.RenderContent("", a.workingDir)
	if !a.directs(def) {
		return prompt
	}
	return strings.TrimSpace(prompt + "\n\n" + directorPrompt)
}

// reviewTools are what a director closes a run's changes with; there are none
// without a worker.
func (w *worker) reviewTools() []domain.ToolManager {
	if w == nil {
		return nil
	}
	callbacks := tool.WorkerReviewCallbacks{Diff: w.diff, Resolve: w.resolve}
	return []domain.ToolManager{tool.NewWorkerReviewToolManager(callbacks)}
}

// directorTools are the tools the agent itself contributes to a whole-agent
// backend. Without a worker there are none: the session's LLM is then a stub
// that cannot run a subagent.
func (a *Agent) directorTools() []domain.ToolManager {
	if a.worker == nil {
		return nil
	}
	tasks := tool.NewForegroundTaskAgentToolManager()
	tasks.SetCallback(a.DispatchTask)
	tasks.SetCatalogProvider(a.AgentCatalog)
	tasks.SetWorker(a.worker.model)
	return append([]domain.ToolManager{tasks}, a.worker.reviewTools()...)
}
