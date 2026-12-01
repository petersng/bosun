package tmux

import "fmt"

// nextSession and prevSession are switch-client's direction flags.
const (
	nextSession = "-n"
	prevSession = "-p"
)

// switchMarker is the command a cycle binding runs. It pairs with taskMarker, since
// tmux's own mouse bindings run switch-client too.
const switchMarker = "switch-client"

// switchBindingFormat is one cycle key's conf line: inside a bosun session it switches
// to the neighbor, hopping once more past a task shell, which always sorts right after
// its task. Verbs supply the key, tests and direction, so no % in them is read as a verb.
const switchBindingFormat = `bind -n %s if -F '%s' { switch-client %s ; if -F '%s' { switch-client %s } }`

// switchBinding renders the cycle key for dir. The second test must read
// client_session, since session_name still names the pressed-in session after the
// switch and would hop on every press.
func switchBinding(key, dir string) string {
	return fmt.Sprintf(switchBindingFormat, quoteKey(key), sessionMatch(taskGlob), dir, clientSessionMatch(shellGlob), dir)
}

// clientSessionMatch is true while the pressing client's session matches glob.
func clientSessionMatch(glob string) string {
	return "#{m:" + glob + ",#{client_session}}"
}
