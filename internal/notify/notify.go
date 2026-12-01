// Package notify tells the user a task wants attention. A tmux hook runs
// bosun notify, which records a marker for the dashboard, rings attached
// terminals and runs the user's notifier, since only tmux is always running.
package notify

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/petersng/bosun/internal/paths"
)

// Command is the hidden subcommand the conf's alert-bell hook runs.
const Command = "notify"

// Bell is the byte a terminal rings, or flashes, on.
const Bell = "\a"

// OSC 9 opens a desktop notification and ST closes it.
const (
	osc9 = "\x1b]9;"
	st   = "\x1b\\"
)

// Notification is an OSC 9 notification naming one task or counting several.
// It travels to the user's own terminal over SSH, which notify_command cannot.
// The "bosun: " prefix keeps it from reading as a ConEmu OSC 9;n command.
func Notification(names []string) string {
	message := fmt.Sprintf("%d tasks want attention", len(names))
	if len(names) == 1 {
		message = names[0] + " wants attention"
	}
	// Keeping only printable runes stops a name ending the notification early,
	// writing an escape of its own, or reordering text with a bidi override.
	return osc9 + "bosun: " + paths.DropUnprintable(message) + st
}

// Alert is the bell followed by the notification, for a terminal tmux did not ring.
func Alert(names []string) string {
	return Bell + Notification(names)
}

// flagContent fills a marker the user set, which a bell's empty marker never holds.
const flagContent = "flag\n"

// Marker is one task's pending attention.
type Marker struct {
	// At is when the marker was last written.
	At time.Time
	// Flagged is a marker the user set to come back to, which never rings.
	Flagged bool
}

// Record marks slug as wanting attention and reports whether this bell
// notifies. Bells inside cooldown of the last are dropped, mtime included, so a
// burst rings once. Cooldown zero records every bell.
func Record(dir, slug string, now time.Time, cooldown time.Duration) (bool, error) {
	path, err := markerPath(dir, slug)
	if err != nil {
		return false, err
	}
	// Only a past marker counts toward the cooldown; a future one, left by a
	// clock moved backwards, would mute the task for the whole skew.
	if info, statErr := os.Stat(path); statErr == nil {
		if age := now.Sub(info.ModTime()); age >= 0 && age < cooldown {
			return false, nil
		}
	}
	return true, writeMarker(dir, path, "", now)
}

// Flag marks slug as wanting attention without ringing, for a task the user
// looked at and wants to come back to.
func Flag(dir, slug string, now time.Time) error {
	path, err := markerPath(dir, slug)
	if err != nil {
		return err
	}
	return writeMarker(dir, path, flagContent, now)
}

// writeMarker replaces path's content in one rename, so a bell clears a flag
// and a poll never reads a flag half written as a bell. Its mtime is the
// marker's time, set from the caller's clock.
func writeMarker(dir, path, content string, now time.Time) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := paths.WriteAtomic(path, []byte(content), 0o600); err != nil {
		return err
	}
	return os.Chtimes(path, now, now)
}

// Pending maps each slug with a marker to it. A missing directory is no
// markers, not an error.
func Pending(dir string) (map[string]Marker, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]Marker{}, nil
		}
		return nil, err
	}
	pending := make(map[string]Marker, len(entries))
	for _, e := range entries {
		// A slug is never a dot name, so this skips doctor's write probe.
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue // removed between the listing and the stat
		}
		pending[e.Name()] = Marker{At: info.ModTime(), Flagged: info.Size() > 0}
	}
	return pending, nil
}

// Seen clears slug's marker once the user has plainly looked at the task. A
// missing marker is already seen.
func Seen(dir, slug string) error {
	path, err := markerPath(dir, slug)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// probeName is the file Writable creates and removes; Pending skips dot names.
const probeName = ".writable"

// Writable reports whether markers can be written, creating the directory.
// It is doctor's check, since the hook's own output is discarded.
func Writable(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	probe := filepath.Join(dir, probeName)
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		return err
	}
	return os.Remove(probe)
}

// markerPath is slug's marker file. The slug comes from a tmux session name,
// so it is validated as one path component.
func markerPath(dir, slug string) (string, error) {
	if err := paths.ValidateComponent(slug); err != nil {
		return "", err
	}
	return filepath.Join(dir, slug), nil
}

// Ring writes s to w in one write, ignoring a short one.
func Ring(w io.Writer, s string) {
	_, _ = io.WriteString(w, s)
}

// RingTTY writes s to a tmux client's tty, opened non-blocking so an undrained
// terminal cannot hang the tmux server the hook runs inside.
func RingTTY(path, s string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // a missed bell is harmless
	Ring(f, s)
	return nil
}
