package tui

import (
	"context"
	"fmt"
	"os/exec"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/agent"
	"github.com/petersng/bosun/internal/command"
	"github.com/petersng/bosun/internal/notify"
	"github.com/petersng/bosun/internal/task"
)

// The dashboard screen's own keys and the status-gated actions they dispatch.

// attachDoneMsg carries the result of handing the terminal to tmux: a
// refused check, or tea.ExecProcess returning control.
type attachDoneMsg struct{ err error }

// restartDoneMsg carries task.Launcher.Restart's result for t.
type restartDoneMsg struct {
	t   task.Task
	err error
}

// handleKey dispatches a key press. An active filter takes every printable
// key ahead of any screen.
func (m Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.filtering {
		return m.handleFilterKey(msg)
	}
	switch m.screen {
	case screenHelp:
		return m.handleHelpKey(msg)
	case screenConfirm:
		return m.handleConfirmKey(msg)
	case screenForm:
		return m.handleFormKey(msg)
	case screenRename:
		return m.handleRenameKey(msg)
	case screenProgress:
		return m.handleProgressKey(msg)
	case screenSetupLog:
		return m.handleSetupLogKey(msg)
	case screenDiff:
		return m.handleDiffKey(msg)
	case screenPreviewMax:
		return m.handlePreviewMaxKey(msg)
	case screenSort:
		return m.handleSortKey(msg)
	}
	switch {
	case key.Matches(msg, m.keys.Quit):
		if cut := m.quitCuts(); cut != "" && !m.quitArmed {
			m.quitArmed = true
			m.message = fmt.Sprintf("%s; press %s again to quit anyway", cut, m.keys.Quit.Help().Key)
			return m, nil
		}
		return m, quitAfterClose(m.preview.close())
	case key.Matches(msg, m.keys.Help):
		m.help = m.newHelpModel()
		m.screen = screenHelp
		m.message = "" // stale action feedback has nothing to do with help
	case key.Matches(msg, m.keys.Filter):
		m.filtering = true
		m.message = "" // otherwise it renders on top of the filtered list below it
		// The filter box adds a line, so re-center or a last-row cursor drops off.
		m.scrollTo(m.selectedIndex())
	case key.Matches(msg, m.keys.Sort):
		m.handleSort()
	// On the dashboard esc only clears an active filter. enter commits a
	// filter and stops capturing, so this is the only path left to clear one.
	case key.Matches(msg, m.keys.Esc) && m.filter != "":
		return m, m.clearFilter()
	// While a poll error shows, ErrorDetail and Remove act on the banner
	// ahead of their ordinary bindings.
	case key.Matches(msg, m.keys.ErrorDetail) && m.errVisible():
		m.errDetail = !m.errDetail
	case key.Matches(msg, m.keys.Remove) && m.errVisible():
		m.dismissedErr = m.err.Error()
		m.errDetail = false
	case key.Matches(msg, m.keys.Up):
		m.moveCursor(-1)
		return m, m.syncSelection()
	case key.Matches(msg, m.keys.Down):
		m.moveCursor(1)
		return m, m.syncSelection()
	case key.Matches(msg, m.keys.Top):
		m.moveToTop()
		return m, m.syncSelection()
	case key.Matches(msg, m.keys.Bottom):
		m.moveToBottom()
		return m, m.syncSelection()
	case key.Matches(msg, m.keys.NextWaiting):
		m.jumpToNext("waiting", func(t task.Task) bool { return t.Status == task.StatusWaiting })
		return m, m.syncSelection()
	case key.Matches(msg, m.keys.NextAttention):
		m.jumpToNext("flagged", m.flagged)
		return m, m.syncSelection()
	case key.Matches(msg, m.keys.Attach):
		return m, m.handleAttach()
	case key.Matches(msg, m.keys.Diff):
		return m, m.handleDiff()
	case key.Matches(msg, m.keys.SetupLog):
		m.handleSetupLog()
	case key.Matches(msg, m.keys.RerunSetup):
		return m, m.handleRerunSetup()
	case key.Matches(msg, m.keys.Restart):
		return m, m.handleRestart()
	case key.Matches(msg, m.keys.OpenPR):
		m.handlePRLink()
	case key.Matches(msg, m.keys.Remove):
		m.handleRemove()
	case key.Matches(msg, m.keys.Refresh):
		return m, tea.Batch(m.forceRefresh(), m.loadPRBar(false, true), m.rescanRepos())
	case key.Matches(msg, m.keys.RefreshPRs):
		return m, m.refreshOpenPRs()
	case key.Matches(msg, m.keys.TogglePreview):
		m.togglePreview()
	case key.Matches(msg, m.keys.MaximizePreview):
		if _, ok := m.selectedTask(); ok {
			m.screen = screenPreviewMax
			m.preview.scrollOffset = 0
			// Mouse reporting costs native text selection, so the plain
			// dashboard never turns it on.
			return m, tea.EnableMouseCellMotion
		}
	case key.Matches(msg, m.keys.Expand):
		return m, m.toggleExpand()
	case key.Matches(msg, m.keys.New):
		return m, m.handleNew()
	case key.Matches(msg, m.keys.Rename):
		return m, m.handleRename()
	}
	return m, nil
}

