package tui

import (
	"os"
	"os/signal"
	"syscall"

	tea "github.com/charmbracelet/bubbletea"
)

// hangupMsg reports that the dashboard's terminal hung up.
type hangupMsg struct{}

// catchHangup turns SIGHUP into hangupMsg so in-flight task changes finish
// before the dashboard quits; Bubble Tea alone never quits on a hung-up tty.
// Subprocesses run in their own process groups (xexec), so the hangup misses
// them. The returned func stops the catch.
func catchHangup(send func(tea.Msg)) (stop func()) {
	sig := make(chan os.Signal, 1)
	done := make(chan struct{})
	signal.Notify(sig, syscall.SIGHUP)
	go func() {
		select {
		case <-sig:
			send(hangupMsg{})
		case <-done:
		}
	}()
	return func() {
		signal.Stop(sig)
		close(done)
	}
}

// mutating reports whether anything this process started is still changing a
// task, which a hung-up dashboard waits out before it quits.
func (m Model) mutating() bool {
	return len(m.creations) > 0 || len(m.removals) > 0 || len(m.setupRuns) > 0 || m.actions > 0
}

// quitIfHungUp passes an Update result through, quitting once the terminal
// has hung up and nothing is left mutating a task.
func quitIfHungUp(next tea.Model, cmd tea.Cmd) (tea.Model, tea.Cmd) {
	m, ok := next.(Model)
	if !ok || !m.hungUp || m.mutating() {
		return next, cmd
	}
	return m, quitAfterClose(m.preview.close())
}
