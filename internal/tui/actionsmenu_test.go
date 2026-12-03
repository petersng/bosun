package tui

import (
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/command"
	"github.com/petersng/bosun/internal/render"
)

// testActionsMenu holds a hint, a prompt action and a confirming merge.
func testActionsMenu() command.ActionsMenu {
	return command.ActionsMenu{Items: []command.ActionItem{
		{Action: render.Action{Kind: render.ActionPending, Label: "checks running"}},
		{Action: render.Action{Kind: render.ActionCI, Label: "fix CI (2)", Letter: 'i'}},
		{Action: render.Action{Kind: render.ActionMerge, Label: "merge", Letter: 'm'}, Confirm: "merge PR #49 in api with squash?"},
	}}
}

// pressActions sends keys in order and reports whether the last one quit.
func pressActions(m actionsModel, keys ...tea.KeyMsg) (actionsModel, bool) {
	quit := false
	for _, k := range keys {
		next, cmd := m.Update(k)
		m = next.(actionsModel)
		quit = quits(cmd)
	}
	return m, quit
}

func runeKey(r rune) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}} }

func TestActionsMenuLetterPicksDirectly(t *testing.T) {
	m, quit := pressActions(newActionsModel(testActionsMenu(), false), runeKey('i'))
	if !quit || !m.picked || m.menu.Items[m.cursor].Kind != render.ActionCI {
		t.Errorf("picked = %v, cursor = %d, quit = %v, want fix CI picked", m.picked, m.cursor, quit)
	}
}

func TestActionsMenuCursorSkipsHints(t *testing.T) {
	m := newActionsModel(testActionsMenu(), false)
	if m.cursor != 1 {
		t.Fatalf("cursor = %d, want the first runnable item", m.cursor)
	}
	m, _ = pressActions(m, tea.KeyMsg{Type: tea.KeyUp})
	if m.cursor != 1 {
		t.Errorf("up onto a hint moved the cursor to %d", m.cursor)
	}
	m, _ = pressActions(m, tea.KeyMsg{Type: tea.KeyDown}, tea.KeyMsg{Type: tea.KeyDown})
	if m.cursor != 2 {
		t.Errorf("cursor = %d, want it stopped on the last item", m.cursor)
	}
}

// j and k move like the arrows, never picking an action that holds the letter.
func TestActionsMenuVimKeysMove(t *testing.T) {
	menu := testActionsMenu()
	menu.Items = append(menu.Items, command.ActionItem{Action: render.Action{Kind: render.ActionCommit, Label: "commit changes", Letter: 'k'}})
	m, quit := pressActions(newActionsModel(menu, false), runeKey('j'), runeKey('j'))
	if quit || m.cursor != 3 {
		t.Fatalf("after j j: cursor = %d, quit = %v, want 3 and open", m.cursor, quit)
	}
	m, quit = pressActions(m, runeKey('k'), runeKey('k'), runeKey('k'))
	if quit || m.picked || m.cursor != 1 {
		t.Errorf("after k k k: cursor = %d, picked = %v, quit = %v, want 1, nothing picked", m.cursor, m.picked, quit)
	}
}

func TestActionsMenuHintIsNotSelectable(t *testing.T) {
	menu := command.ActionsMenu{Items: []command.ActionItem{
		{Action: render.Action{Kind: render.ActionPending, Label: "checks running"}},
	}}
	m, quit := pressActions(newActionsModel(menu, false), tea.KeyMsg{Type: tea.KeyEnter})
	if quit || m.picked {
		t.Errorf("enter on a hint-only menu picked = %v, quit = %v", m.picked, quit)
	}
	if view := m.View(); !strings.Contains(view, "checks running") || strings.Contains(view, "enter run") {
		t.Errorf("view = %q, want the hint listed with no run key", view)
	}
}

func TestActionsMenuConfirmFlow(t *testing.T) {
	m, quit := pressActions(newActionsModel(testActionsMenu(), false), runeKey('m'))
	if quit || m.picked || !m.confirming {
		t.Fatalf("m picked = %v, confirming = %v, quit = %v, want a confirmation", m.picked, m.confirming, quit)
	}
	if !strings.Contains(m.View(), "merge PR #49 in api with squash?") {
		t.Errorf("view = %q, want the question", m.View())
	}
	m, quit = pressActions(m, runeKey('n'))
	if quit || m.confirming || m.picked {
		t.Fatalf("n: confirming = %v, picked = %v, want back on the list", m.confirming, m.picked)
	}
	m, quit = pressActions(m, tea.KeyMsg{Type: tea.KeyEnter}, runeKey('y'))
	if !quit || !m.picked || m.menu.Items[m.cursor].Kind != render.ActionMerge {
		t.Errorf("y: picked = %v, quit = %v, want merge picked", m.picked, quit)
	}
}

