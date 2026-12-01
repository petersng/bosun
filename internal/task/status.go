package task

import (
	"regexp"
	"slices"
	"strings"
	"time"
)

// Status is a task's state, derived on every poll rather than stored.
type Status string

// The statuses a task can render as; orphan is a session with no task directory.
// Setup failure is a separate flag, since the agent is still launchable.
const (
	StatusSetup       Status = "setup"
	StatusInterrupted Status = "interrupted"
	StatusRunning     Status = "running"
	StatusWaiting     Status = "waiting"
	StatusIdle        Status = "idle"
	StatusStopped     Status = "stopped"
	StatusExited      Status = "exited"
	StatusBroken      Status = "broken"
	StatusOrphan      Status = "orphan"
)

// Snapshot is everything DeriveStatus needs, so it touches no filesystem,
// subprocess, or clock.
type Snapshot struct {
	SetupState    SetupState
	Provisioning  bool // File.Provisioning: setup pending or running, owner alive
	Stopped       bool
	HasSession    bool
	PaneDead      bool
	Screen        []string
	Waiting, Busy []*regexp.Regexp
	LastActivity  time.Time
	Now           time.Time
	IdleAfter     time.Duration
}

// screenTailLines is how much of the screen status matching reads; the whole
// screen would read stale output as a live prompt.
const screenTailLines = 5

// DeriveStatus maps a snapshot to a status and, for idle, how long it has been
// quiet. Waiting beats busy, since being blocked on the user matters most.
func DeriveStatus(s Snapshot) (Status, time.Duration) {
	switch {
	case s.Provisioning && !s.HasSession:
		return StatusSetup, 0
	case s.SetupState.InProgress() && !s.Provisioning && !s.HasSession:
		return StatusInterrupted, 0
	case !s.HasSession, s.PaneDead:
		if s.Stopped {
			return StatusStopped, 0
		}
		return StatusExited, 0
	}

	tail := LastNonEmpty(s.Screen, screenTailLines)
	if matchAny(s.Waiting, tail) {
		return StatusWaiting, 0
	}
	if matchAny(s.Busy, tail) {
		return StatusRunning, 0
	}
	idle := s.Now.Sub(s.LastActivity)
	if idle < s.IdleAfter {
		return StatusRunning, 0
	}
	return StatusIdle, idle
}

// InProgress reports whether setup is pending or running, so the task is
// still being created.
func (s SetupState) InProgress() bool {
	return s == SetupPending || s == SetupRunning
}

// Finished reports whether setup ended, done or failed. An empty or unknown
// state is not finished.
func (s SetupState) Finished() bool {
	return s == SetupDone || s == SetupFailed
}

// LastNonEmpty returns up to n trailing non-blank lines in screen order.
func LastNonEmpty(lines []string, n int) []string {
	out := make([]string, 0, n)
	for i := len(lines) - 1; i >= 0 && len(out) < n; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			out = append(out, lines[i])
		}
	}
	slices.Reverse(out)
	return out
}

func matchAny(pats []*regexp.Regexp, lines []string) bool {
	for _, re := range pats {
		for _, line := range lines {
			if re.MatchString(line) {
				return true
			}
		}
	}
	return false
}

// NeedsRestartConfirm names the statuses whose restart discards a preserved
// final screen, stopped included.
func NeedsRestartConfirm(s Status) bool {
	return s == StatusWaiting || s == StatusExited || s == StatusStopped
}
