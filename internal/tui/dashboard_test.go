package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/google/go-cmp/cmp"
	"github.com/muesli/termenv"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/render/rendertest"
	"github.com/petersng/bosun/internal/task"
)

// testConfig sets every interval the dashboard ticks on, short enough that tests
// driving ticks never wait long.
func testConfig() *config.Config {
	return &config.Config{
		PollInterval:   config.Duration(time.Millisecond),
		GitInterval:    config.Duration(time.Millisecond),
		PRInterval:     config.Duration(time.Millisecond),
		PreviewRatio:   0.6,
		PreviewMinRows: 6,
		ListMinRows:    5,
	}
}

func testPaths() paths.Paths {
	return paths.Paths{Config: "/home/user/.config/bosun/config.toml"}
}

func nilReconcile(context.Context) ([]task.Task, error) { return nil, nil }

// newTestModel wires reconcile as both the full and the status-only poll.
func newTestModel(reconcile func(context.Context) ([]task.Task, error)) Model {
	return New(Deps{Task: task.Deps{Cfg: testConfig(), Paths: testPaths()}, Reconcile: reconcile, ReconcileStatus: reconcile})
}

// update is Model.Update with its result asserted back to Model.
func update(m Model, msg tea.Msg) (Model, tea.Cmd) {
	next, cmd := m.Update(msg)
	return next.(Model), cmd
}

// runCmd runs cmd, recursing into any tea.BatchMsg, and returns every message.
func runCmd(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	batch, ok := msg.(tea.BatchMsg)
	if !ok {
		return []tea.Msg{msg}
	}
	var out []tea.Msg
	for _, c := range batch {
		out = append(out, runCmd(c)...)
	}
	return out
}

// quits reports whether cmd, run to completion, quits the program.
func quits(cmd tea.Cmd) bool {
	for _, msg := range runCmd(cmd) {
		if _, ok := msg.(tea.QuitMsg); ok {
			return true
		}
	}
	return false
}

// drainAll drives m through cmd and every cmd its messages produce until none
// remain, for async flows a single runCmd pass would miss.
func drainAll(m Model, cmd tea.Cmd) Model {
	for cmd != nil {
		var next []tea.Cmd
		for _, msg := range runCmd(cmd) {
			if msg == nil {
				continue
			}
			var c tea.Cmd
			m, c = update(m, msg)
			if c != nil {
				next = append(next, c)
			}
		}
		cmd = nil
		if len(next) > 0 {
			cmd = tea.Batch(next...)
		}
	}
	return m
}

func findTasksMsg(t *testing.T, msgs []tea.Msg) tasksMsg {
	t.Helper()
	for _, msg := range msgs {
		if tm, ok := msg.(tasksMsg); ok {
			return tm
		}
	}
	t.Fatalf("no tasksMsg among %v", msgs)
	return tasksMsg{}
}

func slugOrder(tasks []task.Task) []string {
	out := make([]string, len(tasks))
	for i, tk := range tasks {
		out[i] = tk.Slug
	}
	return out
}

// forceColorlessProfile pins lipgloss's renderer so goldens never depend on
// TERM, COLORTERM or a tty, restoring the profile after the test.
func forceColorlessProfile(t *testing.T) {
	t.Helper()
	prev := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.Ascii)
	t.Cleanup(func() { lipgloss.SetColorProfile(prev) })
}

// pinClock fixes the model's and preview's clock so goldens, "stale Ns" and
// row ages never depend on when the render ran.
func pinClock(m *Model) {
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return at }
	m.preview.now = m.now
}

// sizedTestModel is a model with a pinned clock, the given size, and color off.
func sizedTestModel(width, height int) Model {
	m := newTestModel(nilReconcile)
	m.color = false
	pinClock(&m)
	m, _ = update(m, tea.WindowSizeMsg{Width: width, Height: height})
	return m
}

// markerCell is the attention marker's cell, right after an unstyled row's cursor.
func markerCell(row string) string {
	return row[colCursor : colCursor+listWidths.Marker]
}

// goldenTestModel is a sized model showing rendertest.GoldenTasks with their
// workspaces declared and a PR column load landed: checks running, ready to
// merge, and no PR.
func goldenTestModel(width int) Model {
	m := sizedTestModel(width, 24)
	m.deps.Task.Cfg.Repos = []config.Repo{{Name: "backend", Path: "/src/backend"}}
	m.deps.Task.Cfg.Workspaces = goldenWorkspaces()
	m.deps.PRRow = (&prLoads{}).row
	m, _ = update(m, tasksMsg{tasks: rendertest.GoldenTasks()})
	prs := map[string]gh.PR{
		"email-notifications": {Number: 41, State: "OPEN", Unresolved: 2, Pending: 3, Total: 5},
		"index-perf":          {Number: 12, State: "OPEN", Total: 4, MergeState: "CLEAN"},
	}
	rows := map[string]prstatus.Bar{}
	for _, t := range m.tasks {
		rows[t.Key()] = prstatus.Bar{Repos: []prstatus.Repo{{Name: "backend", PR: prs[t.Slug]}}}
	}
	m, _ = update(m, columnMsg(m, rows))
	return m
}

// goldenWorkspaces declares every workspace rendertest.GoldenTasks records, each
// holding the one configured repo.
func goldenWorkspaces() []config.Workspace {
	var workspaces []config.Workspace
	seen := map[string]bool{}
	for _, t := range rendertest.GoldenTasks() {
		if name := t.File.Workspace; name != "backend" && !seen[name] {
			seen[name] = true
			workspaces = append(workspaces, config.Workspace{Name: name, Repos: []string{"backend"}})
		}
	}
	return workspaces
}

// goldenFixedWidth is every golden row cell's width but BRANCH's.
func goldenFixedWidth() int {
	m := goldenTestModel(0)
	return rowFixedWidth(m.columnWidths())
}

// View() matches testdata/dashboard.golden byte for byte.
func TestDashboardRendersTasks(t *testing.T) {
	forceColorlessProfile(t)

	m := goldenTestModel(120) // wide enough to show every dashboard column

	got := m.View()

	want, err := os.ReadFile("testdata/dashboard.golden")
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("dashboard view does not match golden:\ngot:\n%s\nwant:\n%s", got, want)
	}

	first := rendertest.GoldenTasks()[0].File
	for _, substr := range []string{
		"email-notifications", "index-perf", "reconnect-bug", "socket reconnect",
		first.Workspace, "backend", first.Branch,
		"waiting", "running", "idle",
		"#41 💬 2 ◷ 3",
	} {
		if !strings.Contains(got, substr) {
			t.Errorf("view missing %q:\n%s", substr, got)
		}
	}
}

// No row overruns the terminal, since an overrunning row wraps and pushes the menu off screen.
func TestDashboardRowsFitTheTerminalWidth(t *testing.T) {
	forceColorlessProfile(t)

	for _, width := range []int{80, 100, 60} {
		m := goldenTestModel(width)
		m.toggleExpand()

		for i, line := range strings.Split(m.View(), "\n") {
			if got := len([]rune(line)); got > width {
				t.Errorf("width %d: line %d is %d columns wide:\n%q", width, i+1, got, line)
			}
		}
	}
}

