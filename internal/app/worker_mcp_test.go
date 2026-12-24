package app

import (
	"context"
	"io"
	"strings"
	"testing"

	mcpapi "github.com/mark3labs/mcp-go/mcp"

	"github.com/fpt/klein-cli/internal/skill"
	"github.com/fpt/klein-cli/internal/tool"
	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/message"
)

// docsServer is a connected MCP server with one tool that only reads and one
// that says nothing about itself.
type docsServer struct{ domain.MCPClient }

func (docsServer) CallTool(context.Context, mcpapi.CallToolRequest) (*mcpapi.CallToolResult, error) {
	return mcpapi.NewToolResultText("fn acquire_many"), nil
}

type docsTools map[message.ToolName]message.Tool

func newDocsTools() docsTools {
	yes := true
	read, save := mcpapi.Tool{Name: "read_docs"}, mcpapi.Tool{Name: "save_docs"}
	read.Annotations.ReadOnlyHint = &yes
	return docsTools{
		"read_docs": domain.NewMCPToolAdapter(read, "docs", docsServer{}),
		"save_docs": domain.NewMCPToolAdapter(save, "docs", docsServer{}),
	}
}

func (d docsTools) GetTools() map[message.ToolName]message.Tool { return d }
func (d docsTools) CallTool(
	ctx context.Context, name message.ToolName, args message.ToolArgumentValues,
) (message.ToolResult, error) {
	return d[name].Handler()(ctx, args)
}

func (docsTools) RegisterTool(message.ToolName, message.ToolDescription, []message.ToolArgument,
	func(context.Context, message.ToolArgumentValues) (message.ToolResult, error)) {
}

func TestWorkerRun_MCPToolsByAgent(t *testing.T) {
	t.Parallel()
	capped := &skill.Definition{
		Name: "capped", Kind: skill.KindAgent, Tools: []string{catToolRead},
		Modes: []skill.Mode{skill.ModeSubagent}, Content: "x",
	}
	for name, tc := range map[string]struct {
		agent      string
		sandbox    []string
		extra      message.ToolArgumentValues
		read, save bool
	}{
		"explore":              {agent: "explore", read: true},
		"plan":                 {agent: "plan", read: true},
		"code":                 {agent: "code", read: true},
		"general-purpose":      {agent: "general-purpose", read: true},
		"a grant opens more":   {agent: "explore", extra: message.ToolArgumentValues{"mcp_tools": []any{"docs:save_docs"}}, read: true, save: true},
		"a strict tool list":   {agent: "capped"},
		"--allowed-tools":      {agent: "explore", sandbox: []string{catToolRead, "Task"}},
		"--allowed-tools, MCP": {agent: "explore", sandbox: []string{catToolRead, "Task", "read_docs"}, read: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := &responsesServer{steps: []responsesStep{{Tool: "read_docs", Args: map[string]any{}}, {Text: "done"}}}
			setup := func(a *Agent) {
				a.allToolManagers = tool.NewCompositeToolManager(a.allToolManagers, newDocsTools())
				a.definitions[capped.Name] = capped
				a.confirm = func(context.Context, io.Writer, string) (bool, error) { return true, nil }
				a.SetAllowedToolsOverride(tc.sandbox)
			}
			args := message.ToolArgumentValues{"subagent_type": tc.agent}
			for k, v := range tc.extra {
				args[k] = v
			}
			runDirector(t, srv, t.TempDir(), setup, func(call callFunc) {
				wantText(t, "report", call("Task", task("look it up", args)), "done")
			})
			for tool, want := range map[string]bool{"read_docs": tc.read, "save_docs": tc.save} {
				if got := strings.Contains(srv.bodies[0], `"name":"`+tool+`"`); got != want {
					t.Errorf("%s offered = %v, want %v", tool, got, want)
				}
			}
			if got := strings.Contains(srv.bodies[1], "fn acquire_many"); got != tc.read {
				t.Errorf("read_docs answered = %v, want %v", got, tc.read)
			}
		})
	}
}
