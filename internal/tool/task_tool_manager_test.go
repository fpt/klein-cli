package tool

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/fpt/klein-cli/pkg/message"
)

func newTestTaskManager() *TaskToolManager {
	return NewInMemoryTaskToolManager()
}

func callTask(t *testing.T, m *TaskToolManager, tool message.ToolName, args message.ToolArgumentValues) string {
	t.Helper()
	res, err := m.CallTool(context.Background(), tool, args)
	if err != nil {
		t.Fatalf("CallTool(%s) unexpected error: %v", tool, err)
	}
	if res.Error != "" {
		return res.Error
	}
	return res.Text
}

func TestTaskCreate_Basic(t *testing.T) {
	m := newTestTaskManager()
	out := callTask(t, m, "TaskCreate", message.ToolArgumentValues{
		"subject": "Implement login",
	})
	if !strings.Contains(out, "PASS") {
		t.Errorf("expected PASS, got: %s", out)
	}
	if !strings.Contains(out, "Implement login") {
		t.Errorf("subject missing from output: %s", out)
	}
}

func TestTaskCreate_MissingSubject(t *testing.T) {
	m := newTestTaskManager()
	out := callTask(t, m, "TaskCreate", message.ToolArgumentValues{})
	if !strings.Contains(out, "subject is required") {
		t.Errorf("expected validation error, got: %s", out)
	}
}

func TestTaskCreate_WithDescription(t *testing.T) {
	m := newTestTaskManager()
	out := callTask(t, m, "TaskCreate", message.ToolArgumentValues{
		"subject":     "Add tests",
		"description": "Write unit tests for the auth module",
	})
	if !strings.Contains(out, "PASS") {
		t.Errorf("expected PASS, got: %s", out)
	}
	// Verify stored
	listOut := m.ListDisplay()
	if !strings.Contains(listOut, "Add tests") {
		t.Errorf("task not listed: %s", listOut)
	}
}

func TestTaskCreate_BlockedBy(t *testing.T) {
	m := newTestTaskManager()

	// Create blocker
	out := callTask(t, m, "TaskCreate", message.ToolArgumentValues{"subject": "Blocker"})
	// Extract ID from "PASS Created task #<id>: Blocker"
	parts := strings.Split(out, "#")
	if len(parts) < 2 {
		t.Fatalf("could not parse id from: %s", out)
	}
	blockerID := strings.SplitN(parts[1], ":", 2)[0]

	// Create task blocked by it
	out2 := callTask(t, m, "TaskCreate", message.ToolArgumentValues{
		"subject":    "Dependent",
		"blocked_by": []interface{}{blockerID},
	})
	if !strings.Contains(out2, "PASS") {
		t.Errorf("expected PASS, got: %s", out2)
	}

	// Blocker should have Blocks populated via reverse link
	if blocks := taskByID(t, m, blockerID).Blocks; len(blocks) != 1 {
		t.Errorf("reverse link missing on blocker: %v", blocks)
	}
	listOut := m.ListDisplay()
	if !strings.Contains(listOut, "blocked by") {
		t.Errorf("blocked_by not reflected in list: %s", listOut)
	}
}

func TestTaskCreate_BlockedBy_InvalidID(t *testing.T) {
	m := newTestTaskManager()
	out := callTask(t, m, "TaskCreate", message.ToolArgumentValues{
		"subject":    "Task",
		"blocked_by": []interface{}{"nonexistent"},
	})
	if !strings.Contains(out, "not found") {
		t.Errorf("expected not found error, got: %s", out)
	}
}

func TestTaskUpdate_Status(t *testing.T) {
	m := newTestTaskManager()
	out := callTask(t, m, "TaskCreate", message.ToolArgumentValues{"subject": "Task A"})
	id := extractID(t, out)

	upd := callTask(t, m, "TaskUpdate", message.ToolArgumentValues{
		"id":     id,
		"status": "in_progress",
	})
	if !strings.Contains(upd, "PASS") {
		t.Errorf("expected PASS, got: %s", upd)
	}

	if got := taskByID(t, m, id).Status; got != "in_progress" {
		t.Errorf("status not updated: %s", got)
	}
}