// handleFilterKey handles keys while the filter input is active: esc clears,
// enter commits, everything else edits the text.
func (m Model) handleFilterKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEsc:
		return m, m.clearFilter()
	case tea.KeyEnter:
		m.filtering = false
	case tea.KeyBackspace, tea.KeyRunes:
		m.filter = filterEdit(m.filter, msg)
		m.syncSelectionToFilter()
	}
	return m, m.syncSelection()
}

// filterEdit applies one typing key to filter text. An Alt chord types
// nothing. Shared by the dashboard filter and the workspace picker.
func filterEdit(filter string, msg tea.KeyMsg) string {
	switch msg.Type {
	case tea.KeyBackspace:
		if r := []rune(filter); len(r) > 0 {
			return string(r[:len(r)-1])
		}
	case tea.KeyRunes:
		if !msg.Alt {
			return filter + string(msg.Runes)
		}
	}
	return filter
}

// clearFilter drops an active filter and re-lands the selection and scroll window.
func (m *Model) clearFilter() tea.Cmd {
	m.filtering = false
	m.filter = ""
	m.syncSelectionToFilter()
	m.scrollTo(m.selectedIndex()) // the filter box's line is gone; re-center on the same selection
	return m.syncSelection()
}

// quitAfterClose closes the preview stream and only then quits. tea.Batch
// dispatches both as independent goroutines and tea.Quit wins every time,
// so the process exits leaving pipe-pane and its relay on an orphaned fifo.
func quitAfterClose(closeStream tea.Cmd) tea.Cmd {
	if closeStream == nil {
		return tea.Quit
	}
	return func() tea.Msg {
		closeStream()
		return tea.Quit()
	}
}

// togglePreview flips the manual preview override, held on the model so it
// survives a resize and a reconcile.
func (m *Model) togglePreview() {
	m.previewHidden = !m.previewHidden
	m.layout = m.computeLayout()
	m.scrollTo(m.selectedIndex())
}

// quitCuts names the work in flight that quitting would stop partway, or ""
// when nothing would be cut short.
func (m Model) quitCuts() string {
	switch {
	case len(m.removals) > 0:
		return "a removal is still running and quitting stops it partway"
	case len(m.creations) > 0:
		return "a task is still being set up and quitting stops its setup"
	}
	return ""
}

