package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/petersng/bosun/internal/autoname"
	"github.com/petersng/bosun/internal/task"
)

// printProgress writes one task.ProgressEvent to stderr, keeping stdout for
// New's confirmation line.
func printProgress(w io.Writer, ev task.ProgressEvent) {
	switch {
	case ev.Err != nil:
		fmt.Fprintf(w, "%s: %v\n", ev.Repo, ev.Err)
	case ev.Phase == task.PhaseSetupCommand:
		fmt.Fprintf(w, "%s $ %s\n", ev.Repo, ev.Command)
	case ev.Line != "":
		fmt.Fprintf(w, "%s %s: %s\n", ev.Repo, ev.Phase, ev.Line)
	default:
		fmt.Fprintf(w, "%s: %s\n", ev.Repo, ev.Phase)
	}
}

// New implements `bosun new <workspace> [slug]`, generating a slug when
// none is given. A failed setup hook exits 0 unless --strict-setup, since
// the worktrees are usable; a failed agent start is kept but exits 1.
func New(ctx context.Context, env Env, args []string) int {
	req := task.CreateRequest{}
	var attach, strictSetup bool
	var positional []string

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--no-setup":
			req.SkipSetup = true
		case a == "--strict-setup":
			strictSetup = true
		case a == "--fetch":
			req.Fetch = true
		case a == "--attach":
			attach = true
		case a == "--agent" || strings.HasPrefix(a, "--agent="):
			v, ok := flagValue(env.Stderr, "new", "--agent", a, args, &i)
			if !ok {
				return ExitUsage
			}
			req.Agent = v
		case a == "--prompt" || strings.HasPrefix(a, "--prompt="):
			v, ok := flagValue(env.Stderr, "new", "--prompt", a, args, &i)
			if !ok {
				return ExitUsage
			}
			req.Prompt = v
		case a == "--base" || strings.HasPrefix(a, "--base="):
			v, ok := flagValue(env.Stderr, "new", "--base", a, args, &i)
			if !ok {
				return ExitUsage
			}
			req.Base = v
		case strings.HasPrefix(a, "--"):
			fmt.Fprintf(env.Stderr, "bosun new: unknown flag %q\n", a)
			return ExitUsage
		default:
			positional = append(positional, a)
		}
	}
	if len(positional) < 1 || len(positional) > 2 {
		fmt.Fprintln(env.Stderr, "usage: bosun new <workspace> [slug] [--agent NAME] [--prompt TEXT] [--base REF] [--no-setup] [--strict-setup] [--fetch] [--attach]")
		return ExitUsage
	}
	req.Workspace = positional[0]
	if len(positional) == 2 {
		req.Slug = positional[1]
	}
	req.Attach = attach
	req.Progress = func(ev task.ProgressEvent) { printProgress(env.Stderr, ev) }

	next := autoname.NewGenerator(env.Now)
	generate := func() string { return next(req.Workspace) }
	f, err := task.CreateAuto(ctx, env.Deps(), req, generate)
	if f == nil {
		return reportCreateError(env, err)
	}
	if err != nil {
		fmt.Fprintf(env.Stderr, "bosun new: %v\n", err)
		fmt.Fprintf(env.Stderr, "bosun new: %s is kept with its worktrees but has no running agent; fix the cause, then run bosun restart %s\n",
			f.Slug, f.Slug)
	}

	setupFailed := f.Setup.State == task.SetupFailed
	if setupFailed {
		reportSetupFailure(env, "new", f)
	}
	if err != nil || (setupFailed && strictSetup) {
		return ExitFailure
	}
	fmt.Fprintf(env.Stdout, "created %s\n", f.Slug)
	if attach {
		return Attach(ctx, env, []string{f.Slug})
	}
	return ExitOK
}

// reportCreateError writes err to stderr with a remedy where one is needed, and
// returns its exitFor code.
func reportCreateError(env Env, err error) int {
	fmt.Fprintf(env.Stderr, "bosun new: %v\n", err)
	switch {
	case errors.Is(err, task.ErrUnknownWorkspace):
		// Discovery's errors are already reported: ResolveWorkspace returns the collision.
		sources, _ := task.WorkspaceNames(env.Deps())
		if len(sources) > 0 {
			sort.Strings(sources)
			fmt.Fprintf(env.Stderr, "available: %s\n", strings.Join(sources, ", "))
		} else {
			fmt.Fprintf(env.Stderr, "no workspaces or repos are available; declare a [[repo]] or set scan_roots in %s\n",
				env.Paths.Config)
		}
	case errors.Is(err, task.ErrBranchInUse):
		fmt.Fprintln(env.Stderr, "to find the worktree holding it: git -C <repo> worktree list")
	}
	return exitFor(err)
}

// Remove implements `bosun rm <task>`: ends the session, removes worktrees and
// deletes the task dir. --force skips the safety check, --delete-branch drops
// local branches. A shell's session name kills only that shell.
func Remove(ctx context.Context, env Env, args []string) int {
	var opts task.RemoveOptions
	var positional []string
	for _, a := range args {
		switch {
		case a == "--force":
			opts.Force = true
		case a == "--delete-branch":
			opts.DeleteBranch = true
		case strings.HasPrefix(a, "--"):
			fmt.Fprintf(env.Stderr, "bosun rm: unknown flag %q\n", a)
			return ExitUsage
		default:
			positional = append(positional, a)
		}
	}
	if len(positional) != 1 {
		fmt.Fprintln(env.Stderr, "usage: bosun rm <task> [--force] [--delete-branch]")
		return ExitUsage
	}
	opts.KillSession = env.Tmux.KillSession

	if slug, ok := task.ShellSlug(positional[0]); ok {
		if err := task.RemoveShell(ctx, env.Deps(), slug, opts); err != nil {
			return reportRemoveError(env, err)
		}
		fmt.Fprintf(env.Stdout, "killed %s\n", task.ShellSessionName(slug))
		return ExitOK
	}
	// Orphan rows are listed by session name, so accept that spelling too.
	slug := task.SlugFromSession(positional[0])

	removal, err := task.Remove(ctx, env.Deps(), slug, opts)
	for _, w := range removal.Warnings {
		fmt.Fprintf(env.Stderr, "bosun rm: %s\n", w)
	}
	if err != nil {
		return reportRemoveError(env, err)
	}
	fmt.Fprintf(env.Stdout, "removed %s: %d worktree(s)\n", slug, removal.WorktreesRemoved)
	if len(removal.KeptBranchRepos) > 0 {
		fmt.Fprintf(env.Stdout, "kept branch in %s: not created by bosun\n",
			strings.Join(removal.KeptBranchRepos, ", "))
	}
	return ExitOK
}

// reportRemoveError writes err to stderr with any --force hint and returns its
// exitFor code.
func reportRemoveError(env Env, err error) int {
	fmt.Fprintf(env.Stderr, "bosun rm: %v\n", err)
	if r, ok := task.AsRefusal(err); ok {
		fmt.Fprintln(env.Stderr, r.ForceHint())
	}
	return exitFor(err)
}
