package preview

import (
	"fmt"
	"io"
	"os"
	"slices"
	"syscall"

	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/xexec"
)

// RelayCommand is the hidden subcommand pipe-pane runs to carry a pane's output into
// a Stream: bosun preview-relay <fifo>.
const RelayCommand = "preview-relay"

// Relay copies in to the fifo at fifoPath with plain reads and writes until either side
// closes. Never splice: uutils cat splices tmux's socket in, stalling every reader.
func Relay(in io.Reader, fifoPath string) error {
	// Non-blocking so the open fails at once if the Stream closed its end; writes then
	// block so a full fifo waits for the Stream to drain.
	fd, err := syscall.Open(fifoPath, syscall.O_WRONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("opening %s: %w", fifoPath, err)
	}
	if err := syscall.SetNonblock(fd, false); err != nil {
		_ = syscall.Close(fd)
		return fmt.Errorf("opening %s: %w", fifoPath, err)
	}
	out := os.NewFile(uintptr(fd), fifoPath)
	defer out.Close() //nolint:errcheck // unbuffered fifo, nothing left to flush

	buf := make([]byte, pipeReadSize)
	for {
		n, err := in.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// relayCommand is the pipe-pane command running relay with fifoPath last, every word
// shell-quoted since TMPDIR or the install path may hold a space or quote.
func relayCommand(relay []string, fifoPath string) string {
	return tmux.Escape("exec " + xexec.QuoteWords(append(slices.Clone(relay), fifoPath)...))
}
