package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/command"
	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/keymap"
	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/task"
)

// reboundKeys resolves user's [keys] tables, failing the test on any error.
func reboundKeys(t *testing.T, user keymap.Tables) keymap.Bindings {
	t.Helper()
	b, problems := keymap.Resolve(user, nil)
	for _, p := range problems {
		if !p.Warning {
			t.Fatalf("Resolve: %s: %s", p.Key, p.Message)
		}
	}
	return b
}

// reboundModel is newTestModel with user's bindings in its config.
func reboundModel(t *testing.T, user keymap.Tables) Model {
	t.Helper()
	cfg := testConfig()
	cfg.Bindings = reboundKeys(t, user)
	m := New(Deps{Task: task.Deps{Cfg: cfg, Paths: testPaths()}, Reconcile: nilReconcile, ReconcileStatus: nilReconcile})
	m.color, m.termCols = false, 200
	return m
}

// helpText is the help popup's body for the screen m is on.
func helpText(m Model) string {
	return strings.Join(m.newHelpModel().bodyLines(0), "\n")
}

// Rebinding rerun_setup to Z replaces u everywhere.
func TestReboundRerunSetupKeyShowsInMenuAndHelp(t *testing.T) {
	m := reboundModel(t, keymap.Tables{keymap.ScreenDashboard: {keymap.RerunSetup: {"z"}}})
	m.termCols = 1000
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusSetup, Provisioning: true}}})

	m, _ = update(m, runeMsg("u"))
	if m.message != "" {
		t.Errorf("u after rebinding rerun_setup: message = %q, want nothing to happen", m.message)
	}
	m, _ = update(m, runeMsg("z"))
	if m.message != "setup is already running" {
		t.Errorf("z: message = %q, want rerun_setup's own refusal", m.message)
	}

	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusRunning}}})
	if menu := m.keyMenu(); !strings.Contains(menu, "z rerun setup") || strings.Contains(menu, "u rerun setup") {
		t.Errorf("key menu = %q, want z rerun setup and no u rerun setup", menu)
	}
	if help := helpText(m); !strings.Contains(help, "  z rerun setup") || strings.Contains(help, "  u rerun setup") {
		t.Errorf("help does not show the rebound rerun_setup key:\n%s", help)
	}
}

// Unbinding rerun_setup removes it from the menu, help and keys.
func TestUnboundActionLeavesMenuHelpAndKeys(t *testing.T) {
	tasks := tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusExited}}}
	def := reboundModel(t, nil)
	def, _ = update(def, tasks)
	def.termCols = 1000 // the whole menu fits either way, so only rerun_setup differs
	if !strings.Contains(def.keyMenu(), "u rerun setup") {
		t.Fatalf("setup: default key menu %q lacks u rerun setup", def.keyMenu())
	}

	m := reboundModel(t, keymap.Tables{keymap.ScreenDashboard: {keymap.RerunSetup: {}}})
	m, _ = update(m, tasks)
	m.termCols = def.termCols
	if menu, want := m.keyMenu(), strings.Replace(def.keyMenu(), "u rerun setup"+menuSeparator, "", 1); menu != want {
		t.Errorf("key menu = %q, want %q", menu, want)
	}
	if help, want := helpText(m), strings.Replace(helpText(def), "  u rerun setup\n", "", 1); help != want {
		t.Errorf("help = %q, want %q", help, want)
	}
	pressed, cmd := update(m, runeMsg("u"))
	if cmd != nil || pressed.message != "" {
		t.Errorf("u with rerun_setup unbound: message %q, cmd %v, want nothing", pressed.message, cmd != nil)
	}
}

func TestReboundConfirmRemoveKey(t *testing.T) {
	m := reboundModel(t, keymap.Tables{keymap.ScreenConfirm: {keymap.Remove: {"Y"}}})
	m, _ = update(m, tea.WindowSizeMsg{Width: 120, Height: 40})
	m.color = false
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusRunning}}})
	m, _ = update(m, runeMsg("x"))
	if m.screen != screenConfirm {
		t.Fatalf("screen = %v, want screenConfirm", m.screen)
	}
	if view := m.View(); !strings.Contains(view, "Y remove") || strings.Contains(view, "y remove") {
		t.Errorf("confirm key line does not name Y:\n%s", view)
	}

	m, _ = update(m, runeMsg("y"))
	if m.confirm.phase != confirmReady {
		t.Errorf("y: phase = %v, want still ready", m.confirm.phase)
	}
	m, _ = update(m, runeMsg("Y"))
	if m.confirm.phase != confirmChecking {
		t.Errorf("Y: phase = %v, want checking", m.confirm.phase)
	}
}

