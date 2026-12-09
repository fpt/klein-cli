package anthropic

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
)

// accFrom builds an accumulated message the way the API would send it.
func accFrom(t *testing.T, raw string) *anthropic.Message {
	t.Helper()
	var m anthropic.Message
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return &m
}

func TestCheckStopReason(t *testing.T) {
	t.Parallel()
	c := &AnthropicCore{maxTokens: 32000}
	textBlock := `[{"type":"text","text":"partial"}]`
	thinkingOnly := `[{"type":"thinking","thinking":"hmm","signature":"s"}]`
	toolBlock := `[{"type":"tool_use","id":"t1","name":"Write","input":{}}]`

	cases := []struct {
		name, raw string
		text      string
		toolCalls int
		wantErr   string // "" = no error
	}{
		{"end turn", `{"stop_reason":"end_turn","content":` + textBlock + `}`, "partial", 0, ""},
		{"refusal with details",
			`{"stop_reason":"refusal","stop_details":{"type":"refusal","category":"cyber","explanation":"not allowed"},"content":[]}`,
			"", 0, "category cyber): not allowed"},
		{"refusal without details", `{"stop_reason":"refusal","content":[]}`, "", 0, "declined to respond"},
		{"max_tokens mid tool call", `{"stop_reason":"max_tokens","content":` + toolBlock + `}`, "", 1, "arguments are incomplete"},
		{"max_tokens during thinking", `{"stop_reason":"max_tokens","content":` + thinkingOnly + `}`, "", 0, "max_tokens 32000"},
		{"max_tokens with text is usable", `{"stop_reason":"max_tokens","content":` + textBlock + `}`, "partial", 0, ""},
		{"context window", `{"stop_reason":"model_context_window_exceeded","content":[]}`, "", 0, "context window"},
		{"thinking only, end turn", `{"stop_reason":"end_turn","content":` + thinkingOnly + `}`, "", 0, ""},
		{"no content", `{"stop_reason":"end_turn","content":[]}`, "", 0, "stop reason: end_turn"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := c.checkStopReason(accFrom(t, tc.raw), tc.text, tc.toolCalls)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}
