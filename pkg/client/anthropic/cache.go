package anthropic

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"

	"github.com/anthropics/anthropic-sdk-go"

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
// parent, so a single "last id" would compare unrelated conversations and
// report misses that are not.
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

// conversationKey identifies a conversation by what opens it: the model and
// the system prompt. A subagent's prompt differs from its parent's, so the two
// are told apart; turns of one conversation share it.
func conversationKey(model anthropic.Model, system []anthropic.TextBlockParam) string {
	h := sha256.New()
	h.Write([]byte(model))
	for _, b := range system {
		h.Write([]byte{0})
		h.Write([]byte(b.Text))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// applyHistoryCaching turns on caching of the conversation history and, when
// this conversation has made a request before, cache-miss diagnostics against
// it.
func (c *AnthropicCore) applyHistoryCaching(params *anthropic.MessageNewParams) {
	params.CacheControl = anthropic.NewCacheControlEphemeralParam()
	if prev := c.conversations.previous(conversationKey(params.Model, params.System)); prev != "" {
		params.Diagnostics = anthropic.DiagnosticsParam{PreviousMessageID: anthropic.String(prev)}
	}
}

// noteResponse records the response as its conversation's latest and logs a
// cache miss the API diagnosed.
func (c *AnthropicCore) noteResponse(params *anthropic.MessageNewParams, acc *anthropic.Message) {
	c.conversations.record(conversationKey(params.Model, params.System), acc.ID)

	reason := acc.Diagnostics.CacheMissReason
	if !acc.Diagnostics.JSON.CacheMissReason.Valid() || reason.Type == "" {
		return // no diagnosis asked for, a cache hit, or still pending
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
