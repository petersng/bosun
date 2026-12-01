package tui

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/notify"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/xexec"
)

// bellModel is a model over a real, empty marker directory, returned beside it.
func bellModel(t *testing.T) (Model, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "bell")
	m := newTestModel(nilReconcile)
	m.deps.Task.Paths.Bells = dir
	m.deps.Task.Paths.Worktrees = t.TempDir()
	return m, dir
}

func bellTasks() []task.Task {
	return []task.Task{{Slug: "happy-panda-0917", Status: task.StatusWaiting,
		File: &task.File{Slug: "happy-panda-0917", Workspace: "acme", Branch: "you/email"}}}
}

// ringsOf drives one poll and reports how many times the terminal rang.
func ringsOf(t *testing.T, m Model) (Model, int) {
	t.Helper()
	m, rung := namesRung(t, m)
	return m, len(rung)
}

// namesRung drives one poll and returns the names each ring carried.
func namesRung(t *testing.T, m Model) (Model, [][]string) {
	t.Helper()
	var rung [][]string
	m.deps.Bell = func(names []string) { rung = append(rung, names) }
	m, cmd := update(m, tasksMsg{tasks: bellTasks()})
	runCmd(cmd)
	return m, rung
}

func recordBell(t *testing.T, dir, slug string, at time.Time) {
	t.Helper()
	if _, err := notify.Record(dir, slug, at, 0); err != nil {
		t.Fatalf("Record: %v", err)
	}
}

// A marker written while no dashboard was open marks its row but never sounds.
func TestFirstPollSeedsBellsWithoutRinging(t *testing.T) {
	m, dir := bellModel(t)
	recordBell(t, dir, "happy-panda-0917", time.Now())

	m, rings := ringsOf(t, m)
	if rings != 0 {
		t.Errorf("rings = %d on the first poll, want 0", rings)
	}
	if !m.belled(bellTasks()[0]) {
		t.Error("row is not marked, want the pending marker shown")
	}
}

func TestANewBellRingsOnceAndOnlyOnce(t *testing.T) {
	m, dir := bellModel(t)
	m, _ = ringsOf(t, m) // the seeding poll, with no markers yet

	recordBell(t, dir, "happy-panda-0917", time.Now())
	m, rings := ringsOf(t, m)
	if rings != 1 {
		t.Fatalf("rings = %d for a new bell, want 1", rings)
	}
	// The marker stays until seen, so later polls must stay silent.
	_, rings = ringsOf(t, m)
	if rings != 0 {
		t.Errorf("rings = %d on the next poll of the same marker, want 0", rings)
	}
}

// A flag the user set from a session marks its row without ringing them.
func TestAFlagMarksTheRowWithoutRinging(t *testing.T) {
	m, dir := bellModel(t)
	m, _ = ringsOf(t, m)
	if err := notify.Flag(dir, "happy-panda-0917", time.Now().Add(-90*time.Second)); err != nil {
		t.Fatalf("Flag: %v", err)
	}

	m, rings := ringsOf(t, m)
	if rings != 0 {
		t.Errorf("rings = %d for a flag, want 0", rings)
	}
	if !m.belled(bellTasks()[0]) {
		t.Error("row is not marked, want the flag shown")
	}
	row := bellTasks()[0]
	row.Dir = "/home/user/.bosun/worktrees/happy-panda-0917"
	if detail := strings.Join(m.detailLines(row), "\n"); !strings.Contains(detail, "flagged 1m ago") {
		t.Errorf("expansion = %q, want it to say the task was flagged and when", detail)
	}
}

// A newer bell on an already-marked task rings again.
func TestALaterBellOnTheSameTaskRingsAgain(t *testing.T) {
	m, dir := bellModel(t)
	m, _ = ringsOf(t, m)
	recordBell(t, dir, "happy-panda-0917", time.Now().Add(-time.Minute))
	m, _ = ringsOf(t, m)

	recordBell(t, dir, "happy-panda-0917", time.Now())
	if _, rings := ringsOf(t, m); rings != 1 {
		t.Errorf("rings = %d for a later bell on the same task, want 1", rings)
	}
}

