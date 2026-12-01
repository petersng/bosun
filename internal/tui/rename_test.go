package tui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/task"
)

// renameTask is a task with a real task.json on disk, since task.Rename
// re-reads the file it rewrites. An empty name means not named yet.
func renameTask(t *testing.T, slug, name string) task.Task {
	t.Helper()
	dir := filepath.Join(t.TempDir(), slug)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &task.File{Slug: slug, Name: name, Workspace: "acme", Branch: "you/" + slug, Agent: "claude"}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	return task.Task{Slug: slug, Dir: dir, File: f, Status: task.StatusIdle}
}

// openRename loads tk into m and presses N.
func openRename(t *testing.T, m Model, tk task.Task) Model {
	t.Helper()
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})
	m, _ = update(m, runeMsg("N"))
	if m.screen != screenRename {
		t.Fatalf("screen = %v, want screenRename", m.screen)
	}
	return m
}

// submitRename presses enter and runs the returned write, so tests assert on
// what reached the disk.
func submitRename(t *testing.T, m Model) (Model, renameDoneMsg) {
	t.Helper()
	m, write := update(m, enterMsg())
	if m.screen != screenDashboard {
		t.Fatalf("screen = %v, want the popup closed once enter submitted", m.screen)
	}
	msgs := runCmd(write)
	if len(msgs) != 1 {
		t.Fatalf("the write produced %d messages, want exactly one: %v", len(msgs), msgs)
	}
	done, ok := msgs[0].(renameDoneMsg)
	if !ok {
		t.Fatalf("the write produced %T, want renameDoneMsg", msgs[0])
	}
	if done.err != nil {
		t.Fatalf("the write failed: %v", done.err)
	}
	return m, done
}

// recordedName is the name task.json in dir holds now.
func recordedName(t *testing.T, dir string) string {
	t.Helper()
	f, err := task.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	return f.Name
}

// The cursor starts past the current name, so typing extends it.
func TestRenameOpensPrefilledWithTheNameTheTaskHasNow(t *testing.T) {
	tk := renameTask(t, "reconnect-bug", "socket reconnect")
	m := openRename(t, newTestModel(nilReconcile), tk)

	if got, want := m.rename.input.Value(), "socket reconnect"; got != want {
		t.Fatalf("field = %q, want the name the task has now: %q", got, want)
	}
	if got, want := m.rename.input.Position(), len([]rune("socket reconnect")); got != want {
		t.Fatalf("cursor at %d of %d, want it at the end of the name", got, want)
	}

	m, _ = update(m, runeMsg("s"))

	if got, want := m.rename.input.Value(), "socket reconnects"; got != want {
		t.Errorf("field = %q after one keystroke, want %q: the cursor sat in front of the name", got, want)
	}
}

func TestRenameEscClosesWithoutWriting(t *testing.T) {
	tk := renameTask(t, "reconnect-bug", "socket reconnect")
	m := openRename(t, newTestModel(nilReconcile), tk)
	m, _ = update(m, runeMsg(" rewritten"))

	m, cmd := update(m, escMsg())

	if cmd != nil {
		t.Error("esc returned a command, want nothing to run: esc writes nothing")
	}
	runCmd(cmd) // whatever esc handed back must still leave task.json alone
	if m.screen != screenDashboard {
		t.Fatalf("screen = %v, want screenDashboard", m.screen)
	}
	if m.rename.slug != "" {
		t.Errorf("rename state = %+v, want it zeroed once the popup closes", m.rename)
	}
	if got, want := recordedName(t, tk.Dir), "socket reconnect"; got != want {
		t.Errorf("task.json name = %q, want %q: esc saved what was typed", got, want)
	}
}

// The write lands in task.json, and its result clears the message line and polls at once.
func TestRenameEnterWritesTheNameAndRefreshes(t *testing.T) {
	var count int32
	tk := renameTask(t, "reconnect-bug", "")
	m := openRename(t, newTestModel(countingReconcile(&count)), tk)
	m, _ = update(m, runeMsg("socket reconnect"))

	m, done := submitRename(t, m)

	if done.slug != "reconnect-bug" {
		t.Errorf("renameDoneMsg names %q, want the task the popup was opened on", done.slug)
	}
	if got, want := recordedName(t, tk.Dir), "socket reconnect"; got != want {
		t.Fatalf("task.json name = %q, want %q", got, want)
	}

	m, refresh := update(m, done)

	if m.message != "" {
		t.Errorf("message = %q, want nothing said about a write that succeeded", m.message)
	}
	if !m.inFlight {
		t.Fatal("a finished rename did not start an immediate poll")
	}
	runCmd(refresh)
	if got := atomic.LoadInt32(&count); got != 1 {
		t.Errorf("reconcile ran %d times after the rename, want 1", got)
	}
}

