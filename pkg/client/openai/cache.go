package openai

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/responses"

	"github.com/fpt/klein-cli/pkg/message"
)

// promptCacheKey returns the prompt_cache_key for a request.
//
// OpenAI caches prompt prefixes automatically, but routes a request to a cache
// by a hash of its first tokens plus this key. Without a key, requests that
// share a long prefix can still land on different machines and miss. The key
// is the session ID when the caller set one; otherwise it is derived from the
// model and the system messages that open the conversation — the role prompt,
// which is the same for every turn of a session and for every session of the
// same role, so those requests are routed together. Conversations that open
// differently (a Task subagent with its own prompt) get a different key.
//
// The key is a hash, so neither the session ID nor prompt text is sent in it.
func (c *OpenAIClient) promptCacheKey(messages []message.Message) string {
	h := sha256.New()
	h.Write([]byte(c.model))
	h.Write([]byte{0})
	session := c.sessionID
	if session == "" {
		session = c.cacheOpts.SessionID
	}
	if session != "" {
		h.Write([]byte("session\x00" + session))
	} else {
		for _, m := range messages {
			if m.Type() != message.MessageTypeSystem {
				break
			}
			h.Write([]byte(m.Content()))
			h.Write([]byte{0})
		}
	}
	return "klein-" + hex.EncodeToString(h.Sum(nil))[:32]
}

// applyPromptCache sets the request's prompt cache key. OpenAI's prompt
// caching is always on and cannot be turned off per request, so there is
// nothing in ModelSideCacheOptions to honor beyond its session ID.
func (c *OpenAIClient) applyPromptCache(params *responses.ResponseNewParams, messages []message.Message) {
	params.PromptCacheKey = openai.String(c.promptCacheKey(messages))
}