func TestReboundPreviewScrollUp(t *testing.T) {
	fs := newFakeStream(preview.Live)
	fs.scrollbackLen = 100
	m := reboundModel(t, keymap.Tables{keymap.ScreenPreview: {keymap.ScrollUp: {"pgup"}}})
	m.preview = newPreviewModel(nil, "")
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusRunning}}})
	m.preview.stream = fs
	m.preview.targetSlug, m.preview.targetKind = "alpha", kindLive
	m, _ = update(m, runeMsg("f"))
	if m.screen != screenPreviewMax {
		t.Fatal("setup: f did not maximize")
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyCtrlU})
	if m.preview.scrollOffset != 0 {
		t.Errorf("ctrl+u scrolled with scroll_up rebound: offset = %d", m.preview.scrollOffset)
	}
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyPgUp})
	if m.preview.scrollOffset == 0 {
		t.Error("pgup did not scroll the preview")
	}
	if footer := m.preview.footer(m.keys, "back"); !strings.HasPrefix(footer, "pgup scroll up") {
		t.Errorf("footer = %q, want it to lead with pgup", footer)
	}
}

func TestReboundDiffStatOnly(t *testing.T) {
	m := reboundModel(t, keymap.Tables{keymap.ScreenDiff: {keymap.StatOnly: {"t"}}})
	m.screen, m.diff = screenDiff, diffSummaryModel{slug: "alpha"}

	m, _ = update(m, runeMsg("s"))
	if m.diff.statOnly {
		t.Error("s toggled stat only after rebinding it")
	}
	m, _ = update(m, runeMsg("t"))
	if !m.diff.statOnly {
		t.Error("t did not toggle stat only")
	}
	if footer := strings.Join(m.diff.lines(m.keys), "\n"); !strings.Contains(footer, "t stat only") {
		t.Errorf("diff footer does not name t:\n%s", footer)
	}
}

func TestReboundSetupLogRerun(t *testing.T) {
	m := openSetupLog(t, t.TempDir(), failedSetupTask("pnpm install"))
	m.keys = newKeyMap(reboundKeys(t, keymap.Tables{keymap.ScreenSetupLog: {keymap.Rerun: {"u"}}}))
	var calls []string
	m.setupLog.rerun = func(repoFilter string) (*task.File, error) {
		calls = append(calls, repoFilter)
		return setupFixed(), nil
	}

	m, cmd := update(m, runeMsg("r"))
	m = drainAll(m, cmd)
	if len(calls) != 0 {
		t.Fatalf("r reran setup after rebinding rerun: %v", calls)
	}
	if view := m.View(); !strings.Contains(view, "u re-run setup for this repo") {
		t.Errorf("setup log footer does not name u:\n%s", view)
	}
	m, cmd = update(m, runeMsg("u"))
	drainAll(m, cmd)
	if len(calls) != 1 || calls[0] != "shared" {
		t.Errorf("u: rerun calls = %v, want [shared]", calls)
	}
}

// Ctrl+c still quits when quit is rebound.
func TestReboundQuitKeepsCtrlC(t *testing.T) {
	m := reboundModel(t, keymap.Tables{keymap.ScreenDashboard: {keymap.Quit: {"Q"}}})
	for _, c := range []struct {
		name  string
		key   tea.KeyMsg
		quits bool
	}{
		{"q", runeMsg("q"), false},
		{"Q", runeMsg("Q"), true},
		{"ctrl+c", tea.KeyMsg{Type: tea.KeyCtrlC}, true},
	} {
		if _, cmd := update(m, c.key); quits(cmd) != c.quits {
			t.Errorf("%s: quits = %v, want %v", c.name, !c.quits, c.quits)
		}
	}
}

