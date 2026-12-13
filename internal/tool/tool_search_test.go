package tool

import (
	"context"
	"strings"
	"testing"

	"github.com/fpt/klein-cli/pkg/message"
)

// fakeTool is a minimal message.Tool for tests.
type fakeTool struct {
	name message.ToolName
	desc string
}

func (t fakeTool) RawName() message.ToolName            { return t.name }
func (t fakeTool) Name() message.ToolName               { return t.name }
func (t fakeTool) Description() message.ToolDescription { return message.ToolDescription(t.desc) }
func (t fakeTool) Arguments() []message.ToolArgument    { return nil }
func (t fakeTool) Handler() func(ctx context.Context, args message.ToolArgumentValues) (message.ToolResult, error) {
	return func(ctx context.Context, args message.ToolArgumentValues) (message.ToolResult, error) {
		return message.NewToolResultText("ran " + string(t.name)), nil
	}
}

// fakeManager is a minimal domain.ToolManager backed by a map.
type fakeManager struct {
	tools map[message.ToolName]message.Tool
}

func newFakeManager(defs ...fakeTool) *fakeManager {
	m := &fakeManager{tools: map[message.ToolName]message.Tool{}}
	for _, d := range defs {
		m.tools[d.name] = d
	}
	return m
}
func (m *fakeManager) GetTool(n message.ToolName) (message.Tool, bool) {
	t, ok := m.tools[n]
	return t, ok
}
func (m *fakeManager) GetTools() map[message.ToolName]message.Tool { return m.tools }
func (m *fakeManager) CallTool(ctx context.Context, n message.ToolName, a message.ToolArgumentValues) (message.ToolResult, error) {
	if t, ok := m.tools[n]; ok {
		return t.Handler()(ctx, a)
	}
	return message.NewToolResultError("not found"), nil
}
func (m *fakeManager) RegisterTool(message.ToolName, message.ToolDescription, []message.ToolArgument, func(context.Context, message.ToolArgumentValues) (message.ToolResult, error)) {
}

func newTestDeferred() *DeferredToolManager {
	src := newFakeManager(
		fakeTool{"Read", "Read a file"},         // core
		fakeTool{"Bash", "Run a shell command"}, // core
		fakeTool{"WebFetch", "Fetch a webpage and extract content"},
		fakeTool{"WebSearch", "Search the web for information"},
		fakeTool{"MarketQuote", "Latest stock price and day change"},
		fakeTool{"ScheduleCreate", "Create a recurring scheduled message"},
	)
	return NewDeferredToolManager(src)
}

func TestDeferredInitialExposure(t *testing.T) {
	d := newTestDeferred()
	tools := d.GetTools()
	// Core + ToolSearch exposed; deferred hidden.
	for _, want := range []message.ToolName{"Read", "Bash", ToolSearchName} {
		if _, ok := tools[want]; !ok {
			t.Errorf("expected %s exposed initially", want)
		}
	}
	for _, hidden := range []message.ToolName{"WebFetch", "MarketQuote", "ScheduleCreate"} {
		if _, ok := tools[hidden]; ok {
			t.Errorf("expected %s deferred (hidden) initially", hidden)
		}
	}
}

func TestDeferredKeywordSearchActivates(t *testing.T) {
	d := newTestDeferred()
	res, _ := d.CallTool(context.Background(), ToolSearchName, message.ToolArgumentValues{"query": "web"})
	if res.Error != "" || !strings.Contains(res.Text, "WebFetch") || !strings.Contains(res.Text, "WebSearch") {
		t.Fatalf("search result: %q err %q", res.Text, res.Error)
	}
	tools := d.GetTools()
	if _, ok := tools["WebFetch"]; !ok {
		t.Error("WebFetch should be exposed after keyword search")
	}
	if _, ok := tools["MarketQuote"]; ok {
		t.Error("MarketQuote should still be deferred (didn't match 'web')")
	}
}

func TestDeferredSelectActivates(t *testing.T) {
	d := newTestDeferred()
	_, _ = d.CallTool(context.Background(), ToolSearchName, message.ToolArgumentValues{"query": "select:MarketQuote,ScheduleCreate"})
	tools := d.GetTools()
	if _, ok := tools["MarketQuote"]; !ok {
		t.Error("MarketQuote should be exposed after select")
	}
	if _, ok := tools["ScheduleCreate"]; !ok {
		t.Error("ScheduleCreate should be exposed after select")
	}
}

func TestDeferredCatalogHintShrinks(t *testing.T) {
	d := newTestDeferred()
	hint := d.CatalogHint()
	if !strings.Contains(hint, "WebFetch") || !strings.Contains(hint, "MarketQuote") {
		t.Errorf("hint should list deferred tools: %q", hint)
	}
	// After loading WebFetch, it drops out of the hint.
	_, _ = d.CallTool(context.Background(), ToolSearchName, message.ToolArgumentValues{"query": "select:WebFetch"})
	hint = d.CatalogHint()
	if strings.Contains(hint, "WebFetch") {
		t.Errorf("loaded tool should not be in hint: %q", hint)
	}
}

