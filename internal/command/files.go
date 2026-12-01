package command

import (
	"context"
	"fmt"

	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
)

// FilesCommand is the hidden subcommand the files popup runs.
const FilesCommand = tmux.FilesSubcommand

const filesUsage = "usage: bosun files [<task>]"

// FilesRenderer runs the files list for one task. A parameter since the TUI
// imports this package.
type FilesRenderer func(t task.Task) error

// Files lists a task's changed files in the window the files key opens.
func Files(ctx context.Context, env Env, args []string, render FilesRenderer) int {
	f, dir, code := popupTask(ctx, env, FilesCommand, filesUsage, args)
	if code != ExitOK {
		return code
	}
	if err := render(taskOf(f, dir)); err != nil {
		fmt.Fprintf(env.Stderr, "bosun files: %v\n", err)
		return ExitFailure
	}
	return ExitOK
}
