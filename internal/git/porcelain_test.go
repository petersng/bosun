package git

import (
	"slices"
	"testing"

	"github.com/petersng/bosun/internal/testutil"
)

// Porcelain -z parsing reads one-sided, two-sided, untracked, conflict, and rename
// records.
func TestParsePorcelainZ(t *testing.T) {
	out := []byte("M  staged.go\x00 M unstaged.go\x00MM both.go\x00?? new.txt\x00UU conflict.go\x00AA both-added.go\x00R  new.go\x00old.go\x00")
	got := parsePorcelainZ(out)
	want := []porcelainEntry{
		{x: 'M', y: ' ', path: "staged.go"},
		{x: ' ', y: 'M', path: "unstaged.go"},
		{x: 'M', y: 'M', path: "both.go"},
		{x: '?', y: '?', path: "new.txt"},
		{x: 'U', y: 'U', path: "conflict.go"},
		{x: 'A', y: 'A', path: "both-added.go"},
		{x: 'R', y: ' ', path: "new.go", oldPath: "old.go"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

// Name-status parsing reads add, modify, delete, and a rename and copy with a similarity
// score and old path.
func TestParseNameStatusZ(t *testing.T) {
	out := []byte("M\x00a.go\x00A\x00b.go\x00D\x00c.go\x00R100\x00old.go\x00new.go\x00C075\x00src.go\x00copy.go\x00")
	got := parseNameStatusZ(out)
	want := []FileChange{
		{Path: "a.go", Code: 'M'}, {Path: "b.go", Code: 'A'}, {Path: "c.go", Code: 'D'},
		{Path: "new.go", OldPath: "old.go", Code: 'R'}, {Path: "copy.go", OldPath: "src.go", Code: 'C'},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

// A path holding a newline stays whole, since -z output is read by NUL fields, not lines.
func TestParsePorcelainZKeepsAPathWithANewline(t *testing.T) {
	got := parsePorcelainZ([]byte(" M odd\nname.go\x00"))
	if len(got) != 1 || got[0].path != "odd\nname.go" {
		t.Fatalf("got %+v", got)
	}
}

// Every branch header porcelain v1 writes parses into its branch and upstream state.
func TestParseBranchHeader(t *testing.T) {
	cases := []struct {
		header string
		want   upstreamState
	}{
		{"## main", upstreamState{}},
		{"## main...origin/main", upstreamState{HasUpstream: true}},
		{"## main...origin/main [ahead 2]", upstreamState{HasUpstream: true, Ahead: 2}},
		{"## main...origin/main [behind 3]", upstreamState{HasUpstream: true}},
		{"## main...origin/main [ahead 2, behind 3]", upstreamState{HasUpstream: true, Ahead: 2}},
		{"## main...origin/main [gone]", upstreamState{}},
		{"## you/v1.2/x.y...origin/you/v1.2/x.y [ahead 1]", upstreamState{HasUpstream: true, Ahead: 1}},
		{"## loc...main [ahead 4]", upstreamState{HasUpstream: true, Ahead: 4}},
		{"## HEAD (no branch)", upstreamState{}},
		{"## No commits yet on main", upstreamState{}},
		{"## No commits yet on main...origin/main [gone]", upstreamState{}},
		{"", upstreamState{Unknown: true}},
		{"M  file.go", upstreamState{Unknown: true}},
		{"## main...origin/main [ahead two]", upstreamState{Unknown: true}},
		{"## main...origin/main [different]", upstreamState{Unknown: true}},
		{"## main...origin/main [ahead 2", upstreamState{Unknown: true}},
	}
	for _, c := range cases {
		if got := parseBranchHeader(c.header); got != c.want {
			t.Errorf("parseBranchHeader(%q) = %+v, want %+v", c.header, got, c.want)
		}
	}
}

func TestBranchStatusKeepsTheHeaderOutOfTheEntries(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/wt", Line: "git --no-optional-locks status --porcelain=v1 -z --untracked-files=all --branch"}: {
			Stdout: "## main...origin/main [ahead 1]\x00 M a.go\x00R  new.go\x00old.go\x00",
		},
	})
	up, entries, err := branchStatus(testutil.Context(t), r, "/wt")
	if err != nil {
		t.Fatal(err)
	}
	if up != (upstreamState{HasUpstream: true, Ahead: 1}) {
		t.Errorf("upstream = %+v", up)
	}
	want := []porcelainEntry{{x: ' ', y: 'M', path: "a.go"}, {x: 'R', y: ' ', path: "new.go", oldPath: "old.go"}}
	if !slices.Equal(entries, want) {
		t.Errorf("entries = %+v, want %+v", entries, want)
	}
}
