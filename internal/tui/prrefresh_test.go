package tui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/task"
)

// loadedColumn is a PR column model whose first load has landed.
func loadedColumn(t *testing.T, loads *prLoads, tasks ...task.Task) Model {
	t.Helper()
	m, cmd := prColumnModel(loads, tasks...)
	return applyMsgs[prRowsMsg](m, runCmd(cmd))
}

// The key fetches every task but those whose PR is merged or closed, a task
// with no PR yet included, and shows the fresh state in the column.
func TestRefreshPRsFetchesAllButSettledPRs(t *testing.T) {
	loads := &prLoads{prs: map[string]gh.PR{
		"alpha": {Number: 7, State: gh.StateOpen},
		"bravo": {Number: 8, State: gh.StateMerged},
		"delta": {Number: 9, State: gh.StateClosed},
	}}
	m := loadedColumn(t, loads, prTask("alpha"), prTask("bravo"), prTask("charlie"), prTask("delta"))
	loads.calls, loads.prs["charlie"] = nil, gh.PR{Number: 10, State: gh.StateOpen}

	m, cmd := update(m, altRuneMsg("r"))
	if m.message != "refreshing pull requests for 2 tasks" {
		t.Errorf("message = %q, want the count of tasks being refreshed", m.message)
	}
	m = applyMsgs[prRowsMsg](m, runCmd(cmd))
	got := loads.seen()
	slices.Sort(got)
	if want := []string{"alpha!", "charlie!"}; !slices.Equal(got, want) {
		t.Errorf("loads = %v, want forced loads of %v only", got, want)
	}
	if row := rowOf(m, "charlie"); !strings.HasSuffix(row, "#10") {
		t.Errorf("charlie's row = %q, want its new PR", row)
	}
	if row := rowOf(m, "bravo"); !strings.HasSuffix(row, "#8 merged") {
		t.Errorf("bravo's row = %q, want it kept from the last column load", row)
	}
	if m.message != "refreshed pull requests for 2 tasks" {
		t.Errorf("message = %q, want the count refreshed", m.message)
	}
}

// Before the column's first load lands nothing is known to be settled, so
// every task is fetched.
func TestRefreshPRsBeforeTheColumnLoadsFetchesEveryTask(t *testing.T) {
	loads := &prLoads{}
	m, _ := prColumnModel(loads, prTask("alpha"), prTask("bravo"))
	_, cmd := update(m, altRuneMsg("r"))
	runCmd(cmd)
	got := loads.seen()
	slices.Sort(got)
	if want := []string{"alpha!", "bravo!"}; !slices.Equal(got, want) {
		t.Errorf("loads = %v, want %v", got, want)
	}
}

// A column load running when the key is pressed read the cache before the
// fetch, so it is dropped rather than landing older data over the refresh.
func TestRefreshPRsDropsTheColumnLoadItOvertakes(t *testing.T) {
	m := sizedTestModel(120, 24)
	m.deps.PRRow = func(_ context.Context, t task.Task, force bool) prstatus.Bar {
		b := prstatus.ForTask(t)
		state := gh.StateOpen
		if force {
			state = gh.StateMerged
		}
		b.Repos = []prstatus.Repo{{Name: "backend", PR: gh.PR{Number: 7, State: state}}}
		return b
	}
	m, column := update(m, tasksMsg{tasks: []task.Task{prTask("alpha")}})

	m, refresh := update(m, altRuneMsg("r"))
	m = applyMsgs[prRowsMsg](m, runCmd(refresh))
	m = applyMsgs[prRowsMsg](m, runCmd(column))
	if row := rowOf(m, "alpha"); !strings.HasSuffix(row, "#7 merged") {
		t.Errorf("alpha's row = %q, want the refreshed state kept", row)
	}
	if m.prRowsLoad.busy() {
		t.Error("the dropped load left the column's loader busy")
	}
	m = applyMsgs[prRowsMsg](m, runCmd(m.loadPRRows()))
	if row := rowOf(m, "alpha"); !strings.HasSuffix(row, "#7") {
		t.Errorf("alpha's row = %q, want the next column load applied", row)
	}
}

func TestRefreshPRsCountsFailedFetches(t *testing.T) {
	m := sizedTestModel(120, 24)
	m.deps.PRRow = func(_ context.Context, t task.Task, _ bool) prstatus.Bar {
		b := prstatus.ForTask(t)
		b.Repos = []prstatus.Repo{{Name: "backend"}}
		if t.Slug == "bravo" {
			b.Repos[0].Err = errors.New("gh: rate limited").Error()
		}
		return b
	}
	m, _ = update(m, tasksMsg{tasks: []task.Task{prTask("alpha"), prTask("bravo")}})
	m, cmd := update(m, altRuneMsg("r"))
	m = applyMsgs[prRowsMsg](m, runCmd(cmd))
	if want := "refreshed pull requests for 2 tasks; 1 could not reach GitHub"; m.message != want {
		t.Errorf("message = %q, want %q", m.message, want)
	}
}

func TestRefreshPRsWithNothingOpenSaysSo(t *testing.T) {
	loads := &prLoads{prs: map[string]gh.PR{"alpha": {Number: 8, State: gh.StateMerged}}}
	m := loadedColumn(t, loads, prTask("alpha"))
	if m, cmd := update(m, altRuneMsg("r")); cmd != nil || m.message != "no open pull requests to refresh" {
		t.Errorf("cmd %v, message %q; want no load and a note", cmd != nil, m.message)
	}
}

func TestRefreshPRsWithPRStatusOffSaysWhy(t *testing.T) {
	m := prTestModel(nil, 120, prTask("alpha"))
	if m, cmd := update(m, altRuneMsg("r")); cmd != nil || m.message != prRefreshOff {
		t.Errorf("cmd %v, message %q; want no load and %q", cmd != nil, m.message, prRefreshOff)
	}
}

// Neither a second press nor the column's tick starts a load while a refresh runs.
func TestRefreshPRsIsNotOvertakenWhileItRuns(t *testing.T) {
	m := loadedColumn(t, &prLoads{}, prTask("alpha"))
	m, _ = update(m, altRuneMsg("r"))
	if _, cmd := update(m, altRuneMsg("r")); cmd != nil {
		t.Error("a second press started another refresh")
	}
	if cmd := m.loadPRRows(); cmd != nil {
		t.Error("the column's tick started a load during the refresh")
	}
}
