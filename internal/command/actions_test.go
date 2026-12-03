package command

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
)

// fakeActions records every effect an action reaches for.
type fakeActions struct {
	typed       []string // "session|text"
	typeMissing bool
	merged      []string // "dir|number|method|head"
	readied     []string
	entered     []string // sessions Enter was pressed in
	opened      []string
	invalidated []string // "worktree|branch"
	ghErr       error
}

func (f *fakeActions) effects(bar prstatus.Bar) actionEffects {
	return actionEffects{
		menu: func(context.Context, task.Task) (prstatus.Bar, []render.Action) {
			return bar, render.PRActions(bar, true)
		},
		typeText: func(_ context.Context, session, text string) (bool, error) {
			f.typed = append(f.typed, session+"|"+text)
			return !f.typeMissing, nil
		},
		pressEnter: func(_ context.Context, session string) (bool, error) {
			f.entered = append(f.entered, session)
			return true, nil
		},
		merge: func(_ context.Context, dir string, number int, method, head string) error {
			f.merged = append(f.merged, strings.Join([]string{dir, strconv.Itoa(number), method, head}, "|"))
			return f.ghErr
		},
		ready: func(_ context.Context, dir string, number int) error {
			f.readied = append(f.readied, dir+"|"+strconv.Itoa(number))
			return f.ghErr
		},
		openPR: func(_ context.Context, slug string, out io.Writer) error {
			f.opened = append(f.opened, slug)
			fmt.Fprintln(out, "api: https://github.com/you/api/pull/50")
			return f.ghErr
		},
		invalidate: func(worktree, branch string) {
			f.invalidated = append(f.invalidated, worktree+"|"+branch)
		},
	}
}

// actionsEnv writes task amber, with repos api and web, and returns an Env
// whose stdin answers the closing enter.
func actionsEnv(t *testing.T, method string) (Env, *bytes.Buffer, *bytes.Buffer, *task.File) {
	t.Helper()
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	env := Env{
		Paths:  paths.Paths{Worktrees: t.TempDir()},
		Cfg:    &config.Config{MergeMethod: method},
		Stdout: stdout, Stderr: stderr,
		Stdin: strings.NewReader("\n"),
	}
	f := &task.File{Slug: "amber", Workspace: "amber", Branch: "you/amber", Base: "main", Primary: "api",
		Repos: []task.RepoRef{{Name: "api", Worktree: "/wt/amber/api"}, {Name: "web", Worktree: "/wt/amber/web"}}}
	writeSessionTask(t, env, f)
	return env, stdout, stderr, f
}

// pickKind is a picker choosing the first item of kind, as if confirmed.
func pickKind(kind render.ActionKind, seen *ActionsMenu) menuPicker {
	return func(menu ActionsMenu) (ActionItem, bool, error) {
		*seen = menu
		for _, it := range menu.Items {
			if it.Kind == kind {
				return it, true, nil
			}
		}
		return ActionItem{}, false, nil
	}
}

func openRepo(name string, pr gh.PR) prstatus.Repo {
	pr.State = "OPEN"
	return prstatus.Repo{Name: name, PR: pr}
}

func TestActionPromptPerKind(t *testing.T) {
	repo := openRepo("api", gh.PR{Number: 49, Failed: 2, Unresolved: 3})
	tests := []struct {
		kind render.ActionKind
		base string
		want string
	}{
		{render.ActionConflicts, "main", "run git fetch origin, merge origin/main into this branch, resolve the merge conflicts, and run the tests"},
		{render.ActionCI, "main", "fix the failing CI checks on PR #49 (see gh pr checks 49)"},
		{render.ActionComments, "main", "address the 3 unresolved review comments on PR #49 (read them with gh)"},
		{render.ActionBehind, "origin/release", "run git fetch origin, then merge origin/release into this branch and resolve any conflicts"},
		{render.ActionMerge, "main", ""},
		{render.ActionCommit, "main", "commit the changes on this branch"},
		{render.ActionOpen, "main", ""},
	}
	for _, tt := range tests {
		got := actionPrompt(render.Action{Kind: tt.kind, Repo: repo}, tt.base, false)
		if got != tt.want {
			t.Errorf("%s: prompt = %q, want %q", tt.kind, got, tt.want)
		}
	}
}

func TestActionPromptDropsTheCountForChangesRequested(t *testing.T) {
	a := render.Action{Kind: render.ActionComments, Repo: openRepo("api", gh.PR{Number: 7, ReviewDecision: "CHANGES_REQUESTED"})}
	want := "address the unresolved review comments on PR #7 (read them with gh)"
	if got := actionPrompt(a, "main", false); got != want {
		t.Errorf("prompt = %q, want %q", got, want)
	}
}

