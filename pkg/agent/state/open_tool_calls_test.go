package state

import (
	"testing"

	"github.com/fpt/klein-cli/pkg/message"
)

func TestCloseOpenToolCalls(t *testing.T) {
	t.Parallel()
	s := NewMessageState()
	done := message.NewToolCallMessage("Read", message.ToolArgumentValues{"path": "a"})
	open := message.NewToolCallMessage("screenshot", message.ToolArgumentValues{"view": "front"})
	s.AddMessage(message.NewChatMessage(message.MessageTypeUser, "go"))
	s.AddMessage(done)
	s.AddMessage(message.NewToolResultMessage(done.ID(), "ok", ""))
	s.AddMessage(open) // Ctrl+C landed here

	if n := s.CloseOpenToolCalls("interrupted"); n != 1 {
		t.Fatalf("closed %d tool calls, want 1", n)
	}
	last, ok := s.GetLastMessage().(*message.ToolResultMessage)
	if !ok || last.ID() != open.ID() || last.Error != "interrupted" {
		t.Fatalf("last message = %#v, want an error result for the open call", s.GetLastMessage())
	}
	if n := s.CloseOpenToolCalls("interrupted"); n != 0 {
		t.Errorf("second call closed %d, want 0 (idempotent)", n)
	}
	if got := len(s.GetMessages()); got != 5 {
		t.Errorf("history has %d messages, want 5", got)
	}
}