// A wider terminal shows more of the branch.
func TestBranchColumnSpendsTheWidthTheTerminalLeaves(t *testing.T) {
	shown := func(width int) string {
		m := goldenTestModel(width)
		return m.rowView(m.tasks[0])
	}

	fixed := goldenFixedWidth()
	narrowWidth, wideWidth := fixed+12, fixed+colBranchMax
	narrow, wide := shown(narrowWidth), shown(wideWidth)
	if ansi.StringWidth(narrow) != narrowWidth || ansi.StringWidth(wide) != wideWidth {
		t.Fatalf("rows are %d and %d wide, want them filling %d and %d",
			ansi.StringWidth(narrow), ansi.StringWidth(wide), narrowWidth, wideWidth)
	}
	branch := rendertest.GoldenTasks()[0].File.Branch
	if !strings.Contains(narrow, branch[:9]+"...") {
		t.Errorf("the narrow row does not mark its truncated branch: %q", narrow)
	}
	if !strings.Contains(wide, branch[:17]+"...") {
		t.Errorf("the wide row does not spend its extra width on the branch: %q", wide)
	}
}

// BRANCH stops growing at its ceiling, so a wide terminal never strands STATUS and PR behind
// blanks.
func TestBranchColumnStopsAtItsCeiling(t *testing.T) {
	m := goldenTestModel(goldenFixedWidth() + colBranchMax + 40)

	if got := m.columnWidths().Branch; got != colBranchMax {
		t.Errorf("BRANCH is %d wide on a very wide terminal, want the ceiling %d", got, colBranchMax)
	}
}

// A setup failure is counted in the header and flags its row.
func TestDashboardFlagsASetupFailure(t *testing.T) {
	m := sizedTestModel(100, 24)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusIdle, File: &task.File{
			Agent: "claude",
			Setup: task.Setup{State: task.SetupFailed, Repos: map[string]task.RepoSetup{
				"acme-shared": {State: task.SetupFailed, FailedCmd: "pnpm install", Exit: 1},
			}},
		}},
		{Slug: "bravo", Status: task.StatusIdle, File: &task.File{Agent: "claude"}},
	}})

	if !strings.Contains(m.headerView(), "1 setup failed") {
		t.Errorf("header does not count the failed setup: %q", m.headerView())
	}

	failed, healthy := m.rowView(m.tasks[0]), m.rowView(m.tasks[1])
	if got := markerCell(failed); got != "!" || strings.Contains(failed, "! alpha") {
		t.Errorf("failed row does not lead with the flag marker: %q", failed)
	}
	if strings.Contains(healthy, "!") {
		t.Errorf("healthy row carries a flag marker: %q", healthy)
	}
	if note := m.selectedRowNote(); !strings.Contains(note, "acme-shared") || !strings.Contains(note, "S") {
		t.Errorf("row note = %q, want it to name the broken repo and the key that shows why", note)
	}
}

// A poll error explains itself in a banner that replaces the key menu, with no keypress needed.
func TestPollErrorExplainsItselfInTheBannerWithoutAKeypress(t *testing.T) {
	m := sizedTestModel(80, 24)
	m, _ = update(m, tasksMsg{
		tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}},
		err:   errors.New("acme-app: git status exit 128, dubious ownership"),
	})

	lines := strings.Split(m.View(), "\n")
	banner := lines[len(lines)-1]
	for _, want := range []string{"acme-app", "dubious ownership", "x dismiss"} {
		if !strings.Contains(banner, want) {
			t.Errorf("banner %q does not contain %q", banner, want)
		}
	}
	if strings.Contains(m.headerView(), "poll error") || strings.Contains(m.headerView(), "!!") {
		t.Errorf("header still carries the error marker: %q", m.headerView())
	}
}

// The list is sized on its rendered lines, not the task count, so every task shows while the
// preview has slack.
func TestListShowsEveryTaskWhileThePreviewHasSlack(t *testing.T) {
	// 6 tasks is the boundary: the list is already at its full share, so the
	// preview holds no slack to give back and scrolling takes over.
	for _, count := range []int{4, 5} {
		m := sizedTestModel(80, 24)
		m, _ = update(m, tasksMsg{tasks: manyTasks(count)})

		if got := m.taskRowBudget(); got < count {
			t.Errorf("%d tasks: row budget = %d, want room for every task (ListRows %d)", count, got, m.layout.ListRows)
		}
		if m.layout.PreviewRows < m.previewMinRows() {
			t.Errorf("%d tasks: PreviewRows = %d, below the minimum of %d", count, m.layout.PreviewRows, m.previewMinRows())
		}

		view := m.View()
		for _, tk := range m.tasks {
			if !strings.Contains(view, tk.Slug) {
				t.Errorf("%d tasks: %q is not on screen while the preview has slack:\n%s", count, tk.Slug, view)
			}
		}
	}
}

// The filter line is reserved up front, so opening it costs no task row.
func TestOpeningTheFilterCostsNoTaskRow(t *testing.T) {
	for _, count := range []int{3, 4} {
		m := sizedTestModel(80, 24)
		m, _ = update(m, tasksMsg{tasks: manyTasks(count)})

		m, _ = update(m, runeMsg("/"))
		view := m.View()
		for _, tk := range m.tasks {
			if !strings.Contains(view, tk.Slug) {
				t.Errorf("%d tasks: %q fell off the list once the filter opened:\n%s", count, tk.Slug, view)
			}
		}
	}
}

// The empty state's repo counts tell a new user whether n has workspaces to offer.
func TestEmptyStateNamesTheRepoCounts(t *testing.T) {
	m := newTestModel(nilReconcile)
	// Discovery is only asked for by a poll that found nothing.
	m, _ = update(m, tasksMsg{})
	m, _ = update(m, discoveryMsg("3 repos, 7 found"))

	if got := m.headerView(); !strings.Contains(got, "0 tasks") || !strings.Contains(got, "3 repos, 7 found") {
		t.Errorf("empty header = %q, want the task and repo counts", got)
	}

	// With rows on screen the status counts replace the repo counts.
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}})
	if got := m.headerView(); strings.Contains(got, "found") {
		t.Errorf("header = %q, want no discovery counts once tasks exist", got)
	}
}

func TestExpandedRowNamesRepoStateDirAgentAgeAndSetup(t *testing.T) {
	m := sizedTestModel(100, 30)
	// ListMin 5 leaves 3 task lines after the header and thin rule; this row's
	// detail is 3 lines, so bump it by one.
	m.deps.Task.Cfg.ListMinRows = 6
	m, _ = update(m, tasksMsg{tasks: []task.Task{{
		Slug:   "alpha",
		Status: task.StatusIdle,
		Dir:    "/home/user/.bosun/worktrees/alpha",
		File: &task.File{
			Agent: "claude", Branch: "you/alpha",
			CreatedAt: m.now().Add(-2 * time.Hour),
			Setup:     task.Setup{State: task.SetupDone},
		},
		Repos: []task.RepoState{
			{Name: "acme-api", Status: git.Status{Staged: 4}},
			{Name: "acme-app"},
		},
	}}})
	m.toggleExpand()

	want := []string{
		"    acme-api             +4",
		"    acme-app             clean",
		"    /home/user/.bosun/worktrees/alpha - agent claude - created 2h ago - setup ok",
	}
	if diff := cmp.Diff(want, m.detailLines(m.tasks[0])); diff != "" {
		t.Errorf("expanded row (-want +got):\n%s", diff)
	}
	if view := m.View(); !strings.Contains(view, strings.Join(want, "\n")) {
		t.Errorf("view does not show the expanded lines under the row:\n%s", view)
	}
}

