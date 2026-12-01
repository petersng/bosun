package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/command"
	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/keymap"
	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/task"
)

// testBranchesMenu is the spec's mockup: a merged current branch, an open PR
// and a branch with none.
func testBranchesMenu() command.BranchesMenu {
	return command.BranchesMenu{Name: "tidy-sparrow", Rows: []command.BranchRow{
		{Branch: "you/checkout-retry-double-bill", Current: true, PRs: []task.RecordedPR{
			{Number: 1072, URL: "https://github.com/o/r/pull/1072", Title: "Fix double fee", State: gh.StateMerged},
		}},
		{Branch: "you/checkout-retry-event-recorder", PRs: []task.RecordedPR{
			{Number: 1076, URL: "https://github.com/o/r/pull/1076", Title: "Record retries", State: gh.StateOpen},
		}},
		{Branch: "you/old-spike"},
	}}
}

// pressBranches sends keys in order, feeding a switch's outcome back, and
// reports whether the last key quit.
func pressBranches(m branchesModel, keys ...tea.KeyMsg) (branchesModel, bool) {
	quit := false
	for _, k := range keys {
		var cmd tea.Cmd
		m, cmd = updateBranches(m, k)
		if cmd == nil {
			quit = false
			continue
		}
		if msg, ok := cmd().(branchSwitchedMsg); ok {
			m, cmd = updateBranches(m, msg)
		}
		quit = quits(cmd)
	}
	return m, quit
}

// updateBranches is Update with the model's type kept.
func updateBranches(m branchesModel, msg tea.Msg) (branchesModel, tea.Cmd) {
	next, cmd := m.Update(msg)
	return next.(branchesModel), cmd
}

// switchingTo is a model whose switches go to *picked and answer err, on the
// branch picked when moved, else still on the current row's.
func switchingTo(m branchesModel, picked *[]string, moved bool, err error) branchesModel {
	from := ""
	if i := slices.IndexFunc(m.menu.Rows, func(r command.BranchRow) bool { return r.Current }); i >= 0 {
		from = m.menu.Rows[i].Branch
	}
	m.switchTo = func(branch string) (string, error) {
		*picked = append(*picked, branch)
		if moved {
			return branch, err
		}
		return from, err
	}
	return m
}

func TestBranchesViewMatchesMockup(t *testing.T) {
	m := newBranchesModel(testBranchesMenu(), nil, false)
	m, _ = pressBranches(m)
	next, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 9})
	m = next.(branchesModel)

	want := strings.Join([]string{
		"    ┏━━ Branches · tidy-sparrow ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━┓",
		"    ┃ ● you/checkout-retry-double-bill     #1072 merged  Fix double fee    ┃",
		"    ┃     https://github.com/o/r/pull/1072                                 ┃",
		"    ┃ ▸ you/checkout-retry-event-recorder  #1076 open    Record retries    ┃",
		"    ┃     https://github.com/o/r/pull/1076                                 ┃",
		"    ┃   you/old-spike                      no PR                           ┃",
		"    ┃                                                                      ┃",
		"    ┃ enter switch · esc close                                             ┃",
		"    ┗━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━┛",
	}, "\n")
	if got := m.View(); got != want {
		t.Errorf("view:\n%s\nwant:\n%s", got, want)
	}
}

