package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/key"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/petersng/bosun/internal/command"
	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/xexec"
)

// gitLegend explains every marker render.GitSummary can emit in the tab expansion.
const gitLegend = "+ staged   ~ unstaged   ? untracked   ! conflicted   ^ ahead of base"

// rowMarkerLegend explains a row's leading "!", which the git legend uses differently.
const rowMarkerLegend = "! wants attention (bell, failed setup, config, or a repo git could not read)"

// helpModel is the ? popup: the key menu's keyMap plus session keys, paths,
// legends, and the selected task's raw tmux attach and shell commands.
type helpModel struct {
	keys         keyMap
	from         screen // where ? was pressed, and whose keymap this lists
	sessionKeys  []helpKey
	configPath   string
	taskDir      string
	session      string
	attachArgv   []string
	shellSession string
	shellArgv    []string
	scroll       int
}

// helpKey is one key bound inside a session, as help lists it.
type helpKey struct {
	label, key string
}

// sessionKeys lists cfg's attached keys, each marked with any live tmux
// conflict. A nil cfg reads as every key unset.
func sessionKeys(cfg *config.Config, conflicts []command.KeyConflict) []helpKey {
	if cfg == nil {
		cfg = &config.Config{}
	}
	var keys []helpKey
	for _, a := range cfg.AttachedKeys() {
		text := a.Keys.StringOrNone()
		for _, c := range conflicts {
			if c.Setting == a.Setting {
				text += fmt.Sprintf(" (! %s %s)", c.Key, c.Reason())
			}
		}
		keys = append(keys, helpKey{a.Setting, text})
	}
	return keys
}

// newHelpModel builds help for the screen ? was pressed on. The socket comes
// from the launcher, not Cfg.TmuxSocket, which ignores --socket; a row with no
// worktree (orphan or broken) gets no shell command.
func (m Model) newHelpModel() helpModel {
	h := helpModel{
		keys: m.keys, from: m.screen, sessionKeys: sessionKeys(m.deps.Task.Cfg, m.deps.KeyConflicts),
		configPath: m.deps.Task.Paths.Config, taskDir: m.deps.Task.Paths.Worktrees,
	}
	if m.deps.Task.Cfg == nil {
		return h
	}
	t, ok := m.selectedTask()
	if !ok {
		return h
	}
	socket := m.deps.Launcher.Tmux.Socket
	h.session = taskSession(t)
	h.attachArgv = command.AttachPlan(socket, h.session)
	if session, argv, err := taskShellPlan(socket, t); err == nil {
		h.shellSession, h.shellArgv = session, argv
	}
	return h
}

// helpMaxWidth lets help grow with the terminal past boxMax, since its raw
// commands are the widest content any popup carries.
const helpMaxWidth = boxUncapped

// commandIndent indents a raw command under its own header line, since
// hanging it off a session-name label leaves a narrow ragged column.
const commandIndent = "  "

// helpFooterRows is the pinned blank and closing-key lines under the body.
const helpFooterRows = 2

// title names the screen whose keymap this help lists.
func (h helpModel) title() string {
	name, _ := h.keys.screenKeys(h.from)
	return name + " keys"
}

// bodyLines lists the screen's bindings, then session keys, paths, legends and
// any raw commands, each wrapped at width cells (zero leaves them unwrapped).
func (h helpModel) bodyLines(width int) []string {
	var lines []string
	add := func(prefix, value string) {
		lines = append(lines, wrapPlain(prefix, value, width)...)
	}

	_, bindings := h.keys.screenKeys(h.from)
	for _, b := range bindings {
		if !b.Enabled() {
			continue
		}
		help := b.Help()
		add("  "+help.Key+" ", help.Desc)
	}

	lines = append(lines, "")
	for _, k := range h.sessionKeys {
		add(k.label+": ", k.key)
	}
	add("config: ", h.configPath)
	add("tasks: ", h.taskDir)
	add("tab row: ", gitLegend)
	add("row: ", rowMarkerLegend)
	command := func(header string, argv []string) {
		lines = append(lines, "", header)
		lines = append(lines, wrapPlain(commandIndent, xexec.ShellJoin(argv), width)...)
	}
	if len(h.attachArgv) > 0 {
		command("attach to "+h.session, h.attachArgv)
	}
	if len(h.shellArgv) > 0 {
		command("shell for "+h.shellSession, h.shellArgv)
	}
	return lines
}

// helpLayoutFor measures the popup in a rows by cols terminal, with the pinned
// footer taking its rows ahead of the body.
func helpLayoutFor(rows, cols int) overlayLayout {
	return overlayLayoutFor(rows, cols, helpMaxWidth, helpFooterRows)
}

// visible is the body scrolled and clipped to the layout, with the closing key
// pinned under it so it never scrolls off.
func (h helpModel) visible(l overlayLayout) []string {
	body := clipLines(h.bodyLines(l.width), l.rows, h.scroll)
	return append(body, "", h.keys.Help.Help().Key+" to go back")
}

// View paints help as a popup over backdrop, the screen ? was pressed on.
func (h helpModel) View(backdrop []string, rows, cols int, color bool) string {
	body := h.visible(helpLayoutFor(rows, cols))
	return strings.Join(overlayLines(backdrop, h.title(), body, rows, cols, helpMaxWidth, -1, color), "\n")
}

// handleHelpKey closes help on ? or esc and pages it with the preview scroll keys.
func (m Model) handleHelpKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch {
	case key.Matches(msg, m.keys.Help), msg.Type == tea.KeyEsc:
		m.screen = m.help.from
		m.help = helpModel{}
	case key.Matches(msg, m.keys.PreviewKeys.ScrollUp, m.keys.PreviewKeys.ScrollDown):
		l := helpLayoutFor(m.termRows, m.termCols)
		scrollPage(&m.help.scroll, key.Matches(msg, m.keys.PreviewKeys.ScrollDown), len(m.help.bodyLines(l.width)), l.rows)
	}
	return m, nil
}