// assertStatusLines fails the test unless lines end with m.statusLines().
func assertStatusLines(t *testing.T, m Model, lines []string) {
	t.Helper()
	want := m.statusLines()
	if len(lines) < len(want) {
		t.Fatalf("view has %d lines, want at least the %d under the list", len(lines), len(want))
	}
	for i, w := range want {
		n := len(lines) - len(want) + i
		if lines[n] != w {
			t.Errorf("line %d = %q, want %q", n+1, lines[n], w)
		}
	}
}

// The view is exactly TermRows lines with the preview shown, larger, or hidden.
func TestDashboardViewFillsTerminalExactly(t *testing.T) {
	cases := []struct {
		name            string
		width, height   int
		taskCount       int
		wantShowPreview bool
	}{
		{"short terminal hides the preview", 80, 14, 5, false},
		{"tall terminal, preview larger than the list", 80, 40, 20, true},
		{"preview absorbs slack from a short task list", 80, 24, 3, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := newTestModel(nilReconcile)
			m, _ = update(m, tea.WindowSizeMsg{Width: c.width, Height: c.height})
			m, _ = update(m, tasksMsg{tasks: manyTasks(c.taskCount)})

			if m.layout.ShowPreview != c.wantShowPreview {
				t.Fatalf("ShowPreview = %v, want %v (setup assumption via the real layoutFor path)", m.layout.ShowPreview, c.wantShowPreview)
			}

			view := m.View()
			lines := strings.Split(view, "\n")
			if len(lines) != c.height {
				t.Errorf("line count = %d, want %d (TermRows):\n%s", len(lines), c.height, view)
			}
			assertStatusLines(t, m, lines)
		})
	}
}

// The short-terminal fallback switches at dashboardChrome, the same threshold layoutFor uses.
func TestDashboardViewGuardMatchesComputesThreshold(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: manyTasks(5)})

	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: dashboardChrome - 1})
	if got, want := m.View(), m.dashboardViewUnbounded(); got != want {
		t.Errorf("below dashboardChrome: View() did not take the unbounded path\ngot:\n%s\nwant:\n%s", got, want)
	}

	for _, height := range []int{dashboardChrome, dashboardChrome + 1} {
		m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: height})
		if lines := strings.Split(m.View(), "\n"); len(lines) != height {
			t.Errorf("height %d: line count = %d, want exactly %d:\n%s", height, len(lines), height, m.View())
		}
	}
}

// isHeavyRule reports whether line is the bare heavy rule or the preview's titled one.
func isHeavyRule(m Model, line string) bool {
	if line == titledRule("", m.termCols, m.color) {
		return true
	}
	return m.layout.ShowPreview && line == titledRule(m.preview.headerLine(), m.termCols, m.color)
}

// No two heavy rules render back to back.
func TestBarLeadsListWithNoAdjacentRules(t *testing.T) {
	for _, c := range []struct {
		name            string
		height          int
		taskCount       int
		wantShowPreview bool
	}{
		{"preview shown", 40, 20, true},
		{"preview hidden", 14, 5, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newTestModel(nilReconcile)
			m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: c.height})
			m, _ = update(m, tasksMsg{tasks: manyTasks(c.taskCount)})
			if m.layout.ShowPreview != c.wantShowPreview {
				t.Fatalf("ShowPreview = %v, want %v (setup assumption via the real layoutFor path)", m.layout.ShowPreview, c.wantShowPreview)
			}

			lines := strings.Split(m.View(), "\n")
			for i := 0; i+1 < len(lines); i++ {
				if isHeavyRule(m, lines[i]) && isHeavyRule(m, lines[i+1]) {
					t.Errorf("lines %d and %d are both heavy rules, want never two in a row:\n%q\n%q", i, i+1, lines[i], lines[i+1])
				}
			}

			barIdx := 1
			if m.layout.ShowPreview {
				barIdx = m.layout.PreviewRows + 2
			}
			if got, want := lines[barIdx], m.prBarLine(); got != want {
				t.Errorf("bar line at %d = %q, want %q", barIdx, got, want)
			}
			if got := lines[barIdx-1]; !isHeavyRule(m, got) {
				t.Errorf("line above the bar = %q, want the heavy rule that marks it as bosun's own", got)
			}
			if got, want := lines[barIdx+1], thinRule(m.termCols, m.color); got != want {
				t.Errorf("line after the bar = %q, want the thin rule %q", got, want)
			}
			if got, want := lines[barIdx+2], m.columnHeaderLine(); got != want {
				t.Errorf("line after the thin rule = %q, want the column header %q", got, want)
			}
		})
	}
}

// With no tasks, the empty state follows the bar directly with no thin rule.
func TestEmptyStateShowsNoThinRule(t *testing.T) {
	m := sizedTestModel(80, 24)

	lines := m.listLines()
	if len(lines) == 0 {
		t.Fatal("empty state rendered no lines at all")
	}
	if got := lines[0]; got == thinRule(m.termCols, m.color) {
		t.Errorf("empty state leads with the thin rule: %q", got)
	}
	for _, line := range lines {
		if line == thinRule(m.termCols, m.color) {
			t.Errorf("empty state view contains the thin rule: %q", line)
		}
	}
}

// Expanding a row on a tall terminal keeps the other tasks, since renderWindow gets the real list
// budget.
func TestDashboardExpandDoesNotStarveOtherTasksOnATallTerminal(t *testing.T) {
	m := newTestModel(nilReconcile)
	// ListMin 5 leaves room for one repo line once the thin rule takes a line, so
	// bump it by one to fit both of dash-one's repos and dash-two.
	m.deps.Task.Cfg.ListMinRows = 6
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 30})
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "dash-one", Status: task.StatusIdle, Repos: []task.RepoState{{Name: "repo-a"}, {Name: "repo-b"}}},
		{Slug: "dash-two", Status: task.StatusIdle},
	}})
	if m.layout.ListRows != 6 {
		t.Fatalf("ListRows = %d, want the configured ListMin of 6, not the raw task count of 2 (setup assumption via the real layoutFor path)", m.layout.ListRows)
	}

	m.toggleExpand()
	if !m.expanded {
		t.Fatal("setup: tab did not expand the selected row")
	}

	view := m.View()
	for _, want := range []string{"dash-one", "dash-two", "repo-a", "repo-b"} {
		if !strings.Contains(view, want) {
			t.Errorf("view missing %q after expanding dash-one:\n%s", want, view)
		}
	}
	if lines := strings.Split(view, "\n"); len(lines) != 30 {
		t.Errorf("line count = %d, want 30 even with a row expanded:\n%s", len(lines), view)
	}
}

