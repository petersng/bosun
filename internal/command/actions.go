package command

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
)

// ActionsCommand is the hidden subcommand the act key's popup runs.
const ActionsCommand = tmux.ActionsSubcommand

const actionsUsage = "usage: bosun actions [<task>]"

// ActionItem is one row of the actions popup. Confirm is the question asked
// before an action that changes GitHub runs, "" when it runs at once.
type ActionItem struct {
	render.Action
	Confirm string
}

// ActionsMenu is the task's PR bar and the actions it calls for, hint-only ones included.
type ActionsMenu struct {
	Bar   prstatus.Bar
	Items []ActionItem
}

// Sole is the index of menu's only runnable item, ok false for none or several.
func (m ActionsMenu) Sole() (i int, ok bool) {
	i = -1
	for j, it := range m.Items {
		if !it.Runnable() {
			continue
		}
		if i >= 0 {
			return -1, false
		}
		i = j
	}
	return i, i >= 0
}

// ActionsPicker shows menu and returns the picked item, already confirmed. ok
// is false when closed without one. fitted is a popup sized by an
// ActionsPopupSizer. A parameter since the TUI imports this package.
type ActionsPicker func(menu ActionsMenu, fitted bool) (item ActionItem, ok bool, err error)

// menuPicker is an ActionsPicker told whether its popup is fitted.
type menuPicker func(menu ActionsMenu) (item ActionItem, ok bool, err error)

// ActionsPopupSizer is the width and height in cells a fitted actions popup
// needs to show menu.
type ActionsPopupSizer func(menu ActionsMenu) (width, height int)

const openActionsUsage = "usage: bosun actions " + tmux.PopupOpenFlag + " <session> <client> [<client width> <client height>]"

// Actions runs the act key's popup, running the action picked. A failure
// returns non-zero, since dispatch holds failed popups open. With
// tmux.ActionsDirectFlag and a task it runs without a screen instead, as the
// act key does before deciding to open the popup at all. With
// tmux.PopupOpenFlag it opens a popup fitted to the menu, which runs Actions
// with tmux.PopupFittedFlag.
func Actions(ctx context.Context, env Env, args []string, pick ActionsPicker, size ActionsPopupSizer) int {
	switch {
	case len(args) == 2 && args[0] == tmux.ActionsDirectFlag:
		return runActionDirect(ctx, env, args[1:], liveActionEffects(env, false))
	case len(args) > 0 && args[0] == tmux.PopupOpenFlag:
		return openActions(ctx, env, args[1:], liveActionEffects(env, false), size)
	}
	fitted := len(args) > 0 && args[0] == tmux.PopupFittedFlag
	if fitted {
		args = args[1:]
	}
	return runActionsPopup(ctx, env, args, func(menu ActionsMenu) (ActionItem, bool, error) {
		return pick(menu, fitted)
	}, liveActionEffects(env, true))
}

// openActions is the act key's run-shell step: it sizes the popup to the
// task's cached menu, clamped to the client's size when given, and becomes
// tmux opening it on client. The popup fetches the PR status afresh.
func openActions(ctx context.Context, env Env, args []string, fx actionEffects, size ActionsPopupSizer) int {
	if len(args) != 2 && len(args) != 4 {
		fmt.Fprintln(env.Stderr, openActionsUsage)
		return ExitUsage
	}
	t, menu, code := loadActions(ctx, env, args[:1], fx)
	if code != ExitOK {
		return code
	}
	width, height := size(menu)
	return openFittedPopup(env, ActionsCommand, args[1:], width, height, true, tmux.PopupFittedFlag, t.slug)
}

// actionEffects is every external effect an action has, swapped out by tests.
type actionEffects struct {
	menu       func(ctx context.Context, t task.Task) (prstatus.Bar, []render.Action)
	typeText   func(ctx context.Context, session, text string) (bool, error)
	pressEnter func(ctx context.Context, session string) (bool, error)
	merge      func(ctx context.Context, dir string, number int, method, head string) error
	ready      func(ctx context.Context, dir string, number int) error
	openPR     func(ctx context.Context, slug string) error
	invalidate func(worktree, branch string)
}

