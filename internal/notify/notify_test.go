package notify

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

var epoch = time.Date(2026, 9, 17, 10, 0, 0, 0, time.UTC)

func TestRecordCreatesTheMarkerAtTheGivenTime(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "bell")
	recorded, err := Record(dir, "sturdy-badger-0917", epoch, 5*time.Second)
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if !recorded {
		t.Error("Record = false, want true for the first bell")
	}
	pending, err := Pending(dir)
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	at, ok := pending["sturdy-badger-0917"]
	if !ok {
		t.Fatalf("Pending = %v, want the recorded slug", pending)
	}
	if !at.At.Equal(epoch) {
		t.Errorf("marker time = %v, want the time Record was given (%v)", at, epoch)
	}
}

// A bell inside the cooldown must also leave the marker's time alone.
func TestRecordDropsABellInsideTheCooldown(t *testing.T) {
	dir := t.TempDir()
	if _, err := Record(dir, "task", epoch, 5*time.Second); err != nil {
		t.Fatalf("first Record: %v", err)
	}
	recorded, err := Record(dir, "task", epoch.Add(4*time.Second), 5*time.Second)
	if err != nil {
		t.Fatalf("second Record: %v", err)
	}
	if recorded {
		t.Error("Record = true inside the cooldown, want false")
	}
	pending, _ := Pending(dir)
	if at := pending["task"]; !at.At.Equal(epoch) {
		t.Errorf("marker time = %v, want the first bell's time (%v) left alone", at, epoch)
	}
}

func TestRecordTakesABellPastTheCooldown(t *testing.T) {
	dir := t.TempDir()
	if _, err := Record(dir, "task", epoch, 5*time.Second); err != nil {
		t.Fatalf("first Record: %v", err)
	}
	later := epoch.Add(6 * time.Second)
	recorded, err := Record(dir, "task", later, 5*time.Second)
	if err != nil {
		t.Fatalf("second Record: %v", err)
	}
	if !recorded {
		t.Error("Record = false past the cooldown, want true")
	}
	pending, _ := Pending(dir)
	if at := pending["task"]; !at.At.Equal(later) {
		t.Errorf("marker time = %v, want the second bell's time (%v)", at, later)
	}
}

func TestZeroCooldownRecordsEveryBell(t *testing.T) {
	dir := t.TempDir()
	if _, err := Record(dir, "task", epoch, 0); err != nil {
		t.Fatalf("first Record: %v", err)
	}
	recorded, err := Record(dir, "task", epoch, 0)
	if err != nil {
		t.Fatalf("second Record: %v", err)
	}
	if !recorded {
		t.Error("Record = false with no cooldown, want every bell recorded")
	}
}

func TestSeenClearsTheMarkerAndForgivesAMissingOne(t *testing.T) {
	dir := t.TempDir()
	if _, err := Record(dir, "task", epoch, 0); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if err := Seen(dir, "task"); err != nil {
		t.Fatalf("Seen: %v", err)
	}
	if pending, _ := Pending(dir); len(pending) != 0 {
		t.Errorf("Pending = %v after Seen, want none", pending)
	}
	if err := Seen(dir, "task"); err != nil {
		t.Errorf("second Seen = %v, want nil: an absent marker is already seen", err)
	}
}

func TestMarkerRefusesASlugThatLeavesTheDirectory(t *testing.T) {
	dir := t.TempDir()
	for _, slug := range []string{"..", ".", "", "a/b"} {
		if _, err := Record(dir, slug, epoch, 0); err == nil {
			t.Errorf("Record(%q) = nil error, want a refusal", slug)
		}
		if err := Seen(dir, slug); err == nil {
			t.Errorf("Seen(%q) = nil error, want a refusal", slug)
		}
	}
}

func TestPendingIsEmptyWithNoDirectory(t *testing.T) {
	pending, err := Pending(filepath.Join(t.TempDir(), "never-written"))
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	if len(pending) != 0 {
		t.Errorf("Pending = %v, want none", pending)
	}
}

func TestPendingSkipsDirectories(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "subdir"), 0o700); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if _, err := Record(dir, "task", epoch, 0); err != nil {
		t.Fatalf("Record: %v", err)
	}
	pending, _ := Pending(dir)
	if _, ok := pending["subdir"]; ok {
		t.Errorf("Pending = %v, want no directory entry", pending)
	}
	if len(pending) != 1 {
		t.Errorf("Pending = %v, want the one marker", pending)
	}
}

func TestRingWritesWhatItIsGiven(t *testing.T) {
	var buf shortWriter
	Ring(&buf, Bell)
	if buf.written != Bell {
		t.Errorf("Ring wrote %q, want %q", buf.written, Bell)
	}
}

func TestNotificationNamesOneTask(t *testing.T) {
	got := Notification([]string{"socket reconnect"})
	if want := "\x1b]9;bosun: socket reconnect wants attention\x1b\\"; got != want {
		t.Errorf("Notification = %q, want %q", got, want)
	}
}

