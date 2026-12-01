package tui

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/task"
)

// setupLogModel shows what broke in one repo's setup and reruns it through
// task.RerunSetup, the same path `bosun setup` uses.
type setupLogModel struct {
	slug      string
	name      string // what the header calls the task, its display name or slug
	repo      string // the flagged repo, task.File.SetupFailedRepo()
	failedCmd string
	exit      int
	output    string

	rerun func(repoFilter string) (*task.File, error)

	note   string
	scroll int
}

// readSetupLog reads a repo's captured setup output, or "" when unreadable.
func readSetupLog(worktrees, slug, repo string) string {
	dir, err := task.TaskDir(worktrees, slug)
	if repo == "" || err != nil {
		return ""
	}
	data, err := os.ReadFile(task.SetupLogPath(dir, repo))
	if err != nil {
		return ""
	}
	return string(data)
}

// newSetupLogModel builds the view for t's setup state, failed or not, since
// the setup log key answers on every row.
func (m Model) newSetupLogModel(t task.Task) setupLogModel {
	slug := taskSlug(t)
	s := setupLogModel{slug: slug, name: task.DisplayName(t.File, slug)}
	s.load(m.deps.Task.Paths.Worktrees, t.File)
	s.rerun = func(repoFilter string) (*task.File, error) { return m.rerunSetup(slug, repoFilter) }
	return s
}

// load reads f's failed repo, command, exit code and output, clearing them when nothing failed.
func (s *setupLogModel) load(worktrees string, f *task.File) {
	s.repo, s.failedCmd, s.exit = "", "", 0
	if f != nil {
		s.repo = f.SetupFailedRepo()
		if rs, ok := f.Setup.Repos[s.repo]; ok {
			s.failedCmd, s.exit = rs.FailedCmd, rs.Exit
		}
	}
	s.output = readSetupLog(worktrees, s.slug, s.repo)
}

// rerunSetup reruns setup for repoFilter, or every repo when empty, returning
// task.RerunSetup's real error.
func (m Model) rerunSetup(slug, repoFilter string) (*task.File, error) {
	return task.RerunSetup(context.Background(), m.deps.Task, slug, repoFilter, nil)
}

// setupRerunDoneMsg carries a rerun's outcome, run off the Update goroutine
// since it blocks on subprocesses.
type setupRerunDoneMsg struct {
	slug       string
	repoFilter string
	file       *task.File
	err        error
}

// setupRerunCmd runs rerun off the update loop and reports a setupRerunDoneMsg.
func setupRerunCmd(slug, repoFilter string, rerun func(repoFilter string) (*task.File, error)) tea.Cmd {
	return func() tea.Msg {
		f, err := rerun(repoFilter)
		return setupRerunDoneMsg{slug: slug, repoFilter: repoFilter, file: f, err: err}
	}
}

// startSetupRerun starts a rerun for slug, refusing one already in flight since
// two runs would truncate the same log and race the same commands.
func (m *Model) startSetupRerun(slug, repoFilter string) tea.Cmd {
	if m.setupRuns[slug] {
		m.message = fmt.Sprintf("%v for %s", task.ErrSetupRunning, slug)
		m.setupLog.note = m.message
		return nil
	}
	m.setupRuns[slug] = true
	m.message = ""
	m.setupLog.note = ""
	rerun := m.setupLog.rerun
	if m.screen != screenSetupLog {
		rerun = func(repoFilter string) (*task.File, error) { return m.rerunSetup(slug, repoFilter) }
	}
	return tea.Batch(setupRerunCmd(slug, repoFilter, rerun), m.startSpinner())
}

// handleRerunSetup reruns every repo's setup for the selected task without opening the log.
func (m *Model) handleRerunSetup() tea.Cmd {
	t, ok := m.selectedTask()
	if !ok {
		return nil
	}
	if allow, reason := task.Allow(task.ActionRerunSetup, t); !allow {
		m.message = reason
		return nil
	}
	return m.startSetupRerun(taskSlug(t), "")
}

