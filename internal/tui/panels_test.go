package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/google/go-cmp/cmp"
	"github.com/mattn/go-runewidth"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/command"
	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/xexec"
)

// openSetupLog presses S on tk, already loaded into m, and returns the setup log screen.
func openSetupLog(t *testing.T, worktrees string, tk task.Task) Model {
	t.Helper()
	m := New(Deps{Task: task.Deps{Cfg: testConfig(), Paths: paths.Paths{Worktrees: worktrees}}, Reconcile: nilReconcile, ReconcileStatus: nilReconcile})
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})
	m, _ = update(m, runeMsg("S"))
	if m.screen != screenSetupLog {
		t.Fatalf("screen = %v, want screenSetupLog", m.screen)
	}
	return m
}

// failedSetupTask is an interrupted task with one repo whose setup failed.
func failedSetupTask(failedCmd string) task.Task {
	return task.Task{
		Slug: "alpha", Status: task.StatusInterrupted,
		File: &task.File{
			Slug: "alpha",
			Setup: task.Setup{State: task.SetupFailed, Repos: map[string]task.RepoSetup{
				"shared": {State: task.SetupFailed, FailedCmd: failedCmd, Exit: 1},
			}},
		},
	}
}

// setupFixed is what a rerun returns once nothing is failing any more.
func setupFixed() *task.File {
	return &task.File{Slug: "alpha", Setup: task.Setup{Repos: map[string]task.RepoSetup{}}}
}

// The log shows the failing command, its exit code and its captured output.
func TestSetupLogShowsFailedCommandAndOutput(t *testing.T) {
	worktrees := t.TempDir()
	dir := filepath.Join(worktrees, "alpha")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	logContent := "$ pnpm install --frozen-lockfile\nERR_PNPM_OUTDATED_LOCKFILE  Cannot install with frozen-lockfile\n"
	if err := os.WriteFile(filepath.Join(dir, "setup-shared.log"), []byte(logContent), 0o600); err != nil {
		t.Fatal(err)
	}

	m := openSetupLog(t, worktrees, failedSetupTask("pnpm install --frozen-lockfile"))

	view := m.View()
	for _, want := range []string{
		"alpha", "shared", "pnpm install --frozen-lockfile", "exit 1",
		"ERR_PNPM_OUTDATED_LOCKFILE",
		"r re-run setup for this repo", "R re-run all",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("setup log view missing %q:\n%s", want, view)
		}
	}
}

// In the setup log, r reruns the flagged repo and R reruns every repo.
func TestSetupLogOffersRerunForOneRepoAndAll(t *testing.T) {
	m := openSetupLog(t, t.TempDir(), failedSetupTask("pnpm install"))

	var calls []string
	m.setupLog.rerun = func(repoFilter string) (*task.File, error) {
		calls = append(calls, repoFilter)
		return setupFixed(), nil
	}

	m, cmd := update(m, runeMsg("r"))
	m = drainAll(m, cmd)
	if diff := cmp.Diff([]string{"shared"}, calls); diff != "" {
		t.Fatalf("r did not rerun only the flagged repo (-want +got):\n%s", diff)
	}
	if m.setupRuns["alpha"] {
		t.Fatal("the in-flight guard is still set after the rerun finished")
	}

	// The second press proves the guard released.
	m, cmd = update(m, runeMsg("R"))
	m = drainAll(m, cmd)
	if diff := cmp.Diff([]string{"shared", ""}, calls); diff != "" {
		t.Fatalf("R did not rerun every repo (-want +got):\n%s", diff)
	}
}

// A second rerun is refused while one runs, since two runs would race in one worktree and log.
func TestSetupRerunRefusesASecondRunInTheSameWorktree(t *testing.T) {
	m := openSetupLog(t, t.TempDir(), failedSetupTask("pnpm install"))

	var mu sync.Mutex
	var calls int
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	m.setupLog.rerun = func(repoFilter string) (*task.File, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		started <- struct{}{}
		<-release // still running, exactly as a real pnpm install would be
		return setupFixed(), nil
	}

	m, first := update(m, runeMsg("r"))
	go runCmd(first)
	<-started // the first rerun is genuinely in flight now

	m, second := update(m, runeMsg("r"))
	if second != nil {
		t.Error("the second r returned a command, want it refused while the first is running")
	}
	if m.setupLog.note == "" {
		t.Error("the second r said nothing; a key that does not apply must explain why")
	}

	close(release)
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Errorf("%d setup runs started in the same worktree, want 1", calls)
	}
}