// maximizedPreview is m on a running task's maximized preview, with fake scrollback.
func maximizedPreview(t *testing.T, m Model) Model {
	t.Helper()
	fs := newFakeStream(preview.Live)
	fs.scrollbackLen = 100
	m.preview = newPreviewModel(nil, "")
	m, _ = update(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusRunning}}})
	m.preview.stream = fs
	m.preview.targetSlug, m.preview.targetKind = "alpha", kindLive
	m, _ = update(m, runeMsg("f"))
	if m.screen != screenPreviewMax {
		t.Fatal("setup: f did not maximize")
	}
	return m
}

func TestReboundPreviewAttachOnTheMaximizedPreview(t *testing.T) {
	m := maximizedPreview(t, reboundModel(t, keymap.Tables{keymap.ScreenPreview: {keymap.Attach: {"a"}}}))

	if pressed, _ := update(m, tea.KeyMsg{Type: tea.KeyEnter}); pressed.screen != screenPreviewMax {
		t.Errorf("enter left the maximized preview after rebinding attach: screen = %v", pressed.screen)
	}
	if pressed, cmd := update(m, runeMsg("a")); pressed.screen != screenDashboard || cmd == nil {
		t.Errorf("a: screen = %v, cmd %v, want the attach to leave the preview", pressed.screen, cmd != nil)
	}
}

// `bosun follow` reads the same binding.
func TestReboundPreviewAttachUnderFollow(t *testing.T) {
	fs := newFakeStream(preview.Live)
	tk := task.Task{Slug: "demo", Status: task.StatusRunning}
	m := followWithFakePreview(fakeOpener(func(task.Task) (previewStream, error) { return fs, nil }, new(int)), tk)
	m.keys = newKeyMap(reboundKeys(t, keymap.Tables{keymap.ScreenPreview: {keymap.Attach: {"a"}}}))
	m, _ = followUpdate(m, tea.WindowSizeMsg{Width: 40, Height: 10})
	m = attachFollow(m, fs, preview.Frame{Lines: []string{"output"}})

	if pressed, cmd := followUpdate(m, tea.KeyMsg{Type: tea.KeyEnter}); pressed.attach || cmd != nil {
		t.Errorf("enter after rebinding attach: attach = %v, cmd %v, want nothing", pressed.attach, cmd != nil)
	}
	pressed, cmd := followUpdate(m, runeMsg("a"))
	if !pressed.attach {
		t.Error("a did not ask the caller to attach")
	}
	assertQuits(t, cmd)
}

// The banner's keys and their names follow config.
func TestReboundErrorBannerKeys(t *testing.T) {
	m := reboundModel(t, keymap.Tables{keymap.ScreenDashboard: {
		keymap.ErrorDetail: {"E"}, keymap.Remove: {"X"},
	}})
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}, err: errors.New("poll failed")})
	if line := m.errLine(); !strings.Contains(line, "E details") || !strings.Contains(line, "X dismiss") {
		t.Errorf("banner = %q, want it to name E and X", line)
	}

	m, _ = update(m, runeMsg("e"))
	if m.errDetail {
		t.Error("e toggled the error detail after rebinding it")
	}
	m, _ = update(m, runeMsg("E"))
	if !m.errDetail {
		t.Error("E did not toggle the error detail")
	}
	m, _ = update(m, runeMsg("x"))
	if !m.errVisible() || m.screen != screenDashboard {
		t.Errorf("x after rebinding remove: visible = %v, screen = %v, want the banner untouched", m.errVisible(), m.screen)
	}
	m, _ = update(m, runeMsg("X"))
	if m.errVisible() {
		t.Error("X did not dismiss the banner")
	}
}