func TestDeferredSetCore(t *testing.T) {
	d := newTestDeferred()
	// Simulate a skill whose allowed-tools = {Read, WebFetch}. Those become the
	// exposed core; everything else (e.g. MarketQuote, an MCP-style tool) stays
	// deferred but still loadable via ToolSearch.
	d.SetCore([]string{"Read", "WebFetch"})
	tools := d.GetTools()
	for _, want := range []message.ToolName{"Read", "WebFetch", ToolSearchName} {
		if _, ok := tools[want]; !ok {
			t.Errorf("%s should be exposed as core", want)
		}
	}
	if _, ok := tools["Bash"]; ok {
		t.Error("Bash not in allowed-tools core, should be deferred")
	}
	if _, ok := tools["MarketQuote"]; ok {
		t.Error("MarketQuote should be deferred")
	}
	// Still loadable on demand.
	_, _ = d.CallTool(context.Background(), ToolSearchName, message.ToolArgumentValues{"query": "select:MarketQuote"})
	if _, ok := d.GetTools()["MarketQuote"]; !ok {
		t.Error("MarketQuote should be loadable via ToolSearch even with a custom core")
	}
	// Empty restores the default core.
	d.SetCore(nil)
	if _, ok := d.GetTools()["Bash"]; !ok {
		t.Error("empty SetCore should restore default core (Bash)")
	}
}

func TestCatalogHintGroupsMCP(t *testing.T) {
	src := newFakeManager(
		fakeTool{"Read", "Read a file"}, // core
		fakeTool{"WebFetch", "Fetch a webpage"},
		fakeTool{"navigate", "[browser-sandbox] Navigate the browser to a URL"},
		fakeTool{"screenshot", "[browser-sandbox] Capture a screenshot"},
		fakeTool{"tree_dir", "[godevmcp] Show a directory tree"},
	)
	d := NewDeferredToolManager(src)
	hint := d.CatalogHint()

	if !strings.Contains(hint, "ToolSearch") {
		t.Error("hint should mention ToolSearch")
	}
	if !strings.Contains(hint, "browser-sandbox") || !strings.Contains(hint, "navigate") {
		t.Errorf("hint should group browser-sandbox tools: %q", hint)
	}
	if !strings.Contains(hint, "godevmcp") {
		t.Errorf("hint should list godevmcp: %q", hint)
	}
	if !strings.Contains(hint, "WebFetch") {
		t.Errorf("non-MCP deferred tools should still be listed: %q", hint)
	}
}

func TestMCPServerOf(t *testing.T) {
	cases := map[string]string{
		"[browser-sandbox] do a thing": "browser-sandbox",
		"[godevmcp] tree":              "godevmcp",
		"Read a file":                  "",
		"[unterminated desc":           "",
	}
	for desc, want := range cases {
		got, ok := mcpServerOf(desc)
		if got != want || (want != "") != ok {
			t.Errorf("mcpServerOf(%q) = (%q,%v), want %q", desc, got, ok, want)
		}
	}
}

func TestDeferredDelegatesCall(t *testing.T) {
	d := newTestDeferred()
	// Core tool call delegates to source.
	res, _ := d.CallTool(context.Background(), "Read", nil)
	if res.Text != "ran Read" {
		t.Errorf("delegate failed: %q", res.Text)
	}
	// Unknown query returns a helpful message, not a crash.
	res, _ = d.CallTool(context.Background(), ToolSearchName, message.ToolArgumentValues{"query": "nonexistent-xyz"})
	if res.Error != "" || !strings.Contains(res.Text, "No tools matched") {
		t.Errorf("no-match: %q err %q", res.Text, res.Error)
	}
}

// Loading one member of a family loads the whole family, whether by keyword
// or by name; Activate loads tools without a search.
func TestDeferredFamilyLoadsTogether(t *testing.T) {
	t.Parallel()
	newDeferred := func() *DeferredToolManager {
		d := NewDeferredToolManager(newFakeManager(
			fakeTool{"Read", "Read a file"},
			fakeTool{"TaskCreate", "Add a task to this session's task list"},
			fakeTool{"TaskUpdate", "Update a task's status"},
			fakeTool{"WebFetch", "Fetch a webpage"},
		))
		d.AddFamily(TaskToolNames...)
		return d
	}
	for name, query := range map[string]string{"keyword": "update status", "select": "select:TaskCreate"} {
		d := newDeferred()
		res := d.handleSearch(message.ToolArgumentValues{"query": query})
		if res.Error != "" {
			t.Fatalf("%s: %s", name, res.Error)
		}
		exposed := d.GetTools()
		for _, n := range TaskToolNames {
			if _, ok := exposed[message.ToolName(n)]; !ok {
				t.Errorf("%s search: %s not loaded with its family; exposed %v", name, n, keys(exposed))
			}
		}
		if _, ok := exposed["WebFetch"]; ok {
			t.Errorf("%s search loaded an unrelated tool", name)
		}
	}

	d := newDeferred()
	if _, ok := d.GetTools()["TaskCreate"]; ok {
		t.Fatal("task tools must start deferred")
	}
	d.Activate(TaskToolNames...)
	if _, ok := d.GetTools()["TaskUpdate"]; !ok || !d.IsActive("TaskCreate") {
		t.Error("Activate did not load the family")
	}
}

func keys(m map[message.ToolName]message.Tool) []string {
	var out []string
	for k := range m {
		out = append(out, string(k))
	}
	return out
}