func TestActionPromptNamesTheRepoWhenLabeled(t *testing.T) {
	a := render.Action{Kind: render.ActionCI, Repo: openRepo("web", gh.PR{Number: 8, Failed: 1})}
	want := "In the web repo, fix the failing CI checks on PR #8 (see gh pr checks 8)"
	if got := actionPrompt(a, "main", true); got != want {
		t.Errorf("prompt = %q, want %q", got, want)
	}
}

// An action run from the shell types into the agent session, labeled by repo since
// the task spans two.
func TestActionsTypesIntoTheAgentSessionFromTheShell(t *testing.T) {
	env, _, stderr, _ := actionsEnv(t, gh.MergeSquash)
	bar := prstatus.Bar{Labeled: true, Repos: []prstatus.Repo{
		openRepo("api", gh.PR{Number: 49}),
		openRepo("web", gh.PR{Number: 50, MergeState: "DIRTY"}),
	}}
	fx := &fakeActions{}
	var seen ActionsMenu

	code := runActionsPopup(context.Background(), env, []string{task.ShellSessionName("amber")}, pickKind(render.ActionConflicts, &seen), fx.effects(bar))
	if code != ExitOK {
		t.Fatalf("exit = %d: %s", code, stderr)
	}
	want := task.SessionName("amber") + "|In the web repo, run git fetch origin, merge origin/main into this branch, resolve the merge conflicts, and run the tests"
	if len(fx.typed) != 1 || fx.typed[0] != want {
		t.Errorf("typed = %q, want %q", fx.typed, want)
	}
}

func TestActionsFailsWhenTheAgentSessionIsGone(t *testing.T) {
	env, _, stderr, _ := actionsEnv(t, gh.MergeSquash)
	bar := prstatus.Bar{Repos: []prstatus.Repo{openRepo("api", gh.PR{Number: 49, Failed: 1})}}
	fx := &fakeActions{typeMissing: true}
	var seen ActionsMenu

	if code := runActionsPopup(context.Background(), env, []string{"amber"}, pickKind(render.ActionCI, &seen), fx.effects(bar)); code != ExitFailure {
		t.Fatalf("exit = %d, want %d", code, ExitFailure)
	}
	if !strings.Contains(stderr.String(), "not running") {
		t.Errorf("stderr = %q, want the missing session named", stderr)
	}
}

// Merge confirms, then uses the worktree, merge_method and HEAD pin and invalidates
// the PR cache.
func TestActionsMergesWithTheConfiguredMethod(t *testing.T) {
	env, stdout, stderr, _ := actionsEnv(t, gh.MergeRebase)
	repo := openRepo("api", gh.PR{Number: 49, MergeState: "CLEAN", HeadOID: "remote"})
	repo.Head = "local"
	bar := prstatus.Bar{Repos: []prstatus.Repo{repo}}
	fx := &fakeActions{}
	var seen ActionsMenu

	if code := runActionsPopup(context.Background(), env, []string{"amber"}, pickKind(render.ActionMerge, &seen), fx.effects(bar)); code != ExitOK {
		t.Fatalf("exit = %d: %s", code, stderr)
	}
	if len(seen.Items) != 1 || seen.Items[0].Confirm != "merge PR #49 in api with rebase?" {
		t.Errorf("items = %+v, want merge confirming its number, repo and method", seen.Items)
	}
	if want := "/wt/amber/api|49|rebase|local"; len(fx.merged) != 1 || fx.merged[0] != want {
		t.Errorf("merged = %q, want %q", fx.merged, want)
	}
	if want := "/wt/amber/api|you/amber"; len(fx.invalidated) != 1 || fx.invalidated[0] != want {
		t.Errorf("invalidated = %q, want %q", fx.invalidated, want)
	}
	if !strings.Contains(stdout.String(), "merged PR #49 in api") || !strings.Contains(stdout.String(), "press enter") {
		t.Errorf("stdout = %q, want the result held open", stdout)
	}
}

func TestMergeHeadFallsBackToThePRHead(t *testing.T) {
	if got := mergeHead(openRepo("api", gh.PR{HeadOID: "remote"})); got != "remote" {
		t.Errorf("mergeHead = %q, want the PR head when HEAD is unknown", got)
	}
}

