package client

import (
	"testing"

	"github.com/fpt/klein-cli/internal/config"
	"github.com/fpt/klein-cli/pkg/agent/domain"
)

// llm.context_window reaches the client, and through it decides who compacts.
func TestContextWindow_FromSettings(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{config.DefaultBackend, "anthropic"} {
		for _, window := range []int{0, 32768} {
			c, err := NewLLMClient(config.LLMSettings{
				Backend: backend, Model: localModel, BaseURL: "http://localhost:1/v1", ContextWindow: window,
			})
			if err != nil {
				t.Fatal(err)
			}
			// The wrapper built per run shares the core, and is what ReAct asks.
			tooled, err := NewClientWithToolManager(c, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, llm := range []domain.LLM{c, tooled} {
				if got := llm.(domain.ConfiguredContextWindow).ConfiguredContextTokens(); got != window {
					t.Errorf("%s: configured = %d, want %d", backend, got, window)
				}
				if got := llm.(domain.ContextWindowProvider).MaxContextTokens(); window > 0 && got != window {
					t.Errorf("%s: MaxContextTokens = %d, want %d", backend, got, window)
				}
				if s, ok := llm.(domain.ServerSideCompactionLLM); ok && s.SupportsServerSideCompaction() != (window == 0) {
					t.Errorf("%s: window %d, server-side compaction = %v", backend, window, s.SupportsServerSideCompaction())
				}
			}
		}
	}
}