func TestRenameFailureNamesTheTaskOnTheMessageLine(t *testing.T) {
	m := newTestModel(nilReconcile)
	m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: task.StatusIdle}}})

	m, _ = update(m, renameDoneMsg{slug: "alpha", err: errors.New("boom")})

	want := "rename alpha: boom"
	if m.message != want {
		t.Errorf("message = %q, want %q", m.message, want)
	}
	if !strings.Contains(m.View(), want) {
		t.Errorf("view does not surface the failure:\n%s", m.View())
	}
}

// A name CleanName rejects is refused in the open popup, and the next edit clears the refusal.
func TestRenameRefusesANameNoSurfaceCanRender(t *testing.T) {
	tk := renameTask(t, "reconnect-bug", "")
	m := openRename(t, sizedTestModel(80, 24), tk)
	m, _ = update(m, runeMsg("socket\u00a0reconnect"))

	m, _ = update(m, enterMsg())

	if m.screen != screenRename {
		t.Fatalf("screen = %v, want the popup still open on a refused name", m.screen)
	}
	if view := m.View(); !strings.Contains(view, "not printable") {
		t.Errorf("popup does not say why the name was refused:\n%s", view)
	}
	if got := recordedName(t, tk.Dir); got != "" {
		t.Errorf("task.json name = %q, want a refused name written nowhere", got)
	}

	m, _ = update(m, tea.KeyMsg{Type: tea.KeyBackspace})

	if m.rename.err != "" {
		t.Errorf("refusal = %q, want the next edit to clear it", m.rename.err)
	}
}

// An empty field removes the name rather than being refused.
func TestRenameClearingTheNameIsAllowed(t *testing.T) {
	tk := renameTask(t, "reconnect-bug", "socket reconnect")
	m := openRename(t, newTestModel(nilReconcile), tk)
	m.rename.input.SetValue("")

	m, _ = submitRename(t, m)

	if got := recordedName(t, tk.Dir); got != "" {
		t.Errorf("task.json name = %q, want it cleared", got)
	}
}

// The rename key refuses wherever task.Allow does.
func TestRenameOnADegradedRowOpensNothing(t *testing.T) {
	for _, status := range []task.Status{task.StatusBroken, task.StatusOrphan} {
		t.Run(string(status), func(t *testing.T) {
			m := newTestModel(nilReconcile)
			m, _ = update(m, tasksMsg{tasks: []task.Task{{Slug: "alpha", Status: status}}})

			m, cmd := update(m, runeMsg("N"))

			if m.screen != screenDashboard {
				t.Fatalf("screen = %v, want screenDashboard", m.screen)
			}
			if cmd != nil {
				t.Error("N returned a command on a row it refused")
			}
			if m.rename.slug != "" {
				t.Errorf("rename state = %+v, want nothing built for a refused row", m.rename)
			}
			if m.message == "" {
				t.Error("N said nothing; a key that does not apply must explain why")
			}
		})
	}
}

// The box carries its title and footer, and no line overruns the terminal.
func TestRenamePopupDrawsABoxWithinTheTerminal(t *testing.T) {
	const cols = 80
	tk := renameTask(t, "reconnect-bug", "socket reconnect")
	m := openRename(t, sizedTestModel(cols, 24), tk)

	view := m.View()

	for _, want := range []string{"┏", "┃", "┗", "rename reconnect-bug", renameHint, renameFooter} {
		if !strings.Contains(view, want) {
			t.Errorf("view is missing %q:\n%s", want, view)
		}
	}
	for i, line := range strings.Split(view, "\n") {
		if got := len([]rune(line)); got > cols {
			t.Errorf("line %d is %d columns wide in a %d column terminal:\n%q", i+1, got, cols, line)
		}
	}
}

// The expansion adds the slug only when a name hides it in the list.
func TestExpandedRowShowsTheSlugOnlyForANamedTask(t *testing.T) {
	named := task.Task{
		Slug: "reconnect-bug", Dir: "/tasks/reconnect-bug", Status: task.StatusIdle,
		File: &task.File{Slug: "reconnect-bug", Name: "socket reconnect", Agent: "claude"},
	}
	unnamed := task.Task{
		Slug: "index-perf", Dir: "/tasks/index-perf", Status: task.StatusIdle,
		File: &task.File{Slug: "index-perf", Agent: "claude"},
	}
	m := sizedTestModel(120, 24)
	m, _ = update(m, tasksMsg{tasks: []task.Task{named, unnamed}})

	m, _ = update(m, tabMsg()) // the list sorts index-perf first
	if got := m.View(); strings.Contains(got, "slug index-perf") {
		t.Errorf("the expansion repeats a slug the unnamed task's row already shows:\n%s", got)
	}

	// Moving the cursor collapses the expansion, so the named row needs its own tab.
	m, _ = update(m, runeMsg("j"))
	m, _ = update(m, tabMsg())
	if got := m.View(); !strings.Contains(got, "slug reconnect-bug") {
		t.Errorf("the expansion of a named task does not show its slug:\n%s", got)
	}
}