// Every modal borrowing the preview's scroll keys follows a rebind.
func TestReboundScrollDownPagesEveryModal(t *testing.T) {
	long := strings.Repeat("line\n", 60)
	var repos []task.RepoState
	for i := range 40 {
		repos = append(repos, task.RepoState{Name: fmt.Sprintf("repo-%02d", i)})
	}
	cases := []struct {
		name   string
		open   func(*Model)
		scroll func(Model) int
	}{
		{"help", func(m *Model) { m.help, m.screen = m.newHelpModel(), screenHelp }, func(m Model) int { return m.help.scroll }},
		{"progress", func(m *Model) {
			m.progress, m.screen = newProgressModel("x"), screenProgress
			for i := range 40 {
				m.progress.repoIndex(fmt.Sprintf("repo-%02d", i))
			}
		}, func(m Model) int { return m.progress.scroll }},
		{"confirm", func(m *Model) {
			tk := task.Task{Slug: "alpha", Status: task.StatusIdle, File: &task.File{Slug: "alpha"}, Repos: repos}
			m.confirm, m.screen = newConfirmModel(tk, nil), screenConfirm
		}, func(m Model) int { return m.confirm.scroll }},
		{"diff", func(m *Model) { m.diffFallback, m.screen = strings.Split(long, "\n"), screenDiff }, func(m Model) int { return m.diff.scroll }},
		{"setup log", func(m *Model) { m.setupLog, m.screen = setupLogModel{output: long}, screenSetupLog }, func(m Model) int { return m.setupLog.scroll }},
	}
	keys := newKeyMap(reboundKeys(t, keymap.Tables{keymap.ScreenPreview: {keymap.ScrollDown: {"J"}}}))
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := sizedTestModel(80, 10)
			m.keys = keys
			c.open(&m)
			m, _ = update(m, tea.KeyMsg{Type: tea.KeyCtrlD})
			if c.scroll(m) != 0 {
				t.Fatalf("scroll = %d after ctrl-d with scroll_down rebound, want 0", c.scroll(m))
			}
			m, _ = update(m, runeMsg("J"))
			if c.scroll(m) <= 0 {
				t.Errorf("scroll = %d after J, want it moved down", c.scroll(m))
			}
		})
	}
}

// The picker reads the dashboard's up, down and filter.
func TestReboundPickerKeys(t *testing.T) {
	def := newFormModel(simpleFormDeps(t, threeWorkspaceConfig()), nil)
	if footer, want := pickerFooter(def.keys), "j/k move   / filter   enter select   esc cancel"; footer != want {
		t.Errorf("default picker footer = %q, want %q", footer, want)
	}

	cfg := threeWorkspaceConfig()
	cfg.Bindings = reboundKeys(t, keymap.Tables{keymap.ScreenDashboard: {
		keymap.Down: {"J"}, keymap.Up: {"K"}, keymap.Filter: {"F"},
	}})
	f := newFormModel(simpleFormDeps(t, cfg), nil)
	if view := formView(f); !strings.Contains(view, "K/J move") || !strings.Contains(view, "F filter") {
		t.Errorf("picker footer does not name K/J and F:\n%s", view)
	}

	for _, c := range []struct {
		key, want string
	}{
		{"j", "app"}, {"J", "site"}, {"k", "site"}, {"K", "app"},
	} {
		if f = formUpdate(f, runeMsg(c.key)); f.cursor != c.want {
			t.Errorf("cursor after %s = %q, want %q", c.key, f.cursor, c.want)
		}
	}
	if f = formUpdate(f, runeMsg("/")); f.filtering {
		t.Error("/ started the filter after rebinding it")
	}
	if f = formUpdate(f, runeMsg("F")); !f.filtering {
		t.Error("F did not start the filter")
	}
}

// blockedTask is a task whose staged work blocks a plain removal.
func blockedTask() task.Task {
	return task.Task{
		Slug: "alpha", Status: task.StatusIdle,
		File:  &task.File{Slug: "alpha", Branch: "you/alpha"},
		Repos: []task.RepoState{{Name: "backend", Status: git.Status{Staged: 1}}},
	}
}

// openReboundConfirm opens the remove confirmation on tk under user's
// bindings, with a recheck that finds tk unchanged.
func openReboundConfirm(t *testing.T, user keymap.Tables, tk task.Task) Model {
	t.Helper()
	m := openConfirmOn(t, reboundModel(t, user), tk)
	m.confirm.regather = func() []task.RepoState { return tk.Repos }
	return m
}

