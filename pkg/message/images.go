package message

import "fmt"

// imagesOmittedNote stands in for images a model cannot take. It says plainly
// that the images were not seen: a text-only model handed only a mention of an
// image tends to describe one anyway.
const imagesOmittedNote = "[%d image(s) omitted: this model has no image input, so you cannot see them. " +
	"Do not guess what they show; work from the text, or say what you cannot check.]"

// WithoutImages returns msgs with image data removed, for a model that takes no
// image input (llm.vision = false). Each message that carried images is
// replaced by a shallow copy without them, its text marked with how many were
// dropped; everything else — ids, metadata such as reasoning items — is kept.
// msgs itself is not modified, and comes back as is when nothing had images.
func WithoutImages(msgs []Message) []Message {
	var out []Message
	for i, msg := range msgs {
		stripped, ok := withoutImages(msg)
		if !ok {
			if out != nil {
				out = append(out, msg)
			}
			continue
		}
		if out == nil {
			out = append(make([]Message, 0, len(msgs)), msgs[:i]...)
		}
		out = append(out, stripped)
	}
	if out == nil {
		return msgs
	}
	return out
}

func withoutImages(msg Message) (Message, bool) {
	switch m := msg.(type) {
	case *ToolResultMessage:
		if len(m.images) == 0 {
			return msg, false
		}
		cp := *m
		note := fmt.Sprintf(imagesOmittedNote, len(m.images))
		cp.images = nil
		cp.content = appendNote(cp.content, note)
		cp.Result = appendNote(cp.Result, note)
		return &cp, true
	case *ToolCallMessage:
		if len(m.images) == 0 {
			return msg, false
		}
		cp := *m
		cp.content = appendNote(cp.content, fmt.Sprintf(imagesOmittedNote, len(m.images)))
		cp.images = nil
		return &cp, true
	case *ChatMessage:
		if len(m.images) == 0 {
			return msg, false
		}
		cp := *m
		cp.content = appendNote(cp.content, fmt.Sprintf(imagesOmittedNote, len(m.images)))
		cp.images = nil
		return &cp, true
	}
	return msg, false
}

func appendNote(text, note string) string {
	if text == "" {
		return note
	}
	return text + "\n" + note
}