// Menu entries drop whole, and "? more" closes the menu.
func TestKeyMenuDropsWholeEntriesAndPointsAtHelp(t *testing.T) {
	m := newTestModel(nilReconcile)
	m.color = false
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}})

	full := m.keyMenu()
	if !strings.HasSuffix(full, "? help") || strings.Contains(full, "more") {
		t.Fatalf("unsized menu = %q, want every entry, closing with ? help", full)
	}
	if strings.Contains(full, m.keys.Up.Help().Key) {
		t.Errorf("menu = %q, want the movement keys left to the help screen", full)
	}
	entries := strings.Split(full, menuSeparator)

	for _, width := range []int{40, 80} {
		m, _ = update(m, tea.WindowSizeMsg{Width: width, Height: 24})
		menu := m.keyMenu()
		if got := ansi.StringWidth(menu); got > width {
			t.Errorf("width %d: menu is %d cells wide: %q", width, got, menu)
		}
		if !strings.HasSuffix(menu, menuSeparator+"? more") {
			t.Fatalf("width %d: menu = %q, want it to close with ? more", width, menu)
		}
		kept := strings.Split(strings.TrimSuffix(menu, menuSeparator+"? more"), menuSeparator)
		if diff := cmp.Diff(entries[:len(kept)], kept); diff != "" {
			t.Errorf("width %d: menu is not a whole-entry prefix of the full menu (-want +got):\n%s", width, diff)
		}
	}

	m, _ = update(m, tea.WindowSizeMsg{Width: ansi.StringWidth(full), Height: 24})
	if got := m.keyMenu(); got != full {
		t.Errorf("menu at exactly its own width = %q, want the whole menu %q", got, full)
	}
}

// With no overflow text, the last entry keeps its own description.
func TestFitMenuKeepsLastWithoutOverflow(t *testing.T) {
	helps := []key.Help{
		{Key: "a", Desc: "aaa"},
		{Key: "b", Desc: "bbb"},
		{Key: "c", Desc: "ccc"},
	}
	last := key.Help{Key: "z", Desc: "close"}
	plain := func(s lipgloss.Style, text string) string { return text }

	got := fitMenu(helps, last, 10, "", plain)

	if !strings.HasSuffix(got, "z close") {
		t.Errorf("fitMenu(overflow=%q) = %q, want it to close with last's own description %q", "", got, "z close")
	}
	if strings.Contains(got, "more") {
		t.Errorf("fitMenu(overflow=%q) = %q, want no overflow text substituted", "", got)
	}
}

// A row carries its status color; the waiting row is second, since the selected row's fill owns
// its cells.
func TestDashboardRowAppliesStatusColor(t *testing.T) {
	m := newTestModel(nilReconcile) // New defaults m.color to true
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusRunning},
		{Slug: "beta", Status: task.StatusWaiting},
	}})

	got := m.View()
	if !strings.Contains(got, "\x1b") {
		t.Errorf("view with color enabled contains no escape byte:\n%s", got)
	}
	// Spelled out rather than built from render, so a wrong style or width fails here.
	want := "\x1b[1;33mwaiting         \x1b[0m"
	if !strings.Contains(got, want) {
		t.Errorf("view does not contain the styled status cell %q:\n%s", want, got)
	}
}

// Only the selected row gets the full-width fill, and its cells stay plain.
func TestDashboardFillsTheSelectedRow(t *testing.T) {
	m := newTestModel(nilReconcile) // New defaults m.color to true
	m, _ = update(m, tea.WindowSizeMsg{Width: 100, Height: 40})
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusRunning},
		{Slug: "beta", Status: task.StatusRunning},
	}})
	m.deps.Task.Cfg.SelectedRowColor = "5"

	selected, other := m.rowView(m.tasks[0]), m.rowView(m.tasks[1])
	if !strings.HasPrefix(selected, "\x1b[45m") || !strings.HasSuffix(selected, "\x1b[0m") {
		t.Errorf("selected row is not wrapped in the configured background: %q", selected)
	}
	if got := ansi.StringWidth(selected); got != m.termCols {
		t.Errorf("filled row is %d columns wide, want the terminal's %d: %q", got, m.termCols, selected)
	}
	if inner := strings.TrimSuffix(strings.TrimPrefix(selected, "\x1b[45m"), "\x1b[0m"); strings.Contains(inner, "\x1b") {
		t.Errorf("filled row styles its own cells, which would end the fill early: %q", selected)
	}
	if strings.Contains(other, "\x1b[45m") {
		t.Errorf("unselected row is filled too: %q", other)
	}
}

// The red marker survives the fill, which resumes after its reset.
func TestDashboardFillsPastTheMarker(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tea.WindowSizeMsg{Width: 100, Height: 40})
	m, _ = update(m, tasksMsg{tasks: []task.Task{failedSetupTask("pnpm install")}})
	m.deps.Task.Cfg.SelectedRowColor = "5"

	row := m.rowView(m.tasks[0])
	if want := "\x1b[1;31m!\x1b[0m\x1b[45m"; !strings.Contains(row, want) {
		t.Errorf("row does not resume its fill right after the red marker %q: %q", want, row)
	}
}

// With the highlight off, the selected row keeps its status color.
func TestSelectedRowColorNoneLeavesTheRowUnfilled(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tea.WindowSizeMsg{Width: 100, Height: 40})
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusWaiting}}})
	m.deps.Task.Cfg.SelectedRowColor = config.ColorNone

	row := m.rowView(m.tasks[0])
	if strings.Contains(row, "\x1b[4") {
		t.Errorf("row is still filled with a background: %q", row)
	}
	if !strings.Contains(row, "\x1b[1;33mwaiting") {
		t.Errorf("row lost its status color with the highlight off: %q", row)
	}
}

// Messages name the bound keys, not a hardcoded n or ?.
func TestDashboardMessagesReadKeyTextFromKeymap(t *testing.T) {
	m := newTestModel(nilReconcile)
	m.keys.New = key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "new task"))
	m.keys.Help = key.NewBinding(key.WithKeys("z"), key.WithHelp("z", "help"))

	empty := m.emptyView()
	if strings.Contains(empty, "press n ") || strings.Contains(empty, "? for help") {
		t.Errorf("empty view still names the default keys after a rebind:\n%s", empty)
	}
	if !strings.Contains(empty, "press x ") || !strings.Contains(empty, "z for help") {
		t.Errorf("empty view does not name the rebound keys:\n%s", empty)
	}

	cfg := testConfig()
	m2 := New(Deps{Task: task.Deps{Cfg: cfg, Paths: testPaths()}, Reconcile: nilReconcile, ReconcileStatus: nilReconcile})
	m2.keys.New = m.keys.New
	m2 = drainAll(m2, m2.handleNew())
	if !strings.Contains(m2.message, "press x again") {
		t.Errorf("no-task-sources message does not name the rebound key: %q", m2.message)
	}

	// Through the real ? transition, so the help screen under test is the user's.
	m, _ = update(m, runeMsg("z"))
	if m.screen != screenHelp {
		t.Fatalf("screen = %v after the rebound help key, want screenHelp", m.screen)
	}
	help := m.View()
	if strings.Contains(help, "? to go back") {
		t.Errorf("help view still names the default key after a rebind:\n%s", help)
	}
	if !strings.Contains(help, "z to go back") {
		t.Errorf("help view does not name the rebound key:\n%s", help)
	}
}