// Two tasks ringing between polls are one ring naming both.
func TestOnePollRingsOnceHoweverManyTasksRang(t *testing.T) {
	m, dir := bellModel(t)
	m, _ = ringsOf(t, m)
	recordBell(t, dir, "happy-panda-0917", time.Now())
	recordBell(t, dir, "other-task-0917", time.Now())

	_, rung := namesRung(t, m)
	if len(rung) != 1 {
		t.Fatalf("rings = %d for two tasks ringing in one poll, want 1", len(rung))
	}
	if want := []string{"happy-panda-0917", "other-task-0917"}; !slices.Equal(rung[0], want) {
		t.Errorf("ring named %q, want both tasks %q", rung[0], want)
	}
}

// A ring names a polled task from its row, without reading task.json.
func TestANewBellNamesTheTaskByItsDisplayName(t *testing.T) {
	m, dir := bellModel(t)
	m, _ = ringsOf(t, m)
	tasks := bellTasks()
	tasks[0].File.Name = "socket reconnect"

	recordBell(t, dir, "happy-panda-0917", time.Now())
	var rung [][]string
	m.deps.Bell = func(names []string) { rung = append(rung, names) }
	_, cmd := update(m, tasksMsg{tasks: tasks})
	runCmd(cmd)
	if len(rung) != 1 || !slices.Equal(rung[0], []string{"socket reconnect"}) {
		t.Errorf("rings = %q, want one naming %q", rung, "socket reconnect")
	}
}

// A ring for a task the poll did not list reads its name from task.json.
func TestANewBellNamesAnUnlistedTaskFromItsFile(t *testing.T) {
	m, dir := bellModel(t)
	m, _ = ringsOf(t, m)
	taskDir := filepath.Join(m.deps.Task.Paths.Worktrees, "other-task-0917")
	if err := os.MkdirAll(taskDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := (&task.File{Slug: "other-task-0917", Name: "socket reconnect"}).Write(taskDir); err != nil {
		t.Fatal(err)
	}

	recordBell(t, dir, "other-task-0917", time.Now())
	_, rung := namesRung(t, m)
	if len(rung) != 1 || !slices.Equal(rung[0], []string{"socket reconnect"}) {
		t.Errorf("rings = %q, want one naming %q", rung, "socket reconnect")
	}
}

// With no Bell wired, markers are still tracked.
func TestMarkersStillApplyWithNoBellWired(t *testing.T) {
	m, dir := bellModel(t)
	recordBell(t, dir, "happy-panda-0917", time.Now())

	m, cmd := update(m, tasksMsg{tasks: bellTasks()})
	runCmd(cmd)
	if !m.belled(bellTasks()[0]) {
		t.Error("row is not marked with no Bell wired, want the marker tracked anyway")
	}
}

// The bell shows as the row's "!" and is named in the expansion.
func TestBelledRowCarriesTheMarkerAndNamesItInTheExpansion(t *testing.T) {
	m, dir := bellModel(t)
	m.color = false
	m.termCols, m.termRows = 120, 24
	// The workspace must resolve, or a config warning would supply the "!".
	m.deps.Task.Cfg.Repos = []config.Repo{{Name: "backend", Path: "/src/backend"}}
	m.deps.Task.Cfg.Workspaces = []config.Workspace{{Name: "acme", Repos: []string{"backend"}}}
	tasks := bellTasks()
	tasks[0].File.Agent = "claude"
	tasks[0].Dir = "/home/user/.bosun/worktrees/happy-panda-0917"

	m, cmd := update(m, tasksMsg{tasks: tasks})
	runCmd(cmd)
	if row := m.rowView(tasks[0]); strings.Contains(row, "!") {
		t.Fatalf("row = %q before any bell, want no marker", row)
	}

	recordBell(t, dir, "happy-panda-0917", time.Now().Add(-90*time.Second))
	m, cmd = update(m, tasksMsg{tasks: tasks})
	runCmd(cmd)
	if row := m.rowView(tasks[0]); !strings.Contains(row, "! ") {
		t.Errorf("row = %q, want the attention marker", row)
	}
	detail := strings.Join(m.detailLines(tasks[0]), "\n")
	if !strings.Contains(detail, "bell 1m ago") {
		t.Errorf("expansion = %q, want it to name the bell and when it rang", detail)
	}
}

func TestClearedMarkerStopsMarkingTheRow(t *testing.T) {
	m, dir := bellModel(t)
	recordBell(t, dir, "happy-panda-0917", time.Now())
	m, _ = ringsOf(t, m)
	if err := notify.Seen(dir, "happy-panda-0917"); err != nil {
		t.Fatalf("Seen: %v", err)
	}

	m, rings := ringsOf(t, m)
	if rings != 0 {
		t.Errorf("rings = %d after the marker was cleared, want 0", rings)
	}
	if m.belled(bellTasks()[0]) {
		t.Error("row still marked after its marker was cleared")
	}
}

// `bosun follow` rings for any task's new bell, not just the one on screen.
func TestFollowRingsOnANewBellForAnyTask(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "bell")
	rings := 0
	tk := task.Task{Slug: "demo", Status: task.StatusRunning}
	deps := Deps{Task: task.Deps{Cfg: testConfig(), Paths: testPaths()}, Bell: func([]string) { rings++ }}
	deps.Task.Paths.Bells = dir
	m := newFollowModel(deps, tk)

	m, cmd := followUpdate(m, tickStatusMsg(time.Now()))
	runCmd(cmd)
	if rings != 0 {
		t.Fatalf("rings = %d on the seeding tick, want 0", rings)
	}

	recordBell(t, dir, "some-other-task-0917", time.Now())
	_, cmd = followUpdate(m, tickStatusMsg(time.Now()))
	runCmd(cmd)
	if rings != 1 {
		t.Errorf("rings = %d after another task rang, want 1", rings)
	}
}

