package render

import (
	"fmt"
	"strings"

	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/task"
)

// barColor names one of the PR bar's colors; barPlain is uncolored text.
type barColor int

const (
	barPlain barColor = iota
	barBold
	barBlue
	barMagenta
	barCyan
	barYellow
	barRed
	barGreen
	barDim
)

// BarStyle renders the PR bar for one surface: ANSIBar for the dashboard,
// TmuxBar for tmux. link hyperlinks the PR number where a surface can.
type BarStyle struct {
	text func(c barColor, text string) string
	link func(url, text string) string
}

// plainLink is the link for a surface that cannot draw one.
func plainLink(_, text string) string { return text }

// Hyperlink makes text an OSC 8 hyperlink to url; an empty url changes nothing.
func Hyperlink(url, text string) string {
	if url == "" {
		return text
	}
	const start, end = "\x1b]8;;", "\x1b\\"
	return start + url + end + text + start + end
}

// ansiBarPaints maps each bar color to its terminal escapes.
var ansiBarPaints = map[barColor]Paint{
	barBold:    PaintOf(NewStyle().Bold(true)),
	barBlue:    PaintOf(Palette.Blue),
	barMagenta: PaintOf(Palette.Magenta),
	barCyan:    PaintOf(Palette.Cyan),
	barYellow:  PaintOf(Palette.Yellow),
	barRed:     PaintOf(Palette.Red),
	barGreen:   PaintOf(Palette.Green),
	barDim:     PaintOf(NewStyle().Faint(true)),
}

// ANSIBar styles the bar with terminal colors and a linked PR number, or plain
// text with color off.
func ANSIBar(color bool) BarStyle {
	s := BarStyle{link: plainLink, text: func(_ barColor, text string) string { return text }}
	if !color {
		return s
	}
	s.link = Hyperlink
	s.text = func(c barColor, text string) string {
		if p, ok := ansiBarPaints[c]; ok {
			return p.Render(text)
		}
		return text
	}
	return s
}

// tmuxBarStyles maps each bar color to its opening and closing directives.
var tmuxBarStyles = map[barColor][2]string{
	barBold:    {"#[bold]", "#[nobold]"},
	barBlue:    {"#[fg=blue]", "#[fg=default]"},
	barMagenta: {"#[fg=magenta]", "#[fg=default]"},
	barCyan:    {"#[fg=cyan]", "#[fg=default]"},
	barYellow:  {"#[fg=yellow]", "#[fg=default]"},
	barRed:     {"#[fg=red]", "#[fg=default]"},
	barGreen:   {"#[fg=green]", "#[fg=default]"},
	barDim:     {"#[dim]", "#[nodim]"},
}

// TmuxBar styles the bar with tmux #[...] directives, doubling every # in the
// text. It draws no hyperlink: tmux's status line drops an OSC escape and
// leaves its URL as text (tmux 3.4 and 3.6), unlike pane content.
func TmuxBar() BarStyle {
	return BarStyle{link: plainLink, text: func(c barColor, text string) string {
		text = strings.ReplaceAll(text, "#", "##")
		if s, ok := tmuxBarStyles[c]; ok {
			return s[0] + text + s[1]
		}
		return text
	}}
}

// PRBar lays b out on one line: name, workspace, worktree, branch, setup and
// suggestion state, then one segment per repo with something to show, then the
// count of the task's other branches, so cropping the right edge drops it first.
func PRBar(b prstatus.Bar, s BarStyle) string {
	var parts []string
	add := func(c barColor, text string) {
		if text != "" {
			parts = append(parts, s.text(c, text))
		}
	}
	add(barBold, b.Name)
	add(barBlue, b.Workspace)
	if b.Worktree != "" {
		add(barMagenta, "⑂ "+b.Worktree)
	}
	if b.Dirty && b.Branch != "" {
		add(barCyan, b.Branch+"*")
	} else {
		add(barCyan, b.Branch)
	}
	if b.Setup {
		add(barYellow, "setup running")
	}
	if b.Suggested != "" {
		add(barYellow, strings.TrimSpace("topic moved? "+b.RenameKey))
	}
	for _, r := range b.Repos {
		if seg := prSegment(r, b.Labeled, s); seg != "" {
			parts = append(parts, seg)
		}
	}
	switch b.OtherBranches {
	case 0:
	case 1:
		add(barDim, "+1 branch")
	default:
		add(barDim, fmt.Sprintf("+%d branches", b.OtherBranches))
	}
	return strings.Join(parts, "  ")
}

// PR readiness ranks, best first, as PRRank returns them.
const (
	PRRankReady = iota
	PRRankConflict
	PRRankOpen
	PRRankSettled
	PRRankNone
)

// PRRank is how close b is to merging, for sorting the dashboard by PR: its
// best repo's rank, so one ready PR lifts a task spanning several repos.
func PRRank(b prstatus.Bar) int {
	best := PRRankNone
	for _, r := range b.Repos {
		best = min(best, repoPRRank(r))
	}
	return best
}

