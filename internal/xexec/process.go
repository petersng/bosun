package xexec

import (
	"errors"
	"syscall"
)

// ProcessAlive reports whether pid exists, by kill(pid, 0). EPERM counts as
// alive, since the process exists but belongs to another user. A zombie
// also counts as alive.
func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
