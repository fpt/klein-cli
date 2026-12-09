package anthropic

import (
	"testing"

	"github.com/fpt/klein-cli/pkg/message"
)

func TestSplitLeadingSystem(t *testing.T) {
	t.Parallel()
	sys := func(s string) message.Message { return message.NewSystemMessage(s) }
	user := func(s string) message.Message { return message.NewChatMessage(message.MessageTypeUser, s) }
	asst := func(s string) message.Message { return message.NewChatMessage(message.MessageTypeAssistant, s) }

	t.Run("leading run is hoisted, later system messages stay inline", func(t *testing.T) {
		t.Parallel()
		system, rest := splitLeadingSystem([]message.Message{
			sys("role prompt"), sys("catalog"), user("hi"), asst("hello"), sys("situation"), user("next"),
		})
		if len(system) != 2 || system[0].Text != "role prompt" || system[1].Text != "catalog" {
			t.Fatalf("system = %+v", system)
		}
		if system[0].CacheControl.Type != "" || system[1].CacheControl.Type != "ephemeral" {
			t.Errorf("cache_control belongs on the last system block only: %+v", system)
		}
		if len(rest) != 4 || rest[0].Content() != "hi" || rest[2].Type() != message.MessageTypeSystem {
			t.Errorf("rest = %d messages, first %q", len(rest), rest[0].Content())
		}
	})

	for name, msgs := range map[string][]message.Message{
		"no system messages":          {user("hi")},
		"only system messages":        {sys("a"), sys("b")},
		"first other is not the user": {sys("a"), asst("hello")},
	} {
		t.Run(name+" leaves messages unchanged", func(t *testing.T) {
			t.Parallel()
			system, rest := splitLeadingSystem(msgs)
			if system != nil || len(rest) != len(msgs) {
				t.Errorf("system = %+v, rest = %d of %d", system, len(rest), len(msgs))
			}
		})
	}
}
