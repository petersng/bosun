package tmux

import "strings"

// bellBlock is the conf's bell settings. Only bell-action any fires alert-bell for a
// session whose one window is current, as every bosun session's is, so bosun skips
// the client tmux already rang. The hook runs with -b, since a slow notify_command
// would otherwise hold tmux's command queue.
const bellBlock = `set -g monitor-bell on
set -g bell-action any
set-hook -g alert-bell `

// hookSessionName is the belling session, expanded when the hook fires. q: escapes
// it for the shell, since anyone reaching this server can name a session and a ";"
// in it would otherwise run as a command.
const hookSessionName = "#{q:hook_session_name}"

// notifyBlock renders bell monitoring and the alert-bell hook running argv plus the
// belling session. Empty or unquotable argv renders nothing, since one unparseable
// line makes tmux skip the whole conf.
func notifyBlock(argv []string) string {
	command, ok := hookWords(argv)
	if !ok {
		return ""
	}
	return bellBlock + quoteConfString("run-shell -b '"+command+" "+hookSessionName+"'")
}

// serveLine starts the upload server argv in the background on every conf load,
// silenced and always succeeding so tmux shows nothing. Unquotable argv renders nothing.
func serveLine(argv []string) string {
	command, ok := hookWords(argv)
	if !ok {
		return ""
	}
	return "run-shell -b '" + command + " >/dev/null 2>&1 || true'"
}

// hookRefused are characters a word cannot hold: the command rides in tmux single
// quotes, which cannot escape a quote, and sh reads $, backtick and backslash in a
// double-quoted word. Such a path loses its hook rather than voiding the conf.
const hookRefused = "'\"$`\\"

// hookWords renders argv as one sh command line for the run-shell argument, each
// word double quoted, then escaped so # or % is not read as a format or strftime.
func hookWords(argv []string) (string, bool) {
	if len(argv) == 0 {
		return "", false
	}
	words := make([]string, len(argv))
	for i, w := range argv {
		if w == "" || strings.ContainsAny(w, hookRefused) {
			return "", false
		}
		words[i] = Escape(`"` + w + `"`)
	}
	return strings.Join(words, " "), true
}
