package tmux

import "fmt"

// popupBindingFormat is a popup key's conf line, opening the popup only in a bosun
// session. Verbs supply the key, test and command, so no % in them is read as a verb.
const popupBindingFormat = `bind -n %s if -F '%s' { %s }`

// popupBinding renders one popup key's conf line. command gets no arguments, since
// display-popup expands no format; it finds its session through $TMUX.
func popupBinding(key string, popup PopupSize, close closeMode, command []string) string {
	return fmt.Sprintf(popupBindingFormat,
		quoteKey(key), sessionMatch(taskGlob), popupCommand(popup, close, literalWords(command)))
}