func TestActionsMergeFailureSkipsTheInvalidate(t *testing.T) {
	env, _, stderr, _ := actionsEnv(t, gh.MergeSquash)
	bar := prstatus.Bar{Repos: []prstatus.Repo{openRepo("api", gh.PR{Number: 49, MergeState: "CLEAN"})}}
	fx := &fakeActions{ghErr: errors.New("gh pr merge: not mergeable")}
	var seen ActionsMenu

	if code := runActionsPopup(context.Background(), env, []string{"amber"}, pickKind(render.ActionMerge, &seen), fx.effects(bar)); code != ExitFailure {
		t.Fatalf("exit = %d, want %d", code, ExitFailure)
	}
	if len(fx.invalidated) != 0 {
		t.Errorf("invalidated = %q, want none", fx.invalidated)
	}
	if !strings.Contains(stderr.String(), "not mergeable") {
		t.Errorf("stderr = %q, want gh's failure", stderr)
	}
}

func TestActionsMarksADraftReady(t *testing.T) {
	env, _, stderr, _ := actionsEnv(t, gh.MergeSquash)
	bar := prstatus.Bar{Repos: []prstatus.Repo{openRepo("api", gh.PR{Number: 49, MergeState: "DRAFT"})}}
	fx := &fakeActions{}
	var seen ActionsMenu

	if code := runActionsPopup(context.Background(), env, []string{"amber"}, pickKind(render.ActionDraft, &seen), fx.effects(bar)); code != ExitOK {
		t.Fatalf("exit = %d: %s", code, stderr)
	}
	if seen.Items[0].Confirm == "" {
		t.Error("mark ready asks nothing, want a confirmation")
	}
	if len(fx.readied) != 1 || fx.readied[0] != "/wt/amber/api|49" || len(fx.invalidated) != 1 {
		t.Errorf("readied = %q, invalidated = %q", fx.readied, fx.invalidated)
	}
}

func TestActionsOpensAPRForTheTask(t *testing.T) {
	env, _, stderr, _ := actionsEnv(t, gh.MergeSquash)
	bar := prstatus.Bar{Repos: []prstatus.Repo{{Name: "api", Ahead: 1}}}
	fx := &fakeActions{}
	var seen ActionsMenu

	if code := runActionsPopup(context.Background(), env, []string{task.SessionName("amber")}, pickKind(render.ActionOpen, &seen), fx.effects(bar)); code != ExitOK {
		t.Fatalf("exit = %d: %s", code, stderr)
	}
	if len(fx.opened) != 1 || fx.opened[0] != "amber" {
		t.Errorf("opened = %q, want amber", fx.opened)
	}
}

// runPicked is a fitted picker that runs the first item of kind through the
// popup's runner, recording what it returned.
func runPicked(kind render.ActionKind, popup *ActionsPopup, message *string, err *error) ActionsPicker {
	return func(p ActionsPopup) (ActionItem, bool, error) {
		*popup = p
		for _, it := range p.Menu.Items {
			if it.Kind == kind && p.Run != nil {
				*message, *err = p.Run(it)
			}
		}
		return ActionItem{}, false, nil
	}
}

// The fitted popup has no border, so each outcome shows in the box, never as
// plain text over the agent's pane.
func TestFittedActionsShowTheOutcomeInTheBox(t *testing.T) {
	tests := []struct {
		name    string
		bar     prstatus.Bar
		kind    render.ActionKind
		ghErr   error
		message string
		err     string
	}{
		{"open PR shows bosun pr's link", prstatus.Bar{Repos: []prstatus.Repo{{Name: "api", Ahead: 1}}}, render.ActionOpen, nil,
			"api: https://github.com/you/api/pull/50", ""},
		{"merge shows what it did", prstatus.Bar{Repos: []prstatus.Repo{openRepo("api", gh.PR{Number: 49, MergeState: "CLEAN"})}}, render.ActionMerge, nil,
			"merged PR #49 in api", ""},
		{"prompt closes at once", prstatus.Bar{Repos: []prstatus.Repo{openRepo("api", gh.PR{Number: 49, Failed: 1})}}, render.ActionCI, nil,
			"", ""},
		{"failure shows its reason", prstatus.Bar{Repos: []prstatus.Repo{openRepo("api", gh.PR{Number: 49, MergeState: "CLEAN"})}}, render.ActionMerge, errors.New("head moved"),
			"", "head moved"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env, stdout, stderr, _ := actionsEnv(t, gh.MergeSquash)
			fx := &fakeActions{ghErr: tt.ghErr}
			var popup ActionsPopup
			var message string
			var err error

			if code := runFittedActions(context.Background(), env, []string{"amber"}, runPicked(tt.kind, &popup, &message, &err), fx.effects(tt.bar)); code != ExitOK {
				t.Fatalf("exit = %d: %s", code, stderr)
			}
			if !popup.Fitted || popup.Run == nil {
				t.Fatalf("popup = %+v, want fitted with a runner", popup)
			}
			gotErr := ""
			if err != nil {
				gotErr = err.Error()
			}
			if message != tt.message || gotErr != tt.err {
				t.Errorf("run = %q, %q; want %q, %q", message, gotErr, tt.message, tt.err)
			}
			if stdout.Len()+stderr.Len() != 0 {
				t.Errorf("printed outside the box: stdout %q, stderr %q", stdout, stderr)
			}
		})
	}
}

