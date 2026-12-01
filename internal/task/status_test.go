package task

import (
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/agent"
	"github.com/petersng/bosun/internal/config"
)

// with returns a copy of base with one case's changes applied.
func with(base *Snapshot, f func(*Snapshot)) Snapshot {
	s := *base
	f(&s)
	return s
}

func TestDeriveStatus(t *testing.T) {
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	waiting := []*regexp.Regexp{regexp.MustCompile(`\(y/n\)`)}
	busy := []*regexp.Regexp{regexp.MustCompile(`esc to interrupt`)}

	base := Snapshot{
		SetupState: SetupDone, HasSession: true, Now: now,
		LastActivity: now.Add(-time.Second), IdleAfter: 30 * time.Second,
		Waiting: waiting, Busy: busy,
	}

	cases := []struct {
		name string
		snap Snapshot
		want Status
	}{
		{"setup with a live owner", with(&base, func(s *Snapshot) {
			s.SetupState, s.Provisioning, s.HasSession = SetupRunning, true, false
		}), StatusSetup},
		{"setup with a dead owner is interrupted", with(&base, func(s *Snapshot) {
			s.SetupState, s.Provisioning, s.HasSession = SetupRunning, false, false
		}), StatusInterrupted},
		{"setup beside a launched agent reads as the agent", with(&base, func(s *Snapshot) {
			s.SetupState, s.Provisioning = SetupRunning, true
			s.Screen = []string{"Continue? (y/n)"}
		}), StatusWaiting},
		{"setup whose owner died beside a live agent reads as the agent", with(&base, func(s *Snapshot) {
			s.SetupState, s.Provisioning = SetupRunning, false
			s.Screen = []string{"Continue? (y/n)"}
		}), StatusWaiting},
		{"setup beside an exited agent is exited", with(&base, func(s *Snapshot) {
			s.SetupState, s.Provisioning, s.PaneDead = SetupRunning, true, true
		}), StatusExited},
		{"pending setup with a live owner is still setup", with(&base, func(s *Snapshot) {
			s.SetupState, s.Provisioning, s.HasSession = SetupPending, true, false
		}), StatusSetup},
		{"pending setup with a dead owner is interrupted", with(&base, func(s *Snapshot) {
			s.SetupState, s.Provisioning, s.HasSession = SetupPending, false, false
		}), StatusInterrupted},
		{"no session is exited", with(&base, func(s *Snapshot) { s.HasSession = false }), StatusExited},
		{"no session plus stopped_at is stopped", with(&base, func(s *Snapshot) {
			s.HasSession, s.Stopped = false, true
		}), StatusStopped},
		{"dead pane is exited", with(&base, func(s *Snapshot) { s.PaneDead = true }), StatusExited},
		{"dead pane plus stopped_at is stopped", with(&base, func(s *Snapshot) {
			s.PaneDead, s.Stopped = true, true
		}), StatusStopped},
		{"waiting beats busy", with(&base, func(s *Snapshot) {
			s.Screen = []string{"esc to interrupt", "Continue? (y/n)"}
		}), StatusWaiting},
		{"busy pattern means running even when quiet", with(&base, func(s *Snapshot) {
			s.Screen = []string{"thinking, esc to interrupt"}
			s.LastActivity = now.Add(-5 * time.Minute)
		}), StatusRunning},
		{"recent activity means running", with(&base, func(s *Snapshot) {
			s.Screen = []string{"some output"}
		}), StatusRunning},
		{"quiet with no busy marker is idle", with(&base, func(s *Snapshot) {
			s.Screen = []string{"> "}
			s.LastActivity = now.Add(-2 * time.Minute)
		}), StatusIdle},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, since := DeriveStatus(tc.snap)
			if got != tc.want {
				t.Errorf("DeriveStatus = %q, want %q", got, tc.want)
			}
			if got == StatusIdle && since < time.Minute {
				t.Errorf("idle elapsed = %v, want the time since last activity", since)
			}
		})
	}
}

func TestLastNonEmptyKeepsScreenOrder(t *testing.T) {
	got := LastNonEmpty([]string{"one", "", "two", "three", ""}, 2)
	if !slices.Equal(got, []string{"two", "three"}) {
		t.Errorf("LastNonEmpty = %q, want the tail in screen order", got)
	}
}

// quietSnapshot is a long-silent live agent, so only a pattern match makes it non-idle.
func quietSnapshot(now time.Time, screen []string) Snapshot {
	return Snapshot{
		SetupState: SetupDone, HasSession: true, Now: now,
		LastActivity: now.Add(-2 * time.Minute), IdleAfter: 30 * time.Second,
		Screen: screen,
	}
}

