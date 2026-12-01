package command

import (
	"os"

	"github.com/mattn/go-isatty"
)

// IsTerminal reports whether stream is an interactive terminal.
// os.ModeCharDevice alone also matches /dev/null.
func IsTerminal(stream any) bool {
	f, ok := stream.(*os.File)
	if !ok {
		return false
	}
	return isatty.IsTerminal(f.Fd()) || isatty.IsCygwinTerminal(f.Fd())
}
