package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/google/go-cmp/cmp"

	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/task"
)

var altS = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s"), Alt: true}

// sortTestModel holds tasks given out of key order, so every sort shows its own order.
func sortTestModel(t *testing.T) Model {
	t.Helper()
	m := sizedTestModel(120, 40)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "echo", Status: task.StatusRunning},
		{Slug: "alpha", Status: task.StatusIdle},
		{Slug: "delta", Status: task.StatusIdle, Repos: []task.RepoState{{Name: "api", Err: errors.New("unreadable")}}},
		{Slug: "charlie", Status: task.StatusWaiting},
		{Slug: "bravo", Status: task.StatusRunning},
	}})
	return m
}

// pickSort opens the popup with alt+s and presses letter.
func pickSort(t *testing.T, m Model, letter string) Model {
	t.Helper()
	m, _ = update(m, altS)
	if m.screen != screenSort {
		t.Fatalf("screen = %v after alt+s, want the sort popup", m.screen)
	}
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(letter)})
	if m.screen != screenDashboard {
		t.Fatalf("screen = %v after picking %q, want the popup closed", m.screen, letter)
	}
	return m
}

func openPR(merge gh.MergeState) prstatus.Bar {
	return prstatus.Bar{Repos: []prstatus.Repo{{PR: gh.PR{Number: 1, State: gh.StateOpen, MergeState: merge}}}}
}

func TestSortDefaultsToRepoOrder(t *testing.T) {
	m := sortTestModel(t)
	want := []string{"alpha", "bravo", "charlie", "delta", "echo"}
	if diff := cmp.Diff(want, slugOrder(m.tasks)); diff != "" {
		t.Errorf("default order (-want +got):\n%s", diff)
	}
}

func TestSortByStatusPutsRunningFirstAndIdleLast(t *testing.T) {
	m := pickSort(t, sortTestModel(t), "s")
	want := []string{"bravo", "echo", "charlie", "alpha", "delta"}
	if diff := cmp.Diff(want, slugOrder(m.tasks)); diff != "" {
		t.Errorf("status order (-want +got):\n%s", diff)
	}

	// The order holds across a poll that moves a task between statuses.
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusRunning},
		{Slug: "bravo", Status: task.StatusIdle},
	}})
	if diff := cmp.Diff([]string{"alpha", "bravo"}, slugOrder(m.tasks)); diff != "" {
		t.Errorf("status order after a poll (-want +got):\n%s", diff)
	}
}

func TestSortByAttentionPutsFlaggedRowsFirst(t *testing.T) {
	m := pickSort(t, sortTestModel(t), "a")
	want := []string{"delta", "alpha", "bravo", "charlie", "echo"}
	if diff := cmp.Diff(want, slugOrder(m.tasks)); diff != "" {
		t.Errorf("attention order (-want +got):\n%s", diff)
	}
}

// withPRColumn turns on the PR column, which the PR order reads.
func withPRColumn(m Model) Model {
	m.deps.PRRow = func(context.Context, task.Task, bool) prstatus.Bar { return prstatus.Bar{} }
	return m
}

func TestSortByPRRanksReadyThenConflictThenNoPR(t *testing.T) {
	m := pickSort(t, withPRColumn(sortTestModel(t)), "p")
	m, _ = update(m, columnMsg(m, map[string]prstatus.Bar{
		"alpha":   openPR(gh.MergeBehind),
		"charlie": openPR(gh.MergeDirty),
		"echo":    openPR(gh.MergeClean),
		"delta":   {Repos: []prstatus.Repo{{PR: gh.PR{Number: 2, State: gh.StateMerged}}}},
	}))
	want := []string{"echo", "charlie", "alpha", "delta", "bravo"}
	if diff := cmp.Diff(want, slugOrder(m.tasks)); diff != "" {
		t.Errorf("PR order (-want +got):\n%s", diff)
	}
}

// The selected row's own PR bar load moves it, as the column's load would.
func TestSortByPRFollowsTheSelectedRowsBarLoad(t *testing.T) {
	m := pickSort(t, withPRColumn(sortTestModel(t)), "p")
	m, _ = update(m, columnMsg(m, map[string]prstatus.Bar{"alpha": openPR(gh.MergeClean)}))
	m.selected = "echo"
	m, _ = update(m, prBarMsg{key: "echo", seq: m.prLoad.seq, bar: openPR(gh.MergeDirty)})
	if diff := cmp.Diff([]string{"alpha", "echo", "bravo", "charlie", "delta"}, slugOrder(m.tasks)); diff != "" {
		t.Errorf("PR order after echo's bar load (-want +got):\n%s", diff)
	}
}

