package tmux

import (
	"fmt"
	"strings"
)

// Tool is one program a task's shell session shows, in a window named after it. The
// shell persists; each transientTools entry ends when left, so at most one runs.
type Tool string

const (
	ToolShell   Tool = "shell"
	ToolFiles   Tool = "files"
	ToolLazygit Tool = "lazygit"
)

// transientTools are killed whenever another tool opens or the popup closes.
var (
	transientTools = []Tool{ToolFiles, ToolLazygit}
	allTools       = append([]Tool{ToolShell}, transientTools...)
)

// FilesSubcommand and LazygitSubcommand are the hidden subcommands their tool windows run.
const (
	FilesSubcommand   = string(ToolFiles)
	LazygitSubcommand = string(ToolLazygit)
)

// ToolSessionArgs opens tool in session (created in dir if needed) and attaches, in
// one tmux command so two openers never race. command is the window's argv, none for
// the shell. Each part guards a tmux quirk:
//   - remain-on-exit off: the conf's global on would keep a dead tool pane forever.
//   - detach-on-destroy on: beats a user's global off, which would move the popup's
//     client into the agent's session when the last tool ends.
//   - A pre-tools-session shell is adopted and a transient tool left by a vanished
//     client is ended, so opening from outside keeps the invariants a switch does.
//   - The kills are if-shell strings with full targets, since no relative target
//     reaches the session from outside it. Chained commands follow a lone ";".
func ToolSessionArgs(session, dir string, tool Tool, command ...string) []string {
	window := sessionPaneTarget(session)
	args := append([]string{"new-session", "-A", "-s", session, "-n", string(tool), "-c", dir}, command...)
	args = append(args, ";", "if-shell", "-F", "-t", window, loneShell, `rename-window -t "`+window+`" `+string(ToolShell))
	args = append(append(args, ";", "new-window", "-S", "-t", window, "-n", string(tool), "-c", dir), command...)
	args = append(args,
		";", "set-option", "-w", "-t", window, "remain-on-exit", "off",
		";", "set-hook", "-w", "-t", window, "pane-exited", quitCloses,
		";", "set-option", "-t", window, "detach-on-destroy", "on",
	)
	for _, other := range transientTools {
		if other != tool {
			args = append(args, ";", "if-shell", "-F", "-t", window, toolOpen(other), `kill-window -t "`+window+"="+string(other)+`"`)
		}
	}
	return args
}

// loneShell is 1 in a session whose only window is an unnamed shell, which opening a
// tool adopts rather than starting a second shell.
var loneShell = "#{?#{==:#{session_windows},1},#{?#{||:#{==:#{window_name}," + string(ToolShell) + "}," + isTransient() + "},0,1},0}"

// ShellSessionArgs is ToolSessionArgs for the shell, run by bosun shell and the dashboard.
func ShellSessionArgs(session, dir string) []string {
	return ToolSessionArgs(session, dir, ToolShell)
}

// quitCloses is every tool window's pane-exited hook, closing the popup when the tool
// quits on its own; tmux never fires it for kill-window. It is a pane hook, so it is
// set per window rather than on the session.
const quitCloses = "detach-client -s :"

// toolMarker is the window name flag only a tool's own binding carries; list-keys
// reorders new-window's flags, so it is that flag alone.
func toolMarker(tool Tool) string {
	return "-n " + string(tool)
}

// toolBindingFormat is a tool key's conf line: in a shell session it closes the popup
// when the tool shows and opens it otherwise; elsewhere it opens a popup on the tool.
const toolBindingFormat = `bind -n %s if -F '%s' { if -F '#{==:#{window_name},%s}' { %s } { %s } } { if -F '%s' { %s } }`

// toolBinding renders tool's key. command is the tool window's argv.
func toolBinding(key string, tool Tool, popup PopupSize, command []string) string {
	snippet := "/bin/sh -c '" + toolSnippet(tool) + "' sh"
	if len(command) > 0 {
		snippet += " " + literalWords(command)
	}
	return fmt.Sprintf(toolBindingFormat, quoteKey(key), sessionMatch(shellGlob), tool,
		closeTools, openTool(tool, command), sessionMatch(taskGlob), popupCommand(popup, closeOnSuccess, snippet))
}

