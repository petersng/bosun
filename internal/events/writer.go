// Package events appends Bosun's history to a JSONL file for bosun log and
// ls --history. seq is per file, read back from the log under a directory lock
// so concurrent processes never reuse a number.
package events

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/petersng/bosun/internal/paths"
)

// Event names.
const (
	TaskCreated      = "task_created"
	SetupFailed      = "setup_failed"
	AgentStarted     = "agent_started"
	AgentStopped     = "agent_stopped"
	PromptSendFailed = "prompt_send_failed"
	PROpened         = "pr_opened"
	TaskRemoved      = "task_removed"
)

// maxFreeText caps prompt and command strings, in JSON-escaped bytes, so a
// record stays well under the 4KB that keeps an O_APPEND write atomic.
const maxFreeText = 512

// Event is one record; optional fields are omitempty.
type Event struct {
	TS    time.Time `json:"ts"`
	Seq   int64     `json:"seq"`
	Event string    `json:"event"`
	Slug  string    `json:"slug"`

	Workspace        string   `json:"workspace,omitempty"`
	Branch           string   `json:"branch,omitempty"`
	Base             string   `json:"base,omitempty"`
	Repo             string   `json:"repo,omitempty"`
	Agent            string   `json:"agent,omitempty"`
	Session          string   `json:"session,omitempty"`
	Cmd              string   `json:"cmd,omitempty"`
	Prompt           string   `json:"prompt,omitempty"`
	Reason           string   `json:"reason,omitempty"`
	URL              string   `json:"url,omitempty"`
	Waited           string   `json:"waited,omitempty"`
	Repos            []string `json:"repos,omitempty"`
	Exit             int      `json:"exit,omitempty"`
	Number           int      `json:"number,omitempty"`
	WorktreesRemoved int      `json:"worktrees_removed,omitempty"`
	BranchKept       bool     `json:"branch_kept,omitempty"`
}

// Writer appends events, safe across goroutines and processes: seq is claimed
// under the directory lock and each record is one sub-4KB O_APPEND write.
type Writer struct {
	path      string
	maxBytes  int64
	now       func() time.Time
	ErrorSink io.Writer // where write failures are reported, may be nil

	mu sync.Mutex // serializes this process's appends even where the lock degrades
}

// New returns a Writer that rotates path past maxBytes and stamps events with
// now. Every append reads seq back from the log.
func New(path string, maxBytes int64, now func() time.Time) *Writer {
	return &Writer{path: path, maxBytes: maxBytes, now: now}
}

// Log appends one event, never failing: history is not worth failing over.
func (w *Writer) Log(e Event) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if e.TS.IsZero() {
		e.TS = w.now().UTC()
	}
	e.Cmd = truncate(e.Cmd)
	e.Prompt = truncate(e.Prompt)

	if err := w.append(e); err != nil && w.ErrorSink != nil {
		fmt.Fprintf(w.ErrorSink, "bosun: writing event log: %v\n", err)
	}
}

func (w *Writer) append(e Event) error {
	dir := filepath.Dir(w.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Held across reading and appending seq to keep it unique. It locks the
	// directory since rotation renames the log under an open descriptor.
	unlock := paths.LockDir(dir)
	defer unlock()

	w.rotateIfNeeded()
	e.Seq = w.nextSeq()

	f, err := os.OpenFile(w.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	// json.Encoder issues one Write per Encode, so this is one append syscall.
	if err := json.NewEncoder(f).Encode(e); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// nextSeq numbers the record about to be appended, falling back to the
// rotated generation while the current file is still empty after a rotation.
func (w *Writer) nextSeq() int64 {
	seq := lastSeqInFile(w.path)
	if seq == 0 {
		seq = lastSeqInFile(paths.RotatedEvents(w.path))
	}
	return seq + 1
}

// rotateIfNeeded renames the log once past the limit. The caller holds the
// directory lock, so the size cannot go stale under another rotation.
func (w *Writer) rotateIfNeeded() {
	info, err := os.Stat(w.path)
	if err != nil || info.Size() <= w.maxBytes {
		return
	}
	_ = os.Rename(w.path, paths.RotatedEvents(w.path))
}

// lastSeqInFile returns the seq of path's last complete JSON Event, or 0 when
// there is none, tolerating truncated or malformed lines.
func lastSeqInFile(path string) int64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close() //nolint:errcheck // read only

	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return 0
	}

	// Any event is well under 4KB, so the last 8KB holds a complete one.
	readSize := min(8192, info.Size())
	tail := make([]byte, readSize)
	_, err = f.ReadAt(tail, info.Size()-readSize)
	if err != nil {
		return 0
	}

	// Work backwards a line at a time; a malformed or truncated line is
	// skipped in favour of the one before it.
	for len(tail) > 0 {
		start := bytes.LastIndexByte(tail, '\n') + 1
		line := bytes.TrimSpace(tail[start:])
		tail = tail[:max(start-1, 0)]

		var e Event
		if err := json.Unmarshal(line, &e); err == nil && e.Seq > 0 {
			return e.Seq
		}
	}

	return 0
}

// truncate keeps the longest rune-aligned prefix whose JSON form fits
// maxFreeText, marking the cut.
func truncate(s string) string {
	if encodedLen(s) <= maxFreeText {
		return s
	}
	const ellipsis = "..."
	budget, cut := maxFreeText-len(ellipsis), 0
	for i := range s {
		if encodedLen(s[:i]) > budget {
			break
		}
		cut = i
	}
	return s[:cut] + ellipsis
}

// encodedLen is s's JSON-escaped byte length, quotes excluded, measured with
// the same encoder that writes the record.
func encodedLen(s string) int {
	b, err := json.Marshal(s)
	if err != nil {
		return len(s)
	}
	return len(b) - 2
}
