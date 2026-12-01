package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/task"
)

// confirmPhase is whether the remove popup wants a key or is acting on one.
type confirmPhase int

const (
	confirmReady confirmPhase = iota
	confirmChecking
	confirmRemoving
)

// confirmModel is x's remove confirmation. It regathers repo state on the
// confirming keypress, not on open, and keeps force off any typo's reach.
type confirmModel struct {
	slug    string
	name    string // the task's display name, "" when it has none
	branch  string
	session string
	row     string // the dashboard row x opened this on, its Task.Key()

	// shell marks an orphan shell row, where y kills the session and nothing else acts.
	shell bool

	states  []task.RepoState
	blocked *task.Blocked

	// regather re-reads repo state on a confirming keypress, since the agent
	// keeps working while the modal is open.
	regather func() []task.RepoState

	// deleteBranch and force record the confirming key; seq names its
	// recheck, so a stale one is dropped.
	phase        confirmPhase
	deleteBranch bool
	force        bool
	seq          int

	// refused records that the last removal hit a refusal --force gets past, so
	// shift-F is offered.
	refused bool

	note   string
	scroll int
}

// newConfirmModel seeds the modal from the task snapshot on hand. An orphan
// row's Slug is a session name, and an orphan shell gets the kill-only variant.
func newConfirmModel(t task.Task, regather func() []task.RepoState) confirmModel {
	if slug, ok := task.ShellSlug(t.Slug); ok {
		return confirmModel{slug: slug, session: t.Slug, row: t.Key(), shell: true}
	}
	var branch string
	if t.File != nil {
		branch = t.File.Branch
	}
	slug := taskSlug(t)
	return confirmModel{
		slug: slug, name: task.DisplayName(t.File, slug), branch: branch, session: task.SessionName(slug), row: t.Key(),
		states: t.Repos, blocked: task.FirstBlocker(t.Repos),
		regather: regather,
	}
}

// busy reports whether a confirming keypress is still being acted on.
func (c confirmModel) busy() bool { return c.phase != confirmReady }

// title is the popup's border title; the subject leads the body, since the
// border crops.
func (c confirmModel) title() string {
	if c.shell {
		return "kill shell"
	}
	return "remove task"
}

// subject names what the popup acts on: an orphan shell's session, or the
// display name with the slug beside it when they differ.
func (c confirmModel) subject() string {
	switch {
	case c.shell:
		return c.session
	case c.name == "" || c.name == c.slug:
		return c.slug
	}
	return c.name + " (" + c.slug + ")"
}

// forceable reports whether shift-F has something to force past.
func (c confirmModel) forceable() bool { return c.blocked != nil || c.refused }

// removalActivity describes a removal for the spinner and messages.
func removalActivity(slug string, shell bool) string {
	if shell {
		return "killing " + task.ShellSessionName(slug)
	}
	return "removing " + slug
}

// confirmRegather re-reads task.json and gathers git status. A broken or
// orphaned task reports no states. An unreadable repo stays in its state's
// Err, where it blocks a plain removal and shift-F forces past it.
func confirmRegather(deps task.Deps, slug string) func() []task.RepoState {
	return func() []task.RepoState {
		dir, err := task.TaskDir(deps.Paths.Worktrees, slug)
		if err != nil {
			return nil
		}
		f, err := task.Read(dir)
		if err != nil {
			return nil
		}
		states, _ := task.Gather(context.Background(), deps, f)
		return states
	}
}

// repoStatesEqual reports whether two gathers match. Errors compare by
// message, since each gather wraps a fresh one.
func repoStatesEqual(a, b []task.RepoState) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name || a[i].Status != b[i].Status ||
			!sameError(a[i].Err, b[i].Err) {
			return false
		}
	}
	return true
}

// sameError reports whether a and b carry the same message, a nil error
// reading as an empty one.
func sameError(a, b error) bool {
	return render.ErrMessage(a) == render.ErrMessage(b)
}

// confirmRegatheredMsg carries a regather result; checked is false when the
// modal had no regather function.
type confirmRegatheredMsg struct {
	seq     int
	states  []task.RepoState
	checked bool
}

