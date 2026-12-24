package react

import (
	"context"
	"errors"
	"testing"

	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/agent/events"
	"github.com/fpt/klein-cli/pkg/agent/state"
	"github.com/fpt/klein-cli/pkg/message"
)

// brokenStream is a model whose connection fails halfway through its answer.
type brokenStream struct{ domain.LLM }

func (brokenStream) Chat(ctx context.Context, _ []message.Message, _ bool, _ chan<- string) (message.Message, error) {
	message.StreamText(ctx, "Let me ")
	return nil, errors.New("connection lost")
}

func TestABrokenStreamStillEndsItsLine(t *testing.T) {
	t.Parallel()
	r, emitter := NewReAct(brokenStream{}, nil, state.NewMessageState(), noSituation{}, 3)
	defer r.Close()
	var shown string
	emitter.AddHandler(func(e events.AgentEvent) {
		if data, ok := e.Data.(events.TextChunkData); ok {
			shown += data.Content
		}
	})
	if _, err := r.Run(t.Context(), "hi"); err == nil {
		t.Fatal("no error")
	}
	if shown != "Let me \n" {
		t.Errorf("showed %q", shown)
	}
}

type noSituation struct{}

func (noSituation) InjectMessage(domain.State, int, int) {}