// A workspace missing from config is an error, not a silent success.
func TestRerunSetupSurfacesARealFailureInsteadOfFalseSuccess(t *testing.T) {
	worktrees := t.TempDir()
	dir := filepath.Join(worktrees, "alpha")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &task.File{
		Slug: "alpha", Workspace: "missing-workspace", Base: "main",
		Setup: task.Setup{State: task.SetupFailed, Repos: map[string]task.RepoSetup{
			"shared": {State: task.SetupFailed, FailedCmd: "pnpm install", Exit: 1},
		}},
	}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}

	cfg := testConfig() // declares no repos or workspaces at all
	m := New(Deps{
		Task:      task.Deps{Cfg: cfg, Paths: paths.Paths{Worktrees: worktrees}},
		Reconcile: nilReconcile, ReconcileStatus: nilReconcile,
	})

	if _, err := m.rerunSetup("alpha", ""); err == nil {
		t.Fatal("rerunSetup returned no error for a workspace missing from config, want the real failure surfaced")
	}
}

// Help prints the raw attach command on Launcher.Tmux.Socket, which honors --socket.
func TestHelpIncludesRawTmuxAttachCommand(t *testing.T) {
	cfg := testConfig()
	cfg.DetachKey = config.TmuxKeys{"C-]"}
	m := New(Deps{
		Task:      task.Deps{Cfg: cfg, Paths: testPaths()},
		Launcher:  task.Launcher{Tmux: tmux.Client{Socket: "bosun"}},
		Reconcile: nilReconcile, ReconcileStatus: nilReconcile,
	})
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}})

	m, _ = update(m, runeMsg("?"))
	if m.screen != screenHelp {
		t.Fatalf("screen = %v, want screenHelp", m.screen)
	}

	view := m.View()
	if !strings.Contains(view, "tmux -L bosun attach -t '=bosun/alpha'") {
		t.Errorf("help view missing the raw attach command:\n%s", view)
	}
	if !strings.Contains(view, "C-]") {
		t.Errorf("help view missing the resolved detach key:\n%s", view)
	}
	if !strings.Contains(view, m.deps.Task.Paths.Config) {
		t.Errorf("help view missing the config path:\n%s", view)
	}
	if !strings.Contains(view, m.deps.Task.Paths.Worktrees) {
		t.Errorf("help view missing the task directory:\n%s", view)
	}
}

// The printed command uses --socket over Cfg.TmuxSocket.
func TestHelpAttachCommandUsesOverrideResolvedSocket(t *testing.T) {
	cfg := testConfig()
	cfg.TmuxSocket = "configured-default"
	m := New(Deps{
		Task:      task.Deps{Cfg: cfg, Paths: testPaths()},
		Launcher:  task.Launcher{Tmux: tmux.Client{Socket: "cli-override"}},
		Reconcile: nilReconcile, ReconcileStatus: nilReconcile,
	})
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}})

	m, _ = update(m, runeMsg("?"))
	view := m.View()
	if !strings.Contains(view, "tmux -L cli-override attach -t '=bosun/alpha'") {
		t.Errorf("help view does not use the override-resolved socket:\n%s", view)
	}
	if strings.Contains(view, "configured-default") {
		t.Errorf("help view names the unused configured default socket:\n%s", view)
	}
}

// The legend covers every render.GitSummary marker.
func TestHelpIncludesTheGitLegend(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, runeMsg("?"))

	view := m.View()
	for _, marker := range []string{"+ staged", "~ unstaged", "? untracked", "! conflicted", "^ ahead of base"} {
		if !strings.Contains(view, marker) {
			t.Errorf("help view missing git legend entry %q:\n%s", marker, view)
		}
	}
}

