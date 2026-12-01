package preview

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/testutil"
)

func TestKindForStatus(t *testing.T) {
	cases := []struct {
		status task.Status
		want   TargetKind
	}{
		{task.StatusRunning, TargetLive},
		{task.StatusWaiting, TargetLive},
		{task.StatusIdle, TargetLive},
		{task.StatusExited, TargetDead},
		{task.StatusStopped, TargetDead},
		{task.StatusSetup, TargetLog},
		{task.StatusInterrupted, TargetLog},
		{task.StatusBroken, TargetExplain},
		{task.StatusOrphan, TargetExplain},
	}
	for _, c := range cases {
		if got := KindForStatus(c.status); got != c.want {
			t.Errorf("KindForStatus(%s) = %v, want %v", c.status, got, c.want)
		}
	}
}

// An empty target would resolve to another live pane, so OpenForTask must refuse first.
func TestOpenForTaskRefusesATaskWithNoAgentPane(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "bosun/other", 80, 24, "cat")
	s := liveSource(t, c, 0)
	for _, status := range []task.Status{task.StatusRunning, task.StatusExited} {
		st, err := s.OpenForTask(ctx(t), task.Task{Slug: "demo", Status: status, Session: "bosun/demo"}, "")
		if !errors.Is(err, errNoAgentPane) {
			t.Errorf("OpenForTask(%s) err = %v, want errNoAgentPane", status, err)
		}
		if st != nil {
			st.Close()
			t.Errorf("OpenForTask(%s) opened a stream, want none", status)
		}
	}
	if panePipeActive(t, c, "bosun/other") {
		t.Error("another session's pane was piped for a task with no agent pane")
	}
}

// An orphan still records a live pane, so only OpenForTask's dispatch stops it streaming.
func TestOpenForTaskRefusesAStateItCanOnlyExplain(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "bosun/demo", 80, 24, "cat")
	testutil.WaitUntil(t, 5*time.Second, "bosun/demo's pane never came up alive", func() bool {
		panes, err := c.Panes(ctx(t))
		return err == nil && !panes["bosun/demo"].Dead
	})
	panes, err := c.Panes(ctx(t))
	if err != nil {
		t.Fatal(err)
	}

	s := liveSource(t, c, 0)
	for _, status := range []task.Status{task.StatusOrphan, task.StatusBroken} {
		st, err := s.OpenForTask(ctx(t), task.Task{
			Slug: "demo", Status: status, Session: "bosun/demo",
			Pane: task.PaneInfo{Target: panes["bosun/demo"].Target, Width: 80, Height: 24},
		}, "")
		if !errors.Is(err, ErrExplainOnly) {
			t.Errorf("OpenForTask(%s) err = %v, want ErrExplainOnly", status, err)
		}
		if st != nil {
			st.Close()
			t.Errorf("OpenForTask(%s) opened a stream, want none", status)
		}
	}
	if panePipeActive(t, c, "bosun/demo") {
		t.Error("the pane was piped for a task whose state can only be explained")
	}
}

func TestExplainTask(t *testing.T) {
	if _, ok := ExplainTask(task.Task{Status: task.StatusBroken}); !ok {
		t.Error("ExplainTask(broken) ok = false, want true")
	}
	if _, ok := ExplainTask(task.Task{Status: task.StatusOrphan}); !ok {
		t.Error("ExplainTask(orphan) ok = false, want true")
	}
	if _, ok := ExplainTask(task.Task{Status: task.StatusRunning}); ok {
		t.Error("ExplainTask(running) ok = true, want false: a stream should be attempted")
	}
}

