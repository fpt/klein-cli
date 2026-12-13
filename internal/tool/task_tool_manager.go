package tool

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/fpt/klein-cli/internal/repository"
	"github.com/fpt/klein-cli/pkg/message"
)

// Type alias for convenience
type TaskItem = repository.TaskItem

// argTypeArray is the JSON Schema type of the list arguments.
const argTypeArray = "array"

// stringItems declares an array argument's items as strings (task IDs).
func stringItems() map[string]any {
	return map[string]any{schemaItems: map[string]any{argType: argTypeString}}
}

// schemaItems is the JSON Schema keyword for an array's element schema.
const schemaItems = "items"

// TaskToolNames is the task-tracking tool family. The model is offered both
// or neither: loading one through ToolSearch loads the other (see
// DeferredToolManager.AddFamily), so a keyword search that matches one does
// not leave it able to create tasks it cannot update.
var TaskToolNames = []string{"TaskCreate", "TaskUpdate"}

// maxSituationTasks caps the list rendered into the situation message, and
// completedShown is how many completed tasks are listed by name before the
// rest collapse into a count. The list is sent on every iteration, so its
// size is a per-request cost.
const (
	maxSituationTasks = 20
	completedShown    = 3
)

// TaskToolManager provides session-scoped task tracking with dependency links.
//
// The model writes the list through TaskCreate/TaskUpdate; it never reads it
// back with a tool. klein renders the current list into the situation message
// on every iteration (SituationState), so the list stays in front of the
// model — accurate, one copy, and unaffected by compaction — without a read
// call. See doc/task_management_design.md.
type TaskToolManager struct {
	tools          map[message.ToolName]message.Tool
	taskRepository repository.TaskRepository
}

// NewTaskToolManagerWithRepository creates a TaskToolManager with an injected repository.
func NewTaskToolManagerWithRepository(repo repository.TaskRepository) *TaskToolManager {
	m := &TaskToolManager{
		tools:          make(map[message.ToolName]message.Tool),
		taskRepository: repo,
	}
	_ = repo.Load()
	m.registerTools()
	return m
}

// NewInMemoryTaskToolManager creates a TaskToolManager backed by in-memory storage.
func NewInMemoryTaskToolManager() *TaskToolManager {
	return NewTaskToolManagerWithRepository(repository.NewInMemoryTaskRepository())
}

// SessionTaskFile is where a session's task list is kept: beside the session
// file, so the list belongs to the session. A fresh session starts with none,
// and --continue resumes the list along with the conversation.
func SessionTaskFile(sessionFile string) string {
	return sessionFile + ".tasks.json"
}

// UseRepository switches the manager to another store and loads it — the
// session's own list when the session file becomes known, or another
// session's on a switch.
func (m *TaskToolManager) UseRepository(repo repository.TaskRepository) {
	_ = repo.Load()
	m.taskRepository = repo
}

// Reset empties the list (for /clear: a cleared conversation's tasks
// describe work it no longer remembers).
func (m *TaskToolManager) Reset() {
	m.taskRepository.SetItems(nil)
	m.taskRepository.SetUpdated(time.Now().Format(time.RFC3339))
	_ = m.taskRepository.Save()
}

// domain.ToolManager interface

func (m *TaskToolManager) GetTool(name message.ToolName) (message.Tool, bool) {
	t, ok := m.tools[name]
	return t, ok
}

func (m *TaskToolManager) GetTools() map[message.ToolName]message.Tool {
	return m.tools
}

func (m *TaskToolManager) CallTool(ctx context.Context, name message.ToolName, args message.ToolArgumentValues) (message.ToolResult, error) {
	t, ok := m.tools[name]
	if !ok {
		return message.NewToolResultError(fmt.Sprintf("tool %s not found", name)), nil
	}
	return t.Handler()(ctx, args)
}

