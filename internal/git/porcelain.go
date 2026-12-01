package git

import (
	"context"
	"strconv"
	"strings"

	"github.com/petersng/bosun/internal/xexec"
)

// porcelainEntry is one `git status --porcelain=v1 -z` record: the index
// and worktree columns, and for a rename or copy the path it came from.
type porcelainEntry struct {
	x, y          byte
	path, oldPath string
}

// codes is the entry's staged and unstaged status letters, zero where it has none.
// Untracked (?) and conflicted (U) entries are unstaged only. Stat and Files both read
// through it, so their counts and lists cannot disagree.
func (e porcelainEntry) codes() (staged, unstaged byte) {
	switch {
	case e.x == '?' && e.y == '?':
		return 0, '?'
	case isUnmerged(e.x, e.y):
		return 0, 'U'
	}
	return changed(e.x), changed(e.y)
}

// changed is a porcelain column's letter, or zero for its unchanged space.
func changed(column byte) byte {
	if column == ' ' {
		return 0
	}
	return column
}

// statusEntries reads worktree's index and working tree state, the one status
// read Stat and Files share.
func statusEntries(ctx context.Context, r xexec.Runner, worktree string) ([]porcelainEntry, error) {
	out, err := runStatus(ctx, r, worktree)
	if err != nil {
		return nil, err
	}
	return parsePorcelainZ(out), nil
}

// branchStatus is statusEntries plus the `## ` branch header --branch adds,
// which carries the upstream and how far HEAD is ahead of it.
func branchStatus(ctx context.Context, r xexec.Runner, worktree string) (upstreamState, []porcelainEntry, error) {
	out, err := runStatus(ctx, r, worktree, "--branch")
	if err != nil {
		return upstreamState{}, nil, err
	}
	header, rest, _ := strings.Cut(string(out), "\x00")
	return parseBranchHeader(header), parsePorcelainZ([]byte(rest)), nil
}

// runStatus runs porcelain v1 -z status with --no-optional-locks, so a poll never holds
// index.lock against an agent's own commit.
func runStatus(ctx context.Context, r xexec.Runner, worktree string, flags ...string) ([]byte, error) {
	args := append(pollArgs("status", "--porcelain=v1", "-z", "--untracked-files=all"), flags...)
	return r(ctx, worktree, "git", args...)
}

// upstreamState is what a status branch header says about HEAD's upstream.
// Unknown means the header was not in a form git writes, so Ahead is unread.
type upstreamState struct {
	HasUpstream bool
	Ahead       int
	Unknown     bool
}

// parseBranchHeader reads a header like "## main...origin/main [ahead 2, behind 1]".
// Detached HEAD, no upstream, and [gone] all mean no upstream. Git refuses ".." and
// spaces in ref names, so the first "..." and " [" split it.
func parseBranchHeader(header string) upstreamState {
	h, ok := strings.CutPrefix(header, "## ")
	if !ok {
		return upstreamState{Unknown: true}
	}
	_, upstream, ok := strings.Cut(h, "...")
	if !ok {
		return upstreamState{}
	}
	_, tracking, ok := strings.Cut(upstream, " [")
	if !ok {
		return upstreamState{HasUpstream: true}
	}
	tracking, ok = strings.CutSuffix(tracking, "]")
	if !ok {
		return upstreamState{Unknown: true}
	}
	if tracking == "gone" {
		return upstreamState{}
	}
	st := upstreamState{HasUpstream: true}
	for _, part := range strings.Split(tracking, ", ") {
		word, count, _ := strings.Cut(part, " ")
		n, err := strconv.Atoi(count)
		if err != nil || (word != "ahead" && word != "behind") {
			return upstreamState{Unknown: true}
		}
		if word == "ahead" {
			st.Ahead = n
		}
	}
	return st
}

// parsePorcelainZ reads -z porcelain v1, where a rename or copy in either
// column is followed by one more NUL-terminated field holding its old path.
func parsePorcelainZ(out []byte) []porcelainEntry {
	fields := strings.Split(string(out), "\x00")
	var entries []porcelainEntry
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if len(f) < 4 {
			continue
		}
		e := porcelainEntry{x: f[0], y: f[1], path: f[3:]}
		if (isRenameOrCopy(e.x) || isRenameOrCopy(e.y)) && i+1 < len(fields) {
			i++
			e.oldPath = fields[i]
		}
		entries = append(entries, e)
	}
	return entries
}

// parseNameStatusZ reads `git diff --name-status -z`: a status field, then
// the path, or for a rename or copy the old path and then the new one.
func parseNameStatusZ(out []byte) []FileChange {
	fields := strings.Split(string(out), "\x00")
	var changes []FileChange
	for i := 0; i+1 < len(fields); i += 2 {
		status := fields[i]
		if status == "" {
			continue
		}
		c := FileChange{Code: status[0], Path: fields[i+1]}
		if isRenameOrCopy(c.Code) && i+2 < len(fields) {
			c.OldPath, c.Path = fields[i+1], fields[i+2]
			i++
		}
		changes = append(changes, c)
	}
	return changes
}

func isRenameOrCopy(code byte) bool { return code == 'R' || code == 'C' }
