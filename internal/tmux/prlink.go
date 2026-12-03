package tmux

import (
	"fmt"
	"slices"
	"strconv"
)

// prLinkPopup is the pull request popup's size: the shared one, never full screen.
var prLinkPopup = PopupSize{WidthPercent: DefaultPopupSize.WidthPercent, HeightPercent: DefaultPopupSize.HeightPercent}

// PopupOpenFlag asks a fitted popup's command to size its popup to what it
// shows and open it, given the session and client the key was pressed in.
// PopupFittedFlag tells the branches popup it opened that the popup fits its box.
const (
	PopupOpenFlag   = "--open"
	PopupFittedFlag = "--fitted"
)

// waitingPopupBinding renders a popup whose command waits for a keypress itself, so
// it always closes on exit.
func waitingPopupBinding(key string, command []string) string {
	return popupBinding(key, prLinkPopup, closeAlways, command)
}

// fittedPopupBinding renders the conf line of a key whose popup fits what it
// shows. display-popup cannot size itself to that, so run-shell starts command
// with PopupOpenFlag, which opens a popup sized to it and clamped to the
// client, since tmux refuses a popup bigger than it. A command no hook quoting
// survives gets the shared popup size.
func fittedPopupBinding(key string, command []string) string {
	open, ok := hookWords(append(slices.Clone(command), PopupOpenFlag))
	if !ok {
		return waitingPopupBinding(key, command)
	}
	return fmt.Sprintf(`bind -n %s if -F '%s' { %s }`, quoteKey(key), sessionMatch(taskGlob), openFittedPopup(open))
}

// openFittedPopup is the run-shell step that starts open, the hook words of a
// command with PopupOpenFlag, with the session and client the key was pressed in.
func openFittedPopup(open string) string {
	return fmt.Sprintf(`run-shell -b '%s #{q:session_name} #{q:client_name} #{client_width} #{client_height}'`, open)
}

// PopupArgv is tmux's argv, after the program name, opening a width by height
// popup on client that runs command and closes when it exits. A borderless
// popup leaves its command to draw any box; width and height include a border.
func (c Client) PopupArgv(client string, width, height int, borderless bool, command []string) []string {
	argv := []string{"-L", c.Socket, "-f", c.ConfPath, "display-popup", "-c", client}
	if borderless {
		argv = append(argv, "-B")
	}
	return slices.Concat(argv, []string{"-E", "-w", strconv.Itoa(width), "-h", strconv.Itoa(height)}, command)
}