func TestTaskUpdate_InvalidStatus(t *testing.T) {
	m := newTestTaskManager()
	out := callTask(t, m, "TaskCreate", message.ToolArgumentValues{"subject": "Task"})
	id := extractID(t, out)

	upd := callTask(t, m, "TaskUpdate", message.ToolArgumentValues{
		"id":     id,
		"status": "invalid",
	})
	if !strings.Contains(upd, "invalid status") {
		t.Errorf("expected validation error, got: %s", upd)
	}
}

func TestTaskUpdate_InvalidTransition_CompletedIsTerminal(t *testing.T) {
	m := newTestTaskManager()
	out := callTask(t, m, "TaskCreate", message.ToolArgumentValues{"subject": "Task"})
	id := extractID(t, out)

	// pending → in_progress → completed
	callTask(t, m, "TaskUpdate", message.ToolArgumentValues{"id": id, "status": "in_progress"})
	callTask(t, m, "TaskUpdate", message.ToolArgumentValues{"id": id, "status": "completed"})

	// completed → pending must fail
	upd := callTask(t, m, "TaskUpdate", message.ToolArgumentValues{"id": id, "status": "pending"})
	if !strings.Contains(upd, "invalid transition") {
		t.Errorf("expected transition error, got: %s", upd)
	}
}

func TestTaskUpdate_InvalidTransition_PendingToCompleted(t *testing.T) {
	m := newTestTaskManager()
	out := callTask(t, m, "TaskCreate", message.ToolArgumentValues{"subject": "Task"})
	id := extractID(t, out)

	// pending → completed must fail (must go through in_progress)
	upd := callTask(t, m, "TaskUpdate", message.ToolArgumentValues{"id": id, "status": "completed"})
	if !strings.Contains(upd, "invalid transition") {
		t.Errorf("expected transition error, got: %s", upd)
	}
}

func TestTaskUpdate_BlockedByNotCompleted(t *testing.T) {
	m := newTestTaskManager()
	outA := callTask(t, m, "TaskCreate", message.ToolArgumentValues{"subject": "Blocker"})
	idA := extractID(t, outA)
	outB := callTask(t, m, "TaskCreate", message.ToolArgumentValues{
		"subject":    "Dependent",
		"blocked_by": []interface{}{idA},
	})
	idB := extractID(t, outB)

	// Try to start B while A is still pending — must fail
	upd := callTask(t, m, "TaskUpdate", message.ToolArgumentValues{"id": idB, "status": "in_progress"})
	if !strings.Contains(upd, "not completed") {
		t.Errorf("expected blocker error, got: %s", upd)
	}

	// Complete A, then B can start
	callTask(t, m, "TaskUpdate", message.ToolArgumentValues{"id": idA, "status": "in_progress"})
	callTask(t, m, "TaskUpdate", message.ToolArgumentValues{"id": idA, "status": "completed"})
	upd2 := callTask(t, m, "TaskUpdate", message.ToolArgumentValues{"id": idB, "status": "in_progress"})
	if !strings.Contains(upd2, "PASS") {
		t.Errorf("expected PASS after blocker completed, got: %s", upd2)
	}
}

func TestTaskUpdate_AddBlockedBy(t *testing.T) {
	m := newTestTaskManager()
	outA := callTask(t, m, "TaskCreate", message.ToolArgumentValues{"subject": "A"})
	idA := extractID(t, outA)
	outB := callTask(t, m, "TaskCreate", message.ToolArgumentValues{"subject": "B"})
	idB := extractID(t, outB)

	callTask(t, m, "TaskUpdate", message.ToolArgumentValues{
		"id":             idB,
		"add_blocked_by": []interface{}{idA},
	})

	if !slices.Contains(taskByID(t, m, idB).BlockedBy, idA) {
		t.Errorf("blocked_by not set: %+v", taskByID(t, m, idB))
	}
}

func TestTaskUpdate_NotFound(t *testing.T) {
	m := newTestTaskManager()
	out := callTask(t, m, "TaskUpdate", message.ToolArgumentValues{
		"id":     "deadbeef",
		"status": "completed",
	})
	if !strings.Contains(out, "not found") {
		t.Errorf("expected not found, got: %s", out)
	}
}

