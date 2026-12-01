package command

import (
	"context"
	"fmt"
	"strconv"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/xexec"
)

// StatusLineCommand is the hidden subcommand tmux runs for the status line, or
// with --actions <width> for the actions row.
const StatusLineCommand = "statusline"

// ActionsFlag asks StatusLine for the actions row instead of the PR bar.
const ActionsFlag = "--actions"

// StatusLine prints the session's PR bar, or actions row, in tmux style. It
// always exits 0 with one line, since tmux draws whatever a job prints.
func StatusLine(ctx context.Context, env Env, args []string) int {
	if len(args) == 3 && args[0] == ActionsFlag {
		if f, dir, err := loadTask(env, barSlug(args[2])); err == nil {
			// The row reads each repo's Dirty from withLocalWork, never Bar.Dirty.
			deps := env.PRStatusDeps()
			deps.SkipDirty = true
			width, _ := strconv.Atoi(args[1])
			_, actions := localActions(ctx, env, deps, taskOf(f, dir), false)
			fmt.Fprint(env.Stdout, render.ActionsLine(actions, keyHints(env), width, render.TmuxBar()))
		}
	} else if len(args) == 1 {
		if bar, err := sessionBar(ctx, env, args[0]); err == nil {
			bar.RenameKey = env.Cfg.RenameKey.First()
			fmt.Fprint(env.Stdout, render.PRBar(bar, render.TmuxBar()))
		}
	}
	fmt.Fprintln(env.Stdout)
	return ExitOK
}

// keyHints are the actions row's right side: each bound key, lazygit only when
// installed, help last since ActionsLine keeps the last hint and drops the rest
// from the right.
func keyHints(env Env) []render.KeyHint {
	cfg := env.Cfg
	lazygit := cfg.LazygitKey
	if _, err := env.LookPath(lazygitBinary); err != nil {
		lazygit = nil
	}
	var hints []render.KeyHint
	for _, h := range []struct {
		keys  config.TmuxKeys
		label string
	}{
		{cfg.TerminalKey, "term"},
		{cfg.FilesKey, "files"},
		{lazygit, "lazygit"},
		{cfg.PRKey, "PR"},
		{cfg.ActKey, "act"},
		{cfg.FlagKey, "later"},
		{cfg.HelpKey, "help"},
	} {
		if key := h.keys.First(); key != "" {
			hints = append(hints, render.KeyHint{Key: key, Label: h.label})
		}
	}
	return hints
}

// barSlug is a session's task, shell included, since SlugFromSession keeps the
// /shell suffix.
func barSlug(session string) string {
	if slug, ok := task.ShellSlug(session); ok {
		return slug
	}
	return task.SlugFromSession(session)
}

// sessionBar is the PR bar for a session's task, shared with the PR popup.
func sessionBar(ctx context.Context, env Env, session string) (prstatus.Bar, error) {
	slug := barSlug(session)
	f, dir, err := loadTask(env, slug)
	if err != nil {
		return prstatus.Bar{}, err
	}
	return prstatus.Load(ctx, env.PRStatusDeps(), taskOf(f, dir), false), nil
}

// localActions is t's PR bar with local work filled in, and the actions it calls for.
func localActions(ctx context.Context, env Env, deps prstatus.Deps, t task.Task, force bool) (prstatus.Bar, []render.Action) {
	bar := withLocalWork(ctx, env.Runner, t.File, prstatus.Load(ctx, deps, t, force))
	return bar, render.PRActions(bar, deps.Fetch != nil)
}

// withLocalWork fills Ahead and Dirty on repos with no PR, the only ones whose
// actions use them. An unreadable repo keeps zeros.
func withLocalWork(ctx context.Context, r xexec.Runner, f *task.File, bar prstatus.Bar) prstatus.Bar {
	for i, repo := range bar.Repos {
		if repo.PR.Number != 0 {
			continue
		}
		ref, _ := f.Repo(repo.Name)
		if s, err := git.Stat(ctx, r, ref.Worktree, f.Base); err == nil {
			bar.Repos[i].Ahead, bar.Repos[i].Dirty = s.AheadBase, !s.Clean()
		}
	}
	return bar
}

func taskOf(f *task.File, dir string) task.Task {
	return task.Task{File: f, Dir: dir, Slug: f.Slug, Provisioning: f.Provisioning()}
}