// A task the fitted popup cannot find shows in the box, and exits zero so
// dispatch adds no plain hold under it.
func TestFittedActionsShowALookupFailureInTheBox(t *testing.T) {
	env, stdout, stderr, _ := actionsEnv(t, gh.MergeSquash)
	fx := &fakeActions{}
	var popup ActionsPopup
	var message string
	var err error

	if code := runFittedActions(context.Background(), env, []string{"nosuch"}, runPicked(render.ActionOpen, &popup, &message, &err), fx.effects(prstatus.Bar{})); code != ExitOK {
		t.Fatalf("exit = %d", code)
	}
	if popup.Warning == "" || popup.Run != nil {
		t.Errorf("popup = %+v, want the lookup failure and no runner", popup)
	}
	if stdout.Len()+stderr.Len() != 0 {
		t.Errorf("printed outside the box: stdout %q, stderr %q", stdout, stderr)
	}
}

func TestActionsClosedWithoutAPickDoesNothing(t *testing.T) {
	env, stdout, _, _ := actionsEnv(t, gh.MergeSquash)
	fx := &fakeActions{}
	var seen ActionsMenu

	if code := runActionsPopup(context.Background(), env, []string{"amber"}, pickKind(render.ActionMerge, &seen), fx.effects(prstatus.Bar{})); code != ExitOK {
		t.Fatalf("exit = %d", code)
	}
	if len(seen.Items) != 0 || stdout.Len() != 0 || len(fx.typed)+len(fx.merged)+len(fx.opened) != 0 {
		t.Errorf("items = %+v, stdout = %q, effects ran", seen.Items, stdout)
	}
}

// A lone action runs without the picker, though a lone merge still asks.
func TestActionsRunsTheOnlyActionWithoutThePicker(t *testing.T) {
	env, _, stderr, _ := actionsEnv(t, gh.MergeSquash)
	bar := prstatus.Bar{Repos: []prstatus.Repo{{Name: "api", Ahead: 1}}}
	fx := &fakeActions{}
	never := func(ActionsMenu) (ActionItem, bool, error) {
		t.Error("picker shown for the only action")
		return ActionItem{}, false, nil
	}

	if code := runActionsPopup(context.Background(), env, []string{"amber"}, never, fx.effects(bar)); code != ExitOK {
		t.Fatalf("exit = %d: %s", code, stderr)
	}
	if len(fx.opened) != 1 {
		t.Errorf("opened = %q, want the PR opened at once", fx.opened)
	}

	merge := prstatus.Bar{Repos: []prstatus.Repo{openRepo("api", gh.PR{Number: 49, MergeState: "CLEAN", Pending: 1})}}
	var seen ActionsMenu
	runActionsPopup(context.Background(), env, []string{"amber"}, pickKind(render.ActionMerge, &seen), fx.effects(merge))
	if len(seen.Items) == 0 {
		t.Error("a lone merge ran without its question")
	}
}

func TestActionsMenuSole(t *testing.T) {
	hint := ActionItem{Action: render.Action{Kind: render.ActionPending}}
	open := ActionItem{Action: render.Action{Kind: render.ActionOpen, Letter: 'p'}}
	for _, tc := range []struct {
		items []ActionItem
		want  int
		ok    bool
	}{
		{nil, -1, false},
		{[]ActionItem{hint}, -1, false},
		{[]ActionItem{hint, open}, 1, true},
		{[]ActionItem{open, open}, -1, false},
	} {
		if i, ok := (ActionsMenu{Items: tc.items}).Sole(); i != tc.want || ok != tc.ok {
			t.Errorf("Sole(%v) = %d, %v, want %d, %v", tc.items, i, ok, tc.want, tc.ok)
		}
	}
}

