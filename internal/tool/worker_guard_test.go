package tool

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	mcpapi "github.com/mark3labs/mcp-go/mcp"

	"github.com/fpt/klein-cli/internal/infra"
	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/message"
)

// countingMCP answers every MCP call and counts them.
type countingMCP struct {
	domain.MCPClient
	calls int
}

func (c *countingMCP) CallTool(context.Context, mcpapi.CallToolRequest) (*mcpapi.CallToolResult, error) {
	c.calls++
	return &mcpapi.CallToolResult{}, nil
}

// fakeMCPManager serves adapters without a running server.
type fakeMCPManager struct {
	domain.ToolManager
	tools map[message.ToolName]message.Tool
}

func (m fakeMCPManager) GetTools() map[message.ToolName]message.Tool { return m.tools }

func (m fakeMCPManager) CallTool(
	ctx context.Context, name message.ToolName, args message.ToolArgumentValues,
) (message.ToolResult, error) {
	return m.tools[name].Handler()(ctx, args)
}

const (
	guardServer  = "cad"
	mcpReadOnly  = "describe"
	mcpSave      = "save_model" // no annotations at all
	mcpShadowing = "Read"       // an MCP tool wearing a built-in's name
)

func mcpTools(client domain.MCPClient, names ...string) fakeMCPManager {
	yes := true
	out := fakeMCPManager{tools: map[message.ToolName]message.Tool{}}
	for _, n := range names {
		t := mcpapi.Tool{Name: n}
		if n == mcpReadOnly {
			t.Annotations.ReadOnlyHint = &yes
		}
		out.tools[message.ToolName(n)] = domain.NewMCPToolAdapter(t, guardServer, client)
	}
	return out
}

func newFiles(dir string) *FileSystemToolManager {
	return NewFileSystemToolManager(infra.NewOSFilesystemRepository(), infra.DefaultFileSystemConfig(dir), dir)
}

func TestWorkerGuard_ReadsButNeverWrites(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	inner := NewCompositeToolManager(newFiles(dir), NewBashToolManager(BashConfig{WorkingDir: dir}))
	g := NewWorkerGuard(inner, newFiles(dir), WorkerPolicy{})

	ctx := context.Background()
	if res, err := g.CallTool(ctx, "Read", message.ToolArgumentValues{"file_path": path}); err != nil || res.Error != "" {
		t.Fatalf("Read: err=%v res=%q", err, res.Error)
	}
	for name, args := range map[message.ToolName]message.ToolArgumentValues{
		"Write": {"file_path": path, "content": "after"},
		"Edit":  {"file_path": path, "old_string": "before", "new_string": "after"},
		"Bash":  {"command": "echo after > " + path},
	} {
		if _, shown := g.GetTools()[name]; shown {
			t.Errorf("%s is offered to a read-only worker", name)
		}
		res, err := g.CallTool(ctx, name, args)
		if err != nil {
			t.Fatal(err)
		}
		if res.Error == "" {
			t.Errorf("%s ran", name)
		}
		if !slices.Contains(g.Denied(), string(name)) {
			t.Errorf("%s was refused without being recorded: %v", name, g.Denied())
		}
	}
	if got, _ := os.ReadFile(path); string(got) != "before" { //nolint:gosec // a test file
		t.Errorf("file changed to %q", got)
	}
}

// The director must still read a file itself before writing it, although its
// worker already has.
func TestWorkerGuard_ReadsAreNotTheDirectors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	directors := newFiles(dir)
	g := NewWorkerGuard(directors, newFiles(dir), WorkerPolicy{})
	ctx := context.Background()
	if res, _ := g.CallTool(ctx, "Read", message.ToolArgumentValues{"file_path": path}); res.Error != "" {
		t.Fatal(res.Error)
	}
	res, _ := directors.CallTool(ctx, "Write", message.ToolArgumentValues{"file_path": path, "content": "y"})
	if res.Error == "" {
		t.Error("the director wrote a file only its worker had read")
	}
}

func TestWorkerGuard_MCPNeedsAReadOnlyHintOrTrust(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		policy WorkerPolicy
		want   []string
	}{
		{"default", WorkerPolicy{}, []string{mcpReadOnly}},
		{"one tool", WorkerPolicy{MCPTools: []string{guardServer + ":" + mcpSave}}, []string{mcpReadOnly, mcpSave}},
		{"server", WorkerPolicy{MCPTools: []string{guardServer + ":*"}}, []string{mcpReadOnly, mcpSave, mcpShadowing}},
		{"other server", WorkerPolicy{MCPTools: []string{"cadence:*", "c:" + mcpSave}}, []string{mcpReadOnly}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &countingMCP{}
			all := []string{mcpReadOnly, mcpSave, mcpShadowing}
			g := NewWorkerGuard(mcpTools(client, all...), newFiles(t.TempDir()), tc.policy)
			for _, name := range all {
				before := client.calls
				res, err := g.CallTool(context.Background(), message.ToolName(name), nil)
				if err != nil {
					t.Fatal(err)
				}
				want := slices.Contains(tc.want, name)
				if ran := client.calls > before; ran != want {
					t.Errorf("%s ran = %v, want %v", name, ran, want)
				}
				if (res.Error == "") != want {
					t.Errorf("%s error = %q, want allowed = %v", name, res.Error, want)
				}
				if _, shown := g.GetTools()[message.ToolName(name)]; shown != want {
					t.Errorf("%s shown = %v, want %v", name, shown, want)
				}
				if withheld := slices.Contains(g.WithheldMCPTools(), guardServer+":"+name); withheld == want {
					t.Errorf("%s withheld = %v, want %v", name, withheld, !want)
				}
			}
		})
	}
}