// A poll is not read as an edit and does not clear a refusal.
func TestRenameIgnoresMessagesThatAreNotKeys(t *testing.T) {
	tk := renameTask(t, "reconnect-bug", "socket reconnect")
	m := openRename(t, sizedTestModel(80, 24), tk)
	// Inside the text, since CleanName trims one at either end.
	m, _ = update(m, runeMsg("\u00a0fix"))
	m, _ = update(m, enterMsg())
	if m.rename.err == "" {
		t.Fatal("setup assumption: the refused name should have left a message")
	}

	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})

	if m.screen != screenRename {
		t.Errorf("screen = %v, want the popup still open", m.screen)
	}
	if got := m.rename.input.Value(); got != "socket reconnect\u00a0fix" {
		t.Errorf("field = %q, want the typed text untouched", got)
	}
	if m.rename.err == "" {
		t.Error("the refusal was cleared by a poll, want only a keystroke to answer it")
	}

	// The popup's own Update ignores non-key messages too.
	quiet, cmd := m.rename.Update(tea.WindowSizeMsg{Width: 40, Height: 10})

	if cmd != nil {
		t.Errorf("a window size produced %T, want no command", cmd)
	}
	if quiet.err != m.rename.err || quiet.input.Value() != m.rename.input.Value() {
		t.Errorf("a window size changed the popup to %q/%q", quiet.input.Value(), quiet.err)
	}
}

// Below boxMin the box spans the terminal and its hint wraps.
func TestRenamePopupFillsANarrowTerminalEdgeToEdge(t *testing.T) {
	const cols = 30 // under boxMin, above boxEdgeMin
	tk := renameTask(t, "reconnect-bug", "socket reconnect")
	m := openRename(t, sizedTestModel(cols, 24), tk)

	view := m.View()

	if !strings.Contains(view, "┃") {
		t.Fatalf("no box was drawn at %d columns:\n%s", cols, view)
	}
	if strings.Contains(view, " ┏") {
		t.Errorf("box keeps a margin at %d columns, want it edge to edge:\n%s", cols, view)
	}
	for _, word := range strings.Fields(renameHint) {
		if !strings.Contains(view, word) {
			t.Errorf("view is missing the hint word %q:\n%s", word, view)
		}
	}
}

// Below boxEdgeMin the popup drops its border but keeps every line.
func TestRenamePopupRendersFlatOnANarrowTerminal(t *testing.T) {
	const cols = boxEdgeMin - 1
	tk := renameTask(t, "reconnect-bug", "socket reconnect")
	m := openRename(t, sizedTestModel(cols, 24), tk)

	view := m.View()

	for _, unwanted := range []string{"┏", "┃", "┗"} {
		if strings.Contains(view, unwanted) {
			t.Errorf("view draws %q on a %d column terminal:\n%s", unwanted, cols, view)
		}
	}
	for _, want := range []string{"rename reconnect-bug", "socket reconnect", renameFooter} {
		if !strings.Contains(view, want) {
			t.Errorf("view is missing %q:\n%s", want, view)
		}
	}
}

// Every surface uses the name, except the remove modal, which also names the slug it deletes.
func TestNamedTaskIsCalledItsNameEverywhereItIsNamed(t *testing.T) {
	tk := renameTask(t, "reconnect-bug", "socket reconnect")
	tk.File.Setup = task.Setup{
		State: task.SetupFailed,
		Repos: map[string]task.RepoSetup{"backend": {State: task.SetupFailed, FailedCmd: "pnpm i", Exit: 1}},
	}
	m := sizedTestModel(80, 24)
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})

	// Read the header alone, since the row below carries the same name.
	if got := m.preview.headerLine(); !strings.HasPrefix(got, "socket reconnect ") {
		t.Errorf("preview header = %q, want it to open on the name", got)
	}

	cases := []struct {
		name string
		open func(Model) Model
		want string
	}{
		{"setup log", func(m Model) Model { m.handleSetupLog(); return m }, "Setup failed - socket reconnect"},
		{"remove modal", func(m Model) Model { m.handleRemove(); return m }, "socket reconnect (reconnect-bug)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			opened := c.open(m)

			if view := opened.View(); !strings.Contains(view, c.want) {
				t.Errorf("view is missing %q:\n%s", c.want, view)
			}
		})
	}
}

func TestUnnamedTaskKeepsItsSlugOnThoseSurfaces(t *testing.T) {
	tk := renameTask(t, "reconnect-bug", "")
	m := sizedTestModel(80, 24)
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})

	if got := m.preview.headerLine(); !strings.HasPrefix(got, "reconnect-bug ") {
		t.Errorf("preview header = %q, want it to open on the slug", got)
	}
	m.handleRemove()
	if view := m.View(); !strings.Contains(view, "┃ reconnect-bug ") || strings.Contains(view, "(reconnect-bug)") {
		t.Errorf("remove modal does not name the slug alone:\n%s", view)
	}
}