func TestReboundConfirmKeys(t *testing.T) {
	user := keymap.Tables{keymap.ScreenConfirm: {
		keymap.RemoveBranch: {"K"}, keymap.Force: {"O"}, keymap.Diff: {"v"},
	}}
	clean := task.Task{Slug: "alpha", Status: task.StatusIdle, File: &task.File{Slug: "alpha", Branch: "you/alpha"}}

	m := openReboundConfirm(t, user, clean)
	if pressed, cmd := confirmKey(t, m, "B"); cmd != nil || pressed.confirm.phase != confirmReady {
		t.Errorf("B after rebinding remove_branch: phase %v, removal %v, want nothing", pressed.confirm.phase, cmd != nil)
	}
	if pressed, cmd := confirmKey(t, m, "K"); cmd == nil || !pressed.confirm.deleteBranch {
		t.Errorf("K: removal %v, deleteBranch %v, want a removal deleting the branch", cmd != nil, pressed.confirm.deleteBranch)
	}

	m = openReboundConfirm(t, user, blockedTask())
	if _, cmd := confirmKey(t, m, "F"); cmd != nil {
		t.Error("F forced a removal after rebinding force")
	}
	if pressed, cmd := confirmKey(t, m, "O"); cmd == nil || !pressed.confirm.force {
		t.Errorf("O: removal %v, force %v, want a forced removal", cmd != nil, pressed.confirm.force)
	}
	if pressed, _ := update(m, runeMsg("d")); pressed.screen != screenConfirm {
		t.Errorf("d after rebinding diff: screen = %v, want the popup still open", pressed.screen)
	}
	if pressed, _ := update(m, runeMsg("v")); pressed.screen != screenDiff {
		t.Errorf("v: screen = %v, want the diff screen", pressed.screen)
	}
}

func TestReboundDiffOpenAndNextRepo(t *testing.T) {
	tk, deps := diffTestTask(nil)
	deps.Task.Cfg.Bindings = reboundKeys(t, keymap.Tables{keymap.ScreenDiff: {
		keymap.Open: {"o"}, keymap.NextRepo: {"n"},
	}})
	m := New(deps)
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})
	m.screen = screenDiff
	m.diff = diffSummaryModel{slug: "alpha", repos: []diffRepoSummary{{Name: "one"}, {Name: "two"}}}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyTab})
	if m.diff.cycle != 0 {
		t.Errorf("tab cycled the repo after rebinding next_repo: cycle = %d", m.diff.cycle)
	}
	m, _ = update(m, runeMsg("n"))
	if m.diff.cycle != 1 {
		t.Errorf("n: cycle = %d, want 1", m.diff.cycle)
	}
	if _, cmd := update(m, tea.KeyMsg{Type: tea.KeyEnter}); cmd != nil {
		t.Error("enter opened a diff after rebinding open")
	}
	if _, cmd := update(m, runeMsg("o")); cmd == nil {
		t.Error("o did not open the cycled repo's diff")
	}
}

func TestReboundSetupLogRerunAll(t *testing.T) {
	m := openSetupLog(t, t.TempDir(), failedSetupTask("pnpm install"))
	m.keys = newKeyMap(reboundKeys(t, keymap.Tables{keymap.ScreenSetupLog: {keymap.RerunAll: {"A"}}}))
	var calls []string
	m.setupLog.rerun = func(repoFilter string) (*task.File, error) {
		calls = append(calls, repoFilter)
		return setupFixed(), nil
	}

	m, cmd := update(m, runeMsg("R"))
	m = drainAll(m, cmd)
	if len(calls) != 0 {
		t.Fatalf("R reran setup after rebinding rerun_all: %v", calls)
	}
	m, cmd = update(m, runeMsg("A"))
	drainAll(m, cmd)
	if len(calls) != 1 || calls[0] != "" {
		t.Errorf("A: rerun calls = %v, want one for every repo", calls)
	}
}

func TestReboundPreviewLiveTail(t *testing.T) {
	m := maximizedPreview(t, reboundModel(t, keymap.Tables{keymap.ScreenPreview: {keymap.Live: {"L"}}}))
	m, _ = update(m, tea.KeyMsg{Type: tea.KeyCtrlU})
	if m.preview.scrollOffset == 0 {
		t.Fatal("setup: ctrl+u did not scroll")
	}

	m, _ = update(m, runeMsg("G"))
	if m.preview.scrollOffset == 0 {
		t.Error("G returned to live after rebinding live")
	}
	m, _ = update(m, runeMsg("L"))
	if m.preview.scrollOffset != 0 {
		t.Errorf("L: offset = %d, want 0 (live)", m.preview.scrollOffset)
	}
}