func (m *TaskToolManager) RegisterTool(name message.ToolName, description message.ToolDescription, arguments []message.ToolArgument, handler func(ctx context.Context, args message.ToolArgumentValues) (message.ToolResult, error)) {
	m.tools[name] = &taskTool{name: name, description: description, arguments: arguments, handler: handler}
}

// activeTasks returns the tasks that are not deleted, in creation order.
func (m *TaskToolManager) activeTasks() []TaskItem {
	var active []TaskItem
	for _, it := range m.taskRepository.GetItems() {
		if it.Status != repository.TaskStatusDeleted {
			active = append(active, it)
		}
	}
	return active
}

// HasTasks reports whether the list holds any task — which, the list being
// session-scoped, means this session has opted into task tracking.
func (m *TaskToolManager) HasTasks() bool {
	return len(m.activeTasks()) > 0
}

// Summary is a one-line count for the REPL status line, or "" when empty.
func (m *TaskToolManager) Summary() string {
	active := m.activeTasks()
	if len(active) == 0 {
		return ""
	}
	counts := map[repository.TaskStatus]int{}
	for _, it := range active {
		counts[it.Status]++
	}
	ann := fmt.Sprintf("Task list: %d tasks", len(active))
	var parts []string
	for _, st := range []repository.TaskStatus{repository.TaskStatusInProgress, repository.TaskStatusPending, repository.TaskStatusCompleted} {
		if n := counts[st]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, st))
		}
	}
	if len(parts) > 0 {
		ann += " (" + strings.Join(parts, ", ") + ")"
	}
	return ann
}

