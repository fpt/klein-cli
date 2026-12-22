package message

import (
	"strings"
	"testing"
)

const fakeImage = "aW1n" // base64 placeholder; never decoded

func TestWithoutImages(t *testing.T) {
	t.Parallel()

	plain := NewChatMessage(MessageTypeUser, "no pictures")
	user := NewChatMessageWithImages(MessageTypeUser, "what is this?", []string{fakeImage, fakeImage})
	user.SetMetadata("k", "v")
	tool := NewToolResultMessage("call_1", `{"view":"front"}`, "")
	tool.images = []string{fakeImage}
	in := []Message{plain, user, tool}

	out := WithoutImages(in)
	checkStripped(t, out, plain)

	if got := out[1].Content(); !strings.HasPrefix(got, "what is this?\n[2 image(s) omitted") {
		t.Errorf("user content = %q, want the text followed by the omission note", got)
	}
	if v, _ := out[1].Metadata()["k"]; v != "v" {
		t.Errorf("metadata lost: %v", out[1].Metadata())
	}
	tr, ok := out[2].(*ToolResultMessage)
	if !ok || tr.ID() != "call_1" || !strings.Contains(tr.Result, "[1 image(s) omitted") {
		t.Errorf("tool result = %#v, want same id with the note in Result", out[2])
	}
	// The input is untouched: the session keeps its images for a later model.
	if len(user.Images()) != 2 || len(tool.Images()) != 1 || tool.Result != `{"view":"front"}` {
		t.Errorf("WithoutImages modified its input")
	}
}

func checkStripped(t *testing.T, out []Message, plain Message) {
	t.Helper()
	if len(out) != 3 || out[0] != plain {
		t.Fatalf("messages without images must pass through unchanged")
	}
	for i, m := range out {
		if len(m.Images()) != 0 {
			t.Errorf("message %d still has %d image(s)", i, len(m.Images()))
		}
	}
}

func TestWithoutImages_NoImagesReturnsInput(t *testing.T) {
	t.Parallel()
	in := []Message{NewChatMessage(MessageTypeUser, "a"), NewChatMessage(MessageTypeAssistant, "b")}
	if out := WithoutImages(in); &out[0] != &in[0] {
		t.Error("WithoutImages copied a slice that had no images")
	}
}