// The header counts waiting tasks, since rows are ordered by slug and pending work could sit
// anywhere.
func TestDashboardHeaderCountsWaiting(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusWaiting},
		{Slug: "bravo", Status: task.StatusWaiting},
		{Slug: "charlie", Status: task.StatusRunning},
	}})

	if got := m.View(); !strings.Contains(got, "2 waiting") {
		t.Errorf("header missing \"2 waiting\":\n%s", got)
	}
}

// The empty view says to create a task, ask for help, or check the config.
func TestDashboardEmptyStateOffersHelp(t *testing.T) {
	m := newTestModel(nilReconcile)
	m.color = false
	// Through a landed poll, since before one the list spins instead.
	m, _ = update(m, tasksMsg{})
	got := m.View()

	for _, substr := range []string{"no tasks", "n new task", "? help", testPaths().Config} {
		if !strings.Contains(got, substr) {
			t.Errorf("empty view missing %q:\n%s", substr, got)
		}
	}
}

// With no workspaces, n explains rather than opening an empty picker.
func TestDashboardWithNoWorkspacesExplainsInstead(t *testing.T) {
	cfg := testConfig()
	cfg.ScanRoots = []string{t.TempDir()} // exists, but nothing in it

	m := New(Deps{Task: task.Deps{Cfg: cfg, Paths: testPaths()}, Reconcile: nilReconcile, ReconcileStatus: nilReconcile})
	m = pressNewTask(m)

	if m.screen != screenDashboard {
		t.Errorf("screen = %v, want screenDashboard: n must not open a form with nothing to build a task from", m.screen)
	}
	if !strings.Contains(m.View(), "no repos declared") {
		t.Errorf("view does not explain why n did nothing:\n%s", m.View())
	}
}

// R bypasses the discovery cache, so n offers a fresh clone at once.
func TestRefreshRescansRepos(t *testing.T) {
	root := t.TempDir()
	cfg := testConfig()
	cfg.ScanRoots = []string{root}
	cfg.ScanDepth = 2
	d := task.Deps{Cfg: cfg, Paths: paths.Paths{Cache: t.TempDir(), Worktrees: t.TempDir()}, Now: time.Now}
	if found, _ := task.Discovered(d); len(found) != 0 {
		t.Fatalf("warming scan found %v, want an empty root", found)
	}
	if err := os.MkdirAll(filepath.Join(root, "fresh", ".git"), 0o700); err != nil {
		t.Fatal(err)
	}

	m := New(Deps{Task: d, Reconcile: nilReconcile, ReconcileStatus: nilReconcile})
	m, cmd := update(m, runeMsg("R"))
	rescan, ok := findMsg[rescanMsg](runCmd(cmd))
	if !ok {
		t.Fatal("R did not rescan scan_roots")
	}
	if found, _ := task.Discovered(d); len(found) != 1 || found[0].Name != "fresh" {
		t.Errorf("cached discovery after R = %v, want the new repo", found)
	}

	m, _ = update(m, rescan)
	if m.discovery != "0 repos, 1 found" {
		t.Errorf("counts after R = %q, want the new repo counted", m.discovery)
	}
	if want := "repos rescanned, 1 new: fresh"; m.message != want {
		t.Errorf("message after R = %q, want %q", m.message, want)
	}

	m, cmd = update(m, runeMsg("R"))
	rescan, _ = findMsg[rescanMsg](runCmd(cmd))
	m, _ = update(m, rescan)
	if want := "repos rescanned, nothing new"; m.message != want {
		t.Errorf("message after a second R = %q, want %q", m.message, want)
	}
}

// During a rescan, n opens the form once the rescan lands, and R never stacks walks.
func TestNewDuringRescanWaitsForIt(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, cmd := update(m, runeMsg("R"))
	rescan, ok := findMsg[rescanMsg](runCmd(cmd))
	if !ok {
		t.Fatal("R did not rescan scan_roots")
	}
	if _, again := update(m, runeMsg("R")); again != nil {
		if _, stacked := findMsg[rescanMsg](runCmd(again)); stacked {
			t.Error("R during a rescan started a second walk")
		}
	}

	m, cmd = update(m, runeMsg("n"))
	if cmd != nil || m.formLoading {
		t.Fatal("n during a rescan started building the form")
	}
	if !strings.Contains(m.message, "rescanning repos") {
		t.Errorf("message = %q, want it to say n waits for the rescan", m.message)
	}

	m, cmd = update(m, rescan)
	if cmd == nil || !m.formLoading {
		t.Error("the rescan landing did not open the form n asked for")
	}
}

// findMsg returns the first message of type T in msgs.
func findMsg[T tea.Msg](msgs []tea.Msg) (T, bool) {
	for _, msg := range msgs {
		if t, ok := msg.(T); ok {
			return t, true
		}
	}
	var zero T
	return zero, false
}

// Row order ignores status, since a status-sorted list would slide rows under the cursor.
func TestDashboardRowOrderIsStableAcrossStatusChange(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusIdle},
		{Slug: "bravo", Status: task.StatusIdle},
		{Slug: "charlie", Status: task.StatusIdle},
	}})
	before := slugOrder(m.tasks)

	// charlie becomes the status a priority sort would move to the top.
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusIdle},
		{Slug: "bravo", Status: task.StatusIdle},
		{Slug: "charlie", Status: task.StatusWaiting},
	}})
	after := slugOrder(m.tasks)

	if diff := cmp.Diff(before, after); diff != "" {
		t.Errorf("row order changed after a status change (-before +after):\n%s", diff)
	}
}

func TestDashboardCursorFollowsSlugNotIndex(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "bravo", Status: task.StatusIdle},
		{Slug: "charlie", Status: task.StatusIdle},
	}})
	if m.selected != "bravo" {
		t.Fatalf("selected = %q, want bravo (the first task)", m.selected)
	}

	// alpha sorts before bravo, landing above the current selection.
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusIdle},
		{Slug: "bravo", Status: task.StatusIdle},
		{Slug: "charlie", Status: task.StatusIdle},
	}})

	if m.selected != "bravo" {
		t.Errorf("selected = %q, want bravo: the cursor must follow the slug, not the index", m.selected)
	}
	if idx := m.selectedIndex(); idx != 1 {
		t.Errorf("selectedIndex = %d, want 1 now that alpha sorts first", idx)
	}
}

// manyTasks returns n idle tasks slugged t0..t(n-1), already in slug order.
func manyTasks(n int) []task.Task {
	tasks := make([]task.Task, n)
	for i := range tasks {
		tasks[i] = task.Task{Slug: fmt.Sprintf("t%d", i), Status: task.StatusIdle}
	}
	return tasks
}

