package command

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
)

// PRLinkCommand is the hidden subcommand the conf runs in the pr key's popup,
// taking a task or reading it from $TMUX, since popups expand no formats.
const PRLinkCommand = tmux.PRLinkSubcommand

const prLinkUsage = "usage: bosun pr-link [<task>]"

// BranchRow is one branch of the branches popup and the PRs recorded for it.
type BranchRow struct {
	Branch  string
	Current bool
	PRs     []task.RecordedPR
}

// BranchesMenu is the branches popup: the task's name, its branches with the
// current one first, and a failed PR refresh or task lookup as one line, ""
// when none.
type BranchesMenu struct {
	Name    string
	Rows    []BranchRow
	Warning string
}

// BranchSwitcher switches the task to branch. current is the branch the
// task's worktrees are now on, "" when a partial switch left them split. A
// non-nil err says why nothing or only some repos moved, or warns that the
// switch worked but syncing task.json did not.
type BranchSwitcher func(branch string) (current string, err error)

// BranchesPopup is what the branches picker shows and does. Refresh, nil for
// none, fetches the branches' PRs and returns the menu again. Switch is nil
// when there is no task to switch. Fitted is a popup sized to its box.
type BranchesPopup struct {
	Menu    BranchesMenu
	Refresh func() BranchesMenu
	Switch  BranchSwitcher
	Fitted  bool
}

// BranchesPicker shows the popup until closed, refreshing and switching from
// inside it so any failure shows in the box. A parameter since the TUI
// imports this package.
type BranchesPicker func(popup BranchesPopup) error

// PRLink runs the pr key's popup: it lists the task's branches, refreshes
// their PRs, and switches the task to each branch picked. Switch outcomes
// never change the exit code. In a fitted popup, which has no border, a
// failed task lookup shows in the picker too, since plain text there reads
// as the agent's pane. Other failures wait for enter, since the popup closes
// when the command exits.
func PRLink(ctx context.Context, env Env, args []string, pick BranchesPicker) int {
	fitted := len(args) > 0 && args[0] == tmux.PopupFittedFlag
	if fitted {
		args = args[1:]
	}
	code, shown := pickBranchToSwitch(ctx, env, args, pick, fitted)
	if code != ExitOK && !shown {
		holdOpen(env)
	}
	return code
}

// pickBranchToSwitch is PRLink up to the hold, reporting on stderr whatever
// the picker does not show. shown is a failure the picker already showed.
func pickBranchToSwitch(ctx context.Context, env Env, args []string, pick BranchesPicker, fitted bool) (code int, shown bool) {
	lookup := env
	var lookupErr strings.Builder
	if fitted {
		lookup.Stderr = &lookupErr
	}
	f, dir, code := popupTask(ctx, lookup, PRLinkCommand, prLinkUsage, args)
	if code != ExitOK {
		if !fitted {
			return code, false
		}
		name := strings.Join(args, " ")
		if err := pick(BranchesPopup{Menu: BranchesMenu{Name: name, Warning: oneLine(lookupErr.String())}, Fitted: true}); err != nil {
			fmt.Fprint(env.Stderr, lookupErr.String())
			fmt.Fprintf(env.Stderr, "bosun %s: %v\n", PRLinkCommand, err)
			return code, false
		}
		return code, true
	}
	err := pick(BranchesPopup{
		Menu: branchesMenu(f, task.ReadHistory(dir, f), ""),
		Refresh: func() BranchesMenu {
			history, warning := refreshBranchPRs(ctx, env, f, dir)
			return branchesMenu(f, history, warning)
		},
		Switch: func(branch string) (string, error) {
			synced, err := task.SwitchBranch(ctx, env.Deps(), dir, f, branch)
			if synced == nil {
				return f.Branch, err
			}
			for _, r := range f.Repos {
				prstatus.Invalidate(env.Paths.Cache, r.Worktree, branch, env.Now())
			}
			f = synced // a later pick switches from here
			if errors.Is(err, task.ErrSwitchPartial) {
				return "", err
			}
			return branch, err
		},
		Fitted: fitted,
	})
	if err != nil {
		fmt.Fprintf(env.Stderr, "bosun %s: %v\n", PRLinkCommand, err)
		return ExitFailure, false
	}
	return ExitOK, false
}

// BranchesPopupSizer is the width and height in cells a fitted branches
// popup needs to show menu.
type BranchesPopupSizer func(menu BranchesMenu) (width, height int)

const openBranchesUsage = "usage: bosun pr-link " + tmux.PopupOpenFlag + " <session> <client> [<client width> <client height>]"

// execProcess replaces this process, a variable so tests can stand in.
var execProcess = syscall.Exec

