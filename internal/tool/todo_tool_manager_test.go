package tool

import (
	"strings"
	"testing"

	"github.com/fpt/klein-cli/pkg/message"
)

// The summary the model reads counts completed items — including ones sent as
// "done", which are normalized to "completed" before counting.
func TestTodoWriteSummaryCountsCompleted(t *testing.T) {
	t.Parallel()
	m := NewInMemoryTodoToolManager()
	item := func(id, status string) map[string]any {
		return map[string]any{"id": id, "content": "task " + id, "status": status, "priority": "medium"}
	}
	res, err := m.CallTool(t.Context(), "TodoWrite", message.ToolArgumentValues{
		"todos": []any{item("1", "completed"), item("2", "done"), item("3", "pending")},
	})
	if err != nil || res.Error != "" {
		t.Fatalf("TodoWrite: err=%v result=%+v", err, res)
	}
	if !strings.Contains(res.Text, "1 pending, 0 in_progress, 2 completed") {
		t.Errorf("summary = %q, want 2 completed", res.Text)
	}
}