func TestSetupTailTarget(t *testing.T) {
	worktrees := t.TempDir()

	running := task.Task{Slug: "demo", File: &task.File{
		Repos: []task.RepoRef{{Name: "repo-a"}, {Name: "repo-b"}},
		Setup: task.Setup{Repos: map[string]task.RepoSetup{
			"repo-a": {State: task.SetupDone},
			"repo-b": {State: task.SetupPending},
		}},
	}}
	if path, repo := SetupTailTarget(worktrees, running); repo != "repo-b" || path != filepath.Join(worktrees, "demo", "setup-repo-b.log") {
		t.Errorf("SetupTailTarget(running) = (%q, %q), want the still-pending repo-b", path, repo)
	}

	failed := task.Task{Slug: "demo", File: &task.File{
		Repos: []task.RepoRef{{Name: "repo-a"}, {Name: "repo-b"}},
		Setup: task.Setup{Repos: map[string]task.RepoSetup{
			"repo-a": {State: task.SetupFailed},
			"repo-b": {State: task.SetupPending},
		}},
	}}
	if _, repo := SetupTailTarget(worktrees, failed); repo != "repo-a" {
		t.Errorf("SetupTailTarget(failed) repo = %q, want repo-a (a failure wins over one still pending)", repo)
	}

	if _, repo := SetupTailTarget(worktrees, task.Task{Slug: "demo"}); repo != "" {
		t.Errorf("SetupTailTarget(no File) repo = %q, want empty", repo)
	}
}

// OpenForTask, shared by the dashboard and `bosun follow`, dispatches by task status.
func TestOpenForTaskDispatchesByStatus(t *testing.T) {
	t.Run("dead pane uses OpenDead", func(t *testing.T) {
		c := deadPaneClient(t)
		newSession(t, c, "bosun/demo", 80, 24, "true") // exits immediately
		testutil.WaitUntil(t, 5*time.Second, "bosun/demo's pane never died", func() bool {
			panes, err := c.Panes(ctx(t))
			return err == nil && panes["bosun/demo"].Dead
		})

		panes, err := c.Panes(ctx(t))
		if err != nil {
			t.Fatal(err)
		}
		s := Source{Tmux: c}
		st, err := s.OpenForTask(ctx(t), task.Task{
			Slug: "demo", Status: task.StatusExited, Session: "bosun/demo",
			Pane: task.PaneInfo{Target: panes["bosun/demo"].Target},
		}, "")
		if err != nil {
			t.Fatalf("OpenForTask: %v", err)
		}
		defer st.Close()
		if got := st.State(); got != Final {
			t.Errorf("State() = %v, want Final (OpenDead)", got)
		}
	})

	t.Run("setup task uses OpenLog", func(t *testing.T) {
		worktrees := t.TempDir()
		s := Source{}
		st, err := s.OpenForTask(ctx(t), task.Task{
			Slug: "demo", Status: task.StatusSetup,
			File: &task.File{Repos: []task.RepoRef{{Name: "repo-a"}}},
		}, worktrees)
		if err != nil {
			t.Fatalf("OpenForTask: %v", err)
		}
		defer st.Close()
		if got := st.State(); got != Setup {
			t.Errorf("State() = %v, want Setup (OpenLog)", got)
		}
	})

	t.Run("live task uses Open", func(t *testing.T) {
		c := newTestClient(t)
		newSession(t, c, "bosun/demo", 80, 24, "cat")
		testutil.WaitUntil(t, 5*time.Second, "bosun/demo's pane never came up alive", func() bool {
			panes, err := c.Panes(ctx(t))
			return err == nil && !panes["bosun/demo"].Dead
		})

		panes, err := c.Panes(ctx(t))
		if err != nil {
			t.Fatal(err)
		}
		s := liveSource(t, c, 0)
		st, err := s.OpenForTask(ctx(t), task.Task{
			Slug: "demo", Status: task.StatusRunning, Session: "bosun/demo",
			Pane: task.PaneInfo{Target: panes["bosun/demo"].Target, Width: 80, Height: 24},
		}, "")
		if err != nil {
			t.Fatalf("OpenForTask: %v", err)
		}
		defer st.Close()
		if got := st.State(); got != Live {
			t.Errorf("State() = %v, want Live (Open)", got)
		}
	})
}