func TestAnUnreadableMarkerDirectoryDoesNotResoundEverything(t *testing.T) {
	m, dir := bellModel(t)
	recordBell(t, dir, "happy-panda-0917", time.Now())
	m, rings := ringsOf(t, m)
	if rings != 0 {
		t.Fatalf("rings = %d on the seeding poll, want 0", rings)
	}

	if err := os.Chmod(dir, 0); err != nil {
		t.Fatalf("Chmod: %v", err)
	}
	m, rings = ringsOf(t, m)
	if rings != 0 {
		t.Errorf("rings = %d while the directory was unreadable, want 0", rings)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("Chmod back: %v", err)
	}

	if _, rings = ringsOf(t, m); rings != 0 {
		t.Errorf("rings = %d once the directory was readable again, want 0: the marker was already sounded", rings)
	}
}

func TestARefusedAttachLeavesTheMarker(t *testing.T) {
	const socketPath = "/tmp/tmux-1000/bosun-test"
	cases := []struct {
		name    string
		runner  xexec.Runner
		tmuxVar string
	}{
		{"the session died since the last poll", hasSessionRunner(false), ""},
		{"inside bosun's own tmux", insideRunner(socketPath), socketPath + ",7,$0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "bell")
			recordBell(t, dir, "happy-panda-0917", time.Now())
			deps := Deps{
				Task:     task.Deps{Cfg: testConfig(), Paths: paths.Paths{Bells: dir}},
				Launcher: task.Launcher{Tmux: tmux.Client{Socket: "bosun-test", Runner: tc.runner}},
				TmuxVar:  tc.tmuxVar,
			}
			tk := task.Task{Slug: "happy-panda-0917", Status: task.StatusWaiting, Session: task.SessionName("happy-panda-0917")}

			done, ok := attachCmd(deps, tk)().(attachDoneMsg)
			if !ok || done.err == nil {
				t.Fatalf("attachCmd = %#v, want a refusal", done)
			}
			if pending, _ := notify.Pending(dir); len(pending) != 1 {
				t.Errorf("markers = %v after a refused attach, want the marker kept", pending)
			}
		})
	}
}

// insideRunner answers as a live server on socketPath, so attach reaches the
// nesting check and is refused there.
func insideRunner(socketPath string) xexec.Runner {
	return func(_ context.Context, _, _ string, args ...string) ([]byte, error) {
		if slices.Contains(args, "display-message") {
			return []byte(socketPath + "\n"), nil
		}
		return nil, nil // has-session: it exists
	}
}

func TestDashboardAttachClearsTheMarker(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "bell")
	recordBell(t, dir, "happy-panda-0917", time.Now())
	deps := Deps{
		Task:     task.Deps{Cfg: testConfig(), Paths: paths.Paths{Bells: dir}},
		Launcher: task.Launcher{Tmux: tmux.Client{Socket: "bosun-test", Runner: hasSessionRunner(true)}},
	}
	tk := task.Task{Slug: "happy-panda-0917", Status: task.StatusWaiting, Session: task.SessionName("happy-panda-0917")}

	// The returned tea.execMsg is never run; only the checks ahead of it matter.
	attachCmd(deps, tk)()
	if pending, _ := notify.Pending(dir); len(pending) != 0 {
		t.Errorf("markers = %v after attaching, want none", pending)
	}
}
