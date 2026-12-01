// Package history reconstructs each task's lifetime from the event log
// internal/events appends to. bosun log and bosun ls --history are the
// only readers, so a bad line is tolerated and counted, never fatal.
package history

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"time"

	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/paths"
)

// Entry is one decoded line of the event log. Raw keeps the exact bytes so a
// field from a newer bosun survives re-emission.
type Entry struct {
	events.Event
	Raw []byte
}

// Record is one task's reconstructed lifetime: a task_created paired with
// the task_removed that closed it. Created and Removed are the zero time
// when never in view; Duration clamps at zero rather than going negative.
type Record struct {
	Slug      string
	Workspace string
	Branch    string
	Agent     string
	Created   time.Time
	Removed   time.Time
	Duration  time.Duration

	SetupFailed bool
	PRs         []int
}

// NoLimit tells Read to return every entry; a limit of 0 returns none.
const NoLimit = -1

// Read decodes the event log, rotated generation first, in written order. A
// missing file reads as empty; a malformed line is skipped and counted.
func Read(p paths.Paths, limit int) ([]Entry, int, error) {
	var entries []Entry
	var malformed int

	for _, path := range []string{p.EventsRotated, p.Events} {
		lines, bad, err := readLog(path)
		if err != nil {
			return nil, 0, err
		}
		entries = append(entries, lines...)
		malformed += bad
	}

	if limit >= 0 && len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	return entries, malformed, nil
}

// readLog decodes one file line by line. bufio.Reader, unlike Scanner, never
// fails on an oversized line and still yields a final unterminated one.
func readLog(path string) ([]Entry, int, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	defer f.Close() //nolint:errcheck // read only

	var entries []Entry
	var malformed int
	r := bufio.NewReader(f)
	for {
		line, readErr := r.ReadBytes('\n')
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			var e events.Event
			if err := json.Unmarshal(trimmed, &e); err != nil {
				malformed++
			} else {
				raw := make([]byte, len(trimmed))
				copy(raw, trimmed)
				entries = append(entries, Entry{Event: e, Raw: raw})
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return nil, 0, readErr
		}
	}
	return entries, malformed, nil
}

// Tasks pairs each task_created with the task_removed that closes it, in read
// order rather than by Seq, since Seq restarts at 1 in each rotated file.
func Tasks(entries []Entry) []Record {
	open := map[string]*Record{}
	// One Record per lifetime, ordered by first event. A retry with no removal
	// between replaces in place.
	var records []*Record

	ensureOpen := func(slug string) *Record {
		r, ok := open[slug]
		if !ok {
			r = &Record{Slug: slug}
			open[slug] = r
			records = append(records, r)
		}
		return r
	}

	for _, e := range entries {
		switch e.Event.Event {
		case events.TaskCreated:
			r := ensureOpen(e.Slug)
			r.Workspace, r.Branch, r.Agent, r.Created = e.Workspace, e.Branch, e.Agent, e.TS
			r.SetupFailed = false
			r.PRs = nil

		case events.TaskRemoved:
			r, existed := open[e.Slug]
			if existed {
				// Closing here makes the slug's next creation a new lifetime.
				delete(open, e.Slug)
			} else {
				r = &Record{Slug: e.Slug}
				records = append(records, r)
			}
			r.Removed = e.TS
			if !r.Created.IsZero() {
				if d := r.Removed.Sub(r.Created); d > 0 {
					r.Duration = d
				}
			}

		case events.SetupFailed:
			ensureOpen(e.Slug).SetupFailed = true

		case events.PROpened:
			r := ensureOpen(e.Slug)
			r.PRs = append(r.PRs, e.Number)
		}
	}

	out := make([]Record, len(records))
	for i, r := range records {
		out[i] = *r
	}
	return out
}
