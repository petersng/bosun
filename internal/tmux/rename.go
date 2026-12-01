package tmux

// renamePopup is the rename popup's size, small since it holds one prompt line.
var renamePopup = PopupSize{WidthPercent: 60, HeightPercent: 30}

// renameBinding renders the rename key's conf line. It closes on success, so a refused
// name stays on screen.
func renameBinding(key string, command []string) string {
	return popupBinding(key, renamePopup, closeOnSuccess, command)
}