// liveActionEffects wires the real effects. force fetches the PR status
// afresh, so the popup never offers a merge off a cached state; the act key's
// screenless try reads the cache so the key answers at once.
func liveActionEffects(env Env, force bool) actionEffects {
	deps := env.PRStatusDeps()
	client := gh.Client{Runner: env.GHRunner}
	return actionEffects{
		menu: func(ctx context.Context, t task.Task) (prstatus.Bar, []render.Action) {
			return localActions(ctx, env, deps, t, force)
		},
		typeText:   env.Tmux.TypeLiteral,
		pressEnter: env.Tmux.PressEnter,
		merge:      client.Merge,
		ready:      client.Ready,
		openPR: func(ctx context.Context, slug string) error {
			if PR(ctx, env, []string{slug}) != ExitOK {
				return errors.New("bosun pr failed")
			}
			return nil
		},
		invalidate: func(worktree, branch string) {
			prstatus.Invalidate(env.Paths.Cache, worktree, branch, env.Now())
		},
	}
}

type actionTask struct {
	slug, base, branch, method string
	labeled                    bool
	worktrees                  map[string]string
}

// actionResult is an action's message and whether the popup waits for enter.
type actionResult struct {
	message string
	hold    bool
}

// loadActions reads the task args name and the actions its PR calls for.
func loadActions(ctx context.Context, env Env, args []string, fx actionEffects) (actionTask, ActionsMenu, int) {
	f, dir, code := popupTask(ctx, env, ActionsCommand, actionsUsage, args)
	if code != ExitOK {
		return actionTask{}, ActionsMenu{}, code
	}
	t := newActionTask(f, env.Cfg)
	bar, actions := fx.menu(ctx, taskOf(f, dir))
	t.labeled = bar.Labeled
	return t, ActionsMenu{Bar: bar, Items: actionItems(actions, t.method)}, ExitOK
}

// runActionDirect runs the task's only action when it is a prompt, which
// needs no screen. Any other menu, or a failure, exits non-zero so the act key
// opens the popup, which shows the menu or the failure itself.
func runActionDirect(ctx context.Context, env Env, args []string, fx actionEffects) int {
	t, menu, code := loadActions(ctx, env, args, fx)
	if code != ExitOK {
		return code
	}
	i, ok := menu.Sole()
	if !ok || menu.Items[i].Confirm != "" || actionPrompt(menu.Items[i].Action, t.base, t.labeled) == "" {
		return ExitFailure
	}
	if _, err := runAction(ctx, fx, t, menu.Items[i].Action); err != nil {
		return ExitFailure
	}
	return ExitOK
}

func runActionsPopup(ctx context.Context, env Env, args []string, pick menuPicker, fx actionEffects) int {
	t, menu, code := loadActions(ctx, env, args, fx)
	if code != ExitOK {
		return code
	}
	item, ok, err := pickAction(menu, pick)
	if err != nil {
		fmt.Fprintf(env.Stderr, "bosun %s: %v\n", ActionsCommand, err)
		return ExitFailure
	}
	if !ok {
		return ExitOK
	}
	if _, p := githubActionText(item.Action, t.method); p != "" {
		fmt.Fprintln(env.Stdout, p+"...")
	}
	res, err := runAction(ctx, fx, t, item.Action)
	if err != nil {
		fmt.Fprintf(env.Stderr, "bosun %s: %v\n", ActionsCommand, err)
		return ExitFailure
	}
	if res.hold {
		if res.message != "" {
			fmt.Fprintln(env.Stdout, res.message)
		}
		holdOpen(env)
	}
	return ExitOK
}

// pickAction runs menu's only action directly, else shows the picker, as it
// does when that action asks first.
func pickAction(menu ActionsMenu, pick menuPicker) (ActionItem, bool, error) {
	if i, ok := menu.Sole(); ok && menu.Items[i].Confirm == "" {
		return menu.Items[i], true, nil
	}
	return pick(menu)
}

func newActionTask(f *task.File, cfg *config.Config) actionTask {
	t := actionTask{slug: f.Slug, base: f.Base, branch: f.Branch, method: cfg.MergeMethod, worktrees: map[string]string{}}
	for _, r := range f.Repos {
		t.worktrees[r.Name] = r.Worktree
	}
	return t
}

func actionItems(actions []render.Action, method string) []ActionItem {
	items := make([]ActionItem, len(actions))
	for i, a := range actions {
		confirm, _ := githubActionText(a, method)
		items[i] = ActionItem{Action: a, Confirm: confirm}
	}
	return items
}

