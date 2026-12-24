package app

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/manifoldco/promptui"

	"github.com/fpt/klein-cli/internal/console"
)

var (
	// errCancelledAtPrompt ends a turn whose prompt was left unanswered. A menu
	// reads Ctrl+C as a key, so no signal cancels the turn's context.
	errCancelledAtPrompt = errors.New("cancelled at the prompt")
	// errPromptWithdrawn means the turn ended first, so nothing was answered.
	errPromptWithdrawn = errors.New("the turn ended before an answer")
)

// endTurnKey is the context key for what cancels the turn a context belongs to.
type endTurnKey struct{}

// ask gives show the terminal to itself: the session's other output waits, and
// so do other prompts. show writes to w and must give up when ctx ends. What it
// collected counts only if ask returns nil. Ctrl+C ends the turn
// that ctx belongs to.
func (a *Agent) ask(ctx context.Context, show func(ctx context.Context, w io.Writer) error) error {
	asking, w := ctx, a.OutWriter()
	wanted := func() bool { return ctx.Err() == nil }
	if gate := a.outputGate(); gate != nil {
		held, release, ok := gate.Hold(ctx)
		if !ok {
			return errPromptWithdrawn
		}
		defer release()
		asking, wanted, w = held, release, gate.Terminal()
	}
	err := show(asking, w)
	if !wanted() {
		return errPromptWithdrawn
	}
	if errors.Is(err, promptui.ErrInterrupt) {
		if end, ok := ctx.Value(endTurnKey{}).(context.CancelCauseFunc); ok {
			end(errCancelledAtPrompt)
		}
	}
	return err
}

// runSelect shows a menu and returns the choice. The menu is taken down, with an
// error, when ctx ends.
func runSelect(ctx context.Context, menu promptui.Select) (int, string, error) {
	return selectWith(ctx, menu, false)
}

// runApproval is runSelect for a menu that comes up by itself. Keys pressed
// before it appeared are dropped: Enter picks the highlighted item, so one typed
// ahead would answer a question nobody had read.
func runApproval(ctx context.Context, menu promptui.Select) (int, string, error) {
	return selectWith(ctx, menu, true)
}

func selectWith(ctx context.Context, menu promptui.Select, dropTyped bool) (int, string, error) {
	keys, err := leaseKeys(ctx, dropTyped)
	if err != nil {
		return 0, "", err
	}
	defer keys.Close()
	menu.Stdin = keys
	return menu.Run() //nolint:wrapcheck // callers compare against promptui's errors
}

// runText asks for a line of text, dropping earlier keys as runApproval does.
func runText(ctx context.Context, field promptui.Prompt) (string, error) {
	keys, err := leaseKeys(ctx, true)
	if err != nil {
		return "", err
	}
	defer keys.Close()
	field.Stdin = keys
	return field.Run() //nolint:wrapcheck // callers compare against promptui's errors
}

func leaseKeys(ctx context.Context, dropTyped bool) (*console.Lease, error) {
	keys, err := console.Stdin().Lease(ctx)
	if err != nil {
		return nil, fmt.Errorf("waiting for the terminal: %w", err)
	}
	if dropTyped && !keys.Discard() {
		keys.Close()
		return nil, promptui.ErrInterrupt
	}
	return keys, nil
}
