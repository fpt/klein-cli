package openai

import (
	"testing"

	"github.com/fpt/klein-cli/pkg/agent/domain"
)

// TestGetOpenAIModel pins the model-name policy: an empty name selects the
// default (luna); any other name is used as given — listed or not — so an
// unknown one surfaces as an API error instead of silently running luna.
func TestGetOpenAIModel(t *testing.T) {
	t.Parallel()
	testCases := []struct {
		input    string
		expected string
	}{
		{ModelAstra, ModelAstra},
		{ModelLuna, ModelLuna},
		{ModelSol, ModelSol},
		{ModelSol61, ModelSol61},
		{ModelLuna + "-2026-09-01", ModelLuna + "-2026-09-01"}, // dated variant of an adopted model
		{ModelSol62, ModelSol62},
		{ModelAstra62, ModelAstra62},
		{ModelTerra61, ModelTerra61},
		// Unlisted → passed through, never swapped for the default.
		{"unknown-model", "unknown-model"},
		// Empty → default.
		{"", defaultModel},
	}

	for _, tc := range testCases {
		if result := getOpenAIModel(tc.input); result != tc.expected {
			t.Errorf("getOpenAIModel(%q) = %q, expected %q", tc.input, result, tc.expected)
		}
	}
}

func TestDefaultModelIsLuna(t *testing.T) {
	t.Parallel()
	if defaultModel != ModelLuna {
		t.Errorf("defaultModel = %q, want %q", defaultModel, ModelLuna)
	}
}

// TestGetModelCapabilities: the adopted models share one capability profile.
func TestGetModelCapabilities(t *testing.T) {
	t.Parallel()
	for _, model := range SupportedModels {
		caps := getModelCapabilities(model)

		if !caps.SupportsVision {
			t.Errorf("Model %s: expected vision support", model)
		}
		if !caps.SupportsToolCalling {
			t.Errorf("Model %s: expected tool calling support", model)
		}
		if !caps.SupportsStructured {
			t.Errorf("Model %s: expected structured output support", model)
		}
		if !caps.SupportsSystemPrompt {
			t.Errorf("Model %s: expected system prompt support", model)
		}
		if !caps.SupportsThinking {
			t.Errorf("Model %s: expected reasoning-effort support", model)
		}
		if caps.MaxTokens != 32768 {
			t.Errorf("Model %s max tokens: got %d, expected 32768", model, caps.MaxTokens)
		}
	}
}

func TestNewOpenAIClient_NoAPIKey(t *testing.T) {
	_, err := NewOpenAIClient(ModelLuna, 0, "", domain.LLMEndpoint{})
	if err == nil {
		t.Skip("OPENAI_API_KEY is set in environment, skipping test")
	}

	expectedErr := "OPENAI_API_KEY environment variable not set"
	if err.Error() != expectedErr {
		t.Errorf("Expected error %q, got %q", expectedErr, err.Error())
	}
}

func TestIsToolCapable(t *testing.T) {
	t.Parallel()
	core := &OpenAICore{model: ModelLuna}
	client := NewOpenAIClientFromCore(core)

	concreteClient, ok := client.(*OpenAIClient)
	if !ok {
		t.Fatal("Expected *OpenAIClient type")
	}
	if !concreteClient.IsToolCapable() {
		t.Errorf("Expected %s to support tool calling", ModelLuna)
	}
}

func TestSupportsVision(t *testing.T) {
	t.Parallel()
	core := &OpenAICore{model: ModelLuna}
	client, ok := NewOpenAIClientFromCore(core).(*OpenAIClient)
	if !ok {
		t.Fatal("Expected *OpenAIClient type")
	}
	if !client.SupportsVision() {
		t.Errorf("Expected %s to support vision", ModelLuna)
	}
}
