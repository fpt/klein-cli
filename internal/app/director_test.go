package app

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fpt/klein-cli/internal/config"
	"github.com/fpt/klein-cli/internal/infra"
	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/agent/events"
	pkgLogger "github.com/fpt/klein-cli/pkg/logger"
)

const (
	directorHeading = "# Directing workers"
	directorRole    = "code"
	directorTask    = "Task"
	directorDone    = "done"
	directorLLM     = "openai"
	directorProfile = "local"
	directorThread  = "thread-1"
	directorPromptK = "prompt"
	directorTypeK   = "subagent_type"
)

// promptedBackend records the instructions a turn was given.
type promptedBackend struct{ instructions string }

func (b *promptedBackend) EnsureBackendProcess(
	context.Context, string, ...domain.ToolManager,
) (domain.BackendRunner, func(), error) {
	return b, func() {}, nil
}

func (b *promptedBackend) RunTurn(
	_ context.Context, _, _, instructions string, _ func(events.EventType, any),
) (string, string, error) {
	b.instructions = instructions
	return directorThread, directorDone, nil
}

// sharedPromptedBackend is one that many agents use.
type sharedPromptedBackend struct{ promptedBackend }

func (*sharedPromptedBackend) DropsAgentTools() bool { return true }

func TestDirectorPrompt_FollowsTheWorker(t *testing.T) {
	t.Parallel()
	withTask := []string{catToolRead, directorTask}
	for name, tc := range map[string]struct {
		role, profile string
		allowed       []string
		shared, want  bool
	}{
		"worker":                   {role: directorRole, profile: directorProfile, want: true},
		"any role":                 {role: "cad", profile: directorProfile, want: true},
		"no worker":                {role: directorRole},
		"role without Task":        {role: "game", profile: directorProfile},
		"allowed-tools without it": {role: directorRole, profile: directorProfile, allowed: []string{catToolRead}},
		"allowed-tools with it":    {role: directorRole, profile: directorProfile, allowed: withTask, want: true},
		"shared backend":           {role: directorRole, profile: directorProfile, shared: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			settings := config.GetDefaultSettings()
			settings.LLM = config.LLMSettings{Backend: config.BackendCodex}
			settings.Profiles = map[string]config.LLMSettings{
				directorProfile: {Backend: directorLLM, Model: "m", BaseURL: "http://localhost:1"},
			}
			settings.Subagent.Profile = tc.profile
			shared := &sharedPromptedBackend{}
			recorded, backend := &shared.promptedBackend, domain.AgentBackend(shared)
			if !tc.shared {
				backend = recorded
			}
			a, cleanup, err := NewAgentWithOptions(context.Background(), AgentOptions{
				Settings: settings, WorkingDir: t.TempDir(), Logger: pkgLogger.NewDefaultLogger(), Out: io.Discard,
				FsRepo: infra.NewOSFilesystemRepository(), AgentBackend: backend,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			if tc.allowed != nil {
				a.SetAllowedToolsOverride(tc.allowed)
			}
			if _, err := a.Invoke(context.Background(), "go", tc.role); err != nil {
				t.Fatal(err)
			}
			if recorded.instructions == "" {
				t.Fatal("the role's own prompt is missing")
			}
			if got := strings.Contains(recorded.instructions, directorHeading); got != tc.want {
				t.Errorf("told to direct = %v, want %v", got, tc.want)
			}
		})
	}
}

// klein's own loop gets the prompt and, without searching, the tools it names.
// Its workers get neither.
func TestDirectorPrompt_NativeLoop(t *testing.T) {
	t.Parallel()
	const reviewTool = `"name":"TaskDiff"`
	run := func(profile string) (session, worker string) {
		srv := &responsesServer{steps: []responsesStep{
			{Tool: directorTask, Args: map[string]any{directorTypeK: nameExplore, directorPromptK: "look"}},
			{Text: "report"},
			{Text: directorDone},
		}}
		ts := httptest.NewServer(srv)
		defer ts.Close()
		settings := config.GetDefaultSettings()
		settings.LLM = config.LLMSettings{Backend: directorLLM, Model: "big", BaseURL: ts.URL}
		settings.Profiles = map[string]config.LLMSettings{
			directorProfile: {Backend: directorLLM, Model: "small", BaseURL: ts.URL},
		}
		settings.Subagent.Profile = profile
		a, cleanup, err := NewAgentWithOptions(context.Background(), AgentOptions{
			Settings: settings, WorkingDir: t.TempDir(), Logger: pkgLogger.NewDefaultLogger(), Out: io.Discard,
			FsRepo: infra.NewOSFilesystemRepository(),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		if _, err := a.Invoke(context.Background(), "go", directorRole); err != nil {
			t.Fatal(err)
		}
		if len(srv.bodies) != 3 {
			t.Fatalf("%d requests, want 3", len(srv.bodies))
		}
		return srv.bodies[0], srv.bodies[1]
	}
	session, worker := run(directorProfile)
	if !strings.Contains(session, directorHeading) || !strings.Contains(session, reviewTool) {
		t.Error("the session was not set up to direct")
	}
	if strings.Contains(worker, directorHeading) || strings.Contains(worker, reviewTool) {
		t.Error("the worker was told to direct")
	}
	if session, _ = run(""); strings.Contains(session, directorHeading) || strings.Contains(session, reviewTool) {
		t.Error("a session without a worker was told to direct")
	}
}
