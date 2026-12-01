package task

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/paths"
)

// HistoryFileName is the branch history file's name within a task directory.
const HistoryFileName = "history.json"

const historyVersion = 1

// History records the branches a task has worked on and their PRs.
type History struct {
	Version  int           `json:"version"`
	Branches []BranchEntry `json:"branches"`
}

// BranchEntry is one branch a task has been on, with the PRs seen for it.
type BranchEntry struct {
	Name      string       `json:"name"`
	FirstSeen time.Time    `json:"first_seen"`
	LastSeen  time.Time    `json:"last_seen"`
	PRs       []RecordedPR `json:"prs"`
}

// RecordedPR is a PR as last seen, kept so merged and closed ones are not
// fetched again.
type RecordedPR struct {
	Repo          string     `json:"repo"`
	NameWithOwner string     `json:"name_with_owner"`
	Number        int        `json:"number"`
	URL           string     `json:"url"`
	Title         string     `json:"title"`
	State         gh.PRState `json:"state"`
}

// RecordedPRFrom is pr as recorded for repo, ok false when its URL is not a
// pull request's.
func RecordedPRFrom(repo string, pr gh.PR) (RecordedPR, bool) {
	nameWithOwner, _, ok := gh.ParsePRURL(pr.URL)
	return RecordedPR{
		Repo: repo, NameWithOwner: nameWithOwner, Number: pr.Number,
		URL: pr.URL, Title: pr.Title, State: pr.State,
	}, ok
}

// ReadHistory loads dir's history. A missing, unreadable, unparsable or newer
// file yields a history of only f's branch, which every result includes.
func ReadHistory(dir string, f *File) History {
	h, _ := readHistory(dir, f)
	return h
}

// readHistory is ReadHistory, also reporting whether the file on disk was
// written by a newer version, which must not be overwritten.
func readHistory(dir string, f *File) (h History, newer bool) {
	h = History{Version: historyVersion}
	if data, err := os.ReadFile(filepath.Join(dir, HistoryFileName)); err == nil {
		var read History
		if json.Unmarshal(data, &read) == nil {
			if newer = read.Version > historyVersion; !newer {
				h = read
				h.Version = historyVersion
			}
		}
	}
	if f.Branch != "" && h.entry(f.Branch) == nil {
		h.Branches = append(h.Branches, BranchEntry{Name: f.Branch})
	}
	return h, newer
}

// UpdateHistory re-reads dir's history, applies mutate and writes it back
// under the task directory lock, only when mutate reports a change. A file
// from a newer version is returned as read and never overwritten.
func UpdateHistory(dir string, f *File, mutate func(*History) bool) (History, error) {
	defer paths.LockDir(dir)()

	h, newer := readHistory(dir, f)
	if newer || !mutate(&h) {
		return h, nil
	}
	data, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return h, err
	}
	data = append(data, '\n')
	if err := paths.WriteAtomic(filepath.Join(dir, HistoryFileName), data, 0o600); err != nil {
		return h, fmt.Errorf("writing %s: %w", HistoryFileName, err)
	}
	return h, nil
}

// entry returns the named branch's entry, or nil.
func (h *History) entry(name string) *BranchEntry {
	for i := range h.Branches {
		if h.Branches[i].Name == name {
			return &h.Branches[i]
		}
	}
	return nil
}

// PR returns the PR numbered number of nameWithOwner recorded under branch.
func (h History) PR(branch, nameWithOwner string, number int) (RecordedPR, bool) {
	if e := h.entry(branch); e != nil {
		for _, p := range e.PRs {
			if p.NameWithOwner == nameWithOwner && p.Number == number {
				return p, true
			}
		}
	}
	return RecordedPR{}, false
}

// Holds reports whether h already records pr under branch. Such a PR stays
// the branch's even once its head is past the local tip, as after a push
// from elsewhere or a commit GitHub added.
func (h History) Holds(branch string, pr gh.PR) bool {
	nameWithOwner, _, ok := gh.ParsePRURL(pr.URL)
	if !ok {
		return false
	}
	_, held := h.PR(branch, nameWithOwner, pr.Number)
	return held
}

// Touch adds branch or bumps its LastSeen, reporting whether anything changed.
func (h *History) Touch(branch string, now time.Time) bool {
	if branch == "" {
		return false
	}
	e := h.entry(branch)
	if e == nil {
		h.Branches = append(h.Branches, BranchEntry{Name: branch, FirstSeen: now, LastSeen: now})
		return true
	}
	changed := false
	if e.FirstSeen.IsZero() {
		e.FirstSeen, changed = now, true
	}
	if e.LastSeen.Before(now) {
		e.LastSeen, changed = now, true
	}
	return changed
}

// Rename renames from's entry to to, merging into to's entry if both exist.
func (h *History) Rename(from, to string) bool {
	src := h.entry(from)
	if src == nil || from == to {
		return false
	}
	dst := h.entry(to)
	if dst == nil {
		src.Name = to
		return true
	}
	if !src.FirstSeen.IsZero() && (dst.FirstSeen.IsZero() || src.FirstSeen.Before(dst.FirstSeen)) {
		dst.FirstSeen = src.FirstSeen
	}
	if src.LastSeen.After(dst.LastSeen) {
		dst.LastSeen = src.LastSeen
	}
	for _, pr := range src.PRs {
		dst.addPR(pr)
	}
	h.Branches = slices.DeleteFunc(h.Branches, func(e BranchEntry) bool { return e.Name == from })
	return true
}

// addPR stores pr, replacing the same repo and number, and reports whether
// anything changed.
func (e *BranchEntry) addPR(pr RecordedPR) bool {
	i := slices.IndexFunc(e.PRs, func(p RecordedPR) bool {
		return p.NameWithOwner == pr.NameWithOwner && p.Number == pr.Number
	})
	switch {
	case i < 0:
		e.PRs = append(e.PRs, pr)
		return true
	case e.PRs[i] != pr:
		e.PRs[i] = pr
		return true
	}
	return false
}

// RecordPR stores pr under branch, adding the branch if missing. It reports a
// change only for a new branch or a new or changed PR, so repeated polls of an
// unchanged PR cause no write.
func (h *History) RecordPR(branch string, pr RecordedPR, now time.Time) bool {
	if branch == "" {
		return false
	}
	if e := h.entry(branch); e != nil {
		return e.addPR(pr)
	}
	h.Touch(branch, now)
	h.entry(branch).addPR(pr)
	return true
}

// Ordered returns the branches with current first, then newest LastSeen first,
// ties by name.
func (h History) Ordered(current string) []BranchEntry {
	out := slices.Clone(h.Branches)
	slices.SortFunc(out, func(a, b BranchEntry) int {
		if (a.Name == current) != (b.Name == current) {
			if a.Name == current {
				return -1
			}
			return 1
		}
		if c := b.LastSeen.Compare(a.LastSeen); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

// Others counts the branches other than current.
func (h History) Others(current string) int {
	n := 0
	for _, e := range h.Branches {
		if e.Name != current {
			n++
		}
	}
	return n
}