// handleAttach dispatches enter. Exited and stopped rows pass task.Allow, so
// they get a restart offer instead.
func (m *Model) handleAttach() tea.Cmd {
	t, ok := m.selectedTask()
	if !ok {
		return nil
	}
	// A setup row started elsewhere rebuilds its progress from task.json and
	// the setup logs.
	if t.Status == task.StatusSetup {
		if !m.creating(t.Key()) || m.progress.slug != t.Key() {
			m.progress = diskProgressModel(m.deps.Task.Paths.Worktrees, t.File)
		}
		m.screen = screenProgress
		m.message = ""
		return nil
	}
	if verb, dead := attachDeadVerb(t.Status); dead {
		m.message = t.Slug + " " + verb + "; " + m.restartHint(t.Slug)
		return nil
	}
	if allow, reason := task.Allow(task.ActionAttach, t); !allow {
		m.message = reason
		return nil
	}
	m.message = ""
	return attachCmd(m.deps, t)
}

// attachCmd hands the terminal to tmux attach for t via command.AttachArgv,
// reporting either outcome as attachDoneMsg. The session and nesting checks
// run inside the Cmd, off the update loop.
func attachCmd(deps Deps, t task.Task) tea.Cmd {
	argv := command.AttachArgv(deps.Launcher.Tmux.Socket, taskSession(t), deps.Task.Cfg)
	return func() tea.Msg {
		if err := command.AttachRefusal(context.Background(), deps.Launcher.Tmux, deps.TmuxVar, deps.Task.Cfg, t.Slug); err != nil {
			return attachDoneMsg{err: err}
		}
		// Last, so a refused attach leaves the bell marker unseen.
		_ = notify.Seen(deps.Task.Paths.Bells, taskSlug(t))
		run := exec.Command(argv[0], argv[1:]...)
		return tea.ExecProcess(run, func(err error) tea.Msg { return attachDoneMsg{err: err} })()
	}
}

// handleRestart runs `bosun restart <task>` with no flags, then attaches. An
// interrupted task reruns setup; a status with a preserved screen needs a
// second press, since restarting discards it.
func (m *Model) handleRestart() tea.Cmd {
	t, ok := m.selectedTask()
	if !ok {
		return nil
	}
	armed := m.restartArmed == t.Key()
	m.restartArmed = ""
	if allow, reason := task.Allow(task.ActionRestart, t); !allow {
		m.message = reason
		return nil
	}
	if t.Status == task.StatusInterrupted {
		return m.startSetupRerun(taskSlug(t), "")
	}
	if warn := m.notes[t.Key()].warning; warn != "" {
		m.message = "cannot restart: " + warn
		return nil
	}
	if task.NeedsRestartConfirm(t.Status) && !armed {
		m.restartArmed = t.Key()
		m.message = fmt.Sprintf("restarting %s discards its preserved screen; press %s again to confirm", t.Slug, m.keys.Restart.Help().Key)
		return nil
	}
	m.message = "restarting " + t.Slug
	m.actions++
	return m.restartCmd(t)
}

// restartCmd runs task.Launcher.Restart off the update loop, since it blocks on tmux.
func (m *Model) restartCmd(t task.Task) tea.Cmd {
	launcher := m.deps.Launcher
	return func() tea.Msg {
		return restartDoneMsg{t: t, err: launcher.Restart(context.Background(), t.Slug, t.Dir, "", "", false)}
	}
}

// handleRestartDone attaches to the restarted task while the dashboard is
// still showing, or reports why the restart failed.
func (m *Model) handleRestartDone(msg restartDoneMsg) tea.Cmd {
	m.actions--
	if msg.err != nil || m.hungUp || m.screen != screenDashboard {
		return m.finishAction("restart", msg.t.Slug, msg.err)
	}
	m.message = ""
	return attachCmd(m.deps, msg.t)
}

// restartHint says how to restart slug, by key or by CLI when unbound.
func (m *Model) restartHint(slug string) string {
	if hint := keyPhrase(m.keys.Restart, "press %s to restart"); hint != "" {
		return hint
	}
	return "run bosun restart " + slug
}

// attachDeadVerb names the verb for a status with no session to attach to.
func attachDeadVerb(s task.Status) (verb string, dead bool) {
	switch s {
	case task.StatusExited:
		return "exited", true
	case task.StatusStopped:
		return "stopped", true
	default:
		return "", false
	}
}