// confirmRegatherCmd re-reads every repo's state off the update loop.
func confirmRegatherCmd(seq int, regather func() []task.RepoState) tea.Cmd {
	return func() tea.Msg {
		msg := confirmRegatheredMsg{seq: seq}
		if regather == nil {
			return msg
		}
		msg.checked = true
		msg.states = regather()
		return msg
	}
}

// repoRemovalLine renders one repo's line, worded by the gate that refuses
// removal: tree, then commits, or why the repo could not be read.
func repoRemovalLine(s task.RepoState) string {
	name := render.Cell(s.Name, colRepo)
	b := task.RepoBlocker(s)
	if b == nil {
		return fmt.Sprintf("%s   clean - nothing unpushed", name)
	}
	if b.Unreadable != "" {
		// Same "?" the GIT column uses for an unread repo.
		return fmt.Sprintf("%s   ? %s", name, b.Unreadable)
	}
	tree, commits := "clean", "nothing unpushed"
	if parts := b.TreeClauses(); len(parts) > 0 {
		tree = strings.Join(parts, ", ")
	}
	if parts := b.CommitClauses(); len(parts) > 0 {
		commits = strings.Join(parts, ", ")
	}
	if b.Unknown {
		commits = "? " + commits
	}
	return fmt.Sprintf("%s   %s - %s", name, tree, commits)
}

// confirmMaxWidth caps the remove popup, whose repo lines align on colRepo.
const confirmMaxWidth = boxMax

// bodyLines is the popup's scrolling part: subject, repo lines, and when
// clean, what removal deletes, keeps and kills.
func (c confirmModel) bodyLines(width int) []string {
	lines := append(wrapPlain("", c.subject(), width), "")
	add := func(s string) { lines = append(lines, wrapPlain("  ", s, width)...) }
	if c.shell {
		add("its task is already gone, so this session is all that is left")
		return lines
	}
	for _, s := range c.states {
		add(repoRemovalLine(s))
	}
	if c.blocked != nil {
		return lines
	}
	if len(c.states) > 0 {
		lines = append(lines, "")
	}
	n := len(c.states)
	add(fmt.Sprintf("deletes %d worktree%s and the task directory", n, render.Plural(n)))
	add("keeps branch " + c.branch)
	add("kills sessions " + c.session + " and " + task.ShellSessionName(c.slug))
	return lines
}

// keyLine names the keys the ready popup answers.
func (c confirmModel) keyLine(keys keyMap) string {
	k, cancel := keys.ConfirmKeys, hintAs(keys.Esc, "cancel")
	switch {
	case c.shell:
		return hints(hintAs(k.Remove, "kill"), cancel)
	case c.blocked != nil:
		return hints("blocked by "+c.blocked.Repo, hint(k.Diff), hint(k.Force), cancel)
	case c.refused:
		return hints(hint(k.Remove), hint(k.RemoveBranch), hint(k.Force), cancel)
	}
	return hints(hint(k.Remove), hint(k.RemoveBranch), cancel)
}

// confirmFooter is the pinned part: note and keys, or once a key is taken, a
// spinner naming what runs.
func (m *Model) confirmFooter(width int) []string {
	c, esc := m.confirm, m.keys.Esc.Help().Key
	lines := []string{""}
	add := func(prefix, s string) { lines = append(lines, wrapPlain(prefix, s, width)...) }
	switch c.phase {
	case confirmChecking:
		add(m.spinnerGlyph()+" ", "checking repo state")
		add("", esc+" cancel")
	case confirmRemoving:
		add(m.spinnerGlyph()+" ", removalActivity(c.slug, c.shell))
		add("", esc+" background")
	default:
		if c.note != "" {
			add("", c.note)
			lines = append(lines, "")
		}
		add("", c.keyLine(m.keys))
	}
	return lines
}

// confirmLayout is the popup's overlayLayout plus its measured footer.
type confirmLayout struct {
	overlayLayout
	footer []string
}

// confirmLayout measures the popup in the current terminal.
func (m *Model) confirmLayout() confirmLayout {
	footer := m.confirmFooter(overlayBodyWidth(m.termRows, m.termCols, confirmMaxWidth))
	// A footer too tall loses its top rows, never the key line.
	if keep := max(m.termRows-boxRows-1, 1); m.termRows > 0 && len(footer) > keep {
		footer = footer[len(footer)-keep:]
	}
	return confirmLayout{overlayLayoutFor(m.termRows, m.termCols, confirmMaxWidth, len(footer)), footer}
}

