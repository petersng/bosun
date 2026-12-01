package command

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/charmbracelet/x/term"

	"github.com/petersng/bosun/internal/task"
)

// popupTask loads a popup subcommand's task, reporting refusals under cmd and
// usage. code is ExitOK when f and dir are loaded.
func popupTask(ctx context.Context, env Env, cmd, usage string, args []string) (f *task.File, dir string, code int) {
	if len(args) > 1 || (len(args) == 1 && strings.HasPrefix(args[0], "-")) {
		fmt.Fprintln(env.Stderr, usage)
		return nil, "", ExitUsage
	}
	slug, found, err := popupSlug(ctx, env, args)
	if err != nil {
		fmt.Fprintf(env.Stderr, "bosun %s: %v\n", cmd, err)
		return nil, "", exitFor(err)
	}
	if !found {
		fmt.Fprintf(env.Stderr, "bosun %s: %s\n%s\n", cmd, noTaskOutside, usage)
		return nil, "", ExitUsage
	}
	f, dir, err = loadTask(env, slug)
	if err != nil {
		return nil, "", reportTaskError(env, cmd, err)
	}
	return f, dir, ExitOK
}

// noTaskOutside is why a popup command given no task has none outside tmux.
const noTaskOutside = "not inside tmux, so there is no task to show"

// popupSlug is the named task, else the popup's session. found is false when
// nothing names a task.
func popupSlug(ctx context.Context, env Env, args []string) (slug string, found bool, err error) {
	switch {
	case len(args) == 1:
		return barSlug(args[0]), true, nil
	case env.Tmux.IsInside(ctx, env.TmuxVar):
		slug, err = sessionSlug(ctx, env, noTaskOutside)
		return slug, err == nil, err
	}
	return "", false, nil
}

// waitForKey blocks for any key, so esc, q or the opening key close it. Off a
// terminal it waits for a line.
func waitForKey(env Env) {
	in, isFile := env.Stdin.(*os.File)
	if !env.StdinTTY || !isFile {
		waitForLine(env.Stdin)
		return
	}
	state, err := term.MakeRaw(in.Fd())
	if err != nil {
		waitForLine(env.Stdin)
		return
	}
	defer term.Restore(in.Fd(), state)
	// One read takes a whole key, escape sequences included.
	_, _ = in.Read(make([]byte, 16))
}

// holdForKey keeps a popup's output on screen until any key, esc included.
func holdForKey(env Env) {
	fmt.Fprintln(env.Stdout, "\n"+anyKeyPrompt)
	waitForKey(env)
}

// anyKeyPrompt is what holdForKey asks.
const anyKeyPrompt = "press any key to close"

// holdOpen keeps a popup's output on screen until enter.
func holdOpen(env Env) {
	fmt.Fprintln(env.Stdout)
	PromptClose(env.Stdout, env.Stdin)
}

// PromptClose asks on w for enter and waits for it on stdin, so a popup or
// tool window stays up after its command is done.
func PromptClose(w io.Writer, stdin io.Reader) {
	fmt.Fprintln(w, "press enter to close")
	waitForLine(stdin)
}

// waitForLine blocks until enter or the terminal goes away.
func waitForLine(stdin io.Reader) {
	if stdin == nil {
		return
	}
	_, _ = bufio.NewReader(stdin).ReadString('\n')
}
