package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fpt/klein-cli/internal/infra"
	"github.com/fpt/klein-cli/pkg/agent/domain"
	"github.com/fpt/klein-cli/pkg/agent/state"
	pkgLogger "github.com/fpt/klein-cli/pkg/logger"
	"github.com/fpt/klein-cli/pkg/message"
)

// failingLLM fails every call: with errModel, or — when block is set — by
// waiting for the turn to be canceled, as a Ctrl+C mid-request does.
type failingLLM struct {
	mockAgentToolCallingLLM
	block bool
}

var errModel = errors.New("400 Bad Request")

func (f *failingLLM) fail(ctx context.Context) (message.Message, error) {
	if f.block {
		<-ctx.Done()
		return nil, fmt.Errorf("model call: %w", ctx.Err())
	}
	return nil, errModel
}

func (f *failingLLM) Chat(ctx context.Context, _ []message.Message, _ bool, _ chan<- string) (message.Message, error) {
	return f.fail(ctx)
}

func (f *failingLLM) ChatWithToolChoice(
	ctx context.Context, _ []message.Message, _ domain.ToolChoice, _ bool, _ chan<- string,
) (message.Message, error) {
	return f.fail(ctx)
}

// TestInvoke_SavesSessionWhenTurnDoesNotComplete: a failed or interrupted turn
// must still reach the session file, so quitting right after it keeps what the
// user typed (and any tool work done) for --continue.
func TestInvoke_SavesSessionWhenTurnDoesNotComplete(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		block bool
	}{{"model error", false}, {"ctrl-c", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "session.json")
			a := newTestAgent(t)
			a.llmClient = &failingLLM{block: tc.block}
			a.sharedState = state.NewMessageStateWithRepository(infra.NewMessageHistoryRepository(path))
			a.sessionFilePath = path
			a.logger = pkgLogger.NewComponentLogger("test")

			// A tool call from earlier in the turn that never got its result.
			open := message.NewToolCallMessage("screenshot", message.ToolArgumentValues{"view": "front"})
			a.sharedState.AddMessage(open)

			ctx, cancel := context.WithCancel(context.Background())
			if tc.block {
				cancel() // the user pressed Ctrl+C while the model was thinking
			}
			defer cancel()
			if _, err := a.Invoke(ctx, "remember this request", "code"); err == nil {
				t.Fatal("Invoke succeeded; want the turn to fail")
			}

			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("session file not written: %v", err)
			}
			if !strings.Contains(string(data), "remember this request") {
				t.Errorf("session file lacks the interrupted turn:\n%s", data)
			}
			if !strings.Contains(string(data), "interrupted: the turn ended") {
				t.Errorf("open tool call saved without a result:\n%s", data)
			}
		})
	}
}
