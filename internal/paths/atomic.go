package paths

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// WriteAtomic writes data to path via a temp file renamed into place, so a
// reader never sees a torn write.
func WriteAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// LockDir takes an exclusive flock on dir until the returned func runs. It is
// per descriptor, so goroutines exclude each other like processes. Failure
// degrades to no lock, since callers only guard bookkeeping.
func LockDir(dir string) func() {
	d, err := os.Open(dir)
	if err != nil {
		return func() {}
	}
	if err := syscall.Flock(int(d.Fd()), syscall.LOCK_EX); err != nil {
		_ = d.Close()
		return func() {}
	}
	return func() { _ = d.Close() } // closing the descriptor releases the lock
}

// TryLock takes an exclusive flock on path, creating it, without waiting. held
// is false when another descriptor holds it. Closing f releases the lock.
func TryLock(path string) (f *os.File, held bool, err error) {
	f, err = os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return f, true, nil
}