func TestTaskList_Empty(t *testing.T) {
	m := newTestTaskManager()
	if out := m.ListDisplay(); out != "" {
		t.Errorf("expected empty list, got: %s", out)
	}
	if s := m.SituationState(); s != "" {
		t.Errorf("an empty list must add nothing to the situation message, got: %q", s)
	}
}

func TestTaskList_HidesDeleted(t *testing.T) {
	m := newTestTaskManager()
	callTask(t, m, "TaskCreate", message.ToolArgumentValues{"subject": "Visible"})
	outD := callTask(t, m, "TaskCreate", message.ToolArgumentValues{"subject": "ToDelete2"})
	idD := extractID(t, outD)

	callTask(t, m, "TaskUpdate", message.ToolArgumentValues{"id": idD, "status": "deleted"})

	for name, list := range map[string]string{"display": m.ListDisplay(), "situation": m.SituationState()} {
		if strings.Contains(list, "ToDelete2") {
			t.Errorf("%s: deleted task should be hidden: %s", name, list)
		}
		if !strings.Contains(list, "Visible") {
			t.Errorf("%s: visible task missing: %s", name, list)
		}
	}
}

func TestTaskCreate_StoresDescription(t *testing.T) {
	t.Parallel()
	m := newTestTaskManager()
	out := callTask(t, m, "TaskCreate", message.ToolArgumentValues{
		"subject":     "Full detail",
		"description": "Some details here",
	})
	it := taskByID(t, m, extractID(t, out))
	if it.Subject != "Full detail" || it.Description != "Some details here" {
		t.Errorf("stored task = %+v", it)
	}
}

// IDs are 1, 2, 3, … — short, and unique within the session's list.
func TestTaskIDsAreSequential(t *testing.T) {
	t.Parallel()
	m := newTestTaskManager()
	for want := 1; want <= 3; want++ {
		out := callTask(t, m, "TaskCreate", message.ToolArgumentValues{"subject": "t"})
		if got := extractID(t, out); got != strconv.Itoa(want) {
			t.Errorf("id = %s, want %d", got, want)
		}
	}
}

// The situation message shows the whole list with status marks and open
// blockers — the form the design specifies.
func TestSituationStateRendersList(t *testing.T) {
	t.Parallel()
	m := newTestTaskManager()
	for _, subj := range []string{"Read the failing test", "Reproduce locally", "Fix the pager", "Add a regression test"} {
		callTask(t, m, "TaskCreate", message.ToolArgumentValues{"subject": subj})
	}
	callTask(t, m, "TaskUpdate", message.ToolArgumentValues{"id": "4", "add_blocked_by": []any{"3"}})
	for _, id := range []string{"1", "2"} {
		callTask(t, m, "TaskUpdate", message.ToolArgumentValues{"id": id, "status": "in_progress"})
		callTask(t, m, "TaskUpdate", message.ToolArgumentValues{"id": id, "status": "completed"})
	}
	callTask(t, m, "TaskUpdate", message.ToolArgumentValues{"id": "3", "status": "in_progress"})

	got := m.SituationState()
	for _, want := range []string{
		"Tasks (2 of 4 done):",
		"[x] 1 Read the failing test",
		"[x] 2 Reproduce locally",
		"[>] 3 Fix the pager",
		"[ ] 4 Add a regression test (blocked by 3)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("situation state missing %q:\n%s", want, got)
		}
	}
}

// Past a few completed tasks the oldest collapse into a count, and past the
// cap the rest are counted rather than listed, so the per-request cost stays
// bounded.
func TestSituationStateIsBounded(t *testing.T) {
	t.Parallel()
	m := newTestTaskManager()
	for i := 1; i <= 30; i++ {
		callTask(t, m, "TaskCreate", message.ToolArgumentValues{"subject": fmt.Sprintf("task-%02d", i)})
	}
	for i := 1; i <= 6; i++ {
		id := strconv.Itoa(i)
		callTask(t, m, "TaskUpdate", message.ToolArgumentValues{"id": id, "status": "in_progress"})
		callTask(t, m, "TaskUpdate", message.ToolArgumentValues{"id": id, "status": "completed"})
	}
	got := m.SituationState()
	if !strings.Contains(got, "3 earlier tasks completed") {
		t.Errorf("completed tasks not collapsed:\n%s", got)
	}
	if strings.Contains(got, "task-01") || !strings.Contains(got, "task-04") {
		t.Errorf("wrong completed tasks shown:\n%s", got)
	}
	lines := strings.Count(got, "\n  [ ]") + strings.Count(got, "\n  [x] task") + strings.Count(got, "\n  [x] 4")
	if lines > maxSituationTasks {
		t.Errorf("rendered %d task lines, cap is %d", lines, maxSituationTasks)
	}
	if !strings.Contains(got, "more not shown") {
		t.Errorf("overflow not counted:\n%s", got)
	}
}

