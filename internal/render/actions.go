package render

import (
	"fmt"
	"slices"
	"strings"

	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/prstatus"
)

// ActionKind names one thing a task's PR state can call for.
type ActionKind string

// ActionKind values, in the priority order PRActions lists them.
const (
	ActionConflicts ActionKind = "conflicts"
	ActionCI        ActionKind = "ci"
	ActionComments  ActionKind = "comments"
	ActionBehind    ActionKind = "behind"
	ActionDraft     ActionKind = "draft"
	ActionMerge     ActionKind = "merge"
	ActionPending   ActionKind = "pending"
	ActionCommit    ActionKind = "commit"
	ActionOpen      ActionKind = "open"
	ActionRemove    ActionKind = "remove"
)

// actionKinds are each kind's color on the actions row and its popup letter,
// 0 for a hint-only kind.
var actionKinds = map[ActionKind]struct {
	color  barColor
	letter rune
}{
	ActionConflicts: {barRed, 'c'},
	ActionCI:        {barRed, 'i'},
	ActionComments:  {barYellow, 'r'},
	ActionBehind:    {barYellow, 'u'},
	ActionDraft:     {barDim, 'd'},
	ActionMerge:     {barGreen, 'm'},
	ActionPending:   {barDim, 0},
	ActionCommit:    {barYellow, 'o'},
	ActionOpen:      {barBlue, 'p'},
	ActionRemove:    {barMagenta, 0},
}

// Action is one thing the task's PR state calls for.
type Action struct {
	Kind ActionKind
	Repo prstatus.Repo
	// Label is what the row and popup show, e.g. "fix CI (2)", prefixed
	// "<repo>: " when the bar is Labeled.
	Label string
	// Letter is the action's popup key, 0 for a hint-only action.
	Letter rune
}

// Runnable reports whether the action can be picked from the popup.
func (a Action) Runnable() bool {
	return a.Letter != 0
}

// PRActions lists the actions b's repos call for, in priority order per repo.
// With fetching on, a repo with no PR offers "open PR" once it has commits
// past the base, else "commit changes" when dirty.
func PRActions(b prstatus.Bar, fetching bool) []Action {
	var actions []Action
	for _, r := range b.Repos {
		for _, a := range repoActions(r, fetching) {
			a.Repo = r
			if b.Labeled {
				a.Label = r.Name + ": " + a.Label
			}
			actions = append(actions, a)
		}
	}
	assignLetters(actions)
	return actions
}

// repoActions are the kinds and labels r's PR calls for, with no letters.
func repoActions(r prstatus.Repo, fetching bool) []Action {
	if r.PR.Number == 0 {
		switch {
		case !fetching || r.Err != "":
			return nil
		case r.Ahead > 0:
			return []Action{{Kind: ActionOpen, Label: "open PR"}}
		case r.Dirty:
			return []Action{{Kind: ActionCommit, Label: "commit changes"}}
		}
		return nil
	}
	if !r.OwnsPR() {
		return nil
	}
	pr := r.PR
	switch pr.State {
	case gh.StateMerged:
		return []Action{{Kind: ActionRemove, Label: "remove task"}}
	case gh.StateClosed:
		return nil
	}
	var actions []Action
	add := func(k ActionKind, label string) {
		actions = append(actions, Action{Kind: k, Label: label})
	}
	changes := pr.ReviewDecision == gh.ReviewChangesRequested
	if pr.MergeState == gh.MergeDirty {
		add(ActionConflicts, "fix conflicts")
	}
	if pr.Failed > 0 {
		add(ActionCI, fmt.Sprintf("fix CI (%d)", pr.Failed))
	}
	switch {
	case pr.Unresolved > 0:
		add(ActionComments, fmt.Sprintf("review comments (%d)", pr.Unresolved))
	case changes:
		add(ActionComments, "review comments")
	}
	switch pr.MergeState {
	case gh.MergeBehind:
		add(ActionBehind, "update branch")
	case gh.MergeDraft:
		add(ActionDraft, "mark ready")
	case gh.MergeClean:
		if !changes && pr.Unresolved == 0 && pr.Failed == 0 {
			add(ActionMerge, "merge")
		}
	}
	if pr.Pending > 0 && pr.Failed == 0 {
		add(ActionPending, "checks running")
	}
	return actions
}

