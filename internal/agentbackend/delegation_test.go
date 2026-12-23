package agentbackend

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/fpt/klein-cli/internal/config"
	"github.com/fpt/klein-cli/internal/tool"
	"github.com/fpt/klein-cli/pkg/agent/domain"
)

func TestDelegationConfig(t *testing.T) {
	t.Parallel()
	task := []domain.ToolManager{tool.NewTaskAgentToolManager()}
	for name, tc := range map[string]struct {
		backend string
		tools   []domain.ToolManager
		want    bool
	}{
		"codex with workers":     {config.BackendCodex, task, true},
		"codex without workers":  {config.BackendCodex, nil, false},
		"another app-server":     {config.BackendAppServer, task, false},
		"codex with other tools": {config.BackendCodex, []domain.ToolManager{tool.NewCompositeToolManager()}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			settings := config.GetDefaultSettings()
			settings.LLM.Backend = tc.backend
			got, err := json.Marshal(delegationConfig(settings, tc.tools))
			if err != nil {
				t.Fatal(err)
			}
			// The key is codex's; a misspelled one would be ignored in silence.
			const key = `{"features":{"multi_agent_v2":{"multi_agent_mode_hint_text":`
			if strings.HasPrefix(string(got), key) != tc.want {
				t.Errorf("config = %s, want the hint: %v", got, tc.want)
			}
		})
	}
}