// A sentence drops the clause of an unbound key.
func TestUnboundKeysDropTheirClause(t *testing.T) {
	t.Run("setup_log", func(t *testing.T) {
		m := reboundModel(t, keymap.Tables{keymap.ScreenDashboard: {keymap.SetupLog: {}}})
		m, _ = update(m, setupRerunDoneMsg{slug: "alpha", file: failedSetupTask("pnpm install").File})
		if !strings.HasPrefix(m.message, "setup failed for alpha in shared") || strings.Contains(m.message, "press") {
			t.Errorf("message = %q, want the failure with no setup log clause", m.message)
		}
	})
	t.Run("new", func(t *testing.T) {
		m := reboundModel(t, keymap.Tables{keymap.ScreenDashboard: {keymap.New: {}}})
		if view := m.emptyView(); !strings.Contains(view, "\npress ? for help\n") {
			t.Errorf("empty view = %q, want it to read press ? for help", view)
		}
	})
	t.Run("force", func(t *testing.T) {
		tk := blockedTask()
		m := openReboundConfirm(t, keymap.Tables{keymap.ScreenConfirm: {keymap.Force: {}}}, tk)
		m, _ = confirmKey(t, m, "y")
		if want := m.confirm.blocked.Error(); m.confirm.note != want {
			t.Errorf("note = %q, want %q with no force clause", m.confirm.note, want)
		}
	})
	t.Run("live", func(t *testing.T) {
		def := reboundModel(t, nil)
		def.screen = screenPreviewMax
		m := reboundModel(t, keymap.Tables{keymap.ScreenPreview: {keymap.Live: {}}})
		m.screen = screenPreviewMax
		if help, want := helpText(m), strings.Replace(helpText(def), "  G live\n", "", 1); help == helpText(def) || help != want {
			t.Errorf("help = %q, want %q", help, want)
		}
	})
}

// Config warnings, hidden from stderr by the full screen, reach the message line once.
func TestFirstPollShowsConfigWarnings(t *testing.T) {
	for _, tc := range []struct {
		warnings []string
		want     string
	}{
		{nil, ""},
		{[]string{"config keys.dashboard.remove:2: lost x"}, "config keys.dashboard.remove:2: lost x"},
		{[]string{"config a: one", "config b: two", "config c: three"}, "config a: one (+2 more; run bosun doctor to see them)"},
	} {
		m := reboundModel(t, nil)
		m.deps.ConfigWarnings = tc.warnings
		m, _ = update(m, tasksMsg{})
		if m.message != tc.want {
			t.Errorf("first poll message = %q, want %q", m.message, tc.want)
		}
		m.message = ""
		m, _ = update(m, tasksMsg{})
		if m.message != "" {
			t.Errorf("second poll message = %q, want the note shown only once", m.message)
		}
	}
}

// A tmux conflict marks only its own setting's row.
func TestHelpMarksKeyConflictsOnTheirSetting(t *testing.T) {
	cfg := testConfig()
	cfg.NextKey, cfg.FilesKey, cfg.RenameKey = config.TmuxKeys{"M-."}, config.TmuxKeys{"M-e"}, config.TmuxKeys{"M-n"}
	m := New(Deps{
		Task:      task.Deps{Cfg: cfg, Paths: testPaths()},
		Reconcile: nilReconcile, ReconcileStatus: nilReconcile,
		KeyConflicts: []command.KeyConflict{
			{Setting: "next_key", Key: "M-.", Live: "copy-mode"},
			{Setting: "files_key", Key: "M-e"},
		},
	})
	help := helpText(m)
	for _, want := range []string{
		"next_key: M-. (! M-. rebound in tmux to copy-mode)",
		"files_key: M-e (! M-e unbound in tmux)",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("help missing %q:\n%s", want, help)
		}
	}
	for _, line := range strings.Split(help, "\n") {
		if strings.Contains(line, "rename_key") && strings.Contains(line, "(!") {
			t.Errorf("rename_key row carries another setting's conflict: %q", line)
		}
	}
}

// Help lists every key bound to one action.
func TestHelpNamesEveryKeyOfAnOverride(t *testing.T) {
	m := reboundModel(t, keymap.Tables{keymap.ScreenDashboard: {keymap.Remove: {"x", "delete"}}})
	if help := helpText(m); !strings.Contains(help, "x/delete remove") {
		t.Errorf("help does not name both remove keys:\n%s", help)
	}
}