func TestNotificationCountsSeveralTasks(t *testing.T) {
	got := Notification([]string{"alpha", "bravo"})
	if want := "\x1b]9;bosun: 2 tasks want attention\x1b\\"; got != want {
		t.Errorf("Notification = %q, want %q", got, want)
	}
}

func TestNotificationDropsControlCharacters(t *testing.T) {
	got := Notification([]string{"evil\x1b]0;x\x07"})
	if want := "\x1b]9;bosun: evil]0;x wants attention\x1b\\"; got != want {
		t.Errorf("Notification = %q, want %q", got, want)
	}
}

func TestNotificationDropsFormatCharacters(t *testing.T) {
	got := Notification([]string{"fix\u202egnp.exe\u200b\tnow"})
	if want := "\x1b]9;bosun: fixgnp.exenow wants attention\x1b\\"; got != want {
		t.Errorf("Notification = %q, want %q", got, want)
	}
}

func TestAlertRingsThenNotifies(t *testing.T) {
	names := []string{"alpha"}
	if got, want := Alert(names), Bell+Notification(names); got != want {
		t.Errorf("Alert = %q, want %q", got, want)
	}
}

type shortWriter struct{ written string }

func (w *shortWriter) Write(p []byte) (int, error) {
	w.written += string(p)
	return len(p), nil
}

// A fifo with no reader gives the same ENXIO refusal as a vanished tty.
func TestRingTTYDoesNotBlockWithNoReader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- RingTTY(path, Bell) }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("RingTTY = nil error with nobody reading, want a refusal")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RingTTY blocked with nobody reading")
	}
}

func TestRingTTYReachesTheTerminal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}
	read := make(chan string, 1)
	go func() {
		f, err := os.Open(path)
		if err != nil {
			read <- ""
			return
		}
		defer f.Close()
		buf := make([]byte, 1)
		n, _ := f.Read(buf)
		read <- string(buf[:n])
	}()
	// Retry until the reader's open lands, or the non-blocking open refuses.
	var err error
	for range 50 {
		if err = RingTTY(path, Bell); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("RingTTY never reached the reader: %v", err)
	}
	if got := <-read; got != Bell {
		t.Errorf("reader saw %q, want the bell byte %q", got, Bell)
	}
}

func TestRecordTakesABellWhoseMarkerIsInTheFuture(t *testing.T) {
	dir := t.TempDir()
	if _, err := Record(dir, "task", epoch.Add(time.Hour), 5*time.Second); err != nil {
		t.Fatalf("first Record: %v", err)
	}
	recorded, err := Record(dir, "task", epoch, 5*time.Second)
	if err != nil {
		t.Fatalf("second Record: %v", err)
	}
	if !recorded {
		t.Error("Record = false against a marker stamped in the future, want true")
	}
	pending, _ := Pending(dir)
	if at := pending["task"]; !at.At.Equal(epoch) {
		t.Errorf("marker time = %v, want the bell's own time %v", at, epoch)
	}
}

func TestRingSurvivesAWriterThatFails(t *testing.T) {
	Ring(failingWriter{}, Bell) // must not panic
}

type failingWriter struct{}

func (failingWriter) Write(p []byte) (int, error) { return 0, errors.New("terminal went away") }

func TestWritableCreatesTheDirectoryAndLeavesNoProbeBehind(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "bell")
	if err := Writable(dir); err != nil {
		t.Fatalf("Writable: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("directory holds %v, want the probe removed", entries)
	}
}

func TestWritableReportsADirectoryItCannotWrite(t *testing.T) {
	locked := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(locked, 0); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if err := Writable(filepath.Join(locked, "bell")); err == nil {
		t.Error("Writable = nil error under an unwritable parent, want a failure")
	}
}

func TestPendingSkipsDotNames(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, probeName), nil, 0o600); err != nil {
		t.Fatalf("writing the probe: %v", err)
	}
	pending, err := Pending(dir)
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	if len(pending) != 0 {
		t.Errorf("Pending = %v, want no dot name read as a slug", pending)
	}
}

func TestFlagIsPendingAndFlagged(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "bell")
	if err := Flag(dir, "task", epoch); err != nil {
		t.Fatalf("Flag: %v", err)
	}
	pending, _ := Pending(dir)
	if got := pending["task"]; !got.Flagged || !got.At.Equal(epoch) {
		t.Errorf("marker = %+v, want flagged at %v", got, epoch)
	}
}

// A bell after a flag must read as a bell again, so the dashboard rings for it.
func TestABellReplacesAFlag(t *testing.T) {
	dir := t.TempDir()
	if err := Flag(dir, "task", epoch); err != nil {
		t.Fatalf("Flag: %v", err)
	}
	later := epoch.Add(time.Minute)
	if _, err := Record(dir, "task", later, 5*time.Second); err != nil {
		t.Fatalf("Record: %v", err)
	}
	pending, _ := Pending(dir)
	if got := pending["task"]; got.Flagged || !got.At.Equal(later) {
		t.Errorf("marker = %+v, want an unflagged bell at %v", got, later)
	}
}
