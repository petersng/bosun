package task

import "testing"

// A shell is refused only on broken, orphan, and prunable rows.
func TestAllowShellRefusesOnlyTasksWithNoWorktreeToOpen(t *testing.T) {
	cases := []struct {
		name string
		task Task
		why  string
	}{
		{"setup", Task{Status: StatusSetup}, ""},
		{"interrupted", Task{Status: StatusInterrupted}, ""},
		{"running", Task{Status: StatusRunning}, ""},
		{"waiting", Task{Status: StatusWaiting}, ""},
		{"idle", Task{Status: StatusIdle}, ""},
		{"stopped", Task{Status: StatusStopped}, ""},
		{"exited", Task{Status: StatusExited}, ""},
		{"broken", Task{Status: StatusBroken}, "no worktree to open a shell in"},
		{"orphan", Task{Status: StatusOrphan}, "no worktree to open a shell in"},
		{"prunable", Task{Status: StatusRunning, Prunable: true}, "worktrees are stale"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, why := Allow(ActionShell, tc.task)
			if ok != (tc.why == "") || why != tc.why {
				t.Errorf("Allow(ActionShell, %s) = %v, %q, want %v, %q", tc.name, ok, why, tc.why == "", tc.why)
			}
		})
	}
}

// A rename is allowed on prunable rows, since it touches no worktree.
func TestAllowRenameRefusesOnlyTasksWithNoFileToWrite(t *testing.T) {
	cases := []struct {
		name string
		task Task
		why  string
	}{
		{"setup", Task{Status: StatusSetup}, ""},
		{"running", Task{Status: StatusRunning}, ""},
		{"idle", Task{Status: StatusIdle}, ""},
		{"stopped", Task{Status: StatusStopped}, ""},
		{"exited", Task{Status: StatusExited}, ""},
		{"prunable", Task{Status: StatusRunning, Prunable: true}, ""},
		{"broken", Task{Status: StatusBroken}, "task.json unreadable"},
		{"orphan", Task{Status: StatusOrphan}, "no task directory"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, why := Allow(ActionRename, tc.task)
			if ok != (tc.why == "") || why != tc.why {
				t.Errorf("Allow(ActionRename, %s) = %v, %q, want %v, %q", tc.name, ok, why, tc.why == "", tc.why)
			}
		})
	}
}

// A setup rerun is allowed on interrupted rows but not while setup already runs.
func TestAllowRerunSetupRefusesWhileSetupRuns(t *testing.T) {
	cases := []struct {
		name string
		task Task
		why  string
	}{
		{"interrupted", Task{Status: StatusInterrupted}, ""},
		{"running", Task{Status: StatusRunning}, ""},
		{"idle", Task{Status: StatusIdle}, ""},
		{"stopped", Task{Status: StatusStopped}, ""},
		{"exited", Task{Status: StatusExited}, ""},
		{"setup", Task{Status: StatusSetup, Provisioning: true}, "setup is already running"},
		{"setup beside a launched agent", Task{Status: StatusRunning, Provisioning: true}, "setup is already running"},
		{"broken", Task{Status: StatusBroken}, "task.json unreadable"},
		{"orphan", Task{Status: StatusOrphan}, "no task directory"},
		{"prunable", Task{Status: StatusRunning, Prunable: true}, "worktrees are stale"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ok, why := Allow(ActionRerunSetup, tc.task)
			if ok != (tc.why == "") || why != tc.why {
				t.Errorf("Allow(ActionRerunSetup, %s) = %v, %q, want %v, %q", tc.name, ok, why, tc.why == "", tc.why)
			}
		})
	}
}
