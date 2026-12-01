package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/xexec"
)

// statRunner answers each worktree's git diff --stat from stats, or err, and
// counts its calls.
func statRunner(stats map[string]string, err error) (xexec.Runner, *int) {
	calls := 0
	return serialized(func(_ context.Context, dir, _ string, _ ...string) ([]byte, error) {
		calls++
		if err != nil {
			return nil, err
		}
		return []byte(stats[dir]), nil
	}), &calls
}

// lineStatsModel is a sized model on runner holding diffTestTask's two repos,
// the first staged and the second clean.
func lineStatsModel(runner xexec.Runner) Model {
	tk, deps := diffTestTask(runner)
	tk.Repos = []task.RepoState{{Name: "one", Status: git.Status{Staged: 2}}, {Name: "two"}}
	m := New(deps)
	m.color = false
	m, _ = update(m, tea.WindowSizeMsg{Width: 120, Height: 30})
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})
	return m
}

func TestListLeavesGitToTheExpansion(t *testing.T) {
	m := goldenTestModel(120)
	if header := m.columnHeaderLine(); strings.Contains(header, "GIT") {
		t.Errorf("header = %q, want no GIT column", header)
	}
	if row := m.rowView(m.tasks[0]); strings.Contains(row, "+6 ~1 ^2") {
		t.Errorf("row = %q, want its git state left to the expansion", row)
	}
}

// Only tab gathers line counts, and an unchanged repo shows none.
func TestExpansionShowsLineCountsAgainstBase(t *testing.T) {
	runner, calls := statRunner(map[string]string{
		"/repo/one": " a.go | 450 +++++++++++--\n 1 file changed, 412 insertions(+), 38 deletions(-)\n",
	}, nil)
	m := lineStatsModel(runner)
	if n := *calls; n != 0 {
		t.Fatalf("git ran %d times before any row was expanded", n)
	}

	m, cmd := update(m, tea.KeyMsg{Type: tea.KeyTab})
	m = drainAll(m, cmd)

	want := []string{"    one                  +2                   +412 -38", "    two                  clean"}
	if got := m.detailLines(m.tasks[0])[:2]; strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("repo lines = %q, want %q", got, want)
	}
}

func TestExpansionMarksUnreadableLineCounts(t *testing.T) {
	runner, _ := statRunner(nil, &xexec.ExitError{Cmd: "git diff", Code: 128})
	m := lineStatsModel(runner)
	m, cmd := update(m, tea.KeyMsg{Type: tea.KeyTab})
	m = drainAll(m, cmd)

	if got := m.detailLines(m.tasks[0])[0]; got != "    one                  +2                   ?" {
		t.Errorf("repo line = %q, want its counts marked ?", got)
	}
}

func TestLineStatsDropAStaleGather(t *testing.T) {
	stats := map[string]string{"/repo/one": " 1 file changed, 5 insertions(+)\n"}
	runner, _ := statRunner(stats, nil)
	m := lineStatsModel(runner)
	m.expanded = true

	stale := runCmd(m.loadLineStats())
	m = applyMsgs[lineStatsMsg](m, stale) // lands, so the next gather may start
	stats["/repo/one"] = " 1 file changed, 9 insertions(+)\n"

	m = applyMsgs[lineStatsMsg](m, runCmd(m.loadLineStats()))
	m = applyMsgs[lineStatsMsg](m, stale)
	if got := m.detailLines(m.tasks[0])[0]; !strings.HasSuffix(got, "+9 -0") {
		t.Errorf("repo line = %q, want the later gather's +9 -0", got)
	}
}

// Status-only polls and collapsed rows run no diff.
func TestGitPollReloadsLineStatsOnlyWhileExpanded(t *testing.T) {
	runner, calls := statRunner(nil, nil)
	m := lineStatsModel(runner)
	tasks := m.tasks

	for _, c := range []struct {
		name     string
		expanded bool
		msg      tasksMsg
		want     int
	}{
		{"collapsed git poll", false, tasksMsg{tasks: tasks}, 0},
		{"expanded status poll", true, tasksMsg{tasks: tasks, statusOnly: true}, 0},
		{"expanded git poll", true, tasksMsg{tasks: tasks}, 2},
	} {
		m.expanded = c.expanded
		before := *calls
		_, cmd := update(m, c.msg)
		drainAll(m, cmd)
		if got := *calls - before; got != c.want {
			t.Errorf("%s: %d git calls, want %d", c.name, got, c.want)
		}
	}
}

// Counts are kept per task, since tasks often share repo names.
func TestLineCountsNeverShowAnotherTasksGather(t *testing.T) {
	runner, _ := statRunner(nil, nil)
	m := lineStatsModel(runner)
	m.lineStats, m.lineStatsKey = []diffRepoSummary{{Name: "one", Files: 1, Insertions: 3}}, "another-task"

	if got := m.detailLines(m.tasks[0])[0]; strings.Contains(got, "+3") {
		t.Errorf("repo line = %q, want no counts from another task's gather", got)
	}
}

