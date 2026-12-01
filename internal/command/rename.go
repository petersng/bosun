package command

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
)

// RenameCommand is the hidden subcommand the conf runs in a popup. With no task
// it uses $TMUX's session, since tmux expands no formats in popup commands.
const RenameCommand = tmux.RenameSubcommand

const renameUsage = "usage: bosun rename [<task> [<name>]]"

// Rename sets a task's display name, shown in place of its slug. With no name
// given it prompts, as the popup does.
func Rename(ctx context.Context, env Env, args []string) int {
	if !renameArgsFit(args) {
		fmt.Fprintln(env.Stderr, renameUsage)
		return ExitUsage
	}
	if err := rename(ctx, env, args); err != nil {
		return reportTaskError(env, "rename", err)
	}
	return ExitOK
}

// renameArgsFit reports whether args are at most a task and a name, no flags.
func renameArgsFit(args []string) bool {
	if len(args) > 2 {
		return false
	}
	for _, a := range args {
		if strings.HasPrefix(a, "--") {
			return false
		}
	}
	return true
}

func rename(ctx context.Context, env Env, args []string) error {
	slug, name, ask, err := renameArgs(ctx, env, args)
	if err != nil {
		return err
	}
	f, dir, err := loadTask(env, slug)
	if err != nil {
		return err
	}
	if ask {
		var dismiss bool
		if name, dismiss, err = askName(env, slug, f); err != nil {
			return err
		}
		if dismiss {
			if _, err := task.DismissSuggestion(dir); err != nil {
				return err
			}
			fmt.Fprintf(env.Stdout, "kept the name of %s, dismissing %q\n", slug, f.SuggestedName)
			return nil
		}
	}
	renamed, err := task.Rename(dir, name)
	if err != nil {
		return err
	}
	if renamed.Name == "" {
		fmt.Fprintf(env.Stdout, "cleared the name of %s\n", slug)
		return nil
	}
	fmt.Fprintf(env.Stdout, "named %s %q\n", slug, renamed.Name)
	return nil
}

// renameArgs resolves the task and name. No task means the attached session's;
// no name means ask.
func renameArgs(ctx context.Context, env Env, args []string) (slug, name string, ask bool, err error) {
	switch len(args) {
	case 0:
		slug, err = sessionSlug(ctx, env, "not inside tmux, so there is no task to name, "+renameUsage)
		return slug, "", true, err
	case 1:
		return barSlug(args[0]), "", true, nil
	}
	return barSlug(args[0]), args[1], false, nil
}

// sessionSlug is the attached client's task; a shell names its own task.
// notInside is the error outside tmux.
func sessionSlug(ctx context.Context, env Env, notInside string) (string, error) {
	target, ok := tmux.TargetFromVar(env.TmuxVar)
	if !ok {
		return "", errors.New(notInside)
	}
	session, err := env.Tmux.SessionName(ctx, target)
	if err != nil {
		return "", err
	}
	return barSlug(session), nil
}

// Answers offered beside a suggestion: keep the label, or clear the name.
const (
	keepAnswer  = "-"
	clearAnswer = "."
)

// askName prints the current name, since a popup cannot prefill, and reads the
// new one. With a suggestion, an empty line takes it, keepAnswer dismisses it
// and clearAnswer clears the name.
func askName(env Env, slug string, f *task.File) (name string, dismiss bool, err error) {
	current, suggested := task.DisplayName(f, slug), f.SuggestedName
	if suggested == "" {
		fmt.Fprintf(env.Stdout, "task: %s\nnow:  %s\n\nname (empty clears it): ", slug, current)
	} else {
		fmt.Fprintf(env.Stdout, "task: %s\nnow:  %s\nsuggested: %s\n\n"+
			"name (enter takes the suggestion, %s keeps the current one, %s clears it): ",
			slug, current, suggested, keepAnswer, clearAnswer)
	}
	if env.Stdin == nil {
		return "", false, fmt.Errorf("nothing to read a name from")
	}
	line, err := bufio.NewReader(env.Stdin).ReadString('\n')
	if line == "" && err != nil {
		return "", false, fmt.Errorf("no name was typed")
	}
	if suggested == "" {
		return line, false, nil
	}
	switch strings.TrimSpace(line) {
	case "":
		return suggested, false, nil
	case keepAnswer:
		return "", true, nil
	case clearAnswer:
		return "", false, nil
	}
	return line, false, nil
}