// SituationState renders the whole list for the situation message, or ""
// when it is empty (so a session that never tracked tasks pays nothing):
//
//	Tasks (2 of 4 done):
//	  [x] 1 Read the failing test
//	  [>] 3 Fix the off-by-one in the pager
//	  [ ] 4 Add a regression test (blocked by 3)
//
// Beyond completedShown completed tasks, the oldest collapse into a count;
// beyond maxSituationTasks lines the rest are counted, not listed.
func (m *TaskToolManager) SituationState() string {
	active := m.activeTasks()
	if len(active) == 0 {
		return ""
	}
	done := 0
	for _, it := range active {
		if it.Status == repository.TaskStatusCompleted {
			done++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Tasks (%d of %d done):", done, len(active))
	hidden := done - completedShown // oldest completed tasks to collapse
	if hidden > 0 {
		fmt.Fprintf(&b, "\n  [x] %d earlier tasks completed", hidden)
	}
	lines, omitted := 0, 0
	for _, it := range active {
		if it.Status == repository.TaskStatusCompleted && hidden > 0 {
			hidden--
			continue
		}
		if lines == maxSituationTasks {
			omitted++
			continue
		}
		b.WriteString("\n  " + taskLine(it))
		lines++
	}
	if omitted > 0 {
		fmt.Fprintf(&b, "\n  … %d more not shown", omitted)
	}
	b.WriteString("\nUpdate with TaskUpdate as work progresses; there is no need to re-read the list.")
	return b.String()
}

// ListDisplay renders the list for the user (the REPL's task view), or "".
func (m *TaskToolManager) ListDisplay() string {
	active := m.activeTasks()
	if len(active) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Tasks (%d):", len(active))
	for _, it := range active {
		b.WriteString("\n  " + taskLine(it))
	}
	return b.String()
}

// taskLine is one task: a status mark, its id, subject and open blockers.
func taskLine(it TaskItem) string {
	mark := "[ ]"
	switch it.Status {
	case repository.TaskStatusCompleted:
		mark = "[x]"
	case repository.TaskStatusInProgress:
		mark = "[>]"
	}
	line := fmt.Sprintf("%s %s %s", mark, it.ID, it.Subject)
	if len(it.BlockedBy) > 0 && it.Status != repository.TaskStatusCompleted {
		line += " (blocked by " + strings.Join(it.BlockedBy, ", ") + ")"
	}
	return line
}

// registerTools registers the task tools: two writers. Reading the list back
// is klein's job (SituationState), not a tool call.
func (m *TaskToolManager) registerTools() {
	m.RegisterTool("TaskCreate",
		"Add a task to this session's task list and return its ID. Use for multi-step work "+
			"worth tracking; the current list is shown to you on every step, so you never need to read it back.",
		[]message.ToolArgument{
			{Name: "subject", Description: "Short title (one line)", Required: true, Type: "string"},
			{Name: "description", Description: "Detailed context or acceptance criteria", Required: false, Type: "string"},
			{
				Name: "blocked_by", Description: "IDs of tasks that must complete before this one", Required: false,
				Type: argTypeArray, Properties: stringItems(),
			},
		},
		m.handleCreate)

	m.RegisterTool("TaskUpdate",
		"Update a task's status (pending | in_progress | completed | deleted), subject, description, or dependency links.",
		[]message.ToolArgument{
			{Name: "id", Description: "Task ID to update", Required: true, Type: "string"},
			{Name: "status", Description: "New status: pending | in_progress | completed | deleted", Required: false, Type: "string"},
			{Name: "subject", Description: "Updated title", Required: false, Type: "string"},
			{Name: "description", Description: "Updated description", Required: false, Type: "string"},
			{
				Name: "add_blocked_by", Description: "Task IDs to add as blockers", Required: false,
				Type: argTypeArray, Properties: stringItems(),
			},
			{
				Name: "add_blocks", Description: "Task IDs that this task now blocks", Required: false,
				Type: argTypeArray, Properties: stringItems(),
			},
		},
		m.handleUpdate)
}

// --- handlers ---

func (m *TaskToolManager) handleCreate(ctx context.Context, args message.ToolArgumentValues) (message.ToolResult, error) {
	subject, _ := args["subject"].(string)
	if strings.TrimSpace(subject) == "" {
		return message.NewToolResultError("subject is required"), nil
	}
	description, _ := args["description"].(string)
	blockedBy := toStringSlice(args["blocked_by"])

	// Validate blocker IDs exist
	items := m.taskRepository.GetItems()
	existing := indexByID(items)
	for _, bid := range blockedBy {
		if _, ok := existing[bid]; !ok {
			return message.NewToolResultError(fmt.Sprintf("blocked_by task %q not found", bid)), nil
		}
	}

	now := time.Now().Format(time.RFC3339)
	id := nextID(items)
	task := TaskItem{
		ID:          id,
		Subject:     subject,
		Description: description,
		Status:      repository.TaskStatusPending,
		BlockedBy:   blockedBy,
		Created:     now,
		Updated:     now,
	}
	items = append(items, task)

	// Add reverse links: this task is listed in Blocks of each blocker
	for i, it := range items {
		for _, bid := range blockedBy {
			if it.ID == bid {
				items[i].Blocks = appendUnique(items[i].Blocks, id)
			}
		}
	}

	m.taskRepository.SetItems(items)
	m.taskRepository.SetUpdated(now)
	if err := m.taskRepository.Save(); err != nil {
		return message.NewToolResultError(fmt.Sprintf("failed to save: %v", err)), nil
	}
	return message.NewToolResultText(fmt.Sprintf("PASS Created task #%s: %s", id, subject)), nil
}

func (m *TaskToolManager) handleUpdate(ctx context.Context, args message.ToolArgumentValues) (message.ToolResult, error) {
	id, _ := args["id"].(string)
	if id == "" {
		return message.NewToolResultError("id is required"), nil
	}

	items := m.taskRepository.GetItems()
	idx := findIndex(items, id)
	if idx < 0 {
		return message.NewToolResultError(fmt.Sprintf("task %q not found", id)), nil
	}

	now := time.Now().Format(time.RFC3339)
	task := items[idx]

	if statusStr, ok := args["status"].(string); ok && statusStr != "" {
		next := repository.TaskStatus(statusStr)
		if !repository.ValidTaskStatus(next) {
			return message.NewToolResultError(fmt.Sprintf("invalid status %q; must be pending, in_progress, completed, or deleted", statusStr)), nil
		}
		if err := validateTransition(task.Status, next); err != nil {
			return message.NewToolResultError(err.Error()), nil
		}
		if next == repository.TaskStatusInProgress {
			if err := checkBlockers(items, task); err != nil {
				return message.NewToolResultError(err.Error()), nil
			}
		}
		task.Status = next
	}
	if subject, ok := args["subject"].(string); ok && subject != "" {
		task.Subject = subject
	}
	if desc, ok := args["description"].(string); ok && desc != "" {
		task.Description = desc
	}

	// Validate every dependency ID before changing anything, so a rejected
	// update leaves the list exactly as it was.
	existing := indexByID(items)
	addBlockedBy := toStringSlice(args["add_blocked_by"])
	addBlocks := toStringSlice(args["add_blocks"])
	for _, bid := range addBlockedBy {
		if _, ok := existing[bid]; !ok {
			return message.NewToolResultError(fmt.Sprintf("add_blocked_by task %q not found", bid)), nil
		}
	}
	for _, fid := range addBlocks {
		if _, ok := existing[fid]; !ok {
			return message.NewToolResultError(fmt.Sprintf("add_blocks task %q not found", fid)), nil
		}
	}
	// A self-link or a cycle would leave every task on it unable to start
	// (checkBlockers waits on a blocker that can never complete first).
	waits := waitGraph(items)
	for _, e := range dependencyEdges(id, addBlockedBy, addBlocks) {
		if e.task == e.waitsOn {
			return message.NewToolResultError(fmt.Sprintf("task %q cannot depend on itself", e.task)), nil
		}
		if reaches(waits, e.waitsOn, e.task) {
			msg := fmt.Sprintf("task %q waiting on %q would create a dependency cycle", e.task, e.waitsOn)
			return message.NewToolResultError(msg), nil
		}
		waits[e.task] = append(waits[e.task], e.waitsOn)
	}

	// add_blocked_by: add new blockers
	for _, bid := range addBlockedBy {
		task.BlockedBy = appendUnique(task.BlockedBy, bid)
		// reverse link
		for i, it := range items {
			if it.ID == bid {
				items[i].Blocks = appendUnique(items[i].Blocks, id)
			}
		}
	}

	// add_blocks: this task blocks others
	for _, fid := range addBlocks {
		task.Blocks = appendUnique(task.Blocks, fid)
		// reverse link
		for i, it := range items {
			if it.ID == fid {
				items[i].BlockedBy = appendUnique(items[i].BlockedBy, id)
			}
		}
	}

	task.Updated = now
	items[idx] = task
	m.taskRepository.SetItems(items)
	m.taskRepository.SetUpdated(now)
	if err := m.taskRepository.Save(); err != nil {
		return message.NewToolResultError(fmt.Sprintf("failed to save: %v", err)), nil
	}
	return message.NewToolResultText(fmt.Sprintf("PASS Updated task #%s (%s)", id, task.Status)), nil
}

// --- helpers ---

// validateTransition enforces the allowed status transitions:
//
//	pending    → in_progress | deleted
//	in_progress → completed | pending | deleted
//	completed  → (terminal — no further transitions)
//	deleted    → (terminal)
func validateTransition(from, to repository.TaskStatus) error {
	if from == to {
		return nil
	}
	allowed := map[repository.TaskStatus][]repository.TaskStatus{
		repository.TaskStatusPending:    {repository.TaskStatusInProgress, repository.TaskStatusDeleted},
		repository.TaskStatusInProgress: {repository.TaskStatusCompleted, repository.TaskStatusPending, repository.TaskStatusDeleted},
		repository.TaskStatusCompleted:  {},
		repository.TaskStatusDeleted:    {},
	}
	for _, ok := range allowed[from] {
		if ok == to {
			return nil
		}
	}
	return fmt.Errorf("invalid transition %s → %s", from, to)
}

// checkBlockers returns an error if any blocked_by task is not completed.
func checkBlockers(items []TaskItem, task TaskItem) error {
	byID := indexByID(items)
	for _, bid := range task.BlockedBy {
		idx, ok := byID[bid]
		if !ok {
			continue // dangling ref — skip
		}
		if items[idx].Status != repository.TaskStatusCompleted {
			return fmt.Errorf("cannot start task: blocker #%s (%s) is not completed", bid, items[idx].Status)
		}
	}
	return nil
}

// nextID numbers tasks 1, 2, 3, … within the list: short to write, easy to
// refer to, and unique because the list is the session's alone.
func nextID(items []TaskItem) string {
	highest := 0
	for _, it := range items {
		if n, err := strconv.Atoi(it.ID); err == nil && n > highest {
			highest = n
		}
	}
	return strconv.Itoa(highest + 1)
}

// waitEdge says task cannot start until waitsOn completes.
type waitEdge struct{ task, waitsOn string }

// dependencyEdges lists the waits-on edges a TaskUpdate of id would add.
func dependencyEdges(id string, addBlockedBy, addBlocks []string) []waitEdge {
	edges := make([]waitEdge, 0, len(addBlockedBy)+len(addBlocks))
	for _, bid := range addBlockedBy {
		edges = append(edges, waitEdge{task: id, waitsOn: bid})
	}
	for _, fid := range addBlocks {
		edges = append(edges, waitEdge{task: fid, waitsOn: id})
	}
	return edges
}

// waitGraph maps each task ID to the IDs it waits on. Blocks is read too, so
// a list whose two sides disagree is still checked against every link.
func waitGraph(items []TaskItem) map[string][]string {
	g := make(map[string][]string, len(items))
	for _, it := range items {
		g[it.ID] = append(g[it.ID], it.BlockedBy...)
		for _, b := range it.Blocks {
			g[b] = append(g[b], it.ID)
		}
	}
	return g
}

// reaches reports whether from waits, directly or transitively, on to.
func reaches(g map[string][]string, from, to string) bool {
	seen := map[string]bool{}
	stack := []string{from}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if n == to {
			return true
		}
		if seen[n] {
			continue
		}
		seen[n] = true
		stack = append(stack, g[n]...)
	}
	return false
}

func indexByID(items []TaskItem) map[string]int {
	m := make(map[string]int, len(items))
	for i, it := range items {
		m[it.ID] = i
	}
	return m
}

func findIndex(items []TaskItem, id string) int {
	for i, it := range items {
		if it.ID == id {
			return i
		}
	}
	return -1
}

func appendUnique(slice []string, s string) []string {
	for _, v := range slice {
		if v == s {
			return slice
		}
	}
	return append(slice, s)
}

func toStringSlice(v interface{}) []string {
	if v == nil {
		return nil
	}
	switch val := v.(type) {
	case []string:
		return val
	case []interface{}:
		out := make([]string, 0, len(val))
		for _, item := range val {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// taskTool is the message.Tool implementation for registered task tools.
type taskTool struct {
	name        message.ToolName
	description message.ToolDescription
	arguments   []message.ToolArgument
	handler     func(ctx context.Context, args message.ToolArgumentValues) (message.ToolResult, error)
}

func (t *taskTool) RawName() message.ToolName            { return t.name }
func (t *taskTool) Name() message.ToolName               { return t.name }
func (t *taskTool) Description() message.ToolDescription { return t.description }
func (t *taskTool) Arguments() []message.ToolArgument    { return t.arguments }
func (t *taskTool) Handler() func(ctx context.Context, args message.ToolArgumentValues) (message.ToolResult, error) {
	return t.handler
}