// Only the commit prompt is sent; other prompts are typed but not sent.
func TestActionsSendsOnlyTheCommitPrompt(t *testing.T) {
	env, _, stderr, _ := actionsEnv(t, gh.MergeSquash)
	never := func(ActionsMenu) (ActionItem, bool, error) {
		t.Error("picker shown for the only action")
		return ActionItem{}, false, nil
	}
	for _, tc := range []struct {
		name  string
		repo  prstatus.Repo
		enter bool
	}{
		{"commit", prstatus.Repo{Name: "api", Dirty: true}, true},
		{"conflicts", openRepo("api", gh.PR{Number: 49, MergeState: "DIRTY"}), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := &fakeActions{}
			bar := prstatus.Bar{Repos: []prstatus.Repo{tc.repo}}
			if code := runActionsPopup(context.Background(), env, []string{"amber"}, never, fx.effects(bar)); code != ExitOK {
				t.Fatalf("exit = %d: %s", code, stderr)
			}
			if len(fx.typed) != 1 {
				t.Fatalf("typed = %q, want one prompt", fx.typed)
			}
			want := []string(nil)
			if tc.enter {
				want = []string{task.SessionName("amber")}
			}
			if !slices.Equal(fx.entered, want) {
				t.Errorf("entered = %q, want %q", fx.entered, want)
			}
		})
	}
}

// TestActionDirectRunsOnlyALonePrompt proves the act key's screenless try
// runs a lone prompt action and declines, running nothing, whenever the popup
// has something to show: a confirmation, bosun pr's output, or a choice.
func TestActionDirectRunsOnlyALonePrompt(t *testing.T) {
	env, _, _, _ := actionsEnv(t, gh.MergeSquash)
	for _, tc := range []struct {
		name  string
		repos []prstatus.Repo
		want  int
	}{
		{"lone commit", []prstatus.Repo{{Name: "api", Dirty: true}}, ExitOK},
		{"lone open PR", []prstatus.Repo{{Name: "api", Ahead: 1}}, ExitFailure},
		{"lone merge", []prstatus.Repo{openRepo("api", gh.PR{Number: 49, MergeState: "CLEAN"})}, ExitFailure},
		{"two actions", []prstatus.Repo{openRepo("api", gh.PR{Number: 49, MergeState: "DIRTY", Failed: 1})}, ExitFailure},
		{"nothing", []prstatus.Repo{{Name: "api"}}, ExitFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := &fakeActions{}
			code := runActionDirect(context.Background(), env, []string{"amber"}, fx.effects(prstatus.Bar{Repos: tc.repos}))
			if code != tc.want {
				t.Fatalf("exit = %d, want %d", code, tc.want)
			}
			ran := len(fx.typed) + len(fx.merged) + len(fx.readied) + len(fx.opened)
			if (ran > 0) != (tc.want == ExitOK) {
				t.Errorf("effects ran = %d with exit %d", ran, code)
			}
		})
	}
}

// The open step sizes the popup from the menu and becomes tmux opening the
// actions popup fitted on the client, clamped to the client's size.
func TestOpenActionsExecsASizedPopup(t *testing.T) {
	env, _, stderr, f := actionsEnv(t, gh.MergeSquash)
	env.Self = "/bin/bosun"
	env.Tmux = tmux.Client{Socket: "sock", ConfPath: "/c/tmux.conf"}
	var gotArgv []string
	execProcess = func(_ string, argv, _ []string) error {
		gotArgv = argv
		return errors.New("exec stub")
	}
	t.Cleanup(func() { execProcess = syscall.Exec })
	bar := prstatus.Bar{Repos: []prstatus.Repo{openRepo("api", gh.PR{Number: 49, MergeState: "CLEAN"})}}
	fx := &fakeActions{}
	var sized ActionsMenu
	size := func(m ActionsMenu) (int, int) { sized = m; return 120, 7 }

	openActions(context.Background(), env, []string{task.SessionName(f.Slug), "/dev/pts/3", "80", "24"}, fx.effects(bar), size)

	want := []string{"tmux", "-L", "sock", "-f", "/c/tmux.conf", "display-popup", "-c", "/dev/pts/3", "-B", "-E",
		"-w", "80", "-h", "7", "/bin/bosun", ActionsCommand, tmux.PopupFittedFlag, f.Slug}
	if !slices.Equal(gotArgv, want) {
		t.Errorf("exec argv:\n got %q\nwant %q\nstderr: %s", gotArgv, want, stderr)
	}
	if len(sized.Items) == 0 {
		t.Error("sized an empty menu, want the PR's merge")
	}
}

func TestOpenActionsNeedsSessionAndClient(t *testing.T) {
	env, _, _, f := actionsEnv(t, gh.MergeSquash)
	if code := Actions(context.Background(), env, []string{tmux.PopupOpenFlag, task.SessionName(f.Slug)}, nil, nil); code != ExitUsage {
		t.Errorf("exit = %d, want %d", code, ExitUsage)
	}
}
