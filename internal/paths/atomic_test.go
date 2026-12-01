package paths

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWriteAtomicWritesTheContentAndMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "task.json")
	want := []byte(`{"slug":"email-notifications"}`)
	if err := WriteAtomic(path, want, 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("content = %q, want %q", got, want)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want -rw-------", info.Mode().Perm())
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("directory holds %d entries, want only task.json: the staging file was left behind", len(entries))
	}
}

// A reader never sees a torn atomic write; the two same-length payloads share no byte.
func TestWriteAtomicIsNeverSeenTorn(t *testing.T) {
	const size, rounds = 1 << 18, 200
	first := bytes.Repeat([]byte("a"), size)
	second := bytes.Repeat([]byte("b"), size)
	path := filepath.Join(t.TempDir(), "task.json")
	if err := WriteAtomic(path, first, 0o600); err != nil {
		t.Fatal(err)
	}

	stop := make(chan struct{})
	var writer sync.WaitGroup
	writer.Add(1)
	go func() {
		defer writer.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			payload := first
			if i%2 == 1 {
				payload = second
			}
			if err := WriteAtomic(path, payload, 0o600); err != nil {
				t.Errorf("WriteAtomic: %v", err)
				return
			}
		}
	}()
	defer func() {
		close(stop)
		writer.Wait()
	}()

	for reads := 0; reads < rounds; reads++ {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %d: %v: the path must name a complete file at every instant", reads, err)
		}
		if !bytes.Equal(got, first) && !bytes.Equal(got, second) {
			t.Fatalf("read %d saw %d of %d bytes: a partially written file was visible to a reader", reads, len(got), size)
		}
	}
}

// A failed atomic write into an unwritable directory leaves the previous content intact.
func TestWriteAtomicFailureLeavesThePreviousContentIntact(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "task.json")
	previous := []byte(`{"slug":"email-notifications"}`)
	if err := WriteAtomic(path, previous, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })

	if err := WriteAtomic(path, []byte(`{"slug":"clobbered"}`), 0o600); err == nil {
		t.Error("WriteAtomic reported success in a directory it cannot create a file in: the new content went straight onto the live file")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, previous) {
		t.Errorf("task.json = %q, want the previous content %q: the previous state must survive a write that cannot complete", got, previous)
	}
}

// LockDir serializes holders in one process, since flock excludes per descriptor and
// goroutines each open their own.
func TestLockDirSerializesHolders(t *testing.T) {
	dir := t.TempDir()
	var inside, peak atomic.Int32

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock := LockDir(dir)
			defer unlock()
			if n := inside.Add(1); n > peak.Load() {
				peak.Store(n)
			}
			time.Sleep(5 * time.Millisecond)
			inside.Add(-1)
		}()
	}
	wg.Wait()

	if got := peak.Load(); got != 1 {
		t.Errorf("%d holders were inside the lock at once, want 1", got)
	}
}

// LockDir on an unopenable directory degrades to a no-op release, not a panic.
func TestLockDirDegradesForAnUnopenableDirectory(t *testing.T) {
	LockDir(filepath.Join(t.TempDir(), "does-not-exist"))()
}

// A second taker is told the lock is held, without error, and leaves the recorded
// pid alone.
func TestTryLockLetsOneHolderHoldIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upload.lock")
	if err := os.WriteFile(path, []byte("42"), 0o600); err != nil {
		t.Fatal(err)
	}

	first, held, err := TryLock(path)
	if err != nil || !held {
		t.Fatalf("first take: held = %v, err = %v, want it held", held, err)
	}
	defer first.Close()
	if raw, _ := os.ReadFile(path); string(raw) != "42" {
		t.Errorf("lock holds %q, want the recorded pid kept", raw)
	}

	second, held, err := TryLock(path)
	if err != nil || held || second != nil {
		t.Errorf("second take: file = %v, held = %v, err = %v, want not held and no error", second, held, err)
	}
}
