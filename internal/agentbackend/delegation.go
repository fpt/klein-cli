package agentbackend

import (
	"github.com/fpt/klein-cli/internal/config"
	"github.com/fpt/klein-cli/internal/tool"
	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/message"
)

// delegationHint replaces the message codex adds after klein's instructions,
// which says that earlier instructions to delegate no longer apply and that
// sub-agents need an explicit request. It is about codex's own sub-agents, but
// the model applies it to klein's workers too. The rule for codex's own stays:
// those run on the session's model.
const delegationHint = "The `Task` tool hands work to klein's workers. The user has set them up, " +
	"which is their request to delegate: use `Task` whenever your instructions on directing workers " +
	"call for it, without waiting to be asked. Do not spawn sub-agents with the collaboration tools " +
	"unless the user explicitly asks for that."

// delegationConfig is the codex thread configuration that lets the model use
// the agent's Task tool; nil when there is none, or the server is not codex.
func delegationConfig(settings *config.Settings, agentTools []domain.ToolManager) map[string]any {
	if settings.LLM.Backend != config.BackendCodex {
		return nil
	}
	for _, m := range agentTools {
		if _, ok := m.GetTools()[message.ToolName(tool.DirectorToolNames[0])]; ok {
			return map[string]any{
				"features": map[string]any{
					"multi_agent_v2": map[string]any{"multi_agent_mode_hint_text": delegationHint},
				},
			}
		}
	}
	return nil
}
