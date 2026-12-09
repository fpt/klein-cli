package anthropic

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sync"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/packages/param"

	pkgLogger "github.com/fpt/klein-cli/pkg/logger"
	"github.com/fpt/klein-cli/pkg/message"
)

// Prompt caching of the conversation.
//
// The tool list and the system prompt each carry an explicit cache_control
// breakpoint. applyHistoryCaching adds the top-level cache_control, which
// marks the last cacheable block of the request, so each turn writes the whole
// conversation so far to the cache and the next turn reads it back instead of
// paying full price for the history again. That is three of the four allowed
// breakpoints.
//
// It also asks for cache-miss diagnostics: given the id of this conversation's
// previous response, the API reports why the cached prefix could not be reused
// (tools changed, system changed, messages changed, …). That is how a change
// that silently defeats the cache — a tool list reordered by a ToolSearch
// load, a prompt that changes every turn — shows up. The reason is logged at
// debug level.

// conversations remembers the last response id per conversation, so a request
// is compared with the previous request of the same conversation. The core is
// shared by every wrapper, including subagents running alongside their
// parent and each other, so a single "last id" — or one per prompt — would
// compare unrelated conversations and report misses that are not.
type conversations struct {
	mu   sync.Mutex
	last map[string]string // conversation key → previous response id
}

func (c *conversations) previous(key string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last[key]
}

func (c *conversations) record(key, id string) {
	if id == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last == nil {
		c.last = make(map[string]string)
	}
	c.last[key] = id
}

// conversationKey identifies a conversation by what opens it: the model, the
// system prompt, and the first message — plus the session ID when the caller
// set one. Turns of one conversation share all of these. The first message is
// what tells apart conversations that share a prompt: a subagent from its
// parent, and above all several subagents of one type running side by side
// (an explore fan-out), whose prompts are identical and whose tasks are not.
func conversationKey(params *anthropic.MessageNewParams, sessionID string) string {
	h := sha256.New()
	h.Write([]byte(params.Model))
	h.Write([]byte{0})
	h.Write([]byte(sessionID))
	for _, b := range params.System {
		h.Write([]byte{0})
		h.Write([]byte(b.Text))
	}
	if len(params.Messages) > 0 {
		if first, err := json.Marshal(params.Messages[0]); err == nil {
			h.Write([]byte{0})
			h.Write(first)
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// applyHistoryCaching turns on caching of the conversation history and asks
// for cache-miss diagnostics: against this conversation's previous response
// when there is one, and with an explicit null on its first request. The null
// is the opt-in — the API documents it for the first turn — and it is what
// lets the next request look this response up: without it, the second request
// of every conversation came back "previous_message_not_found" (#173).
func (c *AnthropicCore) applyHistoryCaching(params *anthropic.MessageNewParams, sessionID string) {
	params.CacheControl = anthropic.NewCacheControlEphemeralParam()
	prevID := param.Null[string]()
	if prev := c.conversations.previous(conversationKey(params, sessionID)); prev != "" {
		prevID = anthropic.String(prev)
	}
	params.Diagnostics = anthropic.DiagnosticsParam{PreviousMessageID: prevID}
}

// noteResponse records the response as its conversation's latest and logs a
// cache miss the API diagnosed.
func (c *AnthropicCore) noteResponse(params *anthropic.MessageNewParams, sessionID string, acc *anthropic.Message) {
	c.conversations.record(conversationKey(params, sessionID), acc.ID)

	reason := acc.Diagnostics.CacheMissReason
	if !acc.Diagnostics.JSON.CacheMissReason.Valid() || reason.Type == "" {
		return // no diagnosis asked for, a cache hit, or still pending
	}
	switch reason.Type {
	case "previous_message_not_found", "unavailable":
		// No comparison was made, so nothing is known about the cache: not a
		// miss. (A process restart, or a response the API no longer keeps.)
		anthropicLogger.DebugWithIntention(pkgLogger.IntentionStatistics,
			"Anthropic cache diagnosis unavailable", "reason", reason.Type, "model", c.model)
		return
	}
	args := []any{"reason", reason.Type, "model", c.model}
	if r, ok := reason.AsAny().(anthropic.CacheMissMessagesChanged); ok {
		args = append(args, "missed_input_tokens", r.CacheMissedInputTokens)
	}
	anthropicLogger.DebugWithIntention(pkgLogger.IntentionStatistics, "Anthropic prompt cache miss", args...)
}

// usageFrom converts the API's usage into klein's, where InputTokens is the
// whole prompt. Anthropic's input_tokens counts only the uncached part, with
// cache reads and writes reported beside it; klein's TokenUsage, like OpenAI's
// and Gemini's, counts them inside InputTokens (CachedTokens is a subset).
// Without this, compaction would read the uncached remainder as the context
// size — a few hundred tokens once the history is cached — and never compact.
func usageFrom(u anthropic.Usage) message.TokenUsage {
	input := int(u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens)
	return message.TokenUsage{
		InputTokens:         input,
		OutputTokens:        int(u.OutputTokens),
		TotalTokens:         input + int(u.OutputTokens),
		CachedTokens:        int(u.CacheReadInputTokens),
		CacheCreationTokens: int(u.CacheCreationInputTokens),
	}
}
