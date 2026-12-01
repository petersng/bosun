package render

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/prstatus"
)

// barWith returns a test Bar with fixed names and the given repos.
func barWith(repos ...prstatus.Repo) prstatus.Bar {
	return prstatus.Bar{Workspace: "acme", Worktree: "happy-panda-0915", Branch: "you/email", Repos: repos}
}

// openRepo returns a test Repo with an open PR, defaulting Number, HeadOID and State.
func openRepo(pr gh.PR) prstatus.Repo {
	pr.Number, pr.HeadOID = 695, "aaa"
	if pr.State == "" {
		pr.State = "OPEN"
	}
	return prstatus.Repo{Name: "backend", Head: "aaa", PR: pr}
}

func TestPRBarShowsEveryPiece(t *testing.T) {
	const names = "acme  ⑂ happy-panda-0915  you/email"
	cases := []struct {
		name string
		bar  prstatus.Bar
		want string
	}{
		{"no repos", barWith(), names},
		{"a named task leads with its name",
			func() prstatus.Bar { b := barWith(); b.Name = "socket reconnect"; return b }(),
			"socket reconnect  " + names},
		{"dirty", func() prstatus.Bar { b := barWith(); b.Dirty = true; return b }(), names + "*"},
		{"no PR", barWith(prstatus.Repo{Name: "backend", Head: "aaa"}), names},
		{"comments, changes requested, pending, behind",
			barWith(openRepo(gh.PR{Unresolved: 2, ReviewDecision: "CHANGES_REQUESTED", Pending: 3, Total: 5, MergeState: "BEHIND"})),
			names + "  #695 💬 2 ✗ ◷ 3 behind"},
		{"a failure hides pending", barWith(openRepo(gh.PR{Failed: 1, Pending: 2, Total: 4})), names + "  #695 ✖ 1"},
		{"approved, passed, ready", barWith(openRepo(gh.PR{ReviewDecision: "APPROVED", Total: 3, MergeState: "CLEAN"})), names + "  #695 ✓ ✔ ready"},
		{"conflict", barWith(openRepo(gh.PR{Total: 1, MergeState: "DIRTY"})), names + "  #695 ✔ conflict"},
		{"draft", barWith(openRepo(gh.PR{MergeState: "DRAFT"})), names + "  #695 draft"},
		{"unknown merge state stays silent", barWith(openRepo(gh.PR{MergeState: "UNKNOWN"})), names + "  #695"},
		{"merged at head", barWith(openRepo(gh.PR{State: "MERGED", Unresolved: 3, Total: 2})), names + "  #695 merged"},
		{"closed at head", barWith(openRepo(gh.PR{State: "CLOSED"})), names + "  #695 closed"},
		{"merged but head moved",
			func() prstatus.Bar { r := openRepo(gh.PR{State: "MERGED"}); r.Head = "bbb"; return barWith(r) }(), names},
		{"stale and failing",
			func() prstatus.Bar {
				r := openRepo(gh.PR{})
				r.Age, r.Err = 3*time.Minute, "HTTP 401"
				return barWith(r)
			}(),
			names + "  #695 · 3m ago ⚠ gh"},
		{"failing with no PR ever", barWith(prstatus.Repo{Name: "backend", Err: "HTTP 401"}), names + "  ⚠ gh"},
		{"multi-repo labels each segment",
			func() prstatus.Bar {
				app := openRepo(gh.PR{ReviewDecision: "APPROVED", Total: 1, MergeState: "CLEAN"})
				app.Name, app.PR.Number = "app", 120
				b := barWith(openRepo(gh.PR{Pending: 1, Total: 1}), app, prstatus.Repo{Name: "shared", Head: "aaa"})
				b.Labeled = true
				return b
			}(),
			names + "  backend #695 ◷ 1  app #120 ✓ ✔ ready"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := PRBar(c.bar, ANSIBar(false)); got != c.want {
				t.Errorf("PRBar =\n%q\nwant\n%q", got, c.want)
			}
		})
	}
}