// githubActionText is a GitHub action's confirm question and progress line,
// both "" when not needed.
func githubActionText(a render.Action, method string) (confirm, progress string) {
	pr := fmt.Sprintf("PR #%d in %s", a.Repo.PR.Number, a.Repo.Name)
	switch a.Kind {
	case render.ActionMerge:
		return fmt.Sprintf("merge %s with %s?", pr, method), fmt.Sprintf("merging %s with %s", pr, method)
	case render.ActionDraft:
		return fmt.Sprintf("mark %s ready for review?", pr), fmt.Sprintf("marking %s ready for review", pr)
	}
	return "", ""
}

// runAction carries out a, typing prompts into the agent session, never the
// shell. Only a commit prompt is sent; the rest wait for enter to be edited.
func runAction(ctx context.Context, fx actionEffects, t actionTask, a render.Action) (actionResult, error) {
	if text := actionPrompt(a, t.base, t.labeled); text != "" {
		session := task.SessionName(t.slug)
		ok, err := fx.typeText(ctx, session, text)
		if ok && err == nil && a.Kind == render.ActionCommit {
			ok, err = fx.pressEnter(ctx, session)
		}
		if err != nil {
			return actionResult{}, err
		}
		if !ok {
			return actionResult{}, fmt.Errorf("the agent session %s is not running", session)
		}
		return actionResult{}, nil
	}
	pr, dir := a.Repo.PR.Number, t.worktrees[a.Repo.Name]
	switch a.Kind {
	case render.ActionMerge:
		if err := fx.merge(ctx, dir, pr, t.method, mergeHead(a.Repo)); err != nil {
			return actionResult{}, err
		}
		fx.invalidate(dir, t.branch)
		return actionResult{message: fmt.Sprintf("merged PR #%d in %s", pr, a.Repo.Name), hold: true}, nil
	case render.ActionDraft:
		if err := fx.ready(ctx, dir, pr); err != nil {
			return actionResult{}, err
		}
		fx.invalidate(dir, t.branch)
		return actionResult{message: fmt.Sprintf("PR #%d in %s is ready for review", pr, a.Repo.Name), hold: true}, nil
	case render.ActionOpen:
		if err := fx.openPR(ctx, t.slug); err != nil {
			return actionResult{}, err
		}
		return actionResult{hold: true}, nil
	}
	return actionResult{}, fmt.Errorf("%s has nothing to run", a.Label)
}

// mergeHead is the commit the PR head must still match: the worktree HEAD, so
// unpushed commits refuse the merge, else the PR's head.
func mergeHead(r prstatus.Repo) string {
	if r.Head != "" {
		return r.Head
	}
	return r.PR.HeadOID
}

// actionPrompt is the request a prompt action types, "" for other actions. A
// labeled bar spans repos, so the prompt names the repo.
func actionPrompt(a render.Action, base string, labeled bool) string {
	pr := a.Repo.PR
	upstream := baseRef(base)
	var text string
	switch a.Kind {
	case render.ActionConflicts:
		text = fmt.Sprintf("run git fetch %s, merge %s into this branch, resolve the merge conflicts, and run the tests", git.DefaultRemote, upstream)
	case render.ActionCI:
		text = fmt.Sprintf("fix the failing CI checks on PR #%d (see gh pr checks %d)", pr.Number, pr.Number)
	case render.ActionComments:
		count := ""
		if pr.Unresolved > 0 {
			count = fmt.Sprintf(" %d", pr.Unresolved)
		}
		text = fmt.Sprintf("address the%s unresolved review comments on PR #%d (read them with gh)", count, pr.Number)
	case render.ActionBehind:
		text = fmt.Sprintf("run git fetch %s, then merge %s into this branch and resolve any conflicts", git.DefaultRemote, upstream)
	case render.ActionCommit:
		text = "commit the changes on this branch"
	default:
		return ""
	}
	if labeled {
		text = "In the " + a.Repo.Name + " repo, " + text
	}
	return text
}

// baseRef qualifies base with the default remote unless it already does.
func baseRef(base string) string {
	if strings.HasPrefix(base, git.DefaultRemote+"/") {
		return base
	}
	return git.DefaultRemote + "/" + base
}
