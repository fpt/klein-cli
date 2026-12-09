package anthropic

import (
	"encoding/json"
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
// conversation has a previous response, and never against another one.
func TestApplyHistoryCaching(t *testing.T) {
	t.Parallel()
	c := &AnthropicCore{model: "claude-sonnet-5-5"}
	params := func(system string) *anthropic.MessageNewParams {
		return &anthropic.MessageNewParams{Model: "claude-sonnet-5-5", System: []anthropic.TextBlockParam{{Text: system}}}
	}

	first := params("parent")
	c.applyHistoryCaching(first)
	if first.CacheControl.Type != "ephemeral" {
		t.Errorf("history not cached: %+v", first.CacheControl)
	}
	if first.Diagnostics.PreviousMessageID.Valid() {
		t.Error("first turn has no previous message to compare with")
	}
	c.noteResponse(first, &anthropic.Message{ID: "msg_1"})

	second := params("parent")
	c.applyHistoryCaching(second)
	if second.Diagnostics.PreviousMessageID.Value != "msg_1" {
		t.Errorf("previous_message_id = %v, want msg_1", second.Diagnostics.PreviousMessageID)
	}

	sub := params("subagent")
	c.applyHistoryCaching(sub)
	if sub.Diagnostics.PreviousMessageID.Valid() {
		t.Error("a subagent was compared with its parent's conversation")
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
	c.noteResponse(p, &m) // must not panic; records the id
	if c.conversations.previous(conversationKey("m", nil)) != "msg_2" {
		t.Error("response id not recorded")
	}
}
