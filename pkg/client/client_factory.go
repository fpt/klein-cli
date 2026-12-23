package client

import (
	"fmt"
	"os"

	"github.com/fpt/klein-cli/internal/config"
	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/client/anthropic"
	"github.com/fpt/klein-cli/pkg/client/gemini"
	"github.com/fpt/klein-cli/pkg/client/openai"
)

// NewLLMClient creates an LLM client based on settings. openai is the default:
// unknown backends are rejected by config.ValidateSettings before reaching here.
func NewLLMClient(settings config.LLMSettings) (domain.LLM, error) {
	switch settings.Backend {
	case "codex", "appserver":
	default:
		ep, err := endpointFor(settings)
		if err != nil {
			return nil, err
		}
		c, err := newDirectClient(settings, ep)
		if err != nil {
			return nil, err
		}
		if settings.Vision != nil && !*settings.Vision {
			if t, ok := c.(imageInputDisabler); ok {
				t.DisableImageInput()
			}
		}
		if settings.ContextWindow > 0 {
			if s, ok := c.(contextWindowSetter); ok {
				s.SetContextWindow(settings.ContextWindow)
			}
		}
		return c, nil
	}
	// These are whole-agent backends routed via internal/agentbackend; this
	// stub only satisfies domain.LLM for agent construction (Chat is never
	// called).
	return &agentStubLLM{backend: settings.Backend, model: settings.Model}, nil
}

// imageInputDisabler is implemented by every direct client's core: it makes the
// client replace images with a note (llm.vision = false).
type imageInputDisabler interface{ DisableImageInput() }

// contextWindowSetter is implemented by every direct client's core: it replaces
// the client's own context size (llm.context_window).
type contextWindowSetter interface{ SetContextWindow(tokens int) }

// endpointFor resolves where a direct client talks and with which key. A
// base_url from settings marks the endpoint isolated: the provider's own key
// variables are never read for it, so pointing klein at a local server cannot
// leak OPENAI_API_KEY there. api_key_env names the variable that holds the key
// for such a server (or overrides the provider's default variable).
func endpointFor(settings config.LLMSettings) (domain.LLMEndpoint, error) {
	ep := domain.LLMEndpoint{BaseURL: settings.BaseURL, Isolated: settings.BaseURL != ""}
	if name := settings.APIKeyEnv; name != "" {
		ep.APIKey = os.Getenv(name)
		if ep.APIKey == "" {
			return ep, fmt.Errorf("llm.api_key_env names %s, which is not set", name)
		}
	}
	return ep, nil
}

func newDirectClient(settings config.LLMSettings, ep domain.LLMEndpoint) (domain.LLM, error) {
	switch settings.Backend {
	case "anthropic", "claude":
		c, err := anthropic.NewAnthropicClientWithTokens(settings.Model, settings.MaxTokens, settings.Effort, ep)
		if err != nil {
			return nil, fmt.Errorf("create anthropic client: %w", err)
		}
		return c, nil
	case "gemini":
		c, err := gemini.NewGeminiClientWithTokens(settings.Model, settings.MaxTokens, settings.Effort, ep)
		if err != nil {
			return nil, fmt.Errorf("create gemini client: %w", err)
		}
		return c, nil
	default:
		c, err := openai.NewOpenAIClient(settings.Model, settings.MaxTokens, settings.Effort, ep)
		if err != nil {
			return nil, fmt.Errorf("create openai client: %w", err)
		}
		return c, nil
	}
}

// NewClientWithToolManager creates a tool calling client appropriate for the
// underlying LLM client. It ALWAYS returns a fresh wrapper built from the shared
// core (rather than mutating the passed-in client) so that distinct agents
// (e.g. a parent and a spawned sub-agent) get independent tool managers and do
// not clobber each other mid-run. Cross-call telemetry (token usage) lives on
// the shared core, so the original client still reports accurate usage.
func NewClientWithToolManager(client domain.LLM, toolManager domain.ToolManager) (domain.ToolCallingLLM, error) {
	// Build a fresh wrapper from the shared core based on the concrete type.
	switch c := client.(type) {
	case *anthropic.AnthropicClient:
		toolClient := anthropic.NewAnthropicClientFromCore(c.AnthropicCore)
		toolClient.SetToolManager(toolManager)
		return toolClient, nil
	case *openai.OpenAIClient:
		toolClient := openai.NewOpenAIClientFromCore(c.OpenAICore)
		toolClient.SetToolManager(toolManager)
		return toolClient, nil
	case *gemini.GeminiClient:
		toolClient := gemini.NewGeminiClientFromCore(c.GeminiCore)
		toolClient.SetToolManager(toolManager)
		return toolClient, nil
	}

	// Fallback: an unknown client that already supports tool calling. We cannot
	// clone it, so mutate in place (legacy behavior).
	if toolCallingClient, ok := client.(domain.ToolCallingLLM); ok {
		toolCallingClient.SetToolManager(toolManager)
		return toolCallingClient, nil
	}

	return nil, fmt.Errorf("unsupported client type for tool calling: %T", client)
}

// NewStructuredClient creates a structured client for the given type T and base LLM client
// Uses the most appropriate structured output method for each provider
func NewStructuredClient[T any](client domain.LLM) (domain.StructuredLLM[T], error) {
	// Check if the client already supports structured output
	if structuredClient, ok := client.(domain.StructuredLLM[T]); ok {
		return structuredClient, nil
	}

	// Determine the appropriate structured client based on the client type
	switch c := client.(type) {
	case *anthropic.AnthropicClient:
		// For Anthropic, use the generic tool calling-based structured client
		return NewToolCallingStructuredClient[T](c), nil
	case *openai.OpenAIClient:
		// For OpenAI, use the generic tool calling-based structured client
		return NewToolCallingStructuredClient[T](c), nil
	case *gemini.GeminiClient:
		// For Gemini, use native structured output with ResponseMIMEType and ResponseSchema
		return gemini.NewGeminiStructuredClient[T](c.GeminiCore), nil
	default:
		// For unknown clients, we cannot create a structured client
		return nil, fmt.Errorf("unsupported client type for structured output: %T", client)
	}
}