// Only the last five non-empty lines are read, checked from both sides of the window.
func TestDeriveStatusReadsFiveScreenLines(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name   string
		screen []string
		want   Status
	}{
		// Blanks do not consume the window, so the prompt is still the fifth line.
		{"a prompt on the fifth non-empty line from the end still counts",
			[]string{"Continue? (y/n)", "", "a", "b", "c", "d"}, StatusWaiting},
		{"a prompt one non-empty line further up does not",
			[]string{"Continue? (y/n)", "a", "b", "c", "d", "e"}, StatusIdle},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := quietSnapshot(now, tc.screen)
			s.Waiting = []*regexp.Regexp{regexp.MustCompile(`\(y/n\)`)}
			if got, _ := DeriveStatus(s); got != tc.want {
				t.Errorf("DeriveStatus = %q, want %q for screen %q", got, tc.want, tc.screen)
			}
		})
	}
}

// Setup failure leaves the status alone.
func TestDeriveStatusKeepsItsStatusWhenSetupFailed(t *testing.T) {
	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	base := Snapshot{
		SetupState: SetupFailed, HasSession: true, Now: now,
		LastActivity: now.Add(-time.Second), IdleAfter: 30 * time.Second,
		Waiting: []*regexp.Regexp{regexp.MustCompile(`\(y/n\)`)},
		Busy:    []*regexp.Regexp{regexp.MustCompile(`esc to interrupt`)},
	}
	cases := []struct {
		name string
		snap Snapshot
		want Status
	}{
		{"a live agent is running", base, StatusRunning},
		{"a waiting prompt is waiting", with(&base, func(s *Snapshot) {
			s.Screen = []string{"Continue? (y/n)"}
		}), StatusWaiting},
		{"a quiet agent is idle", with(&base, func(s *Snapshot) {
			s.LastActivity = now.Add(-2 * time.Minute)
		}), StatusIdle},
		{"no session is exited", with(&base, func(s *Snapshot) { s.HasSession = false }), StatusExited},
		{"a stopped task is stopped", with(&base, func(s *Snapshot) {
			s.HasSession, s.Stopped = false, true
		}), StatusStopped},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := DeriveStatus(tc.snap); got != tc.want {
				t.Errorf("DeriveStatus = %q, want %q: a failed setup is a flag, not a status", got, tc.want)
			}
		})
	}
}

// The codex preset reads real captured codex screens.
func TestDeriveStatusReadsCodexScreens(t *testing.T) {
	def, err := agent.Resolve("codex", config.Agent{})
	if err != nil {
		t.Fatal(err)
	}
	footer := "  GPT-6-Astra default · /tmp/probe  ⚠ 1 warning · f2 to view"
	now := time.Now()
	cases := []struct {
		name   string
		screen []string
		want   Status
	}{
		{"the folder trust prompt is waiting", []string{
			"  Trust this folder? Codex can read, edit, and run files here, subject to your permission settings. Folder settings",
			"  can run code automatically, even without a model request. Continue only if you trust these files. Your trust",
			"  decision will be saved.",
			"",
			"› 1. Trust and continue",
			"  2. Quit",
			"",
			"  enter continue · esc quit",
		}, StatusWaiting},
		{"a command approval is waiting", []string{
			"  Would you like to run the following command?",
			"  Environment: local",
			"  Reason: May I list the directory outside the sandbox? The sandbox failed to start.",
			"  $ ls -la",
			"› 1. Yes, proceed (y)",
			"  2. Yes, and don't ask again for commands that start with `ls -la` (p)",
			"  3. No, and tell Codex what to do differently (esc)",
			"  Press enter to confirm or esc to cancel",
		}, StatusWaiting},
		{"an edit approval is waiting", []string{
			"  Would you like to make the following edits?",
			"  Destination:",
			"  /tmp/probe/notes.txt",
			"› 1. Yes, proceed (y)",
			"  2. Yes, and don't ask again for these files (a)",
			"  3. No, and tell Codex what to do differently (esc)",
			"  Press enter to confirm or esc to cancel",
		}, StatusWaiting},
		{"a working turn is running", []string{
			"› list the files in this directory, then create a file named notes.txt containing hi",
			"• I’ll list the directory contents, then create notes.txt containing hi.",
			"• Working (4s • esc to interrupt)",
			"",
			"› Ask Codex to do anything",
			"",
			footer,
		}, StatusRunning},
		{"the empty composer is idle", []string{
			"  drwxrwxr-x 7 user user 240 Sep 24 00:17 .git",
			"  -rw-rw-r-- 1 user user   6 Sep 24 00:17 README.md",
			"",
			"› Ask Codex to do anything",
			"",
			footer,
		}, StatusIdle},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := quietSnapshot(now, tc.screen)
			s.Waiting, s.Busy = def.Waiting, def.Busy
			if got, _ := DeriveStatus(s); got != tc.want {
				t.Errorf("DeriveStatus = %q, want %q", got, tc.want)
			}
		})
	}
}
