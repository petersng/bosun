package tui

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/task"
)

// prTask builds a minimal task whose bar has a workspace, worktree and branch.
func prTask(slug string) task.Task {
	return task.Task{Slug: slug, Status: task.StatusIdle, File: &task.File{
		Slug: slug, Workspace: "acme", Branch: "you/" + slug, Repos: []task.RepoRef{{Name: "backend"}},
	}}
}

// prLoads records every PR load and answers with the task's PR in prs, or
// open PR #7 for every task when prs is nil.
type prLoads struct {
	mu    sync.Mutex
	calls []string // slug, with "!" appended for a forced load
	prs   map[string]gh.PR
}

// load is a Deps.PRStatus stand-in answering with a canned PR.
func (p *prLoads) load(_ context.Context, t task.Task, force bool) prstatus.Bar {
	p.mu.Lock()
	defer p.mu.Unlock()
	call := t.Slug
	if force {
		call += "!"
	}
	p.calls = append(p.calls, call)
	pr, ok := p.prs[t.Slug]
	if p.prs == nil {
		pr, ok = gh.PR{Number: 7, State: "OPEN"}, true
	}
	b := prstatus.ForTask(t)
	b.Repos = []prstatus.Repo{{Name: "backend"}}
	if ok {
		b.Repos[0].PR = pr
	}
	return b
}

// row is a Deps.PRRow stand-in.
func (p *prLoads) row(ctx context.Context, t task.Task, force bool) prstatus.Bar {
	return p.load(ctx, t, force)
}

// seen snapshots the recorded calls.
func (p *prLoads) seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.calls...)
}

// columnMsg is a full PR column load of bars, landing as the latest load.
func columnMsg(m Model, bars map[string]prstatus.Bar) prRowsMsg {
	return prRowsMsg{seq: m.prRowsLoad.seq, bars: bars}
}

// prTestModel is a sized model wired to loads (unless nil) and loaded with tasks.
func prTestModel(loads *prLoads, width int, tasks ...task.Task) Model {
	m := sizedTestModel(width, 24)
	if loads != nil {
		m.deps.PRStatus = loads.load
	}
	m, _ = update(m, tasksMsg{tasks: tasks})
	return m
}

// applyMsgs feeds every T among msgs back into m.
func applyMsgs[T tea.Msg](m Model, msgs []tea.Msg) Model {
	for _, msg := range msgs {
		if tm, ok := msg.(T); ok {
			m, _ = update(m, tm)
		}
	}
	return m
}

// prBarRow is the PR bar's line in m's view, just below the list's leading
// rule (after the preview when it shows).
func prBarRow(m Model) string {
	lines := strings.Split(m.View(), "\n")
	idx := 1
	if m.layout.ShowPreview {
		idx = m.layout.PreviewRows + 2
	}
	return lines[idx]
}

func TestPRBarShowsTheSelectedTaskBeforeAnyLoad(t *testing.T) {
	m := prTestModel(nil, 120, prTask("alpha"))
	if got, want := prBarRow(m), "acme  ⑂ alpha  you/alpha"; got != want {
		t.Errorf("PR bar row = %q, want %q", got, want)
	}
}

func TestPRBarAppliesOnlyTheLatestLoad(t *testing.T) {
	loads := &prLoads{}
	m := prTestModel(loads, 120, prTask("alpha"), prTask("bravo"))

	stale := m.loadPRBar(false, false) // for alpha
	m.moveCursor(1)
	fresh := m.loadPRBar(false, false) // for bravo

	m = applyMsgs[prBarMsg](m, runCmd(stale))
	if !m.prLoad.busy() || strings.Contains(prBarRow(m), "#7") {
		t.Fatalf("the stale load applied: inFlight %v, PR bar row %q", m.prLoad.busy(), prBarRow(m))
	}
	m = applyMsgs[prBarMsg](m, runCmd(fresh))
	if got := prBarRow(m); m.prLoad.busy() || !strings.Contains(got, "you/bravo") || !strings.Contains(got, "#7") {
		t.Errorf("inFlight %v, PR bar row %q, want bravo's bar with #7", m.prLoad.busy(), got)
	}
}

