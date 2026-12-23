package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/fpt/klein-cli/internal/config"
	"github.com/fpt/klein-cli/internal/tool"
	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/client"
)

// worker is the second LLM subagents run on when subagent.profile is set. The
// session's own backend is then the director: it hands work over and gets a
// short report back. See doc/director_worker_design.md.
type worker struct {
	llm   domain.LLM
	slots chan struct{}
	// dir holds what is too long to keep inline: tool results in a worker's
	// conversation, and reports in the director's.
	dir      string
	settings config.SubagentSettings
	seq      atomic.Int64
}

// newWorker builds the worker settings ask for, or returns nil when subagents
// run on the session's LLM. dir is used when non-empty; otherwise (one-shot
// mode, which has no project directory) a temporary one is made, and the
// returned cleanup removes it.
func newWorker(settings *config.Settings, llm domain.LLM, dir string) (*worker, func(), error) {
	noop := func() {}
	if settings == nil {
		return nil, noop, nil
	}
	profile, ok := settings.SubagentLLM()
	if !ok {
		return nil, noop, nil
	}
	if llm == nil {
		var err error
		if llm, err = client.NewLLMClient(profile); err != nil {
			return nil, noop, fmt.Errorf("subagent profile %q: %w", settings.Subagent.Profile, err)
		}
	}
	cleanup := noop
	if dir == "" {
		tmp, err := os.MkdirTemp("", "klein-worker-")
		if err != nil {
			return nil, noop, fmt.Errorf("creating the worker's directory: %w", err)
		}
		dir, cleanup = tmp, func() { _ = os.RemoveAll(tmp) }
	}
	return &worker{
		llm: llm, slots: make(chan struct{}, settings.Subagent.Parallel()),
		dir: dir, settings: settings.Subagent,
	}, cleanup, nil
}

func (w *worker) nextID() string { return fmt.Sprintf("worker-%d", w.seq.Add(1)) }

// acquire waits for a free slot and returns its release.
func (w *worker) acquire(ctx context.Context) (func(), error) {
	select {
	case w.slots <- struct{}{}:
		return func() { <-w.slots }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("waiting for a free worker: %w", ctx.Err())
	}
}

// maxWithheldListed bounds how many withheld MCP tools the worker is told about.
const maxWithheldListed = 40

// workerInstructions follows a definition's own prompt, which was written for a
// subagent with the session's tools and may promise more than a worker has.
func workerInstructions(guard *tool.WorkerGuard) string {
	var b strings.Builder
	b.WriteString("# Working for a director\n\n" +
		"Another agent gave you this task and reads only your final message. This section " +
		"overrides anything above that conflicts with it.\n\n" +
		"- You can read, search and fetch. You cannot change files or run commands. If the task " +
		"needs a change, describe it exactly (file, line, new text) instead of attempting it.\n" +
		"- Keep the final message short: the answer first, then the evidence as `file:line`. Do " +
		"not paste file contents beyond the lines that matter.\n" +
		"- Say what you did not check. Do not present a guess as a finding.\n")
	if withheld := guard.WithheldMCPTools(); len(withheld) > 0 {
		more := ""
		if n := len(withheld) - maxWithheldListed; n > 0 {
			withheld, more = withheld[:maxWithheldListed], fmt.Sprintf(" and %d more", n)
		}
		fmt.Fprintf(&b, "- These tools exist but need the director's permission. If you need one, name it "+
			"in your report: %s%s\n", strings.Join(withheld, ", "), more)
	}
	return b.String()
}

// report is what the director receives: the worker's text, bounded, and klein's
// own account of the run. The account is klein's because the worker's version
// of what it did is a claim, not a record.
func (w *worker) report(id, text string, guard *tool.WorkerGuard) string {
	text = strings.TrimSpace(text)
	if text == "" {
		text = "(the worker returned no text)"
	}
	if limit, runes := w.settings.ReportLimit(), []rune(text); len(runes) > limit {
		cut := fmt.Sprintf("[Report cut at %d of %d characters", limit, len(runes))
		path := filepath.Join(w.dir, id+"-report.md")
		if err := w.save(path, text); err == nil {
			cut += "; full text: " + path
		}
		text = string(runes[:limit]) + "\n" + cut + "]"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n---\n[klein] %s ran on %s. No files changed.", text, id, w.llm.ModelID())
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
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(turn, cancel)
	return ctx, func() { stop(); cancel() }, nil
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
	tasks.SetWorker(a.worker.llm.ModelID())
	return []domain.ToolManager{tasks}
}