// leaveSession closes the popup in a shell session the way a tool key does, and
// detaches elsewhere.
var leaveSession = fmt.Sprintf(`if -F '%s' { %s } { detach-client }`, sessionMatch(shellGlob), closeTools)

// detachBinding renders the detach key's conf line.
func detachBinding(key string) string {
	return "bind -n " + quoteKey(key) + " " + leaveSession
}

// openTool shows tool in the current shell session, reusing its window, then ends any
// other transient tool.
func openTool(tool Tool, command []string) string {
	open := "new-window -S -n " + string(tool) + " -c '#{session_path}'"
	if len(command) > 0 {
		open += " " + literalWords(command)
	}
	adopt := "if -F '" + loneShell + "' { rename-window " + string(ToolShell) + " }"
	return joinCommands(append([]string{adopt, open, "set-option -w remain-on-exit off", "set-hook -w pane-exited '" + quitCloses + "'"}, killTools(tool)...))
}

// closeTools ends every transient tool and detaches, or ends the session when no shell
// or user window would be left.
var closeTools = fmt.Sprintf("if -F '%s' { %s } { kill-session }",
	windowExists("#{?"+isTransient()+",,1}"), joinCommands(append(killTools(""), "detach-client")))

// isTransient is a format that is 1 when the window is a transient tool's.
func isTransient() string {
	var test string
	for i, tool := range transientTools {
		is := "#{==:#{window_name}," + string(tool) + "}"
		if i > 0 {
			is = "#{||:" + test + "," + is + "}"
		}
		test = is
	}
	return test
}

// killTools ends every open transient tool but keep; kill-window on a missing one fails.
func killTools(keep Tool) []string {
	var kills []string
	for _, tool := range transientTools {
		if tool != keep {
			kills = append(kills, fmt.Sprintf("if -F '%s' { kill-window -t :=%s }", toolOpen(tool), tool))
		}
	}
	return kills
}

// toolOpen is a format that is non-empty while tool's window is open.
func toolOpen(tool Tool) string {
	return windowExists("#{?#{==:#{window_name}," + string(tool) + "},1,}")
}

// windowExists is non-empty when test, a per-window format, is non-empty for some
// window of the current session.
func windowExists(test string) string {
	return "#{W:" + test + "}"
}

func joinCommands(commands []string) string {
	return strings.Join(commands, " ; ")
}

// toolSnippet is a tool popup's sh program, lines joined by "; ". It finds the task
// session through $TMUX, refuses a missing worktree or a # (new-session would expand
// it again), and execs ToolSessionArgs with the tool's argv. It rides in a
// single-quoted conf string, so no line may hold a quote.
func toolSnippet(tool Tool) string {
	var (
		// A tmux file in the worktree must not shadow the real one via a relative PATH entry.
		leaveWorktree = `cd /`
		// $TMUX is "<socket path>,<server pid>,<session id>"; the path may hold a comma.
		socket     = `s=${TMUX%,*,*}`
		sessionID  = `id=\$${TMUX##*,}`
		name       = `n=$(tmux -S "$s" display -p -t "$id" "#{session_name}") && [ -n "$n" ] || exit 1`
		dir        = `d=$(tmux -S "$s" display -p -t "$id" "#{session_path}")`
		refuseHash = `case $n$d in *\#*) echo "unsupported # in $n or $d"; exit 1;; esac`
		requireDir = `[ -d "$d" ] || { echo "worktree missing: $d"; exit 1; }`
		open       = `exec tmux -S "$s" ` + shellWords(ToolSessionArgs(`$n`+ShellSuffix, `$d`, tool, `$@`))
	)
	return strings.Join([]string{leaveWorktree, socket, sessionID, name, dir, refuseHash, requireDir, open}, "; ")
}
