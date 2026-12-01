package command

import (
	"context"
	"fmt"

	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/tmux"
)

// PRRefreshCommand is the hidden subcommand the PR refresh key runs with its
// session's name.
const PRRefreshCommand = tmux.PRRefreshSubcommand

const prRefreshUsage = "usage: bosun pr-refresh <session>"

// PRRefresh fetches a session's task's pull requests from GitHub now, skipping
// the cache, so the bar the key redraws next shows them. It fails, which the
// key reports, when PR status is off or any repo's fetch failed.
func PRRefresh(ctx context.Context, env Env, args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(env.Stderr, prRefreshUsage)
		return ExitUsage
	}
	f, dir, err := loadTask(env, barSlug(args[0]))
	if err != nil {
		return reportTaskError(env, "pr-refresh", err)
	}
	deps := env.PRStatusDeps()
	if deps.Fetch == nil {
		fmt.Fprintln(env.Stderr, "bosun pr-refresh: PR status is off, or gh is not on PATH")
		return ExitFailure
	}
	bar := prstatus.Load(ctx, deps, taskOf(f, dir), true)
	if r, failed := bar.FailedRepo(); failed {
		fmt.Fprintf(env.Stderr, "bosun pr-refresh: %s: %s\n", r.Name, r.Err)
		return ExitFailure
	}
	return ExitOK
}