// No gather starts while one runs.
func TestLineStatsNeverStackGathers(t *testing.T) {
	runner, calls := statRunner(nil, nil)
	m := lineStatsModel(runner)
	m.expanded = true
	gather := m.loadLineStats() // one in flight, its result not applied yet

	if cmd := m.syncLineStats(false); cmd != nil {
		t.Error("a poll started a gather while one was running")
	}
	if cmd := m.loadLineStats(); cmd != nil {
		t.Error("a second tab started a gather while one was running")
	}

	m = applyMsgs[lineStatsMsg](m, runCmd(gather))
	if *calls != 2 {
		t.Errorf("git ran %d times, want the one gather's two repos", *calls)
	}
	if cmd := m.syncLineStats(false); cmd == nil {
		t.Error("a poll after a gather landed started none, so the guard never cleared")
	}
}

// A left task's gather does not unlatch the new task's guard.
func TestAStaleGatherLeavesTheGuardSet(t *testing.T) {
	runner, _ := statRunner(nil, nil)
	tk, deps := diffTestTask(runner)
	second := tk
	second.Slug = "bravo"
	m := New(deps)
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk, second}})

	m.expanded = true
	stale := runCmd(m.loadLineStats()) // alpha's gather, still running
	m.moveCursor(1)                    // which collapses the row
	m.expanded = true
	m.loadLineStats() // bravo's gather, also running

	m = applyMsgs[lineStatsMsg](m, stale)
	if cmd := m.syncLineStats(false); cmd != nil {
		t.Error("a stale gather unlatched the guard bravo's own gather holds")
	}
}

// The gather runs under a deadline, so a hung git call cannot hold the guard forever.
func TestLineStatsGatherRunsUnderADeadline(t *testing.T) {
	bounded := false
	runner := serialized(func(ctx context.Context, _, _ string, _ ...string) ([]byte, error) {
		_, bounded = ctx.Deadline()
		return nil, nil
	})
	m := lineStatsModel(runner)
	m.expanded = true

	runCmd(m.loadLineStats())
	if !bounded {
		t.Error("the gather ran git with no deadline")
	}
}

// An unreadable repo shows only its reason, with no counts, on one line.
func TestAnUnreadableRepoCarriesItsReasonAlone(t *testing.T) {
	runner, _ := statRunner(nil, nil)
	m := lineStatsModel(runner)
	m.tasks[0].Repos[0].Err = errors.New("dubious ownership\nin /repo/one")
	m, cmd := update(m, tea.KeyMsg{Type: tea.KeyTab})
	m = drainAll(m, cmd)

	got := m.detailLines(m.tasks[0])[0]
	if !strings.Contains(got, "? dubious ownership") {
		t.Errorf("repo line = %q, want the reason git gave", got)
	}
	if strings.HasSuffix(got, "?") || strings.Contains(got, "+0 -0") {
		t.Errorf("repo line = %q, want its reason alone with no counts after it", got)
	}
	if strings.Contains(got, "\n") {
		t.Errorf("repo line = %q, want git's stderr on one line", got)
	}
}

// An unreadable repo marks its row, since no column shows that state.
func TestAnUnreadableRepoFlagsItsRow(t *testing.T) {
	runner, _ := statRunner(nil, nil)
	m := lineStatsModel(runner)
	if got := markerCell(m.rowView(m.tasks[0])); got != " " {
		t.Errorf("marker = %q on a readable task, want none", got)
	}

	m.tasks[0].Repos[0].Err = errors.New("dubious ownership")
	if got := markerCell(m.rowView(m.tasks[0])); got != "!" {
		t.Errorf("marker = %q for an unreadable repo, want !", got)
	}
}

// Collapsing drops the counts, so a reopened row gathers again and never shows stale ones.
func TestCollapsingDropsTheCounts(t *testing.T) {
	runner, _ := statRunner(map[string]string{"/repo/one": " 1 file changed, 5 insertions(+)\n"}, nil)
	m := lineStatsModel(runner)
	m, cmd := update(m, tea.KeyMsg{Type: tea.KeyTab})
	m = drainAll(m, cmd)
	if got := rowDetail(m, 0); !strings.HasSuffix(got, "+5 -0") {
		t.Fatalf("repo line = %q, want the gather's counts", got)
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyTab}) // collapse
	m.expanded = true
	if got := rowDetail(m, 0); strings.Contains(got, "+5") {
		t.Errorf("reopened row = %q, want no counts until its own gather lands", got)
	}
}

func TestOnlyTheDashboardGathers(t *testing.T) {
	runner, _ := statRunner(nil, nil)
	m := lineStatsModel(runner)
	m.expanded = true

	m.screen = screenDiff
	if cmd := m.syncLineStats(false); cmd != nil {
		t.Error("a poll gathered while the diff screen was up")
	}
	m.screen = screenDashboard
	if cmd := m.syncLineStats(false); cmd == nil {
		t.Error("a poll on the dashboard gathered nothing")
	}
}

// rowDetail is the nth repo line of the selected task's expansion.
func rowDetail(m Model, n int) string {
	return m.detailLines(m.tasks[0])[n]
}
