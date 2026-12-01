package tui

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/keymap"
	"github.com/petersng/bosun/internal/task"
)

// topicModel wires topic checks to a fake that counts calls and answers out,
// with every task always due.
func topicModel(calls *int32, out task.TopicOutcome) Model {
	m := newTestModel(nilReconcile)
	m.deps.TopicDue = func(task.Task) bool { return true }
	m.deps.CheckTopic = func(context.Context, task.Task) (task.TopicOutcome, error) {
		atomic.AddInt32(calls, 1)
		return out, nil
	}
	m.color, m.termCols = false, 200
	return m
}

// topicTask is a task in status s with no workspace, so no config warning
// marks its row.
func topicTask(s task.Status) task.Task {
	return task.Task{Slug: "reconnect-bug", Status: s, File: &task.File{Slug: "reconnect-bug", Title: "socket reconnect"}}
}

// pollTopics lands one poll showing tk and counts the topic checks it ran.
func pollTopics(t *testing.T, m Model, tk task.Task) (Model, int) {
	t.Helper()
	m, cmd := update(m, tasksMsg{tasks: []task.Task{tk}})
	checks := 0
	for _, msg := range runCmd(cmd) {
		if _, ok := msg.(topicDoneMsg); ok {
			checks++
		}
	}
	return m, checks
}

// A check starts only when a running task settles, and never beside one in flight for the same
// task.
func TestTopicCheckStartsWhenATurnEnds(t *testing.T) {
	var calls int32
	m := topicModel(&calls, task.TopicOutcome{})

	m, _ = pollTopics(t, m, topicTask(task.StatusWaiting))
	m, checks := pollTopics(t, m, topicTask(task.StatusIdle))
	if checks != 0 {
		t.Fatalf("waiting to idle started %d checks, want none: no turn ended", checks)
	}
	m, _ = pollTopics(t, m, topicTask(task.StatusRunning))
	m, checks = pollTopics(t, m, topicTask(task.StatusRunning))
	if checks != 0 {
		t.Fatalf("running to running started %d checks, want none: the turn is still going", checks)
	}
	m, checks = pollTopics(t, m, topicTask(task.StatusWaiting))
	if checks != 1 || calls != 1 {
		t.Fatalf("running to waiting started %d checks (%d calls), want exactly one", checks, calls)
	}
	m, checks = pollTopics(t, m, topicTask(task.StatusWaiting))
	if checks != 0 {
		t.Errorf("waiting to waiting started %d checks, want none", checks)
	}

	m, _ = pollTopics(t, m, topicTask(task.StatusRunning))
	m, checks = pollTopics(t, m, topicTask(task.StatusIdle))
	if checks != 0 {
		t.Errorf("a second turn's end started %d checks while the first was in flight, want none", checks)
	}

	m, _ = update(m, topicDoneMsg{key: "reconnect-bug", slug: "reconnect-bug"})
	m, _ = pollTopics(t, m, topicTask(task.StatusRunning))
	if _, checks = pollTopics(t, m, topicTask(task.StatusIdle)); checks != 1 {
		t.Errorf("running to idle after the check landed started %d checks, want one", checks)
	}
}

// A rename names the replaced label (or the slug) and polls.
func TestTopicRenameNamesBothLabels(t *testing.T) {
	var calls int32
	m := topicModel(&calls, task.TopicOutcome{})

	m, cmd := update(m, topicDoneMsg{key: "reconnect-bug", slug: "reconnect-bug", out: task.TopicOutcome{From: "socket reconnect", Renamed: "flaky ci retries"}})
	if want := `renamed "socket reconnect" → "flaky ci retries"`; m.message != want {
		t.Errorf("message = %q, want %q", m.message, want)
	}
	if cmd == nil {
		t.Error("a rename returned no command, want a poll so the row shows the new label")
	}

	m, _ = update(m, topicDoneMsg{key: "reconnect-bug", slug: "reconnect-bug", out: task.TopicOutcome{Renamed: "flaky ci retries"}})
	if want := `renamed "reconnect-bug" → "flaky ci retries"`; m.message != want {
		t.Errorf("message = %q, want the slug standing in for no previous label: %q", m.message, want)
	}
}

// The note reads the rename binding and drops the clause when it is unbound.
func TestTopicSuggestionNamesTheRenameKey(t *testing.T) {
	var calls int32
	done := topicDoneMsg{key: "reconnect-bug", slug: "reconnect-bug", out: task.TopicOutcome{Suggested: "flaky ci retries"}}

	m, _ := update(topicModel(&calls, task.TopicOutcome{}), done)
	if want := `reconnect-bug: topic moved: "flaky ci retries" · N to rename`; m.message != want {
		t.Errorf("message = %q, want %q", m.message, want)
	}

	m = reboundModel(t, keymap.Tables{keymap.ScreenDashboard: {keymap.Rename: {"R"}}})
	m, _ = update(m, done)
	if !strings.HasSuffix(m.message, "· R to rename") {
		t.Errorf("message = %q, want it to name the rebound key R", m.message)
	}

	m = reboundModel(t, keymap.Tables{keymap.ScreenDashboard: {keymap.Rename: {}}})
	m, _ = update(m, done)
	if want := `reconnect-bug: topic moved: "flaky ci retries"`; m.message != want {
		t.Errorf("message = %q, want %q with rename unbound", m.message, want)
	}
}