// visibleSlugs names the rows renderWindow puts on screen, the same call the view makes.
func visibleSlugs(m Model) []string {
	visible, _, _, _ := m.renderWindow()
	return slugOrder(visible)
}

// Crossing the bottom edge scrolls one row, never a jump.
func TestDashboardListWindowScrollsByOneAtBottomEdge(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: manyTasks(6)})
	// ListRows 5 gives a 3-task window: the thin rule and column header take two,
	// so taskRowBudget is ListRows-2.
	m.layout = screenLayout{ListRows: 5}

	if diff := cmp.Diff([]string{"t0", "t1", "t2"}, visibleSlugs(m)); diff != "" {
		t.Fatalf("initial window (-want +got):\n%s", diff)
	}

	m.moveCursor(1) // t1, still inside the window
	m.moveCursor(1) // t2, the window's last row
	if diff := cmp.Diff([]string{"t0", "t1", "t2"}, visibleSlugs(m)); diff != "" {
		t.Errorf("window scrolled before the cursor left it (-want +got):\n%s", diff)
	}

	m.moveCursor(1) // t3, one past the bottom edge
	if diff := cmp.Diff([]string{"t1", "t2", "t3"}, visibleSlugs(m)); diff != "" {
		t.Errorf("window did not scroll by exactly one row (-want +got):\n%s", diff)
	}
}

// A long list starts, and returns, unscrolled.
func TestDashboardListWindowShowsFirstRowAtTop(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: manyTasks(6)})
	// +2 for the thin rule and column header, leaving a 3-row task window.
	m.layout = screenLayout{ListRows: 5}

	if diff := cmp.Diff([]string{"t0", "t1", "t2"}, visibleSlugs(m)); diff != "" {
		t.Errorf("a cursor at the top of a long list must show the first row (-want +got):\n%s", diff)
	}

	for i := 0; i < 3; i++ {
		m.moveCursor(1)
	}
	for i := 0; i < 3; i++ {
		m.moveCursor(-1)
	}
	if diff := cmp.Diff([]string{"t0", "t1", "t2"}, visibleSlugs(m)); diff != "" {
		t.Errorf("window did not return to the top (-want +got):\n%s", diff)
	}
}

// The column header plus N rows of ListRows shows exactly N tasks.
func TestColumnHeaderConsumesListBudget(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: manyTasks(6)})
	m.layout = screenLayout{ListRows: 5} // 2 for the thin rule and header, 3 for tasks

	if got := visibleSlugs(m); len(got) != 3 {
		t.Errorf("visible tasks = %v, want exactly 3: the thin rule and column header must consume two of the 5 ListRows", got)
	}
	view := m.View()
	if !strings.Contains(view, "WORKTREE") || !strings.Contains(view, "STATUS") ||
		!strings.Contains(view, "BRANCH") {
		t.Errorf("view missing the column header:\n%s", view)
	}
	if headerIdx, rowIdx := strings.Index(view, "WORKTREE"), strings.Index(view, "t0"); headerIdx < 0 || rowIdx < 0 || headerIdx > rowIdx {
		t.Errorf("column header does not appear above the task rows:\n%s", view)
	}
}

// The filter line shrinks the window and re-centers the selection at once.
func TestFilterOpeningKeepsSelectionVisible(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: manyTasks(10)})
	m.layout = screenLayout{ListRows: 5} // 2 for the thin rule and header, 3 for tasks, before filtering
	m.moveCursor(2)                      // t2, the window's last row (t0, t1, t2)
	if diff := cmp.Diff([]string{"t0", "t1", "t2"}, visibleSlugs(m)); diff != "" {
		t.Fatalf("setup assumption, window before filtering (-want +got):\n%s", diff)
	}

	m, _ = update(m, runeMsg("/"))

	if !m.filtering {
		t.Fatal("setup: / did not open the filter")
	}
	visible := visibleSlugs(m)
	selectedVisible := false
	for _, s := range visible {
		if s == m.selected {
			selectedVisible = true
		}
	}
	if !selectedVisible {
		t.Fatalf("selected task %q not in the visible window %v after opening the filter", m.selected, visible)
	}
	if tk, _ := m.selectedTask(); !strings.HasPrefix(ansi.Strip(m.rowView(tk)), "> ") {
		t.Errorf("selected row does not show its own cursor marker after opening the filter: %q", m.rowView(tk))
	}
}

// Closing the filter with esc keeps the selection visible, since a filtered scroll may not fit
// the restored list.
func TestFilterClosingViaEscKeepsSelectionVisible(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: manyTasks(10)})
	m.layout = screenLayout{ListRows: 5} // 2 for the thin rule and header, 3 for tasks

	// A filter narrowed to "t7": the offset from a one-row window is invalid over
	// the full ten-task list.
	m.filtering = true
	m.filter = "t7"
	m.setSelected("t7")
	m.listOffset = 0

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyEsc})

	if m.filtering || m.filter != "" {
		t.Fatalf("esc did not clear the filter: filtering=%v filter=%q", m.filtering, m.filter)
	}
	visible := visibleSlugs(m)
	selectedVisible := false
	for _, s := range visible {
		if s == m.selected {
			selectedVisible = true
		}
	}
	if !selectedVisible {
		t.Fatalf("selected task %q not in the visible window %v after esc restored the full list", m.selected, visible)
	}
}

// Shrinking after a scroll keeps the cursor in view.
func TestDashboardResizeShrinkKeepsCursorVisible(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: manyTasks(10)})
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: chrome + listBarRows + 9})
	if m.layout.ListRows != 9 {
		t.Fatalf("ListRows = %d, want 9 (setup assumption via the real layoutFor path)", m.layout.ListRows)
	}
	for i := 0; i < 9; i++ {
		m.moveCursor(1)
	}
	if m.selected != "t9" {
		t.Fatalf("selected = %q, want t9", m.selected)
	}

	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: chrome + listBarRows + 5})
	if m.layout.ListRows != 5 {
		t.Fatalf("ListRows = %d, want 5 (setup assumption via the real layoutFor path)", m.layout.ListRows)
	}

	visible := visibleSlugs(m)
	for _, s := range visible {
		if s == m.selected {
			return // cursor is visible
		}
	}
	t.Errorf("cursor %q not visible after shrinking the terminal; window = %v", m.selected, visible)
}

// Growing the terminal reveals earlier rows to fill the window taskRowBudget allows.
func TestDashboardResizeGrowUsesTheFullWindow(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: manyTasks(10)})
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: chrome + listBarRows + 4})
	if m.layout.ListRows != 4 {
		t.Fatalf("ListRows = %d, want 4 (setup assumption via the real layoutFor path)", m.layout.ListRows)
	}
	for i := 0; i < 9; i++ {
		m.moveCursor(1)
	}
	if diff := cmp.Diff([]string{"t8", "t9"}, visibleSlugs(m)); diff != "" {
		t.Fatalf("window before growing (-want +got):\n%s", diff)
	}

	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: chrome + listBarRows + 7})
	if m.layout.ListRows != 7 {
		t.Fatalf("ListRows = %d, want 7 (setup assumption via the real layoutFor path)", m.layout.ListRows)
	}
	if diff := cmp.Diff([]string{"t5", "t6", "t7", "t8", "t9"}, visibleSlugs(m)); diff != "" {
		t.Errorf("window after growing did not use the full window (-want +got):\n%s", diff)
	}
}

