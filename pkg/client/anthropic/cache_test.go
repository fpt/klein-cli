package anthropic

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
)

// klein's InputTokens is the whole prompt; Anthropic reports the uncached
// part only, with cache reads and writes beside it.
func TestUsageFromCountsCachedTokensAsInput(t *testing.T) {
	t.Parallel()
	var u anthropic.Usage
	if err := json.Unmarshal([]byte(`{"input_tokens":234,"output_tokens":5,"cache_read_input_tokens":6319,"cache_creation_input_tokens":100}`), &u); err != nil {
		t.Fatal(err)
	}
	got := usageFrom(u)
	if got.InputTokens != 6653 || got.TotalTokens != 6658 || got.CachedTokens != 6319 || got.CacheCreationTokens != 100 || got.OutputTokens != 5 {
		t.Errorf("usage = %+v", got)
	}
	if got.CachedTokens > got.InputTokens {
		t.Error("CachedTokens must be a subset of InputTokens")
	}
}

// Every request caches the history; diagnostics are asked for once the same
// conversation has a previous response, and never against another one — not
// a subagent with its own prompt, not a sibling with the same prompt and a
// different task, not another session.
func TestApplyHistoryCaching(t *testing.T) {
	t.Parallel()
	c := &AnthropicCore{model: "claude-sonnet-5-5"}
	params := func(system, task string, later ...string) *anthropic.MessageNewParams {
		msgs := []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(task))}
		for _, m := range later {
			msgs = append(msgs, anthropic.NewAssistantMessage(anthropic.NewTextBlock(m)))
		}
		return &anthropic.MessageNewParams{Model: "claude-sonnet-5-5",
			System: []anthropic.TextBlockParam{{Text: system}}, Messages: msgs}
	}

	first := params("explore", "find the parser")
	c.applyHistoryCaching(first, "")
	if first.CacheControl.Type != "ephemeral" {
		t.Errorf("history not cached: %+v", first.CacheControl)
	}
	if first.Diagnostics.PreviousMessageID.Valid() {
		t.Error("first turn has no previous message to compare with")
	}
	c.noteResponse(first, "", &anthropic.Message{ID: "msg_1"})

	// The same conversation, a turn later.
	second := params("explore", "find the parser", "found it in parse.go")
	c.applyHistoryCaching(second, "")
	if second.Diagnostics.PreviousMessageID.Value != "msg_1" {
		t.Errorf("previous_message_id = %v, want msg_1", second.Diagnostics.PreviousMessageID)
	}

	for name, p := range map[string]struct {
		params  *anthropic.MessageNewParams
		session string
	}{
		"a subagent with its own prompt":                {params("plan", "find the parser"), ""},
		"a sibling with the same prompt, another task":  {params("explore", "find the lexer"), ""},
		"another session with the same prompt and task": {params("explore", "find the parser"), "s2"},
	} {
		c.applyHistoryCaching(p.params, p.session)
		if p.params.Diagnostics.PreviousMessageID.Valid() {
			t.Errorf("%s was compared with another conversation", name)
		}
	}
}

// A diagnosed miss is read without failing on any variant.
func TestNoteResponseReadsCacheMissReason(t *testing.T) {
	t.Parallel()
	var m anthropic.Message
	raw := `{"id":"msg_2","type":"message","role":"assistant","content":[],"model":"m","stop_reason":"end_turn",` +
		`"usage":{"input_tokens":1,"output_tokens":1},` +
		`"diagnostics":{"cache_miss_reason":{"type":"messages_changed","cache_missed_input_tokens":4200}}}`
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	if r, ok := m.Diagnostics.CacheMissReason.AsAny().(anthropic.CacheMissMessagesChanged); !ok || r.CacheMissedInputTokens != 4200 {
		t.Fatalf("reason = %+v", m.Diagnostics.CacheMissReason)
	}
	c := &AnthropicCore{}
	p := &anthropic.MessageNewParams{Model: "m"}
	c.noteResponse(p, "", &m) // must not panic; records the id
	if c.conversations.previous(conversationKey(p, "")) != "msg_2" {
		t.Error("response id not recorded")
	}
}

// The first request opts in with an explicit null (so the next one can be
// compared with it); later ones name the previous response.
func TestDiagnosticsOptInOnFirstRequest(t *testing.T) {
	t.Parallel()
	c := &AnthropicCore{model: "m"}
	p := &anthropic.MessageNewParams{Model: "m", Messages: []anthropic.MessageParam{
		anthropic.NewUserMessage(anthropic.NewTextBlock("hi"))}}
	c.applyHistoryCaching(p, "")
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"diagnostics":{"previous_message_id":null}`) {
		t.Errorf("first request does not opt in: %s", raw)
	}

	c.noteResponse(p, "", &anthropic.Message{ID: "msg_1"})
	p2 := &anthropic.MessageNewParams{Model: "m", Messages: p.Messages}
	c.applyHistoryCaching(p2, "")
	raw, _ = json.Marshal(p2)
	if !strings.Contains(string(raw), `"diagnostics":{"previous_message_id":"msg_1"}`) {
		t.Errorf("second request: %s", raw)
	}
}