// handleSetupRerunDone reports the result on the setup log when it shows that
// task, else on the message line, and forces a poll so the row catches up.
func (m Model) handleSetupRerunDone(msg setupRerunDoneMsg) (tea.Model, tea.Cmd) {
	delete(m.setupRuns, msg.slug)
	if m.screen != screenSetupLog || m.setupLog.slug != msg.slug {
		m.message = m.setupRerunResult(msg)
		return m, m.forceRefresh()
	}
	if msg.err != nil {
		m.setupLog.note = fmt.Sprintf("rerun failed: %v", msg.err)
		return m, m.forceRefresh()
	}
	m.setupLog.load(m.deps.Task.Paths.Worktrees, msg.file)
	if m.setupLog.repo == "" {
		m.setupLog.note = "setup rerun complete, no failures"
	} else {
		m.setupLog.note = "setup rerun complete"
	}
	return m, m.forceRefresh()
}

// setupRerunResult is the message line's account of a finished rerun.
func (m Model) setupRerunResult(msg setupRerunDoneMsg) string {
	if msg.err != nil {
		return fmt.Sprintf("setup rerun failed for %s: %v", msg.slug, msg.err)
	}
	text := task.SetupResult(m.deps.Task.Paths.Worktrees, msg.file)
	if msg.file.Setup.State == task.SetupFailed {
		text += m.setupLogHint()
	}
	return text
}

// setupLogHint points a setup failure at the setup log key, or is "" when unbound.
func (m *Model) setupLogHint() string {
	return keyPhrase(m.keys.SetupLog, "; press %s to see what broke")
}

// lines builds the unclipped content: failing command, its output, then the footer.
func (s setupLogModel) lines(keys keyMap) []string {
	var lines []string
	header := "Setup - " + s.name
	if s.repo != "" {
		header = "Setup failed - " + s.name + " - " + s.repo
	}
	lines = append(lines, header)
	if s.failedCmd != "" {
		lines = append(lines, fmt.Sprintf("%s   exit %d", s.failedCmd, s.exit))
	}
	lines = append(lines, "")
	if s.output != "" {
		lines = append(lines, strings.Split(strings.TrimRight(s.output, "\n"), "\n")...)
	} else if s.repo == "" {
		lines = append(lines, "no setup failures")
	}
	if s.note != "" {
		lines = append(lines, "", s.note)
	}
	lines = append(lines, modalRule)
	lines = append(lines, hints(hint(keys.SetupLogKeys.Rerun), hint(keys.SetupLogKeys.RerunAll),
		hint(keys.Attach), hintAs(keys.Esc, "close")))
	return lines
}

// View renders lines(), clipped to height.
func (s setupLogModel) View(keys keyMap, height int) string {
	return modalView(s.lines(keys), height, s.scroll)
}

// handleSetupLog dispatches S: open the setup log for the selected task.
func (m *Model) handleSetupLog() {
	t, ok := m.selectedTask()
	if !ok {
		return
	}
	if allow, reason := task.Allow(task.ActionSetupLog, t); !allow {
		m.message = reason
		return
	}
	m.setupLog = m.newSetupLogModel(t)
	m.screen = screenSetupLog
	m.message = ""
}

// handleSetupLogKey handles the setup log screen's keys; Attach reuses the dashboard's action.
func (m Model) handleSetupLogKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case msg.Type == tea.KeyEsc:
		m.screen = screenDashboard
		m.setupLog = setupLogModel{}
	case key.Matches(msg, m.keys.PreviewKeys.ScrollUp, m.keys.PreviewKeys.ScrollDown):
		scrollPage(&m.setupLog.scroll, key.Matches(msg, m.keys.PreviewKeys.ScrollDown), len(m.setupLog.lines(m.keys)), m.modalHeight())
	case key.Matches(msg, m.keys.Attach):
		slug := m.setupLog.slug
		m.screen = screenDashboard
		m.setSelected(slug)
		return m, m.handleAttach()
	case key.Matches(msg, m.keys.SetupLogKeys.Rerun):
		return m, m.startSetupRerun(m.setupLog.slug, m.setupLog.repo)
	case key.Matches(msg, m.keys.SetupLogKeys.RerunAll):
		return m, m.startSetupRerun(m.setupLog.slug, "")
	}
	return m, nil
}