// A suggestion earns the "!" marker, the message line, and a place in the expansion.
func TestSuggestedNameMarksTheRow(t *testing.T) {
	var calls int32
	m := topicModel(&calls, task.TopicOutcome{})
	plain := topicTask(task.StatusWaiting)
	m, _ = update(m, tasksMsg{tasks: []task.Task{plain}})
	if row := m.rowView(plain); markerCell(row) == "!" {
		t.Fatalf("row = %q with no suggestion, want no marker", row)
	}

	suggested := topicTask(task.StatusWaiting)
	suggested.File.SuggestedName = "flaky ci retries"
	suggested.File.PreviousTitle = "socket setup"
	m, _ = update(m, tasksMsg{tasks: []task.Task{suggested}})
	if row := m.rowView(suggested); markerCell(row) != "!" {
		t.Errorf("row = %q, want the attention marker for a suggestion", row)
	}
	if line := m.messageLine(); !strings.Contains(line, `topic moved: "flaky ci retries"`) {
		t.Errorf("message line = %q, want it to name the suggestion", line)
	}
	detail := strings.Join(m.detailLines(suggested), "\n")
	for _, want := range []string{"was: socket setup", "suggested: flaky ci retries"} {
		if !strings.Contains(detail, want) {
			t.Errorf("expansion = %q, want %q", detail, want)
		}
	}
}

// suggestedRenameTask is renameTask with a topic suggestion recorded on disk.
func suggestedRenameTask(t *testing.T) task.Task {
	t.Helper()
	tk := renameTask(t, "reconnect-bug", "")
	f, err := task.Update(tk.Dir, func(f *task.File) { f.SuggestedName = "flaky ci retries" })
	if err != nil {
		t.Fatal(err)
	}
	tk.File = f
	return tk
}

// The popup prefills the suggestion, explains it, and saves it on enter.
func TestRenameOffersTheSuggestion(t *testing.T) {
	tk := suggestedRenameTask(t)
	m := openRename(t, newTestModel(nilReconcile), tk)

	if got := m.rename.input.Value(); got != "flaky ci retries" {
		t.Fatalf("field = %q, want the suggestion", got)
	}
	if body := strings.Join(m.rename.lines(80), "\n"); !strings.Contains(body, renameSuggestedHint) {
		t.Errorf("popup = %q, want the suggestion hint", body)
	}

	submitRename(t, m)
	f, err := task.Read(tk.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if f.Name != "flaky ci retries" || f.SuggestedName != "" {
		t.Errorf("task.json name %q, suggestion %q, want the suggestion taken", f.Name, f.SuggestedName)
	}
}

// Esc records the suggestion as dismissed and keeps the old label.
func TestRenameEscDismissesTheSuggestion(t *testing.T) {
	tk := suggestedRenameTask(t)
	m := openRename(t, newTestModel(nilReconcile), tk)

	m, cmd := update(m, escMsg())
	if m.screen != screenDashboard {
		t.Fatalf("screen = %v, want screenDashboard", m.screen)
	}
	for _, msg := range runCmd(cmd) {
		m, _ = update(m, msg)
	}
	f, err := task.Read(tk.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if f.SuggestedName != "" || f.DismissedName != "flaky ci retries" || f.Name != "" {
		t.Errorf("task.json name %q, suggestion %q, dismissed %q, want the suggestion dismissed and no name", f.Name, f.SuggestedName, f.DismissedName)
	}
	if m.actions != 0 {
		t.Errorf("actions = %d after the dismissal landed, want 0", m.actions)
	}
}

// The bar's topic hint names the current rename key, both before and after a load lands.
func TestPRBarNamesTheRenameKeyForASuggestion(t *testing.T) {
	tk := prTask("alpha")
	tk.File.SuggestedName = "flaky ci retries"

	m := prTestModel(nil, 120, tk)
	if row := prBarRow(m); !strings.Contains(row, "topic moved? N") {
		t.Errorf("PR bar row = %q before any load, want the hint naming N", row)
	}

	loads := &prLoads{}
	m = prTestModel(loads, 120, prTask("alpha"))
	m = applyMsgs[prBarMsg](m, runCmd(m.loadPRBar(false, false)))
	m.deps.Task.Cfg.Bindings = reboundKeys(t, keymap.Tables{keymap.ScreenDashboard: {keymap.Rename: {"M"}}})
	m, _ = update(m, tasksMsg{tasks: []task.Task{tk}})
	if row := prBarRow(m); !strings.Contains(row, "#7") || !strings.Contains(row, "topic moved? M") {
		t.Errorf("PR bar row = %q, want the loaded bar with the polled suggestion naming M", row)
	}
}

// An in-flight check is cancelled and waited for on exit, so its model call is killed.
func TestTopicCheckEndsWithTheDashboard(t *testing.T) {
	var calls int32
	m := topicModel(&calls, task.TopicOutcome{})
	ended := make(chan error, 1)
	m.deps.CheckTopic = func(ctx context.Context, _ task.Task) (task.TopicOutcome, error) {
		<-ctx.Done()
		ended <- ctx.Err()
		return task.TopicOutcome{}, ctx.Err()
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.topicCtx = ctx

	m, _ = update(m, tasksMsg{tasks: []task.Task{topicTask(task.StatusRunning)}})
	m, cmd := update(m, tasksMsg{tasks: []task.Task{topicTask(task.StatusWaiting)}})
	go runCmd(cmd)
	cancel()

	start := time.Now()
	waitAtMost(m.topicRuns, 5*time.Second)
	if waited := time.Since(start); waited > 2*time.Second {
		t.Errorf("waited %v for the cancelled check, want it to end at once", waited)
	}
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("check ended with %v, want context.Canceled", err)
		}
	default:
		t.Error("the check was still running after the wait")
	}
}