func TestActionsMenuClosesWithoutAPick(t *testing.T) {
	for _, k := range []tea.KeyMsg{{Type: tea.KeyEsc}, runeKey('q'), {Type: tea.KeyCtrlC}} {
		m, quit := pressActions(newActionsModel(testActionsMenu(), false), k)
		if !quit || m.picked {
			t.Errorf("%s: quit = %v, picked = %v, want closed with no pick", k, quit, m.picked)
		}
	}
}

func TestActionsMenuSaysWhenThereIsNothingToDo(t *testing.T) {
	m := newActionsModel(command.ActionsMenu{}, false)
	if !strings.Contains(m.View(), actionsNothing) {
		t.Errorf("view = %q, want %q", m.View(), actionsNothing)
	}
	if m, quit := pressActions(m, tea.KeyMsg{Type: tea.KeyEnter}); quit || m.picked {
		t.Error("enter with nothing to do picked something")
	}
}

// A lone merge opens on its question, and backing out closes the popup.
func TestActionsMenuOpensOnALoneQuestion(t *testing.T) {
	menu := command.ActionsMenu{Items: []command.ActionItem{
		{Action: render.Action{Kind: render.ActionPending, Label: "checks running"}},
		{Action: render.Action{Kind: render.ActionMerge, Label: "merge", Letter: 'm'}, Confirm: "merge PR #49 in api with squash?"},
	}}
	m := newActionsModel(menu, false)
	if !m.confirming || m.cursor != 1 {
		t.Fatalf("confirming = %v, cursor = %d, want the merge question up", m.confirming, m.cursor)
	}
	if _, quit := pressActions(m, tea.KeyMsg{Type: tea.KeyEsc}); !quit {
		t.Error("esc on a lone question did not close the popup")
	}
	if m, quit := pressActions(m, runeKey('y')); !quit || !m.picked {
		t.Error("y on a lone question did not run it")
	}
}

// A popup sized by ActionsPopupSize holds the fitted box exactly, from the
// top, far smaller than the shared popup, and its question never wraps.
func TestActionsFittedBoxFillsItsPopup(t *testing.T) {
	menu := testActionsMenu()
	w, h := ActionsPopupSize(menu)
	m := newActionsModel(menu, false)
	m.fitted = true
	next, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	m = next.(actionsModel)

	want := strings.Join([]string{
		"┏━━ actions ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━┓",
		"┃                                                 ┃",
		"┃                                                 ┃",
		"┃      checks running                             ┃",
		"┃ ▸ i  fix CI (2)                                 ┃",
		"┃   m  merge                                      ┃",
		"┃                                                 ┃",
		"┃ ↑↓/jk move   enter run   letter run   esc close ┃",
		"┗━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━┛",
	}, "\n")
	if got := m.View(); got != want {
		t.Errorf("view at %dx%d:\n%s\nwant:\n%s", w, h, got, want)
	}

	m, _ = pressActions(m, runeKey('m'))
	view := m.View()
	if got := strings.Count(view, "\n") + 1; got > h || !strings.Contains(view, menu.Items[2].Confirm) {
		t.Errorf("the question did not fit the %d rows unwrapped:\n%s", h, view)
	}
}

// A long question widens the popup so it stays on one row, up to boxMax.
func TestActionsPopupSizeFitsTheQuestion(t *testing.T) {
	menu := testActionsMenu()
	menu.Items[2].Confirm = strings.Repeat("q", 70)
	if w, _ := ActionsPopupSize(menu); w != 70+boxChrome {
		t.Errorf("width = %d, want %d", w, 70+boxChrome)
	}
	menu.Items[2].Confirm = strings.Repeat("q", 300)
	if w, _ := ActionsPopupSize(menu); w != boxMax {
		t.Errorf("width = %d, want boxMax %d", w, boxMax)
	}
}

// fakeRun is an ActionRunner answering message and err, recording each pick.
func fakeRun(message string, err error, ran *[]string) command.ActionRunner {
	return func(item command.ActionItem) (string, error) {
		*ran = append(*ran, item.Label)
		return message, err
	}
}

