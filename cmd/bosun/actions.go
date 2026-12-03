package main

import (
	"context"

	"github.com/petersng/bosun/internal/command"
	"github.com/petersng/bosun/internal/tui"
)

// runActions adapts command.Actions' picker and sizer callbacks to the plain
// handler shape, the popup asking the dashboard's color question.
func runActions(ctx context.Context, env command.Env, args []string) int {
	color := command.ColorEnabled(env)
	return command.Actions(ctx, env, args, func(menu command.ActionsMenu, fitted bool) (command.ActionItem, bool, error) {
		return tui.Actions(menu, color, fitted)
	}, tui.ActionsPopupSize)
}
