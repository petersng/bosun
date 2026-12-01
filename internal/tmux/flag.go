package tmux

import "fmt"

// FlagSubcommand is the hidden subcommand the flag key runs.
const FlagSubcommand = "flag"

// flagMarker is the flag binding's text, paired with taskMarker.
const flagMarker = FlagSubcommand

// flagBinding renders the flag key's conf line: it flags the session's task, then
// leaves the way the detach key does. A failed flag stays put and says so.
// Unquotable argv renders nothing.
func flagBinding(key string, command []string) string {
	words, ok := hookWords(command)
	if !ok {
		return ""
	}
	return fmt.Sprintf(`bind -n %s if -F '%s' { if-shell '%s #{q:session_name} >/dev/null 2>&1' { %s } { display-message "bosun: could not flag this task" } }`,
		quoteKey(key), sessionMatch(taskGlob), words, leaveSession)
}