// finish runs cmd, the popup's pending run, and feeds its outcome back.
func finish(t *testing.T, m actionsModel, cmd tea.Cmd) (actionsModel, bool) {
	t.Helper()
	if cmd == nil {
		t.Fatal("no run started")
	}
	next, after := m.Update(cmd())
	return next.(actionsModel), quits(after)
}

// A fitted popup runs the pick inside its box: progress first, then the
// outcome until enter.
func TestActionsFittedRunShowsItsOutcomeInTheBox(t *testing.T) {
	var ran []string
	menu := testActionsMenu()
	menu.Items[2].Progress = "merging PR #49 in api with squash..."
	m := newActionsPopupModel(command.ActionsPopup{Menu: menu, Run: fakeRun("merged PR #49 in api", nil, &ran), Fitted: true}, false)
	m.cols, m.rows = 60, 9

	m, _ = pressActions(m, runeKey('m'))
	next, cmd := m.Update(runeKey('y'))
	m = next.(actionsModel)
	if !m.running || !strings.Contains(m.View(), "merging PR #49 in api with squash...") {
		t.Fatalf("while running, view:\n%s", m.View())
	}
	m, quit := finish(t, m, cmd)
	if quit || len(ran) != 1 || ran[0] != "merge" {
		t.Fatalf("ran = %q, quit = %v, want merge run and the popup open", ran, quit)
	}
	view := m.View()
	if !strings.Contains(view, "┃ merged PR #49 in api") || !strings.Contains(view, actionsDone) {
		t.Errorf("outcome not in the box:\n%s", view)
	}
	if _, quit = pressActions(m, runeKey('j')); quit {
		t.Error("a stray key closed the outcome")
	}
	if _, quit = pressActions(m, tea.KeyMsg{Type: tea.KeyEnter}); !quit {
		t.Error("enter did not close the outcome")
	}
}

// A prompt has nothing to show, so its popup closes once it is typed.
func TestActionsFittedPromptClosesAtOnce(t *testing.T) {
	var ran []string
	m := newActionsPopupModel(command.ActionsPopup{Menu: testActionsMenu(), Run: fakeRun("", nil, &ran), Fitted: true}, false)
	next, cmd := m.Update(runeKey('i'))
	if _, quit := finish(t, next.(actionsModel), cmd); !quit {
		t.Error("popup stayed open after a prompt")
	}
}

// A failure shows in the box; esc pressed mid-run closes once the run lands.
func TestActionsFittedFailureAndEarlyClose(t *testing.T) {
	var ran []string
	m := newActionsPopupModel(command.ActionsPopup{Menu: testActionsMenu(), Run: fakeRun("", errors.New("head moved"), &ran), Fitted: true}, false)
	m.cols, m.rows = 60, 9
	next, cmd := m.Update(runeKey('i'))
	m = next.(actionsModel)
	failed, quit := finish(t, m, cmd)
	if quit || !strings.Contains(failed.View(), "┃ head moved") {
		t.Errorf("failure not in the box (quit %v):\n%s", quit, failed.View())
	}

	m, quit = pressActions(m, tea.KeyMsg{Type: tea.KeyEsc})
	if quit || !m.closeAfter {
		t.Fatalf("esc mid-run: quit = %v, closeAfter = %v", quit, m.closeAfter)
	}
	if _, quit = finish(t, m, cmd); !quit {
		t.Error("popup stayed open after esc mid-run")
	}
}

// A lone action that asks nothing runs on open; a warning opens on itself.
func TestActionsFittedPopupOpensOnItsOnlyActionOrWarning(t *testing.T) {
	var ran []string
	menu := command.ActionsMenu{Items: []command.ActionItem{
		{Action: render.Action{Kind: render.ActionOpen, Label: "open PR", Letter: 'p'}, Progress: "opening a PR..."},
	}}
	m := newActionsPopupModel(command.ActionsPopup{Menu: menu, Run: fakeRun("api: https://github.com/you/api/pull/50", nil, &ran), Fitted: true}, false)
	m.cols, m.rows = ActionsPopupSize(menu)
	m, quit := finish(t, m, m.Init())
	if quit || len(ran) != 1 || !strings.Contains(m.View(), "┃ api: https://github.com/you/api/pull/50") {
		t.Errorf("ran = %q, quit = %v, view:\n%s", ran, quit, m.View())
	}

	warned := newActionsPopupModel(command.ActionsPopup{Warning: "no task named nosuch", Fitted: true}, false)
	warned.cols, warned.rows = 50, 6
	if warned.Init() != nil || !strings.Contains(warned.View(), "┃ no task named nosuch") {
		t.Errorf("warning popup:\n%s", warned.View())
	}
}
