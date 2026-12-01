package tmux

import "strings"

// formatEscaper doubles every # and %, the characters tmux expands as a format
// and through strftime before a shell ever sees a command it runs.
var formatEscaper = strings.NewReplacer("#", "##", "%", "%%")

// Escape makes s reach a shell literally from a tmux command string, such as a
// pipe-pane command or a status line #() job.
func Escape(s string) string {
	return formatEscaper.Replace(s)
}