func TestSortByPRWithPRStatusOffSaysWhy(t *testing.T) {
	m := pickSort(t, sortTestModel(t), "p")
	if m.sortBy != sortRepo || m.message != sortPROff {
		t.Errorf("sortBy %v, message %q; want repo order kept and %q", m.sortBy, m.message, sortPROff)
	}
}

func TestSortKeepsTheCursorOnItsTask(t *testing.T) {
	m := sortTestModel(t)
	m.selected = "echo"
	m = pickSort(t, m, "s")
	if m.selected != "echo" {
		t.Errorf("selected = %q, want echo", m.selected)
	}
	if idx := m.selectedIndex(); idx != 1 {
		t.Errorf("selectedIndex = %d, want 1, echo's place among the running", idx)
	}
}

func TestSortPopupPicksByCursorAndEnter(t *testing.T) {
	m := sortTestModel(t)
	m, _ = update(m, altS)
	if m.sortCursor != 0 {
		t.Fatalf("sortCursor = %d, want 0, the current repo order", m.sortCursor)
	}
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyDown})
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.screen != screenDashboard || m.sortBy != sortStatus {
		t.Errorf("screen %v, sortBy %v after down and enter; want the dashboard sorted by status", m.screen, m.sortBy)
	}

	m, _ = update(m, altS)
	if m.sortCursor != int(sortStatus) {
		t.Errorf("sortCursor = %d on reopening, want the current status order", m.sortCursor)
	}
}

func TestSortPopupClosesWithoutChangingTheOrder(t *testing.T) {
	for name, msg := range map[string]tea.KeyMsg{
		"esc":   {Type: tea.KeyEsc},
		"q":     {Type: tea.KeyRunes, Runes: []rune("q")},
		"alt+s": altS,
	} {
		t.Run(name, func(t *testing.T) {
			m := sortTestModel(t)
			m, _ = update(m, altS)
			m, _ = update(m, tea.KeyMsg{Type: tea.KeyDown})
			m, _ = update(m, msg)
			if m.screen != screenDashboard || m.sortBy != sortRepo {
				t.Errorf("screen %v, sortBy %v; want the dashboard still in repo order", m.screen, m.sortBy)
			}
		})
	}
}

func TestSortPopupOverlaysTheDashboardAndHeaderNamesTheSort(t *testing.T) {
	m := sortTestModel(t)
	m, _ = update(m, altS)
	view := m.View()
	for _, want := range []string{"sort tasks", "s  status", "p  PR", "alpha"} {
		if !strings.Contains(view, want) {
			t.Errorf("popup view lacks %q:\n%s", want, view)
		}
	}

	if strings.Contains(m.headerView(), "sorted by") {
		t.Errorf("header %q names the default sort", m.headerView())
	}
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	if got := m.headerView(); !strings.Contains(got, "sorted by attention") {
		t.Errorf("header %q, want it to name the attention sort", got)
	}
}

func TestNearestKeyIgnoresTheKeysOrder(t *testing.T) {
	for _, tc := range []struct {
		keys       []string
		want, near string
	}{
		{[]string{"echo", "bravo", "delta"}, "charlie", "delta"},
		{[]string{"echo", "bravo", "delta"}, "foxtrot", "echo"},
		{[]string{"echo", "bravo"}, "alpha", "bravo"},
		{nil, "alpha", ""},
	} {
		if got := nearestKey(tc.keys, tc.want); got != tc.near {
			t.Errorf("nearestKey(%v, %q) = %q, want %q", tc.keys, tc.want, got, tc.near)
		}
	}
}

// A vanished selection lands on its repo-order neighbor, not on whatever row
// the status order put first.
func TestSortVanishedSelectionLandsOnTheNextKey(t *testing.T) {
	m := pickSort(t, sortTestModel(t), "s")
	m.selected = "charlie"
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusIdle},
		{Slug: "delta", Status: task.StatusIdle},
		{Slug: "echo", Status: task.StatusRunning},
	}})
	if m.selected != "delta" {
		t.Errorf("selected = %q, want delta, the key after charlie", m.selected)
	}
}