// Reset empties the list (used by /clear).
func TestTaskReset(t *testing.T) {
	t.Parallel()
	m := newTestTaskManager()
	callTask(t, m, "TaskCreate", message.ToolArgumentValues{"subject": "A"})
	m.Reset()
	if m.HasTasks() {
		t.Error("list not empty after Reset")
	}
}

func TestSummary_Empty(t *testing.T) {
	t.Parallel()
	m := newTestTaskManager()
	if s := m.Summary(); s != "" {
		t.Errorf("expected empty summary for no tasks, got: %q", s)
	}
}

func TestSummary_Counts(t *testing.T) {
	t.Parallel()
	m := newTestTaskManager()
	callTask(t, m, "TaskCreate", message.ToolArgumentValues{"subject": "A"})
	callTask(t, m, "TaskCreate", message.ToolArgumentValues{"subject": "B"})

	s := m.Summary()
	if !strings.Contains(s, "2 tasks") || !strings.Contains(s, "pending") {
		t.Errorf("summary = %q", s)
	}
}

// Only the two writers are offered; reading the list is klein's job.
func TestTaskToolMetadata(t *testing.T) {
	m := newTestTaskManager()
	tools := m.GetTools()
	for _, name := range []message.ToolName{"TaskCreate", "TaskUpdate"} {
		tool, ok := tools[name]
		if !ok {
			t.Errorf("tool %q not registered", name)
			continue
		}
		if tool.RawName() != name {
			t.Errorf("RawName mismatch for %q", name)
		}
		if tool.Description() == "" {
			t.Errorf("empty description for %q", name)
		}
	}
	for _, name := range []message.ToolName{"TaskList", "TaskGet"} {
		if _, ok := tools[name]; ok {
			t.Errorf("%s should no longer be offered", name)
		}
	}
}

// taskByID returns the stored task with id.
func taskByID(t *testing.T, m *TaskToolManager, id string) TaskItem {
	t.Helper()
	for _, it := range m.taskRepository.GetItems() {
		if it.ID == id {
			return it
		}
	}
	t.Fatalf("task %s not found", id)
	return TaskItem{}
}

// extractID parses "#<id>:" or "#<id> " from a TaskCreate/TaskUpdate PASS response.
func extractID(t *testing.T, out string) string {
	t.Helper()
	parts := strings.Split(out, "#")
	if len(parts) < 2 {
		t.Fatalf("could not parse id from: %s", out)
	}
	return strings.Fields(strings.SplitN(parts[1], ":", 2)[0])[0]
}

// A rejected update must not leave half-applied dependency links behind.
func TestTaskUpdate_InvalidDependencyChangesNothing(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"add_blocked_by", "add_blocks"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			m := newTestTaskManager()
			idA := extractID(t, callTask(t, m, "TaskCreate", message.ToolArgumentValues{"subject": "A"}))
			idB := extractID(t, callTask(t, m, "TaskCreate", message.ToolArgumentValues{"subject": "B"}))

			out := callTask(t, m, "TaskUpdate", message.ToolArgumentValues{
				"id":  idB,
				field: []interface{}{idA, "99"},
			})
			if !strings.Contains(out, "not found") {
				t.Fatalf("expected not found, got: %s", out)
			}
			a, b := taskByID(t, m, idA), taskByID(t, m, idB)
			if len(a.Blocks)+len(a.BlockedBy)+len(b.Blocks)+len(b.BlockedBy) != 0 {
				t.Errorf("rejected update changed links: A=%+v B=%+v", a, b)
			}
		})
	}
}