// confirmView paints the popup over the dashboard, clear of the row it removes.
func (m Model) confirmView() string {
	l := m.confirmLayout()
	body := clipLines(m.confirm.bodyLines(l.width), l.rows, m.confirm.scroll)
	backdrop := m.screenLines(screenDashboard)
	keep := -1
	if t, ok := m.selectedTask(); ok {
		keep = slices.Index(backdrop, m.rowView(t))
	}
	lines := overlayLines(backdrop, m.confirm.title(), append(body, l.footer...),
		m.termRows, m.termCols, confirmMaxWidth, keep, m.color)
	return strings.Join(lines, "\n")
}

// removalDoneMsg carries task.Remove's result, or task.RemoveShell's when shell is set.
type removalDoneMsg struct {
	row     string
	slug    string
	removal task.Removal
	err     error
	shell   bool
}

// removeCmd runs task.Remove in the background.
func (m Model) removeCmd(opts task.RemoveOptions) tea.Cmd {
	deps, row, slug := m.deps.Task, m.confirm.row, m.confirm.slug
	return func() tea.Msg {
		removal, err := task.Remove(context.Background(), deps, slug, opts)
		return removalDoneMsg{row: row, slug: slug, removal: removal, err: err}
	}
}

// startRemoval runs remove and marks the row, so it shows as removing even
// once esc hides the popup.
func (m Model) startRemoval(remove tea.Cmd) (tea.Model, tea.Cmd) {
	m.confirm.phase, m.quitArmed = confirmRemoving, false
	m.removals[m.confirm.row] = true
	spin := m.startSpinner()
	return m, tea.Batch(remove, spin)
}

// killShell is y on an orphan shell's modal, killing without a recheck.
func (m Model) killShell() (tea.Model, tea.Cmd) {
	deps, row, slug := m.deps.Task, m.confirm.row, m.confirm.slug
	opts := task.RemoveOptions{KillSession: m.deps.Launcher.Tmux.KillSession}
	return m.startRemoval(func() tea.Msg {
		return removalDoneMsg{row: row, slug: slug, shell: true, err: task.RemoveShell(context.Background(), deps, slug, opts)}
	})
}

// tryRemove is y, shift-B and shift-F: regather in the background, then
// handleConfirmRegathered removes only if nothing changed.
func (m Model) tryRemove(deleteBranch, force bool) (tea.Model, tea.Cmd) {
	m.recheckSeq++
	m.confirm.phase, m.confirm.deleteBranch, m.confirm.force = confirmChecking, deleteBranch, force
	m.confirm.seq = m.recheckSeq
	spin := m.startSpinner()
	return m, tea.Batch(confirmRegatherCmd(m.confirm.seq, m.confirm.regather), spin)
}

// handleConfirmRegathered applies the recheck: changed state updates the
// display and removes nothing, costing one extra keypress.
func (m Model) handleConfirmRegathered(msg confirmRegatheredMsg) (tea.Model, tea.Cmd) {
	if m.screen != screenConfirm || m.confirm.phase != confirmChecking || msg.seq != m.confirm.seq {
		return m, nil // the modal closed, or moved on, while the recheck ran
	}
	m.confirm.phase = confirmReady
	if msg.checked && !repoStatesEqual(m.confirm.states, msg.states) {
		m.confirm.states = msg.states
		m.confirm.blocked = task.FirstBlocker(msg.states)
		m.confirm.note = "repo state changed since this opened, press again to confirm"
		return m, nil
	}
	m.confirm.note = ""
	if m.confirm.blocked != nil && !m.confirm.force {
		m.confirm.note = m.confirm.blocked.Error() + keyPhrase(m.keys.ConfirmKeys.Force, "; %s to force")
		return m, nil
	}
	opts := task.RemoveOptions{Force: m.confirm.force, DeleteBranch: m.confirm.deleteBranch, KillSession: m.deps.Launcher.Tmux.KillSession}
	return m.startRemoval(m.removeCmd(opts))
}