// OpenBranches is the pr key's run-shell step: it sizes the popup to the
// task's recorded branches, clamped to the client's size when given, and
// becomes tmux opening it on client, with the popup running pr-link fitted.
// Its PRs refresh inside the popup. A conf from before the client size passes
// only session and client.
func OpenBranches(ctx context.Context, env Env, args []string, size BranchesPopupSizer) int {
	if len(args) != 2 && len(args) != 4 {
		fmt.Fprintln(env.Stderr, openBranchesUsage)
		return ExitUsage
	}
	f, dir, code := popupTask(ctx, env, PRLinkCommand, openBranchesUsage, args[:1])
	if code != ExitOK {
		return code
	}
	width, height := size(branchesMenu(f, task.ReadHistory(dir, f), ""))
	return openFittedPopup(env, PRLinkCommand, args[1:], width, height, true, tmux.PopupFittedFlag, f.Slug)
}

// openFittedPopup becomes tmux opening a width by height popup on the client
// that client names, clamped to its size when client also gives one, running
// bosun cmd with args. It returns only on failure.
func openFittedPopup(env Env, cmd string, client []string, width, height int, borderless bool, args ...string) int {
	if len(client) == 3 {
		width, height = clampTo(width, client[1]), clampTo(height, client[2])
	}
	inner := slices.Concat([]string{env.Self}, env.Overrides(), []string{cmd}, args)
	path, err := exec.LookPath("tmux")
	if err == nil {
		argv := append([]string{"tmux"}, env.Tmux.PopupArgv(client[0], width, height, borderless, inner)...)
		err = execProcess(path, argv, os.Environ())
	}
	fmt.Fprintf(env.Stderr, "bosun %s: opening the popup: %v\n", cmd, err)
	return ExitFailure
}

// clampTo is n at most limit, a client dimension tmux passed; n when limit is not a positive number.
func clampTo(n int, limit string) int {
	if l, err := strconv.Atoi(limit); err == nil && l > 0 {
		return min(n, l)
	}
	return n
}

// branchesMenu lists h's branches for f, the current one first.
func branchesMenu(f *task.File, h task.History, warning string) BranchesMenu {
	menu := BranchesMenu{Name: task.DisplayName(f, f.Slug), Warning: warning}
	for _, e := range h.Ordered(f.Branch) {
		menu.Rows = append(menu.Rows, BranchRow{Branch: e.Name, Current: e.Name == f.Branch, PRs: e.PRs})
	}
	return menu
}

// branchPR is one PR GitHub reported for a branch, ready to record.
type branchPR struct {
	branch string
	pr     task.RecordedPR
}

// refreshBranchPRs asks GitHub, once per repo, for the PRs of every branch in
// the task's history and records what it finds. Beside it, it force-loads the
// current branch's PR bar, so the shared PR cache the bar and the dashboard
// read is fresh too. It returns the history and any failure as one line.
// pr_status off skips it.
func refreshBranchPRs(ctx context.Context, env Env, f *task.File, dir string) (task.History, string) {
	h := task.ReadHistory(dir, f)
	deps := env.PRStatusDeps()
	if deps.Fetch == nil {
		return h, ""
	}
	deps.SkipDirty = true
	client := gh.Client{Runner: env.GHRunner}
	branches := make([]string, len(h.Branches))
	for i, e := range h.Branches {
		branches[i] = e.Name
	}
	found := make([][]branchPR, len(f.Repos))
	errs := make([]error, len(f.Repos))
	var wg sync.WaitGroup
	wg.Go(func() { prstatus.Load(ctx, deps, taskOf(f, dir), true) })
	for i, r := range f.Repos {
		wg.Go(func() {
			prs, err := client.BranchPRs(ctx, r.Worktree, branches)
			if err != nil {
				if !errors.Is(err, gh.ErrNotGitHub) {
					errs[i] = fmt.Errorf("%s: %w", r.Name, err)
				}
				return
			}
			for _, b := range branches {
				pr, ok := prs[b]
				if !ok || !h.Holds(b, pr) && !pr.OwnedBy(git.BranchTip(ctx, env.Runner, r.Worktree, b)) {
					continue
				}
				if rec, ok := task.RecordedPRFrom(r.Name, pr); ok {
					found[i] = append(found[i], branchPR{b, rec})
				}
			}
		})
	}
	wg.Wait()
	all := slices.Concat(found...)
	now := env.Now()
	h, err := task.UpdateHistory(dir, f, func(h *task.History) bool {
		changed := false
		for _, p := range all {
			changed = h.RecordPR(p.branch, p.pr, now) || changed
		}
		return changed
	})
	return h, WarningLine(errors.Join(append(errs, err)...))
}

// WarningLine is err on one line, "" for nil.
func WarningLine(err error) string {
	if err == nil {
		return ""
	}
	return oneLine(err.Error())
}

// oneLine is s with its whitespace runs, newlines included, as single spaces.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