func TestSelectionSyncLoadsOnlyForANewTask(t *testing.T) {
	loads := &prLoads{}
	m := prTestModel(loads, 120, prTask("alpha"), prTask("bravo"))

	if m.prLoad.key != m.tasks[0].Key() {
		t.Fatalf("prLoadKey = %q, want the first poll to start a load for %q", m.prLoad.key, m.tasks[0].Key())
	}
	if cmd := m.syncPRBar(); cmd != nil {
		t.Error("a sync on the same selection started another load")
	}
	m.moveCursor(1)
	if cmd := m.syncPRBar(); cmd == nil {
		t.Error("moving to bravo started no load")
	}
}

func TestPRTickSkipsWhileALoadRuns(t *testing.T) {
	loads := &prLoads{}
	m := prTestModel(loads, 120, prTask("alpha"))
	m.deps.Task.Cfg.PRInterval = config.Duration(2 * time.Millisecond)

	first := m.loadPRBar(false, false)
	if cmd := m.loadPRBar(true, false); cmd != nil {
		t.Error("a tick started a load while one was running")
	}
	m = applyMsgs[prBarMsg](m, runCmd(first))

	_, cmd := update(m, tickPRMsg(time.Now()))
	runCmd(cmd)
	if got := loads.seen(); len(got) != 2 || got[1] != "alpha" {
		t.Errorf("loads = %v, want alpha twice, the tick's unforced", got)
	}
}

func TestRefreshAndAttachForceAPRLoad(t *testing.T) {
	for name, msg := range map[string]tea.Msg{
		"R":      tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("R")},
		"attach": attachDoneMsg{},
	} {
		loads := &prLoads{}
		m := prTestModel(loads, 120, prTask("alpha"))
		_, cmd := update(m, msg)
		runCmd(cmd)
		if got := loads.seen(); len(got) != 1 || got[0] != "alpha!" {
			t.Errorf("%s: loads = %v, want one forced load of alpha", name, got)
		}
	}
}

func TestPRBarIsCroppedToTheTerminalWidth(t *testing.T) {
	m := prTestModel(nil, 20, prTask("a-very-long-task-name"))
	if got := ansi.StringWidth(prBarRow(m)); got > 20 {
		t.Errorf("PR bar row is %d columns, want at most 20: %q", got, prBarRow(m))
	}
}

// prColumnModel is a sized model with its PR column wired to loads, returning
// the unrun load command.
func prColumnModel(loads *prLoads, tasks ...task.Task) (Model, tea.Cmd) {
	return prColumnModelAt(120, loads, tasks...)
}

// prColumnModelAt is prColumnModel at a chosen terminal width.
func prColumnModelAt(width int, loads *prLoads, tasks ...task.Task) (Model, tea.Cmd) {
	m := sizedTestModel(width, 24)
	m.deps.PRRow = loads.row
	return update(m, tasksMsg{tasks: tasks})
}

// rowOf is slug's list row, its trailing padding trimmed.
func rowOf(m Model, slug string) string {
	for _, t := range m.tasks {
		if t.Slug == slug {
			return strings.TrimRight(m.rowView(t), " ")
		}
	}
	return ""
}

// With no loader the column drops and gives its width to BRANCH.
func TestPRColumnShowsOnlyWithALoader(t *testing.T) {
	// Narrow enough that BRANCH is under its ceiling either way.
	off := prTestModel(nil, 90, prTask("alpha"))
	if strings.Contains(off.columnHeaderLine(), " PR ") {
		t.Errorf("no loader, header = %q, want no PR column", off.columnHeaderLine())
	}
	on, _ := prColumnModelAt(90, &prLoads{}, prTask("alpha"))
	if !strings.Contains(on.columnHeaderLine(), " PR ") {
		t.Errorf("with a loader, header = %q, want a PR column", on.columnHeaderLine())
	}
	if on.columnWidths().Branch >= off.columnWidths().Branch {
		t.Errorf("BRANCH is %d with the PR column and %d without, want it to give way",
			on.columnWidths().Branch, off.columnWidths().Branch)
	}
}