// repoPRRank is one repo's PRRank, counting only a PR OwnsPR accepts.
func repoPRRank(r prstatus.Repo) int {
	if !r.OwnsPR() {
		return PRRankNone
	}
	return phaseOf(r.PR).rank
}

// prPhase is where a PR stands: the bar's word for it ("" for none) and its
// PRRank, so the words on screen and the PR sort cannot disagree.
type prPhase struct {
	word  string
	color barColor
	rank  int
}

// phaseOf classifies pr by its state, then an open PR by its merge state.
// BLOCKED, UNSTABLE and UNKNOWN have no word.
func phaseOf(pr gh.PR) prPhase {
	switch pr.State {
	case gh.StateMerged:
		return prPhase{"merged", barMagenta, PRRankSettled}
	case gh.StateClosed:
		return prPhase{"closed", barRed, PRRankSettled}
	}
	switch pr.MergeState {
	case gh.MergeClean:
		return prPhase{"ready", barGreen, PRRankReady}
	case gh.MergeDirty:
		return prPhase{"conflict", barRed, PRRankConflict}
	case gh.MergeBehind:
		return prPhase{"behind", barYellow, PRRankOpen}
	case gh.MergeDraft:
		return prPhase{"draft", barDim, PRRankOpen}
	}
	return prPhase{rank: PRRankOpen}
}

// prSegment is one repo's PR words.
func prSegment(r prstatus.Repo, labeled bool, s BarStyle) string {
	words := prWords(r, s)
	if r.Age > 0 {
		words = append(words, s.text(barDim, "· "+FormatDuration(r.Age)+" ago"))
	}
	if r.Err != "" {
		words = append(words, ghErr(s))
	}
	if len(words) == 0 {
		return ""
	}
	if labeled {
		words = append([]string{s.text(barPlain, r.Name)}, words...)
	}
	return strings.Join(words, " ")
}

// PRCell is b's dashboard PR column cell: each repo's PR and error words,
// keeping whole words that fit in width, or "-" with no PR.
func PRCell(b prstatus.Bar, width int, s BarStyle) string {
	var words []string
	for _, r := range b.Repos {
		words = append(words, prWords(r, s)...)
		if r.Err != "" {
			words = append(words, ghErr(s))
		}
	}
	if len(words) == 0 {
		return "-"
	}
	fit, used := 0, -1 // the first word takes no space before it
	for _, w := range words {
		if used += 1 + preview.CellWidth(w); used > width {
			break
		}
		fit++
	}
	return strings.Join(words[:fit], " ")
}

// prWords are r's linked PR number and state words, or none when !OwnsPR.
func prWords(r prstatus.Repo, s BarStyle) []string {
	if !r.OwnsPR() {
		return nil
	}
	pr := r.PR
	words := []string{prNumber(pr.Number, pr.URL, s)}
	if !pr.Settled() {
		words = append(words, openPRWords(pr, s)...)
	}
	if p := phaseOf(pr); p.word != "" {
		words = append(words, s.text(p.color, p.word))
	}
	return words
}

// prNumber is a PR's number, linked to url where s can draw a link.
func prNumber(number int, url string, s BarStyle) string {
	return s.link(url, s.text(barYellow, fmt.Sprintf("#%d", number)))
}

// RecordedPRWords are a PR as the task's history holds it: the linked number
// and its state word as the bar spells it, or open, since history keeps no
// checks or merge state to say more.
func RecordedPRWords(pr task.RecordedPR, s BarStyle) string {
	words := []string{prNumber(pr.Number, pr.URL, s)}
	if p := phaseOf(gh.PR{State: pr.State}); p.word != "" {
		words = append(words, s.text(p.color, p.word))
	} else if pr.State == gh.StateOpen {
		words = append(words, s.text(barPlain, "open"))
	}
	return strings.Join(words, " ")
}

// ghErr is the word for a repo whose last fetch failed.
func ghErr(s BarStyle) string {
	return s.text(barRed, "⚠ gh")
}

// openPRWords are an open PR's review and check words, ahead of its phase
// word. Checks collapse to one glyph, worst first.
func openPRWords(pr gh.PR, s BarStyle) []string {
	var words []string
	if pr.Unresolved > 0 {
		words = append(words, s.text(barRed, fmt.Sprintf("💬 %d", pr.Unresolved)))
	}
	switch pr.ReviewDecision {
	case gh.ReviewApproved:
		words = append(words, s.text(barGreen, "✓"))
	case gh.ReviewChangesRequested:
		words = append(words, s.text(barRed, "✗"))
	}
	switch {
	case pr.Failed > 0:
		words = append(words, s.text(barRed, fmt.Sprintf("✖ %d", pr.Failed)))
	case pr.Pending > 0:
		words = append(words, s.text(barYellow, fmt.Sprintf("◷ %d", pr.Pending)))
	case pr.Total > 0:
		words = append(words, s.text(barGreen, "✔"))
	}
	return words
}