// Help explains the row's "!", which the git legend uses for something else.
func TestHelpExplainsTheRowMarker(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, runeMsg("?"))

	if view := m.View(); !strings.Contains(view, "row: ! wants attention") {
		t.Errorf("help view does not explain the row marker:\n%s", view)
	}
}

// An orphan's Slug, which is its session name, does not get the session prefix twice.
func TestHelpAttachCommandForAnOrphanUsesItsSlug(t *testing.T) {
	cfg := testConfig()
	m := New(Deps{
		Task:      task.Deps{Cfg: cfg, Paths: testPaths()},
		Launcher:  task.Launcher{Tmux: tmux.Client{Socket: "bosun"}},
		Reconcile: nilReconcile, ReconcileStatus: nilReconcile,
	})
	// task.Reconcile stores an orphan's session name in Slug.
	m, _ = update(m, tasksMsg{tasks: []task.Task{{
		Slug: task.SessionName("foo"), Status: task.StatusOrphan, Session: task.SessionName("foo"),
	}}})

	m, _ = update(m, runeMsg("?"))
	view := m.View()
	if !strings.Contains(view, "tmux -L bosun attach -t '=bosun/foo'") {
		t.Errorf("help view does not print a usable attach command for an orphan:\n%s", view)
	}
	if strings.Contains(view, "bosun/bosun/foo") {
		t.Errorf("help view doubled the session prefix:\n%s", view)
	}
}

