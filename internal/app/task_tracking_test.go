package app

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fpt/klein-cli/internal/config"
	"github.com/fpt/klein-cli/internal/skill"
	"github.com/fpt/klein-cli/internal/tool"
	"github.com/fpt/klein-cli/pkg/agent/state"
	"github.com/fpt/klein-cli/pkg/message"
)

const (
	argSubject     = "subject"
	toolTaskCreate = "TaskCreate"
)

// taskTestAgent is an Agent with a deferred view over a task manager and one
// other tool, under the given tools.task_tracking mode.
func taskTestAgent(mode string) *Agent {
	tasks := tool.NewInMemoryTaskToolManager()
	all := tool.NewCompositeToolManager(tool.NewWebToolManager(), tasks)
	deferred := tool.NewDeferredToolManager(all)
	deferred.AddFamily(tool.TaskToolNames...)
	settings := config.GetDefaultSettings()
	settings.Tools.TaskTracking = mode
	return &Agent{
		allToolManagers: all,
		deferredTools:   deferred,
		taskToolManager: tasks,
		settings:        settings,
		sharedState:     state.NewMessageState(),
	}
}

func exposesTaskTools(a *Agent) bool {
	view, _ := a.selectToolManager(&skill.Definition{Name: catNameRole})
	_, create := view.GetTools()[toolTaskCreate]
	_, update := view.GetTools()["TaskUpdate"]
	return create && update
}

// Deferred (the default): the task tools are not offered until the model
// loads them — or until the session has a list, as after --continue.
func TestTaskToolsDeferredUntilListExists(t *testing.T) {
	t.Parallel()
	a := taskTestAgent("")
	if exposesTaskTools(a) {
		t.Fatal("deferred mode offered the task tools up front")
	}
	if _, err := a.taskToolManager.CallTool(context.Background(), toolTaskCreate,
		message.ToolArgumentValues{argSubject: "resumed work"}); err != nil {
		t.Fatal(err)
	}
	if !exposesTaskTools(a) {
		t.Error("a session with a list did not get the task tools back")
	}
}

func TestTaskToolsPreloaded(t *testing.T) {
	t.Parallel()
	if !exposesTaskTools(taskTestAgent(config.TaskTrackingPreload)) {
		t.Error("preload mode did not offer the task tools")
	}
}

// A subagent never sees its parent's list: unnamed under "deferred" it gets
// no task tools; named, or under "preload", it gets its own.
func TestSubagentTaskTools(t *testing.T) {
	t.Parallel()
	parent := tool.NewInMemoryTaskToolManager()
	all := tool.NewCompositeToolManager(tool.NewWebToolManager(), parent)
	ctx := context.Background()

	view := buildSubAgentToolManager(all, nil, tool.NewInMemoryTaskToolManager(), config.TaskTrackingDeferred)
	if _, ok := view.GetTools()[toolTaskCreate]; ok {
		t.Error("deferred: an unnamed subagent was offered task tools")
	}

	for name, args := range map[string]struct {
		mode    string
		allowed []string
	}{
		"named":   {config.TaskTrackingDeferred, []string{"WebFetch", toolTaskCreate, "TaskUpdate"}},
		"preload": {config.TaskTrackingPreload, nil},
	} {
		own := tool.NewInMemoryTaskToolManager()
		view := buildSubAgentToolManager(all, args.allowed, own, args.mode)
		if _, ok := view.GetTools()[toolTaskCreate]; !ok {
			t.Fatalf("%s: no task tools", name)
		}
		if _, err := view.CallTool(ctx, toolTaskCreate, message.ToolArgumentValues{argSubject: "sub"}); err != nil {
			t.Fatal(err)
		}
		if !own.HasTasks() || parent.HasTasks() {
			t.Errorf("%s: the subagent's task went to the wrong list (own=%v parent=%v)",
				name, own.HasTasks(), parent.HasTasks())
		}
	}
}

// The list lives beside the session file: a new session starts empty, the
// same session file reloads it, and /clear empties it.
func TestTaskListIsSessionScoped(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sessionA := filepath.Join(dir, "a.json")
	ctx := context.Background()

	tasks := tool.NewInMemoryTaskToolManager()
	useSessionTasks(tasks, sessionA)
	if _, err := tasks.CallTool(ctx, toolTaskCreate, message.ToolArgumentValues{argSubject: "from A"}); err != nil {
		t.Fatal(err)
	}

	fresh := tool.NewInMemoryTaskToolManager()
	useSessionTasks(fresh, filepath.Join(dir, "b.json"))
	if fresh.HasTasks() {
		t.Error("a fresh session inherited another session's list")
	}

	resumed := tool.NewInMemoryTaskToolManager()
	useSessionTasks(resumed, sessionA)
	if !strings.Contains(resumed.ListDisplay(), "from A") {
		t.Errorf("resuming session A lost its list: %q", resumed.ListDisplay())
	}

	a := &Agent{sharedState: state.NewMessageState(), taskToolManager: resumed}
	a.ClearHistory()
	if resumed.HasTasks() {
		t.Error("/clear kept the task list")
	}
}

// The list reaches the model through the situation message, every iteration.
func TestAdvisorInjectsTaskState(t *testing.T) {
	t.Parallel()
	st := state.NewMessageState()
	adv := NewIterationAdvisor(nil).WithTaskState(func() string { return "Tasks (0 of 1 done):\n  [ ] 1 x" })
	adv.InjectMessage(st, 1, 10)
	last := st.GetLastMessage()
	if last == nil || last.Source() != message.MessageSourceSituation || !strings.Contains(last.Content(), "[ ] 1 x") {
		t.Errorf("task state not in the situation message: %v", last)
	}
}

// The final iteration's conclude message still carries the list, so the
// answer can report what is done and what is not.
func TestAdvisorInjectsTaskStateOnLastIteration(t *testing.T) {
	t.Parallel()
	st := state.NewMessageState()
	adv := NewIterationAdvisor(nil).WithTaskState(func() string { return "Tasks (0 of 1 done):\n  [ ] 1 x" })
	adv.InjectMessage(st, 9, 10)
	last := st.GetLastMessage()
	if last == nil || !strings.Contains(last.Content(), "Conclude") || !strings.Contains(last.Content(), "[ ] 1 x") {
		t.Errorf("last-iteration message lacks the task list: %v", last)
	}
}