// The PR bar opens with the name in bold, or the workspace when there is no name.
func TestPRBarOpensWithTheNameInBold(t *testing.T) {
	named := barWith()
	named.Name = "socket reconnect"

	for _, c := range []struct {
		name, bold, workspace string
		style                 BarStyle
	}{
		{"ansi", "\x1b[1msocket reconnect\x1b[0m", "\x1b[34macme\x1b[0m", ANSIBar(true)},
		{"tmux", "#[bold]socket reconnect#[nobold]", "#[fg=blue]acme#[fg=default]", TmuxBar()},
	} {
		t.Run(c.name, func(t *testing.T) {
			if want := c.bold + "  " + c.workspace; !strings.HasPrefix(PRBar(named, c.style), want) {
				t.Errorf("PRBar = %q, want it to open with %q", PRBar(named, c.style), want)
			}
			if got := PRBar(barWith(), c.style); !strings.HasPrefix(got, c.workspace) {
				t.Errorf("an unnamed task's bar = %q, want it to open with the workspace %q", got, c.workspace)
			}
		})
	}
}

// The PR bar hints at a suggested name, naming the rename key when the surface has one.
func TestPRBarHintsAtASuggestedName(t *testing.T) {
	const names = "acme  ⑂ happy-panda-0915  you/email"
	suggested := func(key string, setup bool) prstatus.Bar {
		b := barWith(openRepo(gh.PR{MergeState: "DRAFT"}))
		b.Suggested, b.RenameKey, b.Setup = "socket reconnect", key, setup
		return b
	}
	for _, c := range []struct {
		name  string
		bar   prstatus.Bar
		style BarStyle
		want  string
	}{
		{"plain", suggested("M-n", false), ANSIBar(false), names + "  topic moved? M-n  #695 draft"},
		{"after setup", suggested("M-n", true), ANSIBar(false), names + "  setup running  topic moved? M-n  #695 draft"},
		{"no key", suggested("", false), ANSIBar(false), names + "  topic moved?  #695 draft"},
		{"ansi", suggested("M-n", false), ANSIBar(true), Palette.Yellow.Render("topic moved? M-n")},
		{"tmux", suggested("C-#", false), TmuxBar(), "#[fg=cyan]you/email#[fg=default]  #[fg=yellow]topic moved? C-###[fg=default]  "},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := PRBar(c.bar, c.style); !strings.Contains(got, c.want) {
				t.Errorf("PRBar =\n%q\nwant it to contain\n%q", got, c.want)
			}
		})
	}
}

// The PR bar adds escapes only with color on, and nothing else.
func TestPRBarColorsOnlyWithColorOn(t *testing.T) {
	bar := barWith(openRepo(gh.PR{Unresolved: 1}))
	colored := PRBar(bar, ANSIBar(true))
	if !strings.Contains(colored, "\x1b[") {
		t.Errorf("colored bar has no escape: %q", colored)
	}
	if got, want := ansi.Strip(colored), PRBar(bar, ANSIBar(false)); got != want {
		t.Errorf("stripped = %q, want the plain bar %q", got, want)
	}
}

func TestPRBarTmuxStyleEscapesHashes(t *testing.T) {
	bar := barWith(openRepo(gh.PR{Pending: 2, Total: 2}))
	bar.Branch = "fix#12"
	got := PRBar(bar, TmuxBar())
	for _, want := range []string{
		"#[fg=blue]acme#[fg=default]",
		"#[fg=magenta]⑂ happy-panda-0915#[fg=default]",
		"#[fg=cyan]fix##12#[fg=default]",
		"#[fg=yellow]##695#[fg=default]",
		"#[fg=yellow]◷ 2#[fg=default]",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("tmux bar %q missing %q", got, want)
		}
	}
}

