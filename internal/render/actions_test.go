package render

import (
	"strings"
	"testing"

	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/prstatus"
)

// actionSummary is "label/letter" per action, "-" for a hint-only one.
func actionSummary(actions []Action) []string {
	out := make([]string, len(actions))
	for i, a := range actions {
		letter := "-"
		if a.Runnable() {
			letter = string(a.Letter)
		}
		out[i] = a.Label + "/" + letter
	}
	return out
}

// named is r renamed, for a second repo in one bar.
func named(name string, r prstatus.Repo) prstatus.Repo {
	r.Name = name
	return r
}

// PRActions follows the priority table: each kind's condition, label, letter and order.
func TestPRActionsFollowsThePriorityTable(t *testing.T) {
	merged := func(head string) prstatus.Repo {
		r := openRepo(gh.PR{State: "MERGED"})
		r.Head = head
		return r
	}
	labeled := func(repos ...prstatus.Repo) prstatus.Bar {
		b := barWith(repos...)
		b.Labeled = true
		return b
	}
	cases := []struct {
		name     string
		bar      prstatus.Bar
		fetching bool
		want     []string
	}{
		{"no repos", barWith(), true, nil},
		{"no PR with commits offers open", barWith(prstatus.Repo{Name: "backend", Ahead: 2}), true, []string{"open PR/p"}},
		{"no PR, only changes, offers commit", barWith(prstatus.Repo{Name: "backend", Dirty: true}), true, []string{"commit changes/o"}},
		{"no PR and nothing done offers nothing", barWith(prstatus.Repo{Name: "backend"}), true, nil},
		{"no PR without fetching offers nothing", barWith(prstatus.Repo{Name: "backend"}), false, nil},
		{"no PR with a fetch error offers nothing", barWith(prstatus.Repo{Name: "backend", Err: "HTTP 401"}), true, nil},
		{"everything wrong, worst first",
			barWith(openRepo(gh.PR{MergeState: "DIRTY", Failed: 2, Unresolved: 3, Pending: 1})), true,
			[]string{"fix conflicts/c", "fix CI (2)/i", "review comments (3)/r"}},
		{"changes requested with no threads",
			barWith(openRepo(gh.PR{ReviewDecision: "CHANGES_REQUESTED", MergeState: "CLEAN"})), true,
			[]string{"review comments/r"}},
		{"behind with checks running",
			barWith(openRepo(gh.PR{MergeState: "BEHIND", Pending: 2})), true,
			[]string{"update branch/u", "checks running/-"}},
		{"draft", barWith(openRepo(gh.PR{MergeState: "DRAFT"})), true, []string{"mark ready/d"}},
		{"clean merges", barWith(openRepo(gh.PR{MergeState: "CLEAN", ReviewDecision: "APPROVED"})), true, []string{"merge/m"}},
		{"clean with threads does not merge",
			barWith(openRepo(gh.PR{MergeState: "CLEAN", Unresolved: 1})), true, []string{"review comments (1)/r"}},
		{"merged at head", barWith(merged("aaa")), true, []string{"remove task/-"}},
		{"merged old PR shows nothing", barWith(merged("bbb")), true, nil},
		{"closed shows nothing", barWith(openRepo(gh.PR{State: "CLOSED"})), true, nil},
		{"multi-repo labels and letters",
			labeled(
				openRepo(gh.PR{MergeState: "DIRTY", Failed: 1}),
				named("frontend", openRepo(gh.PR{MergeState: "DIRTY", Failed: 4})),
				prstatus.Repo{Name: "infra", Ahead: 1},
			), true,
			[]string{"backend: fix conflicts/c", "backend: fix CI (1)/i", "frontend: fix conflicts/a", "frontend: fix CI (4)/b", "infra: open PR/p"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := actionSummary(PRActions(tc.bar, tc.fetching))
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("PRActions = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPRActionsCarryTheirRepo(t *testing.T) {
	b := barWith(openRepo(gh.PR{Failed: 1}), prstatus.Repo{Name: "infra", Ahead: 1})
	got := PRActions(b, true)
	if len(got) != 2 || got[0].Repo.Name != "backend" || got[1].Repo.Name != "infra" {
		t.Fatalf("PRActions repos = %+v", got)
	}
}

// A repeated kind's spare letter skips the popup's own keys: q closes, j and k
// move.
func TestRepeatedActionsSkipThePopupKeys(t *testing.T) {
	actions := make([]Action, 12)
	for i := range actions {
		actions[i].Kind = ActionCI
	}
	assignLetters(actions)
	for _, a := range actions {
		if a.Letter == 'q' || a.Letter == 'j' || a.Letter == 'k' {
			t.Errorf("an action got the popup key %q", a.Letter)
		}
	}
}

// testHints are the attached keys in the order the actions row shows them.
var testHints = []KeyHint{{"C-t", "term"}, {"M-e", "files"}, {"M-a", "act"}, {"M-?", "help"}}

// testActions are two actions, 28 cells with the lead.
func testActions() []Action {
	return PRActions(barWith(openRepo(gh.PR{MergeState: "DIRTY", Failed: 2})), true)
}

// ActionsLine lays out actions and hints, drops hints, then crops to fit the width.
func TestActionsLineFitsTheWidth(t *testing.T) {
	plain := ANSIBar(false)
	const left = "▸ fix conflicts · fix CI (2)"
	const allHints = "C-t term  M-e files  M-a act  M-? help"
	cases := []struct {
		name    string
		actions []Action
		hints   []KeyHint
		width   int
		want    string
	}{
		{"unpadded", testActions(), testHints, 0, left + "  " + allHints},
		{"no actions shows only hints", nil, testHints, 0, allHints},
		{"no hints shows only actions", testActions(), nil, 0, left},
		{"padded right-aligns the hints", testActions(), testHints, 80,
			left + strings.Repeat(" ", 80-28-38) + allHints},
		{"no actions pads to the hints", nil, testHints[3:], 12, "    M-? help"},
		{"hints drop from the right, help stays", testActions(), testHints, 60,
			left + strings.Repeat(" ", 60-28-29) + "C-t term  M-e files  M-? help"},
		{"down to help, then the actions crop", testActions(), testHints, 30,
			"▸ fix conflicts · f…  M-? help"},
		{"an action that exactly fits still leaves room for the ellipsis", testActions(), testHints, 25,
			"▸ fix conflict…  M-? help"},
		{"the first action crops", testActions(), testHints, 20, "▸ fix con…  M-? help"},
		{"no room for actions leaves help", testActions(), testHints, 10, "  M-? help"},
		{"help wider than the row drops", nil, testHints, 5, "     "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ActionsLine(tc.actions, tc.hints, tc.width, plain)
			if got != tc.want {
				t.Errorf("ActionsLine = %q, want %q", got, tc.want)
			}
			if tc.width > 0 && preview.CellWidth(got) != tc.width {
				t.Errorf("width = %d, want %d", preview.CellWidth(got), tc.width)
			}
		})
	}
}

// ActionsLine doubles every # in a label or key for tmux.
func TestActionsLineEscapesForTmux(t *testing.T) {
	b := barWith(named("#infra", openRepo(gh.PR{Failed: 1})))
	b.Labeled = true
	got := ActionsLine(PRActions(b, true), []KeyHint{{"C-#", "help"}}, 0, TmuxBar())
	want := "▸ #[fg=red]##infra: fix CI (1)#[fg=default]  #[bold]C-###[nobold] #[dim]help#[nodim]"
	if got != want {
		t.Errorf("ActionsLine = %q, want %q", got, want)
	}
}