// openDiffFromConfirm opens the diff summary for the modal's task.
func (m Model) openDiffFromConfirm() (tea.Model, tea.Cmd) {
	for _, t := range m.tasks {
		if t.Key() == m.confirm.row {
			return m, m.openDiff(t)
		}
	}
	return m, nil
}

// handleRemovalDone applies a removal's result. A failure the popup still
// shows stays there for a retry; otherwise the message line reports it.
func (m Model) handleRemovalDone(msg removalDoneMsg) (tea.Model, tea.Cmd) {
	delete(m.removals, msg.row)
	showing := m.screen == screenConfirm && m.confirm.row == msg.row
	failure := fmt.Sprintf("%s failed: %v", removalActivity(msg.slug, msg.shell), msg.err)
	if showing && msg.err != nil {
		_, refused := task.AsRefusal(msg.err)
		m.confirm.phase, m.confirm.note, m.confirm.refused = confirmReady, failure, refused
		return m, m.forceRefresh()
	}
	if showing {
		m.screen, m.confirm = screenDashboard, confirmModel{}
	}
	if msg.err != nil {
		m.message = failure
		return m, m.forceRefresh()
	}
	// Drop the row now, or the refresh moves the cursor and clears the message.
	m.dropRow(msg.row)
	if msg.shell {
		m.message = "killed " + task.ShellSessionName(msg.slug)
		return m, m.forceRefresh()
	}
	m.message = fmt.Sprintf("removed %s: %d worktree(s)", msg.slug, msg.removal.WorktreesRemoved)
	if len(msg.removal.KeptBranchRepos) > 0 {
		m.message += fmt.Sprintf("; kept branch in %s", strings.Join(msg.removal.KeptBranchRepos, ", "))
	}
	// Warnings go to the message line, since stderr would print over the frame.
	for _, w := range msg.removal.Warnings {
		m.message += "; " + w
	}
	return m, m.forceRefresh()
}

// dropRow removes a row as a poll would, landing the selection nearby.
func (m *Model) dropRow(key string) {
	m.setTasks(slices.DeleteFunc(slices.Clone(m.tasks), func(t task.Task) bool { return t.Key() == key }))
}

// handleConfirmKey handles keys in the remove confirmation. Once a key is
// taken only esc and scrolling answer; esc hides a removal, which runs on.
func (m Model) handleConfirmKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case msg.Type == tea.KeyEsc:
		if m.confirm.phase == confirmRemoving {
			m.message = removalActivity(m.confirm.slug, m.confirm.shell) + " in the background"
		}
		m.screen, m.confirm = screenDashboard, confirmModel{}
	case key.Matches(msg, m.keys.PreviewKeys.ScrollUp, m.keys.PreviewKeys.ScrollDown):
		l := m.confirmLayout()
		scrollPage(&m.confirm.scroll, key.Matches(msg, m.keys.PreviewKeys.ScrollDown), len(m.confirm.bodyLines(l.width)), l.rows)
	case m.confirm.busy():
		// Already acting on a key.
	case m.confirm.shell:
		if key.Matches(msg, m.keys.ConfirmKeys.Remove) {
			return m.killShell()
		}
	case key.Matches(msg, m.keys.ConfirmKeys.Remove):
		return m.tryRemove(false, false)
	case key.Matches(msg, m.keys.ConfirmKeys.RemoveBranch):
		return m.tryRemove(true, false)
	case key.Matches(msg, m.keys.ConfirmKeys.Force):
		if m.confirm.forceable() {
			return m.tryRemove(false, true)
		}
	case key.Matches(msg, m.keys.ConfirmKeys.Diff):
		if m.confirm.blocked != nil {
			return m.openDiffFromConfirm()
		}
	}
	return m, nil
}

// handleRemove opens the confirmation for the selected task, ungated, since
// removal is the remedy other refusals point at.
func (m *Model) handleRemove() {
	t, ok := m.selectedTask()
	if !ok {
		return
	}
	c := newConfirmModel(t, confirmRegather(m.deps.Task, taskSlug(t)))
	if m.removals[c.row] {
		m.message = "already " + removalActivity(c.slug, c.shell)
		return
	}
	m.confirm, m.screen, m.message = c, screenConfirm, ""
}
