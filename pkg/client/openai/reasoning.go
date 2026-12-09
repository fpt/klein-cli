package openai

import (
	"encoding/json"

	"github.com/openai/openai-go/v3/responses"

	"github.com/fpt/klein-cli/pkg/message"
)

// Reasoning carry-over.
//
// A reasoning model's reasoning items are part of its turn: when the next
// request leaves them out, the model starts each step after a tool call
// without the reasoning that chose the call. klein's history has no place for
// them, so they ride on the message they came with, in metadata:
//
//   - reasoningItemsKey: the turn's reasoning output items, as the JSON array
//     the API returned (each with its encrypted_content).
//   - reasoningModelKey: the model that produced them.
//
// On the next request they are put back immediately before that message —
// before the turn's first function call, or before its text answer — which is
// where they stood in the model's output. Metadata is persisted with the
// session, so a resumed session keeps them too.
//
// The reasoning is requested encrypted (include reasoning.encrypted_content)
// so the round trip works whether or not the API stored the response; an item
// without encrypted content is not kept. Items are replayed only to the model
// that produced them: encrypted reasoning is meaningless to another one.
const (
	reasoningItemsKey = "openai_reasoning_items"
	reasoningModelKey = "openai_reasoning_model"
)

// reasoningItemsJSON returns the response's reasoning items that carry
// encrypted content, as a JSON array of the items exactly as returned, or ""
// when there are none.
func reasoningItemsJSON(resp *responses.Response) string {
	var raws []json.RawMessage
	for _, item := range resp.Output {
		if item.Type != "reasoning" {
			continue
		}
		r := item.AsReasoning()
		if r.EncryptedContent == "" || r.RawJSON() == "" {
			continue
		}
		raws = append(raws, json.RawMessage(r.RawJSON()))
	}
	if len(raws) == 0 {
		return ""
	}
	out, err := json.Marshal(raws)
	if err != nil {
		return ""
	}
	return string(out)
}

// metadataSetter is the part of a message that stores metadata.
type metadataSetter interface {
	SetMetadata(key string, value any)
}

// attachReasoning stores the response's reasoning items on msg, the message
// they precede in the model's output.
func (c *OpenAIClient) attachReasoning(msg message.Message, resp *responses.Response) {
	items := reasoningItemsJSON(resp)
	if items == "" {
		return
	}
	if m, ok := msg.(metadataSetter); ok {
		m.SetMetadata(reasoningItemsKey, items)
		m.SetMetadata(reasoningModelKey, c.model)
	}
}

// reasoningInputItems returns the reasoning items stored on msg, ready to be
// sent back, or nil when it carries none for this client's model.
func (c *OpenAIClient) reasoningInputItems(msg message.Message) []responses.ResponseInputItemUnionParam {
	md := msg.Metadata()
	raw, _ := md[reasoningItemsKey].(string)
	if raw == "" {
		return nil
	}
	if model, _ := md[reasoningModelKey].(string); model != c.model {
		return nil
	}
	var items []responses.ResponseReasoningItem
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		logger.Warn("Dropping unreadable stored reasoning items", "error", err)
		return nil
	}
	out := make([]responses.ResponseInputItemUnionParam, 0, len(items))
	for _, it := range items {
		p := it.ToParam()
		out = append(out, responses.ResponseInputItemUnionParam{OfReasoning: &p})
	}
	return out
}
