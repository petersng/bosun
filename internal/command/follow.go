package command

import (
	"context"
	"fmt"

	"github.com/petersng/bosun/internal/task"
)

// FollowRenderer shows one task's preview full screen and reports whether the
// user escalated to attach. A parameter since the TUI imports this package.
type FollowRenderer func(t task.Task) (attach bool, err error)

// Follow watches one task's live preview full screen, the same preview the
// dashboard uses.
func Follow(ctx context.Context, env Env, args []string, render FollowRenderer) int {
	slug, _, _, code := onlyTask(env, "follow", args)
	if code != ExitOK {
		return code
	}

	// A failed snapshot only makes status a guess; the renderer reports an
	// unreachable stream itself.
	t, err := task.ReconcileOne(ctx, env.Deps(), env.Panes(), slug)
	if err != nil {
		fmt.Fprintf(env.Stderr, "bosun follow: %v\n", err)
	}
	if render == nil {
		fmt.Fprintln(env.Stderr, "bosun follow: no preview renderer wired in")
		return ExitFailure
	}

	attach, err := render(t)
	if err != nil {
		fmt.Fprintf(env.Stderr, "bosun follow: %v\n", err)
		return ExitFailure
	}
	if attach {
		return Attach(ctx, env, args)
	}
	return ExitOK
}