// A tick during a poll is dropped, so slow git never backs up.
func TestDashboardDroppedTickDoesNotQueue(t *testing.T) {
	var count int32
	reconcile := func(context.Context) ([]task.Task, error) {
		atomic.AddInt32(&count, 1)
		return []task.Task{}, nil
	}
	m := newTestModel(reconcile)

	// With nothing in flight the first tick starts a reconcile plus its reschedule.
	m, cmd := update(m, tickStatusMsg(time.Now()))
	if !m.inFlight {
		t.Fatal("first tick did not mark a reconcile in flight")
	}
	firstPoll := runCmd(cmd)
	if len(firstPoll) != 2 {
		t.Fatalf("first tick produced %d messages, want 2 (reschedule + reconcile)", len(firstPoll))
	}

	// Two more ticks before the poll lands must both be dropped.
	m, cmd2 := update(m, tickStatusMsg(time.Now()))
	m, cmd3 := update(m, tickGitMsg(time.Now()))

	if got := len(runCmd(cmd2)); got != 1 {
		t.Errorf("tick during an in-flight poll produced %d messages, want 1 (reschedule only)", got)
	}
	if got := len(runCmd(cmd3)); got != 1 {
		t.Errorf("tick during an in-flight poll produced %d messages, want 1 (reschedule only)", got)
	}
	if got := atomic.LoadInt32(&count); got != 1 {
		t.Fatalf("reconcile ran %d times, want exactly 1 while the first poll is in flight", got)
	}

	m, _ = update(m, findTasksMsg(t, firstPoll))
	if m.inFlight {
		t.Fatal("inFlight still set after the poll completed")
	}

	// With nothing in flight the next tick starts exactly one reconcile.
	m, cmd4 := update(m, tickStatusMsg(time.Now()))
	if !m.inFlight {
		t.Fatal("tick after completion did not start a new reconcile")
	}
	runCmd(cmd4)
	if got := atomic.LoadInt32(&count); got != 2 {
		t.Fatalf("reconcile ran %d times, want exactly 2 (one extra) once the guard released", got)
	}
}

// A hung poll's context error clears inFlight.
func TestDashboardReconcileTimeoutUnlatchesGuard(t *testing.T) {
	prevFloor := reconcileTimeoutMin
	reconcileTimeoutMin = 10 * time.Millisecond
	t.Cleanup(func() { reconcileTimeoutMin = prevFloor })

	var count int32
	reconcile := func(ctx context.Context) ([]task.Task, error) {
		atomic.AddInt32(&count, 1)
		<-ctx.Done() // a hung poll: it never returns unless canceled
		return nil, ctx.Err()
	}
	m := newTestModel(reconcile)

	m, cmd := update(m, tickStatusMsg(time.Now()))
	if !m.inFlight {
		t.Fatal("tick did not start a reconcile")
	}

	var timeout errMsg
	found := false
	for _, msg := range runCmd(cmd) {
		if e, ok := msg.(errMsg); ok {
			timeout, found = e, true
		}
	}
	if !found {
		t.Fatal("no errMsg produced: the timeout never fired")
	}
	if !errors.Is(timeout.err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want context.DeadlineExceeded", timeout.err)
	}

	m, _ = update(m, timeout)
	if m.inFlight {
		t.Fatal("inFlight still set after the timeout: the guard is latched forever")
	}

	m, cmd2 := update(m, tickStatusMsg(time.Now()))
	if !m.inFlight {
		t.Fatal("tick after a timeout did not start a fresh reconcile")
	}
	runCmd(cmd2)
	if got := atomic.LoadInt32(&count); got != 2 {
		t.Fatalf("reconcile ran %d times, want 2 (the one that timed out, and one fresh)", got)
	}
}

// A tmux error keeps the list built from disk.
func TestDashboardKeepsTasksOnPartialReconcileError(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusRunning}}})

	partial := errors.New("tmux: broken socket")
	m, _ = update(m, tasksMsg{
		tasks: []task.Task{{Slug: "alpha", Status: task.StatusRunning}},
		err:   partial,
	})
	if len(m.tasks) != 1 {
		t.Fatalf("tasks = %v, want the disk-built list kept despite the tmux error", m.tasks)
	}
	if !errors.Is(m.err, partial) {
		t.Errorf("err = %v, want %v surfaced for display", m.err, partial)
	}

	m, _ = update(m, errMsg{err: errors.New("disk: permission denied")})
	if len(m.tasks) != 1 {
		t.Errorf("tasks = %v, want the previous list preserved on a hard failure", m.tasks)
	}
}

// The poll_interval tick runs ReconcileStatus and the git_interval tick runs Reconcile.
func TestTickStatusAndTickGitCallDifferentReconcilers(t *testing.T) {
	var statusCalls, gitCalls int32
	m := New(Deps{
		Task: task.Deps{Cfg: testConfig(), Paths: testPaths()},
		ReconcileStatus: func(context.Context) ([]task.Task, error) {
			atomic.AddInt32(&statusCalls, 1)
			return nil, nil
		},
		Reconcile: func(context.Context) ([]task.Task, error) {
			atomic.AddInt32(&gitCalls, 1)
			return nil, nil
		},
	})

	m, cmd := update(m, tickStatusMsg(time.Now()))
	runCmd(cmd)
	if statusCalls != 1 || gitCalls != 0 {
		t.Fatalf("after tickStatusMsg: statusCalls=%d gitCalls=%d, want 1 and 0", statusCalls, gitCalls)
	}

	// Land the status poll so the shared inFlight guard does not drop the git tick.
	m, _ = update(m, tasksMsg{statusOnly: true})

	_, cmd = update(m, tickGitMsg(time.Now()))
	runCmd(cmd)
	if statusCalls != 1 || gitCalls != 1 {
		t.Fatalf("after tickGitMsg: statusCalls=%d gitCalls=%d, want 1 and 1", statusCalls, gitCalls)
	}
}

// A status-only poll carries over Git, Repos and Prunable and refreshes Status.
func TestStatusOnlyPollPreservesGitState(t *testing.T) {
	m := newTestModel(nilReconcile)

	gitState := git.Status{Staged: 3, AheadBase: 2}
	repos := []task.RepoState{{Name: "backend", Status: gitState}}
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusRunning, Git: gitState, Repos: repos, Prunable: true},
	}})

	// No git gathered, exactly what task.ReconcileStatus produces.
	m, _ = update(m, tasksMsg{
		tasks:      []task.Task{{Slug: "alpha", Status: task.StatusWaiting}},
		statusOnly: true,
	})

	if len(m.tasks) != 1 {
		t.Fatalf("tasks = %+v, want exactly one row", m.tasks)
	}
	got := m.tasks[0]
	if got.Status != task.StatusWaiting {
		t.Errorf("Status = %q, want waiting: the status-only poll's own fresh status", got.Status)
	}
	if got.Git != gitState {
		t.Errorf("Git = %+v, want %+v carried forward from the last full poll", got.Git, gitState)
	}
	if len(got.Repos) != 1 || got.Repos[0].Name != "backend" {
		t.Errorf("Repos = %+v, want the previous poll's repo state carried forward", got.Repos)
	}
	if !got.Prunable {
		t.Error("Prunable = false, want true, carried forward from the last full poll")
	}
}