// A narrow popup crops branch and title but keeps each PR's number and state.
func TestBranchesNarrowKeepsPRWords(t *testing.T) {
	m := newBranchesModel(testBranchesMenu(), nil, false)
	next, _ := m.Update(tea.WindowSizeMsg{Width: 40, Height: 10})
	view := next.(branchesModel).View()
	for _, want := range []string{"#1072 merged", "#1076 open", "no PR", "you/che..."} {
		if !strings.Contains(view, want) {
			t.Errorf("narrow view lost %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "Record retries") {
		t.Errorf("narrow view kept the whole title:\n%s", view)
	}
}

// Rows of a multi-repo task name each PR's repo.
func TestBranchesJoinsReposPRs(t *testing.T) {
	menu := command.BranchesMenu{Name: "x", Rows: []command.BranchRow{{Branch: "b", Current: true, PRs: []task.RecordedPR{
		{Repo: "api", Number: 1, Title: "One", State: gh.StateOpen},
		{Repo: "web", Number: 2, Title: "Two", State: gh.StateClosed},
	}}}}
	if view := newBranchesModel(menu, nil, false).View(); !strings.Contains(view, "api #1 open, web #2 closed  One") {
		t.Errorf("view does not join the repos' PRs:\n%s", view)
	}
}

func TestBranchesEnterSwitchesAndCloses(t *testing.T) {
	var picked []string
	m := switchingTo(newBranchesModel(testBranchesMenu(), nil, false), &picked, true, nil)
	_, quit := pressBranches(m, tea.KeyMsg{Type: tea.KeyDown}, tea.KeyMsg{Type: tea.KeyEnter})
	if !quit || !slices.Equal(picked, []string{"you/old-spike"}) {
		t.Errorf("switched to %v, quit = %v, want you/old-spike and closed", picked, quit)
	}
}

func TestBranchesEnterOnCurrentStays(t *testing.T) {
	var picked []string
	m := switchingTo(newBranchesModel(testBranchesMenu(), nil, false), &picked, true, nil)
	m, quit := pressBranches(m, runeKey('k'), tea.KeyMsg{Type: tea.KeyEnter})
	if m.cursor != 0 {
		t.Fatalf("cursor = %d, want the current row", m.cursor)
	}
	if quit || len(picked) > 0 {
		t.Errorf("enter on the current branch switched to %v, quit = %v", picked, quit)
	}
}

// A refused switch keeps the box open with the reason in it, wrapped so a
// long worktree path still shows, and the current branch unchanged.
func TestBranchesRefusalStaysInTheBox(t *testing.T) {
	var picked []string
	refusal := errors.New("you/checkout-retry-event-recorder is checked out in /home/me/src/portal/.claude/worktrees/checkout-retry-event-recorder")
	menu := testBranchesMenu()
	w, h := BranchesPopupSize(menu, nil)
	m := switchingTo(newBranchesModel(menu, nil, false), &picked, false, refusal)
	m.fitted, m.home = true, "/home/me"
	m, _ = updateBranches(m, tea.WindowSizeMsg{Width: w, Height: h})

	m, quit := pressBranches(m, tea.KeyMsg{Type: tea.KeyEnter})

	if quit {
		t.Fatal("a refused switch closed the popup, leaving its reason as bare text")
	}
	view := m.View()
	for _, want := range []string{"is checked out in", "~/src/portal/.claude/worktrees/checkout-retry-event-recorder", "enter switch · esc close"} {
		if !strings.Contains(view, want) {
			t.Errorf("view lost %q:\n%s", want, view)
		}
	}
	if !m.menu.Rows[0].Current {
		t.Error("a refused switch moved the current marker")
	}
	if _, quit := pressBranches(m, tea.KeyMsg{Type: tea.KeyEsc}); !quit {
		t.Error("esc did not close after a refusal")
	}
}

// A switch that worked but warned stays open on the warning, marking the
// branch it moved to as current.
func TestBranchesSwitchWarningMarksTheNewBranch(t *testing.T) {
	var picked []string
	m := switchingTo(newBranchesModel(testBranchesMenu(), nil, false), &picked, true, errors.New("switched but task.json: boom"))
	m, quit := pressBranches(m, tea.KeyMsg{Type: tea.KeyEnter})
	if quit || !strings.Contains(m.View(), "task.json: boom") {
		t.Errorf("quit = %v, view:\n%s\nwant the warning shown", quit, m.View())
	}
	if m.menu.Rows[0].Current || !m.menu.Rows[1].Current {
		t.Errorf("rows = %+v, want the switched-to branch current", m.menu.Rows)
	}
	if m.cursor != 0 {
		t.Errorf("cursor = %d, want it moved off the new current row to the first other", m.cursor)
	}
}

// A partial switch marks no branch current, so the one to go back to can be picked.
func TestBranchesPartialSwitchMarksNone(t *testing.T) {
	m := newBranchesModel(testBranchesMenu(), nil, false)
	m.switchTo = func(string) (string, error) { return "", errors.New("switched api, failed web: boom") }
	m, _ = pressBranches(m, tea.KeyMsg{Type: tea.KeyEnter})
	if slices.ContainsFunc(m.menu.Rows, func(r command.BranchRow) bool { return r.Current }) {
		t.Errorf("rows = %+v, want none current", m.menu.Rows)
	}
	var picked []string
	m = switchingTo(m, &picked, true, nil)
	m, _ = pressBranches(m, runeKey('k'), tea.KeyMsg{Type: tea.KeyEnter})
	if !slices.Equal(picked, []string{"you/checkout-retry-double-bill"}) {
		t.Errorf("switched to %v, want the old branch pickable", picked)
	}
}

// The PRs refresh inside the popup: its footer says so, and no switch starts
// until the refreshed menu lands, the cursor kept on its branch.
func TestBranchesRefreshesInsideThePopup(t *testing.T) {
	refreshed := testBranchesMenu()
	refreshed.Rows[2].PRs = []task.RecordedPR{{Number: 7, State: gh.StateOpen}}
	refreshed.Warning = "web: gh failed"
	var picked []string
	m := switchingTo(newBranchesModel(testBranchesMenu(), nil, false), &picked, false, errors.New("refused"))
	m.refresh = func() command.BranchesMenu { return refreshed }
	m.loading = true
	m, _ = pressBranches(m, tea.KeyMsg{Type: tea.KeyDown})

	if !strings.Contains(m.View(), branchesLoad) {
		t.Errorf("view does not say it is loading:\n%s", m.View())
	}
	if _, cmd := updateBranches(m, tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
		t.Error("enter started a switch while loading")
	}
	m, _ = updateBranches(m, m.Init()())
	view := m.View()
	if m.loading || !strings.Contains(view, "#7 open") || m.menu.Rows[m.cursor].Branch != "you/old-spike" {
		t.Errorf("loading = %v, cursor = %d, view:\n%s\nwant the refreshed menu, cursor on you/old-spike", m.loading, m.cursor, view)
	}

	m, _ = pressBranches(m, tea.KeyMsg{Type: tea.KeyEnter})
	if view := m.View(); !strings.Contains(view, "refused · web: gh failed") {
		t.Errorf("view does not keep the refresh warning beside the refusal:\n%s", view)
	}
	m, _ = updateBranches(m, tea.KeyMsg{Type: tea.KeyEnter})
	if strings.Contains(m.View(), "refused") {
		t.Errorf("the old refusal still shows during a new switch:\n%s", m.View())
	}
}

// A warning cropped to its rows ends on the text left over, so a word the
// wrap broke reads whole up to the crop, with no space put inside it.
func TestBranchesWarningCropKeepsBrokenWordsWhole(t *testing.T) {
	m := newBranchesModel(testBranchesMenu(), nil, false)
	m.fitted, m.cols = true, 30
	m.switchErr = "b is checked out in ~/w/claim-event-records/more"
	lines := m.warningLines()
	if len(lines) != branchesWarningRows {
		t.Fatalf("lines = %q, want %d", lines, branchesWarningRows)
	}
	if strings.Contains(lines[1], "- ") {
		t.Errorf("last line = %q, a space was put where the wrap broke a word", lines[1])
	}
}

// A non-fitted popup wraps and caps the warning the same way.
func TestBranchesUnfittedWarningIsCapped(t *testing.T) {
	m := newBranchesModel(testBranchesMenu(), nil, false)
	m, _ = updateBranches(m, tea.WindowSizeMsg{Width: 60, Height: 20})
	m.switchErr = strings.Repeat("word ", 60)
	if got := len(m.warningLines()); got != branchesWarningRows {
		t.Errorf("warning rows = %d, want %d", got, branchesWarningRows)
	}
}

// A warning known when the popup is sized does not change its height.
func TestBranchesPopupSizeKeepsHeightWithAWarning(t *testing.T) {
	menu := testBranchesMenu()
	_, h := BranchesPopupSize(menu, nil)
	menu.Warning = "backend: gh failed"
	if _, got := BranchesPopupSize(menu, nil); got != h {
		t.Errorf("height with a warning = %d, want %d", got, h)
	}
}

// A second enter while a switch runs starts no other.
func TestBranchesIgnoresEnterWhileSwitching(t *testing.T) {
	var picked []string
	m := switchingTo(newBranchesModel(testBranchesMenu(), nil, false), &picked, true, nil)
	m, cmd := updateBranches(m, tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil || !strings.Contains(m.View(), branchesBusy) {
		t.Fatalf("enter started no switch:\n%s", m.View())
	}
	if _, again := updateBranches(m, tea.KeyMsg{Type: tea.KeyEnter}); again != nil {
		t.Error("a second enter started another switch")
	}
}

func TestBranchesCloses(t *testing.T) {
	for _, k := range []tea.KeyMsg{{Type: tea.KeyEsc}, runeKey('q'), {Type: tea.KeyCtrlC}} {
		var picked []string
		m := switchingTo(newBranchesModel(testBranchesMenu(), nil, false), &picked, true, nil)
		if _, quit := pressBranches(m, k); !quit || len(picked) > 0 {
			t.Errorf("%s: quit = %v, switched to %v, want closed with no switch", k, quit, picked)
		}
	}
}

func TestBranchesRebindSwitch(t *testing.T) {
	b, problems := keymap.Resolve(keymap.Tables{keymap.ScreenBranches: {keymap.Switch: {"s"}}}, nil)
	if len(problems) > 0 {
		t.Fatalf("problems: %+v", problems)
	}
	var picked []string
	m := switchingTo(newBranchesModel(testBranchesMenu(), b, false), &picked, true, nil)
	if _, quit := pressBranches(m, tea.KeyMsg{Type: tea.KeyEnter}); quit || len(picked) > 0 {
		t.Error("enter still switches after switch was rebound")
	}
	if !strings.Contains(m.View(), "s switch · esc close") {
		t.Errorf("footer does not name the rebound key:\n%s", m.View())
	}
	_, quit := pressBranches(m, runeKey('s'))
	if !quit || !slices.Equal(picked, []string{"you/checkout-retry-event-recorder"}) {
		t.Errorf("s: switched to %v, quit = %v, want the open PR's branch", picked, quit)
	}
}

// A refresh failure shows as a line above the footer.
func TestBranchesShowsWarning(t *testing.T) {
	menu := testBranchesMenu()
	menu.Warning = "backend: gh api graphql: boom"
	if view := newBranchesModel(menu, nil, false).View(); !strings.Contains(view, menu.Warning) {
		t.Errorf("view does not show the warning:\n%s", view)
	}
}

// Each PR number and the URL under its branch are OSC 8 links to the PR.
func TestBranchesLinksPRs(t *testing.T) {
	view := newBranchesModel(testBranchesMenu(), nil, true).View()
	link := "\x1b]8;;https://github.com/o/r/pull/1076\x1b\\"
	if got := strings.Count(view, link); got != 2 {
		t.Errorf("view links #1076 %d times, want the number and the URL:\n%q", got, view)
	}
}

// A branch with PRs in several repos lists each URL on its own line, led by
// its repo, and skips a PR with no URL.
func TestBranchesListsEachRepoURL(t *testing.T) {
	menu := command.BranchesMenu{Name: "x", Rows: []command.BranchRow{{Branch: "you/both", PRs: []task.RecordedPR{
		{Repo: "api", Number: 7, URL: "https://github.com/o/api/pull/7", State: gh.StateOpen},
		{Repo: "web", Number: 9, URL: "https://github.com/o/web/pull/9", State: gh.StateOpen},
		{Repo: "cli", Number: 3, State: gh.StateOpen},
	}}}}
	lines := newBranchesModel(menu, nil, false).lines()
	want := []string{"    api https://github.com/o/api/pull/7", "    web https://github.com/o/web/pull/9"}
	if got := lines[1:3]; !slices.Equal(got, want) {
		t.Errorf("URL lines = %q, want %q", got, want)
	}
	if strings.Contains(strings.Join(lines, "\n"), "cli https") {
		t.Errorf("a PR with no URL got a URL line:\n%s", strings.Join(lines, "\n"))
	}
}

// A popup sized by BranchesPopupSize holds the fitted box exactly, from the
// top, with rows spare for a warning.
func TestBranchesFittedBoxFillsItsPopup(t *testing.T) {
	menu := testBranchesMenu()
	w, h := BranchesPopupSize(menu, nil)
	if w >= boxMax || w < branchesMinWidth {
		t.Errorf("width = %d, want between branchesMinWidth (%d) and boxMax (%d) for short rows", w, branchesMinWidth, boxMax)
	}
	m := newBranchesModel(menu, nil, false)
	m.fitted = true
	next, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	m = next.(branchesModel)

	want := strings.Join([]string{
		"┏━━ Branches · tidy-sparrow ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━┓",
		"┃ ● you/checkout-retry-double-bill     #1072 merged  Fix double fee ┃",
		"┃     https://github.com/o/r/pull/1072                              ┃",
		"┃ ▸ you/checkout-retry-event-recorder  #1076 open    Record retries ┃",
		"┃     https://github.com/o/r/pull/1076                              ┃",
		"┃   you/old-spike                      no PR                        ┃",
		"┃                                                                   ┃",
		"┃ enter switch · esc close                                          ┃",
		"┗━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━┛",
	}, "\n")
	if got := m.View(); got != want {
		t.Errorf("view at %dx%d:\n%s\nwant:\n%s", w, h, got, want)
	}
	if lines := strings.Count(want, "\n") + 1; h != lines+branchesWarningRows {
		t.Errorf("height = %d, want the box's %d rows and %d spare", h, lines, branchesWarningRows)
	}

	m.menu.Warning = strings.Repeat("backend: gh failed ", 20)
	view := m.View()
	if got := strings.Count(view, "\n") + 1; got != h {
		t.Errorf("with a long warning the box is %d rows, want the popup's %d", got, h)
	}
	if !strings.HasSuffix(view, "┛") {
		t.Errorf("a long warning pushed the bottom edge out:\n%s", view)
	}
}

// A short menu still gets room for a refusal naming a worktree path.
func TestBranchesPopupSizeHasAMinimumWidth(t *testing.T) {
	menu := command.BranchesMenu{Name: "x", Rows: []command.BranchRow{{Branch: "main", Current: true}}}
	if w, _ := BranchesPopupSize(menu, nil); w != branchesMinWidth {
		t.Errorf("width = %d, want branchesMinWidth (%d)", w, branchesMinWidth)
	}
}

// A short menu still gets a box wide enough for its title.
func TestBranchesPopupSizeFitsTheTitle(t *testing.T) {
	menu := command.BranchesMenu{Name: "a-rather-long-display-name-for-a-task", Rows: []command.BranchRow{{Branch: "x", Current: true}}}
	w, _ := BranchesPopupSize(menu, nil)
	if min := preview.CellWidth(branchesTitle+menu.Name) + branchesTitleChrome; w < min {
		t.Errorf("width = %d, want at least %d for the title", w, min)
	}
}

// Closing while a switch runs waits for it, since quitting would kill git
// part way and skip recording the branch, then closes even on a refusal.
func TestBranchesCloseWaitsForTheSwitch(t *testing.T) {
	for _, err := range []error{nil, errors.New("refused")} {
		var picked []string
		m := switchingTo(newBranchesModel(testBranchesMenu(), nil, false), &picked, err == nil, err)
		m, cmd := updateBranches(m, tea.KeyMsg{Type: tea.KeyEnter})
		m, closing := updateBranches(m, tea.KeyMsg{Type: tea.KeyEsc})
		if closing != nil {
			t.Fatalf("err %v: esc mid-switch returned a command, want it held", err)
		}
		if _, done := updateBranches(m, cmd()); !quits(done) {
			t.Errorf("err %v: the switch landed but the popup stayed open after esc", err)
		}
	}
}

// A popup clamped to a short client scrolls its rows to keep the cursor in
// view, and keeps the box's edges and footer.
func TestBranchesClampedPopupScrollsToTheCursor(t *testing.T) {
	menu := command.BranchesMenu{Name: "x"}
	for _, b := range []string{"main", "b1", "b2", "b3", "b4", "b5"} {
		menu.Rows = append(menu.Rows, command.BranchRow{Branch: b, Current: b == "main"})
	}
	m := newBranchesModel(menu, nil, false)
	m.fitted = true
	m, _ = updateBranches(m, tea.WindowSizeMsg{Width: 40, Height: 7})
	for range 4 {
		m, _ = updateBranches(m, tea.KeyMsg{Type: tea.KeyDown})
	}
	view := m.View()
	if got := strings.Count(view, "\n") + 1; got != 7 {
		t.Errorf("view is %d rows, want the popup's 7:\n%s", got, view)
	}
	for _, want := range []string{"▸ b5", "esc close", "┛"} {
		if !strings.Contains(view, want) {
			t.Errorf("view lost %q:\n%s", want, view)
		}
	}
}

// Scrolling keeps the cursor's PR URL in view with its branch, both moving
// down to the last branch and back up to the first.
func TestBranchesScrollKeepsTheCursorsURL(t *testing.T) {
	menu := command.BranchesMenu{Name: "x"}
	for i, b := range []string{"main", "b1", "b2", "b3"} {
		url := fmt.Sprintf("https://github.com/o/r/pull/%d", i)
		menu.Rows = append(menu.Rows, command.BranchRow{Branch: b, Current: b == "main",
			PRs: []task.RecordedPR{{Number: i, URL: url, State: gh.StateOpen}}})
	}
	m := newBranchesModel(menu, nil, false)
	m.fitted = true
	m, _ = updateBranches(m, tea.WindowSizeMsg{Width: 50, Height: 7})
	for range 2 {
		m, _ = updateBranches(m, tea.KeyMsg{Type: tea.KeyDown})
	}
	if view := m.View(); !strings.Contains(view, "▸ b3") || !strings.Contains(view, "pull/3") {
		t.Errorf("view at the last branch lost it or its URL:\n%s", view)
	}
	for range 3 {
		m, _ = updateBranches(m, tea.KeyMsg{Type: tea.KeyUp})
	}
	if view := m.View(); !strings.Contains(view, "● main") || !strings.Contains(view, "pull/0") {
		t.Errorf("view at the first branch lost it or its URL:\n%s", view)
	}
}
