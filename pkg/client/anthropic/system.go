package anthropic

import (
	"github.com/anthropics/anthropic-sdk-go"

	"github.com/fpt/klein-cli/pkg/message"
)

// splitLeadingSystem moves the system messages that open the conversation into
// Anthropic's top-level system prompt, and returns the rest for the messages
// array.
//
// Only the leading run is moved. klein's history interleaves system messages
// with the conversation — a memory prompt or skill catalog re-injected when it
// changes, a per-iteration situation note — and their position is part of
// their meaning. Hoisting those too would reorder the context and, because the
// system prompt precedes the messages in the cache prefix, a changing one would
// invalidate the cache for the whole history. Later system messages therefore
// stay inline as before.
//
// The last system block carries cache_control so the cached prefix extends
// from the tool list through the system prompt. If the conversation holds
// nothing but system messages, or the first other message is not a user turn,
// nothing is moved.
func splitLeadingSystem(messages []message.Message) ([]anthropic.TextBlockParam, []message.Message) {
	n := 0
	for n < len(messages) && messages[n].Type() == message.MessageTypeSystem {
		n++
	}
	// Moving them must leave a conversation that still opens with a user turn,
	// which is what the inline "System:" user message gave the API before.
	if n == 0 || n == len(messages) || messages[n].Type() != message.MessageTypeUser {
		return nil, messages
	}
	system := make([]anthropic.TextBlockParam, 0, n)
	for _, m := range messages[:n] {
		if m.Content() == "" {
			continue // the API rejects an empty text block
		}
		system = append(system, anthropic.TextBlockParam{Text: m.Content()})
	}
	if len(system) > 0 {
		system[len(system)-1].CacheControl = anthropic.NewCacheControlEphemeralParam()
	}
	return system, messages[n:]
}
