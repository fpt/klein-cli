package app

import (
	"context"
	"fmt"

	"github.com/manifoldco/promptui"

	"github.com/fpt/klein-cli/internal/console"
)

// runSelect shows a menu and returns the choice. The menu is taken down, with an
// error, when ctx ends.
func runSelect(ctx context.Context, menu promptui.Select) (int, string, error) {
	return selectWith(ctx, menu, false)
}

// runApproval is runSelect for a menu that authorizes something. Keys pressed
// before it appeared are dropped: Enter picks the highlighted item, so one typed
// ahead would answer a question nobody had read.
func runApproval(ctx context.Context, menu promptui.Select) (int, string, error) {
	return selectWith(ctx, menu, true)
}

func selectWith(ctx context.Context, menu promptui.Select, dropTyped bool) (int, string, error) {
	keys, err := console.Stdin().Lease(ctx)
	if err != nil {
		return 0, "", fmt.Errorf("waiting for the terminal: %w", err)
	}
	defer keys.Close()
	if dropTyped && !keys.Discard() {
		return 0, "", promptui.ErrInterrupt
	}
	menu.Stdin = keys
	return menu.Run() //nolint:wrapcheck // callers compare against promptui's errors
}
