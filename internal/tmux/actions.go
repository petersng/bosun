package tmux

import "fmt"

// ActionsDirectFlag asks bosun actions to run a lone action that needs no
// screen, exiting non-zero when there is anything to show instead.
const ActionsDirectFlag = "--direct"

// actionsBinding renders the act key's conf line. It first runs command with
// ActionsDirectFlag in the background of the key press, and opens the popup
// only when that exits non-zero, so a lone prompt action never flashes an
// empty popup. A command no hook quoting survives always opens the popup.
func actionsBinding(key string, command []string) string {
	direct, ok := hookWords(append(append([]string{}, command...), ActionsDirectFlag))
	if !ok {
		return waitingPopupBinding(key, command)
	}
	popup := popupCommand(prLinkPopup, closeAlways, literalWords(command))
	return fmt.Sprintf(`bind -n %s if -F '%s' { if-shell '! %s #{q:session_name} >/dev/null 2>&1' { %s } }`,
		quoteKey(key), sessionMatch(taskGlob), direct, popup)
}