// Help names every attached key (or none) and prints the raw shell command.
func TestHelpShowsTheTerminalKeyAndTheShellCommand(t *testing.T) {
	cfg := testConfig()
	cfg.DetachKey, cfg.TerminalKey = config.TmuxKeys{"C-]", "M-q"}, config.TmuxKeys{`C-\`}
	cfg.NextKey, cfg.PrevKey = config.TmuxKeys{"M-."}, config.TmuxKeys{"M-,"}
	cfg.RenameKey = config.TmuxKeys{"M-n"}
	cfg.FilesKey, cfg.LazygitKey = config.TmuxKeys{"M-e"}, config.TmuxKeys{"M-l"}
	cfg.PRKey = config.TmuxKeys{"M-g"}
	m := New(Deps{
		Task:      task.Deps{Cfg: cfg, Paths: testPaths()},
		Launcher:  task.Launcher{Tmux: tmux.Client{Socket: "bosun"}},
		Reconcile: nilReconcile, ReconcileStatus: nilReconcile,
	})
	worktree := t.TempDir()
	m, _ = update(m, tasksMsg{tasks: []task.Task{shellTask(worktree)}})

	m, _ = update(m, runeMsg("?"))
	view := m.View()
	for _, want := range []string{
		"detach_key: C-] or M-q",
		`terminal_key: C-\`,
		"next_key: M-.",
		"prev_key: M-,",
		"pr_key: M-g",
		"rename_key: M-n",
		"files_key: M-e",
		"lazygit_key: M-l",
		"shell for bosun/alpha/shell",
		commandIndent + xexec.ShellJoin(command.ShellPlan("bosun", "bosun/alpha/shell", worktree)),
	} {
		if !strings.Contains(view, want) {
			t.Errorf("help view missing %q:\n%s", want, view)
		}
	}

	cfg.TerminalKey = nil
	m, _ = update(m, escMsg())
	m, _ = update(m, runeMsg("?"))
	if view := m.View(); !strings.Contains(view, "terminal_key: none") {
		t.Errorf("help view does not say no terminal key is bound:\n%s", view)
	}
}

// Help shows the current screen's keys, and esc returns there.
func TestHelpShowsTheKeymapForTheCurrentScreen(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 30})
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}})

	m, _ = update(m, runeMsg("?"))
	if dash := m.View(); !strings.Contains(dash, "x remove") {
		t.Errorf("dashboard help does not list the dashboard keys:\n%s", dash)
	}
	m, _ = update(m, escMsg())

	m, _ = update(m, runeMsg("f"))
	if m.screen != screenPreviewMax {
		t.Fatalf("screen = %v, want screenPreviewMax", m.screen)
	}
	m, _ = update(m, runeMsg("?"))
	if m.screen != screenHelp {
		t.Fatalf("? on the maximized preview did not open help, screen = %v", m.screen)
	}

	view := m.View()
	for _, want := range []string{"maximized preview", "ctrl-u", "ctrl-d", "G live"} {
		if !strings.Contains(view, want) {
			t.Errorf("help for the maximized preview missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "x remove") {
		t.Errorf("help for the maximized preview lists the dashboard's keys:\n%s", view)
	}

	m, _ = update(m, escMsg())
	if m.screen != screenPreviewMax {
		t.Errorf("screen = %v after esc, want the maximized preview ? was pressed on", m.screen)
	}
}

// A many-repo remove confirmation scrolls to its bottom.
func TestModalTallerThanTerminalScrollsRatherThanClipping(t *testing.T) {
	var repos []task.RepoState
	for i := 0; i < 40; i++ {
		repos = append(repos, task.RepoState{Name: fmt.Sprintf("repo-%02d", i)})
	}
	tk := task.Task{
		Slug: "alpha", Status: task.StatusIdle,
		File: &task.File{Slug: "alpha", Branch: "you/alpha"}, Repos: repos,
	}
	m := openConfirm(t, tk)
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 15})

	first := m.View()
	if strings.Contains(first, "repo-39") {
		t.Fatalf("modal was not clipped at all despite being far taller than the terminal:\n%s", first)
	}
	if !strings.Contains(first, "repo-00") {
		t.Fatalf("top of the modal is not visible initially:\n%s", first)
	}

	for i := 0; i < 20; i++ {
		m, _ = update(m, tea.KeyMsg{Type: tea.KeyCtrlD})
	}
	scrolled := m.View()
	if !strings.Contains(scrolled, "repo-39") {
		t.Errorf("scrolling down never reached the bottom of the modal:\n%s", scrolled)
	}
}

// Overscrolling stores the boundary itself, not just renders it.
func TestScrollOffsetClampsRatherThanDrifting(t *testing.T) {
	var repos []task.RepoState
	for i := 0; i < 40; i++ {
		repos = append(repos, task.RepoState{Name: fmt.Sprintf("repo-%02d", i)})
	}
	tk := task.Task{
		Slug: "alpha", Status: task.StatusIdle,
		File: &task.File{Slug: "alpha", Branch: "you/alpha"}, Repos: repos,
	}
	m := openConfirm(t, tk)
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 15})

	for i := 0; i < 20; i++ {
		m, _ = update(m, tea.KeyMsg{Type: tea.KeyCtrlD})
	}
	maxOffset := m.confirm.scroll
	if maxOffset <= 0 {
		t.Fatalf("scroll = %d after 20 ctrl-d, want it to have advanced past 0", maxOffset)
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyCtrlD})
	if m.confirm.scroll != maxOffset {
		t.Errorf("scroll = %d after one more ctrl-d at the bottom, want it to stay at %d", m.confirm.scroll, maxOffset)
	}

	for i := 0; i < 30; i++ {
		m, _ = update(m, tea.KeyMsg{Type: tea.KeyCtrlU})
	}
	if m.confirm.scroll != 0 {
		t.Errorf("scroll = %d after overscrolling up by 30, want it clamped at 0, not merely rendering as 0", m.confirm.scroll)
	}

	page := pageSize(m.confirmLayout().rows)
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyCtrlD})
	if m.confirm.scroll != page {
		t.Errorf("scroll = %d after one ctrl-d from a genuinely clamped 0, want exactly one page (%d)", m.confirm.scroll, page)
	}
}

// Paging at short heights never skips a line.
func TestScrollCoversEveryLineAtShortHeights(t *testing.T) {
	var repos []task.RepoState
	for i := 0; i < 30; i++ {
		repos = append(repos, task.RepoState{Name: fmt.Sprintf("repo-%02d", i)})
	}
	tk := task.Task{
		Slug: "alpha", Status: task.StatusIdle,
		File: &task.File{Slug: "alpha", Branch: "you/alpha"}, Repos: repos,
	}

	for _, height := range []int{3, 4, 5, 6, 7, 9, 12} {
		m := openConfirm(t, tk)
		m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: height})

		l := m.confirmLayout()
		lines := m.confirm.bodyLines(l.width)
		total := len(lines)
		seen := make([]bool, total)
		mark := func() {
			visible := clipLines(lines, l.rows, m.confirm.scroll)
			offset := clampOffset(m.confirm.scroll, total, l.rows)
			for i := range visible {
				seen[offset+i] = true
			}
		}

		mark()
		for i := 0; i < total+5; i++ {
			m, _ = update(m, tea.KeyMsg{Type: tea.KeyCtrlD})
			mark()
		}
		for i := 0; i < total+5; i++ {
			m, _ = update(m, tea.KeyMsg{Type: tea.KeyCtrlU})
			mark()
		}

		for i, ok := range seen {
			if !ok {
				t.Errorf("height %d: line %d (%q) never visible at any reachable scroll offset", height, i, lines[i])
			}
		}
	}
}

// Rows the help box leaves uncovered are the dashboard's own.
func TestHelpOverlaysTheDashboard(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 30})
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}})
	dash := strings.Split(m.dashboardView(), "\n")

	m, _ = update(m, runeMsg("?"))
	out := m.View()
	view := strings.Split(out, "\n")

	if len(view) != len(dash) {
		t.Fatalf("help view is %d rows, want the dashboard's %d", len(view), len(dash))
	}
	if !strings.Contains(out, "┏") {
		t.Errorf("help is not drawn in a box:\n%s", out)
	}
	if !strings.Contains(out, "dashboard keys") {
		t.Errorf("help box is not titled with the screen it documents:\n%s", out)
	}
	if view[len(view)-1] != dash[len(dash)-1] {
		t.Errorf("bottom row = %q, want the dashboard's key menu %q", view[len(view)-1], dash[len(dash)-1])
	}
	if view[0] != dash[0] {
		t.Errorf("top row = %q, want the dashboard's own %q", view[0], dash[0])
	}
}

// A raw command wraps at a plain indent under a header, not hung off a wide label.
func TestHelpPutsACommandUnderItsOwnHeader(t *testing.T) {
	h := helpModel{
		keys: newKeyMap(nil), from: screenDashboard, session: "bosun/alpha",
		attachArgv: []string{"tmux", "-L", "/tmp/a/rather/long/socket/path", "attach", "-t", "=bosun/alpha"},
	}
	const width = 40

	lines := h.bodyLines(width)
	header := -1
	for i, l := range lines {
		if got := runewidth.StringWidth(l); got > width {
			t.Fatalf("line %d is %d cells wide, want at most %d: %q", i, got, width, l)
		}
		if l == "attach to bosun/alpha" {
			header = i
		}
	}
	if header < 0 {
		t.Fatalf("no header line for the attach command:\n%s", strings.Join(lines, "\n"))
	}

	var command []string
	for _, l := range lines[header+1:] {
		if !strings.HasPrefix(l, commandIndent) {
			break
		}
		command = append(command, strings.TrimPrefix(l, commandIndent))
	}
	if len(command) == 0 {
		t.Fatalf("no command under the header:\n%s", strings.Join(lines, "\n"))
	}
	if !strings.HasPrefix(command[0], "tmux ") {
		t.Errorf("command does not start under its header: %q", command[0])
	}
	if !strings.Contains(strings.Join(command, ""), "'=bosun/alpha'") {
		t.Errorf("wrapped command lost its tail:\n%s", strings.Join(command, "\n"))
	}
}

// A blank line leads each command's header.
func TestHelpSeparatesEachCommandBlock(t *testing.T) {
	h := helpModel{
		keys: newKeyMap(nil), from: screenDashboard,
		session: "bosun/alpha", attachArgv: []string{"tmux", "attach"},
		shellSession: "bosun/alpha/shell", shellArgv: []string{"tmux", "new-session"},
	}

	lines := h.bodyLines(0)
	for _, header := range []string{"attach to bosun/alpha", "shell for bosun/alpha/shell"} {
		i := slices.Index(lines, header)
		if i < 1 {
			t.Fatalf("no header %q in:\n%s", header, strings.Join(lines, "\n"))
		}
		if lines[i-1] != "" {
			t.Errorf("header %q is not led by a blank line, it follows %q", header, lines[i-1])
		}
	}
}

// The closing key stays visible on a short terminal.
func TestHelpKeepsItsBackKeyOnScreen(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 16})
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}})

	m, _ = update(m, runeMsg("?"))
	view := m.View()
	if strings.Contains(view, gitLegend) {
		t.Fatalf("help fit on a 16 row terminal, so nothing was scrolled off it:\n%s", view)
	}
	if !strings.Contains(view, "? to go back") {
		t.Errorf("help does not keep its back key on screen:\n%s", view)
	}
}

// Help is plain lines before any resize.
func TestHelpStaysFlatOnAnUnsizedTerminal(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}})

	m, _ = update(m, runeMsg("?"))
	if view := m.View(); strings.Contains(view, "┏") {
		t.Errorf("help drew a box with no terminal size to draw it in:\n%s", view)
	}
}

// A phone-width box draws edge to edge with no gutter.
func TestHelpFillsANarrowTerminalEdgeToEdge(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tea.WindowSizeMsg{Width: 44, Height: 20})
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}})

	m, _ = update(m, runeMsg("?"))
	var boxRows int
	for _, styled := range strings.Split(m.View(), "\n") {
		line := ansi.Strip(styled)
		if !strings.ContainsAny(line, "┏┃┗") {
			continue
		}
		boxRows++
		if got := runewidth.StringWidth(line); got != 44 {
			t.Errorf("box row is %d cells wide, want the terminal's 44: %q", got, line)
		}
		if first := []rune(line)[0]; !strings.ContainsRune("┏┃┗", first) {
			t.Errorf("box row does not start at column 0: %q", line)
		}
	}
	if boxRows == 0 {
		t.Fatalf("no box was drawn at 44 columns:\n%s", m.View())
	}
}

// Help, unlike the form, has no width cap.
func TestHelpGrowsWithAWideTerminal(t *testing.T) {
	const cols = 200
	m := newTestModel(nilReconcile)
	m, _ = update(m, tea.WindowSizeMsg{Width: cols, Height: 30})
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}})

	m, _ = update(m, runeMsg("?"))
	if got, want := boxSpan(t, m.View()), cols-boxMargin; got != want {
		t.Errorf("help box is %d cells wide on a %d column terminal, want %d", got, cols, want)
	}
}

func TestCtrlDAndCtrlUPageEveryScrollingScreen(t *testing.T) {
	long := strings.Repeat("line\n", 60)
	cases := []struct {
		name   string
		open   func(*Model)
		scroll func(Model) int
	}{
		{"help", func(m *Model) { m.help, m.screen = m.newHelpModel(), screenHelp }, func(m Model) int { return m.help.scroll }},
		{"diff", func(m *Model) { m.diffFallback, m.screen = strings.Split(long, "\n"), screenDiff }, func(m Model) int { return m.diff.scroll }},
		{"setup log", func(m *Model) { m.setupLog, m.screen = setupLogModel{output: long}, screenSetupLog }, func(m Model) int { return m.setupLog.scroll }},
		{"progress", func(m *Model) {
			m.progress, m.screen = newProgressModel("x"), screenProgress
			for i := range 40 {
				m.progress.repoIndex(fmt.Sprintf("repo-%02d", i))
			}
		}, func(m Model) int { return m.progress.scroll }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := sizedTestModel(80, 10)
			c.open(&m)
			m, _ = update(m, tea.KeyMsg{Type: tea.KeyCtrlD})
			if c.scroll(m) <= 0 {
				t.Fatalf("scroll = %d after ctrl-d, want it moved down", c.scroll(m))
			}
			m, _ = update(m, tea.KeyMsg{Type: tea.KeyCtrlU})
			if c.scroll(m) != 0 {
				t.Errorf("scroll = %d after ctrl-u, want it back at the top", c.scroll(m))
			}
		})
	}
}