// Only a git poll can clear a repo error.
func TestStatusOnlyPollDoesNotClearAGitError(t *testing.T) {
	m := newTestModel(nilReconcile)

	gatherErr := errors.New("alpha/backend: exit 128: dubious ownership")
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusRunning}}, err: gatherErr})
	if !errors.Is(m.err, gatherErr) {
		t.Fatalf("err = %v, want %v after the git poll that found it", m.err, gatherErr)
	}

	m, _ = update(m, tasksMsg{
		tasks:      []task.Task{{Slug: "alpha", Status: task.StatusRunning}},
		statusOnly: true,
	})
	if !errors.Is(m.err, gatherErr) {
		t.Errorf("err = %v, want the repo-gather error still standing: a status-only poll never re-checked it", m.err)
	}

	// A tmux failure the status poll detects must still surface at once.
	tmuxErr := errors.New("tmux: broken socket")
	m, _ = update(m, tasksMsg{
		tasks:      []task.Task{{Slug: "alpha", Status: task.StatusRunning}},
		err:        tmuxErr,
		statusOnly: true,
	})
	if !errors.Is(m.err, tmuxErr) {
		t.Errorf("err = %v, want the fresh tmux failure to override", m.err)
	}
}

// A multi-line prompt keeps the geometry, since a raw newline would push the status lines off.
func TestDashboardKeepsItsGeometryWithAMultiLinePrompt(t *testing.T) {
	tasks := []task.Task{
		{Slug: "alpha", Status: task.StatusWaiting, File: &task.File{
			Slug: "alpha", Prompt: "read ACME-1421\nthen plan the flow\nno code yet",
		}},
		{Slug: "beta", Status: task.StatusIdle, File: &task.File{Slug: "beta", Prompt: "profile checkout"}},
	}
	for _, height := range []int{14, 24, 40} {
		m := newTestModel(nilReconcile)
		m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: height})
		m, _ = update(m, tasksMsg{tasks: tasks})
		m.toggleExpand()

		view := m.View()
		lines := strings.Split(view, "\n")
		if len(lines) != height {
			t.Errorf("height %d: line count = %d, want exactly the terminal's height:\n%s", height, len(lines), view)
		}
		if !strings.Contains(view, "prompt read ACME-1421 then plan the flow") {
			t.Errorf("height %d: the expansion does not carry the flattened prompt:\n%s", height, view)
		}
		assertStatusLines(t, m, lines)
	}
}

// The scan_roots walk runs once, and only for the empty state.
func TestDiscoveryRunsOnlyOnceAndOnlyWhenEmpty(t *testing.T) {
	asked := func(cmd tea.Cmd) bool {
		for _, msg := range runCmd(cmd) {
			if _, ok := msg.(discoveryMsg); ok {
				return true
			}
		}
		return false
	}

	m := newTestModel(nilReconcile)
	if asked(m.Init()) {
		t.Error("Init walked scan_roots before anything could show the counts")
	}

	m, cmd := update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}})
	if asked(cmd) {
		t.Error("a poll with rows on screen walked scan_roots")
	}

	m, cmd = update(m, tasksMsg{})
	if !asked(cmd) {
		t.Fatal("the first empty poll did not ask for the repo counts")
	}

	_, cmd = update(m, tasksMsg{})
	if asked(cmd) {
		t.Error("a second empty poll walked scan_roots again")
	}
}

func TestNoColorReachesTheDashboard(t *testing.T) {
	view := func(noColor bool) string {
		m := New(Deps{
			Task: task.Deps{Cfg: testConfig(), Paths: testPaths()}, NoColor: noColor,
			Reconcile: nilReconcile, ReconcileStatus: nilReconcile,
		})
		m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusWaiting}}})
		return m.View()
	}

	if !strings.Contains(view(false), "\x1b") {
		t.Error("the default dashboard renders no escape byte, want the status cell styled")
	}
	if got := view(true); strings.ContainsRune(got, '\x1b') {
		t.Errorf("the dashboard still emits an escape byte with NoColor set:\n%q", got)
	}
}

// The dashboard and ls render the same cells, since both read render.Row.
func TestDashboardAndLsRenderTheSameCells(t *testing.T) {
	tk := failedSetupTask("pnpm install")
	m := sizedTestModel(100, 24)
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})

	row := m.rowView(tk)
	if got := markerCell(row); got != "!" {
		t.Errorf("dashboard row does not lead with the failed setup's marker: %q", row)
	}
	if r := render.RowFor(tk); !strings.Contains(row, r.Prompt) {
		t.Errorf("dashboard row %q does not carry render.Row's prompt %q", row, r.Prompt)
	}
}

// Rendering touches neither PATH nor the discovery cache.
func TestViewDoesNotResolveConfigPerFrame(t *testing.T) {
	var lookups int32
	cfg := testConfig()
	cfg.Agents = map[string]config.Agent{"ghost": {Cmd: "ghost-cli"}}
	m := New(Deps{
		Task: task.Deps{Cfg: cfg, Paths: testPaths(), LookPath: func(string) (string, error) {
			atomic.AddInt32(&lookups, 1)
			return "", errors.New("not found")
		}},
		Reconcile: nilReconcile, ReconcileStatus: nilReconcile,
	})
	m, _ = update(m, tea.WindowSizeMsg{Width: 100, Height: 24})
	m, _ = update(m, tasksMsg{tasks: []task.Task{
		{Slug: "alpha", Status: task.StatusExited, File: &task.File{Agent: "ghost"}},
	}})

	polled := atomic.LoadInt32(&lookups)
	if polled == 0 {
		t.Fatal("the poll never looked the agent binary up, so this proves nothing")
	}
	for i := 0; i < 5; i++ {
		_ = m.View()
	}
	if got := atomic.LoadInt32(&lookups) - polled; got != 0 {
		t.Errorf("%d PATH lookups across five renders, want the poll's answer reused", got)
	}
}

// A forced refresh behind a poll runs when that poll lands, since the poll may predate the
// change.
func TestForceRefreshBehindAPollRunsWhenItLands(t *testing.T) {
	for _, landed := range []tea.Msg{tasksMsg{}, errMsg{err: errors.New("tmux gone")}} {
		m := newTestModel(nilReconcile)
		m.inFlight = true
		if m.forceRefresh() != nil {
			t.Fatal("forceRefresh started a second poll beside the one in flight")
		}

		m, _ = update(m, landed)
		if !m.inFlight || m.refreshQueued {
			t.Errorf("%T: inFlight = %v, queued = %v, want the held refresh started", landed, m.inFlight, m.refreshQueued)
		}
	}
}
