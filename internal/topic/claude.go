package topic

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"strings"
	"time"

	"github.com/petersng/bosun/internal/agent"
)

// maxRequests and maxRequestLen bound the context a check sends: the user's
// latest few requests, each cut short.
const (
	maxRequests   = 5
	maxRequestLen = 500
)

// claudeRequests returns the user's latest requests, oldest first, from the
// worktree's transcript written closest to activity, since a second claude in
// the same worktree keeps its own transcript beside it.
func claudeRequests(claudeDir, worktree string, activity time.Time) []string {
	file := closestTranscript(agent.ClaudeTranscripts(claudeDir, worktree), activity)
	if file == "" {
		return nil
	}
	f, err := os.Open(file)
	if err != nil {
		return nil
	}
	defer f.Close() //nolint:errcheck // read only
	info, err := f.Stat()
	if err != nil {
		return nil
	}
	// Read only the tail, widening it until it holds enough requests: a
	// transcript grows by every tool result and can run to tens of MB.
	for window := int64(tailWindow); ; window *= 4 {
		requests := requestsFrom(f, max(0, info.Size()-window))
		if len(requests) >= maxRequests || window >= info.Size() {
			return requests[max(0, len(requests)-maxRequests):]
		}
	}
}

// tailWindow is the first stretch of a transcript's end claudeRequests reads.
const tailWindow = 1 << 20

// requestsFrom reads every user request in f from offset on, skipping the
// partial line an offset inside the file lands in.
func requestsFrom(f *os.File, offset int64) []string {
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil
	}
	var requests []string
	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	if offset > 0 {
		scan.Scan()
	}
	for scan.Scan() {
		if text := userRequest(scan.Bytes()); text != "" {
			requests = append(requests, text)
		}
	}
	return requests
}

// closestTranscript is the file of matches written closest to at, or the
// newest one for a zero at; "" when there is none.
func closestTranscript(matches []string, at time.Time) string {
	var best string
	var bestMod time.Time
	for _, m := range matches {
		info, err := os.Stat(m)
		if err != nil {
			continue
		}
		mod := info.ModTime()
		if best == "" || (at.IsZero() && mod.After(bestMod)) || (!at.IsZero() && distance(mod, at) < distance(bestMod, at)) {
			best, bestMod = m, mod
		}
	}
	return best
}

// distance is the absolute time between a and b.
func distance(a, b time.Time) time.Duration {
	if d := a.Sub(b); d > 0 {
		return d
	}
	return b.Sub(a)
}

// userRequest is the text of one transcript line that the user typed, or ""
// for anything else: tool results, injected context, and slash-command
// wrappers, all of which start with a tag.
func userRequest(line []byte) string {
	var entry struct {
		Type    string `json:"type"`
		IsMeta  bool   `json:"isMeta"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &entry) != nil || entry.Type != "user" || entry.IsMeta {
		return ""
	}
	var text string
	if json.Unmarshal(entry.Message.Content, &text) != nil {
		var blocks []struct{ Type, Text string }
		if json.Unmarshal(entry.Message.Content, &blocks) != nil {
			return ""
		}
		for _, b := range blocks {
			if b.Type == "text" {
				text += b.Text
			}
		}
	}
	text = strings.Join(strings.Fields(text), " ")
	if text == "" || strings.HasPrefix(text, "<") {
		return ""
	}
	if runes := []rune(text); len(runes) > maxRequestLen {
		text = string(runes[:maxRequestLen]) + "…"
	}
	return text
}