// The PR bar puts an OSC 8 link on the number only.
func TestPRBarLinksTheNumber(t *testing.T) {
	const url = "https://github.com/petersng/bosun/pull/695"
	bar := barWith(openRepo(gh.PR{URL: url, ReviewDecision: "APPROVED", Total: 3, MergeState: "CLEAN"}))

	got := PRBar(bar, ANSIBar(true))

	open, close := "\x1b]8;;"+url+"\x1b\\", "\x1b]8;;\x1b\\"
	number := got[strings.Index(got, open) : strings.Index(got, close)+len(close)]
	if want := "695"; !strings.Contains(number, want) {
		t.Fatalf("the linked run %q does not hold the number", number)
	}
	for _, beside := range []string{"✓", "✔", "ready", "acme", "you/email"} {
		if strings.Contains(number, beside) {
			t.Errorf("the link swallowed %q, which is not a link: %q", beside, number)
		}
	}
	// The escapes are invisible, so the bar reads exactly as it always has.
	if want := PRBar(bar, ANSIBar(false)); ansi.Strip(got) != want {
		t.Errorf("visible bar = %q, want %q", ansi.Strip(got), want)
	}
}

func TestPRBarWithoutAURLStaysPlain(t *testing.T) {
	got := PRBar(barWith(openRepo(gh.PR{MergeState: "CLEAN"})), ANSIBar(true))

	if strings.Contains(got, "\x1b]8") {
		t.Errorf("a PR with no URL still emitted a hyperlink: %q", got)
	}
}

// The tmux bar takes no hyperlink, since tmux's status line shows an OSC 8 URL as text.
func TestTmuxBarTakesNoHyperlink(t *testing.T) {
	const url = "https://github.com/petersng/bosun/pull/695"
	got := PRBar(barWith(openRepo(gh.PR{URL: url, MergeState: "CLEAN"})), TmuxBar())

	if strings.ContainsRune(got, '\x1b') {
		t.Errorf("the tmux bar emitted an escape tmux cannot draw: %q", got)
	}
	if strings.Contains(got, url) {
		t.Errorf("the URL would be drawn as text in the status line: %q", got)
	}
	if !strings.Contains(got, "##695") {
		t.Errorf("the number lost its # doubling, so tmux will eat it: %q", got)
	}
}

func TestPlainStyleTakesNoHyperlink(t *testing.T) {
	const url = "https://github.com/petersng/bosun/pull/695"
	got := PRBar(barWith(openRepo(gh.PR{URL: url, MergeState: "CLEAN"})), ANSIBar(false))

	if strings.ContainsRune(got, '\x1b') {
		t.Errorf("the colorless bar is not plain text: %q", got)
	}
}

// The PR cell shows the bar's words that fit, dropping whole words past the width.
func TestPRCellShowsTheBarsWordsThatFit(t *testing.T) {
	busy := barWith(openRepo(gh.PR{Unresolved: 2, Pending: 3, Total: 5, MergeState: "CLEAN"}))
	cases := []struct {
		name  string
		bar   prstatus.Bar
		width int
		want  string
	}{
		{"everything fits", busy, 22, "#695 💬 2 ◷ 3 ready"},
		{"the last word drops whole", busy, 18, "#695 💬 2 ◷ 3"},
		{"a wide glyph drops whole", busy, 8, "#695"},
		{"nothing fits", busy, 3, ""},
		{"no repos", barWith(), 22, "-"},
		{"no PR", barWith(prstatus.Repo{Name: "backend", Head: "aaa"}), 22, "-"},
		{"merged", barWith(openRepo(gh.PR{State: "MERGED", Total: 2})), 22, "#695 merged"},
		{"closed", barWith(openRepo(gh.PR{State: "CLOSED"})), 22, "#695 closed"},
		{"merged but head moved",
			func() prstatus.Bar { r := openRepo(gh.PR{State: "MERGED"}); r.Head = "bbb"; return barWith(r) }(), 22, "-"},
		{"stale data shows no age",
			func() prstatus.Bar { r := openRepo(gh.PR{MergeState: "CLEAN"}); r.Age = time.Hour; return barWith(r) }(), 22, "#695 ready"},
		{"failing with no PR ever", barWith(prstatus.Repo{Name: "backend", Err: "HTTP 401"}), 22, "⚠ gh"},
		{"every repo's PR, unlabeled",
			func() prstatus.Bar {
				app := openRepo(gh.PR{MergeState: "CLEAN"})
				app.Name, app.PR.Number = "app", 120
				b := barWith(openRepo(gh.PR{Pending: 1, Total: 1}), app)
				b.Labeled = true
				return b
			}(), 22, "#695 ◷ 1 #120 ready"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := PRCell(c.bar, c.width, ANSIBar(false)); got != c.want {
				t.Errorf("PRCell = %q, want %q", got, c.want)
			}
		})
	}
}

