package tool

import (
	"context"
	"fmt"
	"strings"

	"github.com/fpt/klein-cli/pkg/message"
)

// Names and arguments of the tools a director reviews a worker's changes with.
const (
	taskDiffTool    = "TaskDiff"
	taskResolveTool = "TaskResolve"

	argRunID      = "run_id"
	argWritePaths = "write_paths"
	argMCPTools   = "mcp_tools"
	argResume     = "resume"
	argBash       = "bash"

	decisionAccept = "accept"
	decisionRevert = "revert"
)

// DirectorToolNames are the tools a session works with its workers through.
var DirectorToolNames = []string{taskToolName, taskDiffTool, taskResolveTool}

// WorkerReviewCallbacks are implemented by the agent that owns the runs.
type WorkerReviewCallbacks struct {
	Diff    func(runID, path string, offset int) (string, error)
	Resolve func(runID string, accept bool, paths []string) (string, error)
}

// WorkerReviewToolManager provides TaskDiff and TaskResolve.
type WorkerReviewToolManager struct {
	tools map[message.ToolName]message.Tool
}

// NewWorkerReviewToolManager returns the review tools, backed by callbacks.
func NewWorkerReviewToolManager(cb WorkerReviewCallbacks) *WorkerReviewToolManager {
	m := &WorkerReviewToolManager{tools: make(map[message.ToolName]message.Tool)}
	m.RegisterTool(taskDiffTool,
		"Show what a Task run changed, as a unified diff. A long diff comes in pages; each says "+
			"which offset continues it. Read all of it before accepting.",
		[]message.ToolArgument{
			{Name: argRunID, Description: "The run, as named in its report (e.g. worker-1)", Required: true, Type: argTypeString},
			{Name: reviewArgPath, Description: "Only this file", Type: argTypeString},
			{Name: "offset", Description: "Line to continue from", Type: argTypeNumber},
		},
		func(_ context.Context, args message.ToolArgumentValues) (message.ToolResult, error) {
			id, _ := args[argRunID].(string)
			path, _ := args[reviewArgPath].(string)
			offset, _ := args["offset"].(float64)
			return reviewResult(cb.Diff(id, path, int(offset)))
		})
	m.RegisterTool(taskResolveTool,
		"Close the review of a Task run's changes. accept keeps them, and requires that you read the "+
			"diff with TaskDiff. revert restores the files. To ask for corrections instead, call Task "+
			"with resume.",
		[]message.ToolArgument{
			{Name: argRunID, Description: "The run, as named in its report", Required: true, Type: argTypeString},
			{
				Name: "decision", Description: "accept or revert", Required: true, Type: argTypeString,
				Properties: map[string]any{"enum": []string{decisionAccept, decisionRevert}},
			},
			{Name: "paths", Description: "Only these files; omit for all", Type: argTypeArray, Properties: stringItems()},
		},
		func(_ context.Context, args message.ToolArgumentValues) (message.ToolResult, error) {
			id, _ := args[argRunID].(string)
			decision, _ := args["decision"].(string)
			if decision != decisionAccept && decision != decisionRevert {
				return message.NewToolResultError(fmt.Sprintf("decision must be %q or %q", decisionAccept, decisionRevert)), nil
			}
			paths, err := stringList(args, "paths")
			if err != nil {
				return message.NewToolResultError(err.Error()), nil
			}
			return reviewResult(cb.Resolve(id, decision == decisionAccept, paths))
		})
	return m
}

func reviewResult(text string, err error) (message.ToolResult, error) {
	if err != nil {
		return message.NewToolResultError(err.Error()), nil
	}
	return message.NewToolResultText(text), nil
}

// GetTools returns both tools.
func (m *WorkerReviewToolManager) GetTools() map[message.ToolName]message.Tool { return m.tools }

// CallTool runs one of them.
func (m *WorkerReviewToolManager) CallTool(
	ctx context.Context, name message.ToolName, args message.ToolArgumentValues,
) (message.ToolResult, error) {
	t, ok := m.tools[name]
	if !ok {
		return message.NewToolResultError(fmt.Sprintf("tool '%s' not found", name)), nil
	}
	return t.Handler()(ctx, args)
}

// RegisterTool adds a tool.
func (m *WorkerReviewToolManager) RegisterTool(
	name message.ToolName, description message.ToolDescription, arguments []message.ToolArgument,
	handler func(ctx context.Context, args message.ToolArgumentValues) (message.ToolResult, error),
) {
	m.tools[name] = &genericTool{name: name, description: description, arguments: arguments, handler: handler}
}

// stringList reads an optional array of strings. A value of another shape is an
// error: read as "none", a malformed grant would look like a refusal, and a
// malformed file list would mean every file.
func stringList(args message.ToolArgumentValues, key string) ([]string, error) {
	switch v := args[key].(type) {
	case nil:
		return nil, nil
	case []string:
		return v, nil
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return nil, fmt.Errorf("%s must be an array of non-empty strings", key)
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("%s must be an array of strings", key)
	}
}