// Rows stay blank until the first poll's single load lands, then show their own PR.
func TestPRColumnLoadsEveryTaskOnTheFirstPoll(t *testing.T) {
	rows := &prLoads{prs: map[string]gh.PR{
		"alpha": {Number: 7, State: "OPEN", Pending: 2, Total: 3},
		"bravo": {Number: 8, State: "MERGED"},
	}}
	orphan := task.Task{Slug: "delta", Session: "bosun/delta", Status: task.StatusOrphan}
	m, cmd := prColumnModel(rows, prTask("alpha"), prTask("bravo"), prTask("charlie"), orphan)

	if row := rowOf(m, "charlie"); strings.HasSuffix(row, "-") {
		t.Errorf("before any load, charlie's row = %q, want no PR cell yet", row)
	}
	m = applyMsgs[prRowsMsg](m, runCmd(cmd))
	if got := rows.seen(); len(got) != 3 {
		t.Fatalf("row loads = %v, want one per task but the orphan", got)
	}
	for slug, want := range map[string]string{"alpha": "#7 ◷ 2", "bravo": "#8 merged", "charlie": "-"} {
		if row := rowOf(m, slug); !strings.HasSuffix(row, want) {
			t.Errorf("%s's row = %q, want it to end with %q", slug, row, want)
		}
	}
}

func TestPRColumnTickSkipsWhileALoadRuns(t *testing.T) {
	rows := &prLoads{}
	m, first := prColumnModel(rows, prTask("alpha"))

	if _, cmd := update(m, tickPRRowsMsg(time.Now())); len(runCmd(cmd)) != 1 {
		t.Error("a tick started a load while one was running")
	}
	m = applyMsgs[prRowsMsg](m, runCmd(first))
	if cmd := m.syncPRRows(); cmd != nil {
		t.Error("a poll after a landed load started another")
	}
	_, cmd := update(m, tickPRRowsMsg(time.Now()))
	runCmd(cmd)
	if got := rows.seen(); len(got) != 2 {
		t.Errorf("row loads = %v, want the first poll's and the tick's", got)
	}
}

// A row keeps the bar's fresher load over the column's, even after the cursor leaves.
func TestPRColumnKeepsTheBarsFresherLoad(t *testing.T) {
	rows := &prLoads{prs: map[string]gh.PR{"alpha": {Number: 7, State: "OPEN", Pending: 1, Total: 1}}}
	m, cmd := prColumnModel(rows, prTask("alpha"), prTask("bravo"))
	m = applyMsgs[prRowsMsg](m, runCmd(cmd))

	bar := prstatus.ForTask(m.tasks[0])
	bar.Repos = []prstatus.Repo{{Name: "backend", PR: gh.PR{Number: 7, State: "OPEN", Total: 1, MergeState: "CLEAN"}}}
	m, _ = update(m, prBarMsg{key: m.tasks[0].Key(), seq: m.prLoad.seq, bar: bar})
	if row := rowOf(m, "alpha"); !strings.HasSuffix(row, "#7 ✔ ready") {
		t.Errorf("selected row = %q, want the bar's #7 ✔ ready", row)
	}

	m.moveCursor(1)
	if row := rowOf(m, "alpha"); !strings.HasSuffix(row, "#7 ✔ ready") {
		t.Errorf("after the cursor left, row = %q, want it to keep #7 ✔ ready", row)
	}
}

// The row fill keeps the PR hyperlink whole and its glyph colored.
func TestFilledRowKeepsThePRLink(t *testing.T) {
	const url = "https://github.com/petersng/bosun/pull/7"
	rows := &prLoads{prs: map[string]gh.PR{"alpha": {Number: 7, URL: url, State: "OPEN", Failed: 1, Total: 1}}}
	m, cmd := prColumnModel(rows, prTask("alpha"))
	m = applyMsgs[prRowsMsg](m, runCmd(cmd))
	m.color = true
	m.deps.Task.Cfg.SelectedRowColor = "5"

	row := m.rowView(m.tasks[0])
	for _, want := range []string{"\x1b]8;;" + url + "\x1b\\", "\x1b]8;;\x1b\\", "\x1b[31m✖ 1\x1b[0m\x1b[45m"} {
		if !strings.Contains(row, want) {
			t.Errorf("filled row = %q, missing %q", row, want)
		}
	}
}
