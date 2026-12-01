package command

import (
	"context"
	"fmt"
	"os"

	"github.com/petersng/bosun/internal/tmux"
)

// LazygitCommand is the hidden subcommand the lazygit window runs.
const LazygitCommand = tmux.LazygitSubcommand

// lazygitBinary is the program the lazygit window runs.
const lazygitBinary = "lazygit"

const lazygitUsage = "usage: bosun lazygit [<task>]"

const lazygitMissing = "lazygit is not installed, see https://github.com/jesseduffield/lazygit#installation"

// Lazygit execs lazygit in the task's primary worktree, or says how to install it.
func Lazygit(ctx context.Context, env Env, args []string) int {
	f, _, code := popupTask(ctx, env, LazygitCommand, lazygitUsage, args)
	if code != ExitOK {
		return code
	}
	dir, err := f.ShellDir()
	if err != nil {
		fmt.Fprintf(env.Stderr, "bosun lazygit: %s: %v\n", f.Slug, err)
		return exitFor(err)
	}
	binary, err := env.LookPath(lazygitBinary)
	if err != nil {
		fmt.Fprintf(env.Stderr, "bosun lazygit: %s\n", lazygitMissing)
		return exitFor(missingTool(err))
	}
	if err := execve(binary, []string{lazygitBinary, "-p", dir}, os.Environ()); err != nil {
		fmt.Fprintf(env.Stderr, "bosun lazygit: %v\n", err)
		return ExitFailure
	}
	return ExitFailure // unreachable on success: Exec replaced this process
}