// assignLetters gives each runnable action its kind's letter. A repeated kind
// takes the next letter no kind owns; 'q' stays free for closing and 'j' and
// 'k' for moving.
func assignLetters(actions []Action) {
	used := map[rune]bool{'q': true, 'j': true, 'k': true}
	for _, k := range actionKinds {
		if k.letter != 0 {
			used[k.letter] = true
		}
	}
	taken := map[rune]bool{}
	for i := range actions {
		letter := actionKinds[actions[i].Kind].letter
		if letter == 0 {
			continue
		}
		if taken[letter] {
			letter = 0
			for c := 'a'; c <= 'z'; c++ {
				if !used[c] {
					letter = c
					break
				}
			}
		}
		used[letter], taken[letter] = true, true
		actions[i].Letter = letter
	}
}

// KeyHint is one key on the actions row's right side.
type KeyHint struct{ Key, Label string }

// Actions row separators and markers.
const (
	actionsLead     = "▸ "
	actionsSep      = " · "
	hintSep         = "  "
	actionsGap      = 2
	actionsEllipsis = "…"
)

// ActionsLine is the actions row: "▸ " and actions on the left, hints right,
// padded to width (<= 0 means none). Hints drop from the right except the last
// (help), then the actions text crops with "…".
func ActionsLine(actions []Action, hints []KeyHint, width int, s BarStyle) string {
	leftWidth := 0
	if len(actions) > 0 {
		leftWidth = preview.CellWidth(actionsLead) + preview.CellWidth(actionsSep)*(len(actions)-1)
		for _, a := range actions {
			leftWidth += preview.CellWidth(a.Label)
		}
	}
	gap := func(hints []KeyHint) int {
		if leftWidth > 0 && len(hints) > 0 {
			return actionsGap
		}
		return 0
	}
	if width > 0 {
		hints = slices.Clone(hints)
		for len(hints) > 1 && leftWidth+gap(hints)+hintsWidth(hints) > width {
			hints = slices.Delete(hints, len(hints)-2, len(hints)-1)
		}
		if hintsWidth(hints) > width {
			hints = nil
		}
	}
	right := renderHints(hints, s)
	rightWidth := hintsWidth(hints)
	budget := -1
	if width > 0 {
		budget = width - rightWidth - gap(hints)
	}
	left, leftWidth := renderActions(actions, budget, s)
	if width <= 0 {
		return left + strings.Repeat(" ", gap(hints)) + right
	}
	return left + strings.Repeat(" ", max(width-leftWidth-rightWidth, 0)) + right
}

// renderActions is the row's left side and its width, cropped to budget cells
// with "…" (budget < 0 never crops).
func renderActions(actions []Action, budget int, s BarStyle) (string, int) {
	ellipsis := preview.CellWidth(actionsEllipsis)
	used := preview.CellWidth(actionsLead)
	if len(actions) == 0 || (budget >= 0 && budget < used+ellipsis) {
		return "", 0
	}
	var b strings.Builder
	b.WriteString(actionsLead)
	for i, a := range actions {
		sep := ""
		if i > 0 {
			sep = actionsSep
		}
		color := actionKinds[a.Kind].color
		w := preview.CellWidth(sep) + preview.CellWidth(a.Label)
		reserve := ellipsis
		if i == len(actions)-1 {
			reserve = 0
		}
		if budget >= 0 && used+w+reserve > budget {
			room := budget - used - preview.CellWidth(sep) - ellipsis
			if room <= 0 {
				b.WriteString(actionsEllipsis)
				return b.String(), used + ellipsis
			}
			label := preview.CropANSI(a.Label, room)
			b.WriteString(sep + s.text(color, label+actionsEllipsis))
			return b.String(), used + preview.CellWidth(sep+label) + ellipsis
		}
		b.WriteString(sep + s.text(color, a.Label))
		used += w
	}
	return b.String(), used
}

// hintsWidth is the cells hints take, joined by hintSep.
func hintsWidth(hints []KeyHint) int {
	if len(hints) == 0 {
		return 0
	}
	w := preview.CellWidth(hintSep) * (len(hints) - 1)
	for _, h := range hints {
		w += preview.CellWidth(h.Key) + 1 + preview.CellWidth(h.Label)
	}
	return w
}

// renderHints is the row's right side: each key bold, its label dim.
func renderHints(hints []KeyHint, s BarStyle) string {
	parts := make([]string, len(hints))
	for i, h := range hints {
		parts[i] = s.text(barBold, h.Key) + " " + s.text(barDim, h.Label)
	}
	return strings.Join(parts, hintSep)
}
