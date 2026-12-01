package command

import (
	"context"
	"fmt"

	"github.com/petersng/bosun/internal/notify"
	"github.com/petersng/bosun/internal/tmux"
)

// FlagCommand is the hidden subcommand the flag key runs with its session's name.
const FlagCommand = tmux.FlagSubcommand

const flagUsage = "usage: bosun flag <session>"

// Flag marks a session's task as wanting attention, the same marker a bell
// leaves but silent, so the dashboard shows its ! until the user attaches again.
func Flag(_ context.Context, env Env, args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, flagUsage)
		return ExitUsage
	}
	slug := barSlug(args[0])
	if _, _, err := loadTask(env, slug); err != nil {
		return reportTaskError(env, "flag", err)
	}
	if err := notify.Flag(env.Paths.Bells, slug, env.Now()); err != nil {
		fmt.Fprintf(env.Stderr, "bosun: flagging %s: %v\n", slug, err)
		return ExitFailure
	}
	return ExitOK
}
