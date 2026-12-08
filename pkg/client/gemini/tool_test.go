package gemini

import (
	"bytes"
	"testing"

	"google.golang.org/genai"

	"github.com/fpt/klein-cli/pkg/message"
)

const (
	toolRead     = "Read"
	modelUnknown = "gemini-9-unknown"
	effortMax    = "max"
)

func TestGetGeminiModel(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"":                  modelGemini4Carbon,
		"carbon":            modelGemini4Carbon,
		"argon":             modelGemini4Argon,
		"neon":              modelGemini4Neon,
		"hydrogen":          modelGemini4Hydrogen,
		"gemini-4-argon":    modelGemini4Argon,
		"gemini-4-hydrogen": modelGemini4Hydrogen,
		modelUnknown:        modelUnknown, // passed through, never swapped
	}
	for in, want := range tests {
		if got := getGeminiModel(in); got != want {
			t.Errorf("getGeminiModel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGemini4Capabilities(t *testing.T) {
	t.Parallel()
	tests := map[string]int{
		modelGemini4Carbon:   32768,
		modelGemini4Neon:     65536,
		modelGemini4Hydrogen: 65536,
		modelGemini4Argon:    32768,
		modelUnknown:         32768,
	}
	for model, want := range tests {
		c := &GeminiClient{GeminiCore: &GeminiCore{model: model}}
		if !c.IsToolCapable() {
			t.Errorf("%s should be tool capable", model)
		}
		if got := getModelCapabilities(model).MaxTokens; got != want {
			t.Errorf("%s MaxTokens = %d, want %d", model, got, want)
		}
	}
}

func TestThinkingLevelFor(t *testing.T) {
	t.Parallel()
	tests := []struct {
		model, effort string
		want          genai.ThinkingLevel
	}{
		{modelGemini4Carbon, "", ""},
		{modelGemini4Carbon, "none", genai.ThinkingLevelLow},
		{modelGemini4Carbon, "minimal", genai.ThinkingLevelLow},
		{modelGemini4Carbon, "medium", genai.ThinkingLevelMedium},
		{modelGemini4Carbon, "high", genai.ThinkingLevelHigh},
		{modelGemini4Carbon, "xhigh", genai.ThinkingLevelHigh}, // no XHIGH on carbon
		{modelGemini4Argon, effortMax, genai.ThinkingLevelHigh},
		{modelGemini4Neon, "high", genai.ThinkingLevelHigh},
		{modelGemini4Neon, "xhigh", genai.ThinkingLevelXhigh},
		{modelGemini4Hydrogen, effortMax, genai.ThinkingLevelXhigh},
	}
	for _, tt := range tests {
		if got := thinkingLevelFor(tt.model, tt.effort); got != tt.want {
			t.Errorf("thinkingLevelFor(%q, %q) = %q, want %q", tt.model, tt.effort, got, tt.want)
		}
	}
}

func TestToolCallsFromPartsKeepsSignature(t *testing.T) {
	t.Parallel()
	sig := []byte{0x12, 0x59, 0x0a}
	parts := []*genai.Part{
		{Text: "thinking", Thought: true},
		{FunctionCall: &genai.FunctionCall{Name: toolRead, Args: map[string]any{"path": "a.go"}}, ThoughtSignature: sig},
	}
	call, ok := toolCallsFromParts(parts).(*message.ToolCallMessage)
	if !ok {
		t.Fatalf("expected a single ToolCallMessage")
	}

	contents, _ := convertMessagesToGemini([]message.Message{
		message.NewChatMessage(message.MessageTypeUser, "read a.go"),
		call,
		message.NewToolResultMessage(call.ID(), "package a", ""),
	})
	if len(contents) != 3 {
		t.Fatalf("got %d contents, want 3", len(contents))
	}
	fcPart := contents[1].Parts[0]
	if fcPart.FunctionCall == nil || fcPart.FunctionCall.Name != toolRead {
		t.Fatalf("expected a native Read functionCall part, got %+v", fcPart)
	}
	if !bytes.Equal(fcPart.ThoughtSignature, sig) {
		t.Errorf("signature = %v, want %v", fcPart.ThoughtSignature, sig)
	}
	fr := contents[2].Parts[0].FunctionResponse
	if fr == nil || fr.Name != toolRead || fr.Response["output"] != "package a" {
		t.Errorf("unexpected functionResponse %+v", fr)
	}
}

func TestConvertMessagesGroupsBatchAndAddsPlaceholder(t *testing.T) {
	t.Parallel()
	// Calls without signatures, e.g. restored from an old session
	a := message.NewToolCallMessage("LS", message.ToolArgumentValues{})
	b := message.NewToolCallMessage("Glob", message.ToolArgumentValues{"pattern": "*.go"})
	contents, _ := convertMessagesToGemini([]message.Message{
		message.NewChatMessage(message.MessageTypeUser, "look around"),
		a, b,
		message.NewToolResultMessage(a.ID(), "x", ""),
		message.NewToolResultMessage(b.ID(), "", "boom"),
	})
	if len(contents) != 3 {
		t.Fatalf("got %d contents, want 3 (user, model calls, user results)", len(contents))
	}
	calls, results := contents[1], contents[2]
	if len(calls.Parts) != 2 || len(results.Parts) != 2 {
		t.Fatalf("batch not grouped: %d calls, %d results", len(calls.Parts), len(results.Parts))
	}
	if !bytes.Equal(calls.Parts[0].ThoughtSignature, skipThoughtSignature) {
		t.Error("unsigned turn should carry the placeholder signature on its first call")
	}
	if len(calls.Parts[1].ThoughtSignature) != 0 {
		t.Error("only the first call of a turn gets a signature")
	}
	if results.Parts[1].FunctionResponse.Response["error"] != "boom" {
		t.Errorf("tool error not forwarded: %+v", results.Parts[1].FunctionResponse.Response)
	}
}

func TestThinkingConfig(t *testing.T) {
	t.Parallel()

	cases := map[string]genai.ThinkingLevel{
		"":        "",
		"none":    genai.ThinkingLevelLow,
		"minimal": genai.ThinkingLevelLow,
		"medium":  genai.ThinkingLevelMedium,
		effortMax: genai.ThinkingLevelHigh,
	}
	for effort, want := range cases {
		cfg := (&GeminiCore{effort: effort}).thinkingConfig(true)
		if cfg == nil || !cfg.IncludeThoughts || cfg.ThinkingLevel != want {
			t.Errorf("effort %q: got %+v, want level %q with thoughts", effort, cfg, want)
		}
	}
	if cfg := (&GeminiCore{}).thinkingConfig(false); cfg != nil {
		t.Errorf("no effort and no thoughts should set nothing, got %+v", cfg)
	}
}
