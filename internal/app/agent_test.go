package app

import (
	"context"
	"testing"
	"time"

	"github.com/fpt/klein-cli/internal/infra"
	"github.com/fpt/klein-cli/internal/skill"
	"github.com/fpt/klein-cli/internal/tool"
	"github.com/fpt/klein-cli/pkg/agent/state"
	"github.com/fpt/klein-cli/pkg/message"
)

// mockAgentLLM is a simple mock for testing Agent
type mockAgentLLM struct{}

func (m *mockAgentLLM) Chat(ctx context.Context, messages []message.Message, enableThinking bool, thinkingChan chan<- string) (message.Message, error) {
	return message.NewChatMessage(message.MessageTypeAssistant, "mock response"), nil
}

func (m *mockAgentLLM) ModelID() string { return "mock-llm" }

// TestSkillBasedToolSelection tests that different skills get different tool managers
func TestSkillBasedToolSelection(t *testing.T) {
	workingDir := "/tmp/klein-agent-test"

	// Create tool managers
	taskManager := tool.NewInMemoryTaskToolManager()
	fsConfig := infra.DefaultFileSystemConfig(workingDir)
	fsRepo := infra.NewOSFilesystemRepository()
	filesystemManager := tool.NewFileSystemToolManager(fsRepo, fsConfig, workingDir)
	bashConfig := tool.BashConfig{WorkingDir: workingDir, MaxDuration: 120 * time.Second}
	bashManager := tool.NewBashToolManager(bashConfig)
	searchManager := tool.NewSearchToolManager(tool.SearchConfig{WorkingDir: workingDir})
	webManager := tool.NewWebToolManager()

	allManagers := tool.NewCompositeToolManager(taskManager, filesystemManager, bashManager, searchManager, webManager)

	// Create skills with different tool scopes
	skills := skill.DefinitionMap{
		"code": &skill.Definition{
			Name:    "code",
			Preload: nil, // all tools
			Content: "Code skill",
		},
		"readonly": &skill.Definition{
			Name:    "readonly",
			Preload: []string{"Read", "Glob", "Grep"},
			Content: "Read-only skill",
		},
	}

	agent := &Agent{
		llmClient:       &mockAgentLLM{},
		allToolManagers: allManagers,
		taskToolManager: taskManager,
		sharedState:     state.NewMessageState(),
		workingDir:      workingDir,
		definitions:     skills,
	}

	t.Run("code skill has all tools", func(t *testing.T) {
		codeSkill := agent.definitions["code"]
		toolManager := codeSkill.FilterTools(agent.allToolManagers)
		tools := toolManager.GetTools()

		// Should have tools from all managers
		requiredTools := []string{
			toolTaskCreate, catToolRead, toolWrite, toolBash,
			catToolGlob, "Grep", "WebFetch", "WebFetchBlock",
		}
		for _, toolName := range requiredTools {
			if _, exists := tools[message.ToolName(toolName)]; !exists {
				t.Errorf("code skill: expected tool '%s' but didn't find it", toolName)
			}
		}
	})

	t.Run("readonly skill has limited tools", func(t *testing.T) {
		readonlySkill := agent.definitions["readonly"]
		toolManager := readonlySkill.FilterTools(agent.allToolManagers)
		tools := toolManager.GetTools()

		if len(tools) != 3 {
			t.Errorf("readonly skill: expected 3 tools, got %d", len(tools))
		}

		// Should have Read, Glob, Grep
		for _, name := range []string{"Read", "Glob", "Grep"} {
			if _, exists := tools[message.ToolName(name)]; !exists {
				t.Errorf("readonly skill: expected tool '%s'", name)
			}
		}

		// Should NOT have Write, Bash, etc.
		for _, name := range []string{toolWrite, toolBash, toolTaskCreate} {
			if _, exists := tools[message.ToolName(name)]; exists {
				t.Errorf("readonly skill: should not have tool '%s'", name)
			}
		}
	})
}

// TestCompositeToolManager_Agent tests the composite tool manager functionality
func TestCompositeToolManager_Agent(t *testing.T) {
	testWorkDir := "/tmp/klein-composite-test"
	taskManager := tool.NewInMemoryTaskToolManager()
	fsConfig := infra.DefaultFileSystemConfig(".")
	fsRepo := infra.NewOSFilesystemRepository()
	fsManager := tool.NewFileSystemToolManager(fsRepo, fsConfig, testWorkDir)
	bashConfig := tool.BashConfig{WorkingDir: testWorkDir, MaxDuration: 120 * time.Second}
	bashManager := tool.NewBashToolManager(bashConfig)

	composite := tool.NewCompositeToolManager(taskManager, fsManager, bashManager)
	tools := composite.GetTools()

	if _, exists := tools[message.ToolName("Bash")]; !exists {
		t.Error("Expected to find Bash tool from bash manager")
	}
	if _, exists := tools[message.ToolName("Read")]; !exists {
		t.Error("Expected to find Read tool from filesystem manager")
	}
	if _, exists := tools[message.ToolName("TaskCreate")]; !exists {
		t.Error("Expected to find TodoWrite tool from todo manager")
	}
	if tool, exists := composite.GetTool(message.ToolName("Read")); !exists {
		t.Error("Expected to be able to get Read tool")
	} else if tool == nil {
		t.Error("Got nil tool when expecting Read")
	}
}
