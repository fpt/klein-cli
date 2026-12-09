package openai

import (
	"strings"
	"testing"

	"github.com/openai/openai-go/v3/responses"

	"github.com/fpt/klein-cli/pkg/message"
)

func TestPromptCacheKey(t *testing.T) {
	t.Parallel()
	client := func() *OpenAIClient { return &OpenAIClient{OpenAICore: &OpenAICore{model: ModelLuna}} }
	conv := func(system, user string) []message.Message {
		return []message.Message{message.NewSystemMessage(system), message.NewChatMessage(message.MessageTypeUser, user)}
	}

	a := client().promptCacheKey(conv("role A", "first question"))
	if !strings.HasPrefix(a, "klein-") || len(a) != len("klein-")+32 {
		t.Fatalf("key = %q", a)
	}
	if strings.Contains(a, "role") {
		t.Errorf("key leaks prompt text: %q", a)
	}
	// Same opening prompt, different turn → same key (routed to the same cache).
	if b := client().promptCacheKey(conv("role A", "another question")); b != a {
		t.Errorf("same prefix, different key: %q vs %q", a, b)
	}
	// A different opening prompt (e.g. a subagent) → a different key.
	if b := client().promptCacheKey(conv("role B", "first question")); b == a {
		t.Error("different prompts share a key")
	}
	// An explicit session ID takes over from the prompt.
	c := client()
	c.SetSessionID("s1")
	if b := c.promptCacheKey(conv("role A", "q")); b == a {
		t.Error("session ID ignored")
	}

	var params responses.ResponseNewParams
	client().applyPromptCache(&params, conv("role A", "q"))
	if params.PromptCacheKey.Value != a {
		t.Errorf("params key = %q, want %q", params.PromptCacheKey.Value, a)
	}
}