// rowNote is a row's config warning and missing-binary flag. Both read the
// filesystem, so setTasks computes them once per poll, not per frame.
type rowNote struct {
	warning       string
	binaryMissing bool
}

// rowNotes computes every task's note for one poll, reusing cache's answers.
func rowNotes(deps Deps, tasks []task.Task, cache *configCache) map[string]rowNote {
	c := newConfigResolver(deps, cache)
	notes := make(map[string]rowNote, len(tasks))
	for _, t := range tasks {
		if n := c.note(t); n != (rowNote{}) {
			notes[t.Key()] = n
		}
	}
	return notes
}

// configCache holds answers across polls, since config is fixed per process and
// a workspace lookup may walk scan_roots. Only resolved workspaces are kept, so a
// repo that later shows up in discovery clears its warning; R's rescan resets them.
type configCache struct {
	workspaceOK map[string]bool
	agentOK     map[string]bool
}

func newConfigCache() *configCache {
	return &configCache{workspaceOK: map[string]bool{}, agentOK: map[string]bool{}}
}

// configResolver answers config checks by name. Workspace misses and binary
// answers last one poll, since discovery and PATH can change while it runs.
type configResolver struct {
	*configCache
	deps            task.Deps
	binaryOK        map[string]bool
	workspaceMissed map[string]bool
}

// newConfigResolver builds a resolver over cache.
func newConfigResolver(deps Deps, cache *configCache) *configResolver {
	return &configResolver{configCache: cache, deps: deps.Task,
		binaryOK: map[string]bool{}, workspaceMissed: map[string]bool{}}
}

// note is t's rowNote, empty when there is no file or config to resolve.
func (c *configResolver) note(t task.Task) rowNote {
	if t.File == nil || c.deps.Cfg == nil {
		return rowNote{}
	}
	return rowNote{warning: c.warning(t), binaryMissing: c.binaryMissing(t)}
}

// warning reports t's recorded workspace or agent that no longer resolves.
func (c *configResolver) warning(t task.Task) string {
	workspace := t.File.Workspace
	if workspace == "" {
		// Only older or test data lacks a workspace.
		return ""
	}
	if !c.workspaceResolves(workspace) {
		return fmt.Sprintf("workspace %q missing from config", workspace)
	}
	if !memo(c.agentOK, t.File.Agent, c.agentResolves) {
		return fmt.Sprintf("agent %q missing from config", t.File.Agent)
	}
	return ""
}

// binaryMissing reports an exited task whose agent command is not on PATH.
func (c *configResolver) binaryMissing(t task.Task) bool {
	if t.Status != task.StatusExited || !memo(c.agentOK, t.File.Agent, c.agentResolves) {
		return false // an agent that does not resolve is already covered by warning
	}
	return !memo(c.binaryOK, t.File.Agent, func(name string) bool {
		_, err := task.AgentAvailable(c.deps.LookPath, c.deps.Cfg, name)
		return err == nil
	})
}

// workspaceResolves looks name up once, keeping a hit for later polls and a
// miss for this poll only.
func (c *configResolver) workspaceResolves(name string) bool {
	if c.workspaceOK[name] {
		return true
	}
	if c.workspaceMissed[name] {
		return false
	}
	_, ok := primaryRepoPath(c.deps, name)
	if ok {
		c.workspaceOK[name] = true
	} else {
		c.workspaceMissed[name] = true
	}
	return ok
}

func (c *configResolver) agentResolves(name string) bool {
	_, err := agent.Resolve(name, c.deps.Cfg.Agents[name])
	return err == nil
}

// memo answers ok(name) once per distinct name, holding the result in cache.
func memo(cache map[string]bool, name string, ok func(string) bool) bool {
	v, seen := cache[name]
	if !seen {
		v = ok(name)
		cache[name] = v
	}
	return v
}