func TestPRCellColorsAndLinksLikeTheBar(t *testing.T) {
	const url = "https://github.com/petersng/bosun/pull/695"
	bar := barWith(openRepo(gh.PR{URL: url, Failed: 2, Total: 3}))

	got := PRCell(bar, 22, ANSIBar(true))

	for _, want := range []string{"\x1b]8;;" + url + "\x1b\\", "\x1b[31m✖ 2\x1b[0m"} {
		if !strings.Contains(got, want) {
			t.Errorf("PRCell = %q, missing %q", got, want)
		}
	}
	if want := PRCell(bar, 22, ANSIBar(false)); ansi.Strip(got) != want {
		t.Errorf("visible cell = %q, want %q", ansi.Strip(got), want)
	}
}

func TestPRRankTakesTheBestRepo(t *testing.T) {
	oldMerged := openRepo(gh.PR{State: gh.StateMerged})
	oldMerged.Head = "bbb" // a merged PR on a reused branch name is not this branch's
	for name, tc := range map[string]struct {
		bar  prstatus.Bar
		want int
	}{
		"no repos":             {barWith(), PRRankNone},
		"no PR":                {barWith(prstatus.Repo{Name: "backend"}), PRRankNone},
		"old merged PR":        {barWith(oldMerged), PRRankNone},
		"merged":               {barWith(openRepo(gh.PR{State: gh.StateMerged})), PRRankSettled},
		"behind":               {barWith(openRepo(gh.PR{MergeState: gh.MergeBehind})), PRRankOpen},
		"conflict":             {barWith(openRepo(gh.PR{MergeState: gh.MergeDirty})), PRRankConflict},
		"ready beats conflict": {barWith(openRepo(gh.PR{MergeState: gh.MergeDirty}), openRepo(gh.PR{MergeState: gh.MergeClean})), PRRankReady},
		"open beats no PR":     {barWith(prstatus.Repo{Name: "web"}, openRepo(gh.PR{})), PRRankOpen},
	} {
		if got := PRRank(tc.bar); got != tc.want {
			t.Errorf("%s: PRRank = %d, want %d", name, got, tc.want)
		}
	}
}

func TestPRBarShowsOtherBranches(t *testing.T) {
	const names = "acme  ⑂ happy-panda-0915  you/email"
	for _, tt := range []struct {
		others int
		want   string
	}{{0, names}, {1, names + "  +1 branch"}, {2, names + "  +2 branches"}} {
		b := barWith()
		b.OtherBranches = tt.others
		if got := ansi.Strip(PRBar(b, ANSIBar(false))); got != tt.want {
			t.Errorf("OtherBranches %d: bar = %q, want %q", tt.others, got, tt.want)
		}
	}
	b := barWith(openRepo(gh.PR{State: "MERGED"}))
	b.OtherBranches = 2
	if got := PRBar(b, ANSIBar(false)); !strings.HasSuffix(got, "#695 merged  +2 branches") {
		t.Errorf("bar = %q, want the count last", got)
	}
}

func TestPRCellOmitsOtherBranches(t *testing.T) {
	b := barWith(openRepo(gh.PR{State: "MERGED"}))
	b.OtherBranches = 3
	if got := PRCell(b, 22, ANSIBar(false)); strings.Contains(got, "branch") {
		t.Errorf("cell = %q, want no branch count", got)
	}
}
