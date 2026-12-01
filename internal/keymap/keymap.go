// Package keymap is the one table of every rebindable TUI key: each screen's
// actions, default keys and help text. Config resolves [keys.<screen>] against
// it and the TUI builds its bindings from the result.
package keymap

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattn/go-runewidth"
)

// ScreenName is a [keys.<screen>] table name.
type ScreenName string

// ActionName is one action's setting name within a screen's table.
type ActionName string

// Tables is the [keys.<screen>] tables as the user wrote them.
type Tables map[ScreenName]map[ActionName][]string

// Action is one rebindable key action on a screen.
type Action struct {
	Name     ActionName
	Help     string   // menu and help text, e.g. "scroll up"
	Label    string   // key shown while the defaults hold; empty means the first default
	Defaults []string // Bubble Tea key names
	Required bool     // must keep at least one key
	Unbound  string   // what stops working when it has no key, warned about
}

// Screen groups the actions one TUI surface matches keys against.
type Screen struct {
	Name    ScreenName
	Actions []Action
}

// Screen names, the [keys.<screen>] tables config accepts.
const (
	ScreenDashboard ScreenName = "dashboard"
	ScreenPreview   ScreenName = "preview"
	ScreenFiles     ScreenName = "files"
	ScreenBranches  ScreenName = "branches"
	ScreenConfirm   ScreenName = "confirm"
	ScreenDiff      ScreenName = "diff"
	ScreenSetupLog  ScreenName = "setup_log"
	ScreenProgress  ScreenName = "progress"
)

// Action names, shared by every screen that declares one.
const (
	Up              ActionName = "up"
	Down            ActionName = "down"
	Top             ActionName = "top"
	Bottom          ActionName = "bottom"
	NextWaiting     ActionName = "next_waiting"
	NextAttention   ActionName = "next_attention"
	Attach          ActionName = "attach"
	MaximizePreview ActionName = "maximize_preview"
	TogglePreview   ActionName = "toggle_preview"
	Diff            ActionName = "diff"
	SetupLog        ActionName = "setup_log"
	RerunSetup      ActionName = "rerun_setup"
	OpenPR          ActionName = "open_pr"
	Restart         ActionName = "restart"
	Remove          ActionName = "remove"
	Refresh         ActionName = "refresh"
	RefreshPRs      ActionName = "refresh_prs"
	Expand          ActionName = "expand"
	Filter          ActionName = "filter"
	Sort            ActionName = "sort"
	New             ActionName = "new"
	Rename          ActionName = "rename"
	ErrorDetail     ActionName = "error_detail"
	Help            ActionName = "help"
	Quit            ActionName = "quit"
	ScrollUp        ActionName = "scroll_up"
	ScrollDown      ActionName = "scroll_down"
	Live            ActionName = "live"
	PageUp          ActionName = "page_up"
	PageDown        ActionName = "page_down"
	NextBucket      ActionName = "next_bucket"
	PrevBucket      ActionName = "prev_bucket"
	Edit            ActionName = "edit"
	Close           ActionName = "close"
	RemoveBranch    ActionName = "remove_branch"
	Force           ActionName = "force"
	Open            ActionName = "open"
	NextRepo        ActionName = "next_repo"
	StatOnly        ActionName = "stat_only"
	Rerun           ActionName = "rerun"
	RerunAll        ActionName = "rerun_all"
	Background      ActionName = "background"
	Switch          ActionName = "switch"
)

// screens is every rebindable surface, in the order docs list them. The
// dashboard's order is its key menu's priority.
var screens = []Screen{
	{Name: ScreenDashboard, Actions: []Action{
		{Name: Up, Help: "up", Label: "↑/k", Defaults: []string{"k", "up"}},
		{Name: Down, Help: "down", Label: "↓/j", Defaults: []string{"j", "down"}},
		{Name: Top, Help: "top", Defaults: []string{"g"}},
		{Name: Bottom, Help: "bottom", Defaults: []string{"G"}},
		{Name: Attach, Help: "attach", Defaults: []string{"enter"}},
		{Name: Diff, Help: "diff", Defaults: []string{"d"}},
		{Name: Remove, Help: "remove", Defaults: []string{"x"}, Unbound: "the error banner cannot be dismissed"},
		{Name: New, Help: "new task", Defaults: []string{"n"}},
		{Name: Filter, Help: "filter", Defaults: []string{"/"}},
		{Name: NextWaiting, Help: "next waiting", Defaults: []string{"w"}},
		{Name: NextAttention, Help: "next flagged", Defaults: []string{"a"}},
		{Name: Expand, Help: "expand", Defaults: []string{"tab"}},
		{Name: Rename, Help: "rename", Defaults: []string{"N"}},
		{Name: SetupLog, Help: "setup log", Defaults: []string{"S"}},
		{Name: RerunSetup, Help: "rerun setup", Defaults: []string{"u"}},
		{Name: Restart, Help: "restart", Defaults: []string{"r"}},
		{Name: OpenPR, Help: "pr link", Defaults: []string{"o"}},
		{Name: Sort, Help: "sort", Defaults: []string{"alt+s"}},
		{Name: MaximizePreview, Help: "maximize preview", Defaults: []string{"f"}},
		{Name: TogglePreview, Help: "toggle preview", Defaults: []string{"p"}},
		{Name: Refresh, Help: "refresh", Defaults: []string{"R"}},
		{Name: RefreshPRs, Help: "refresh PRs", Defaults: []string{"alt+r"}},
		{Name: ErrorDetail, Help: "error detail", Defaults: []string{"e"}},
		{Name: Quit, Help: "quit", Defaults: []string{"q"}, Required: true},
		{Name: Help, Help: "help", Defaults: []string{"?"}, Required: true},
	}},
	{Name: ScreenPreview, Actions: []Action{
		{Name: ScrollUp, Help: "scroll up", Defaults: []string{"ctrl+u"}, Unbound: "help and the popups cannot page up"},
		{Name: ScrollDown, Help: "scroll down", Defaults: []string{"ctrl+d"}, Unbound: "help and the popups cannot page down"},
		{Name: Live, Help: "live", Defaults: []string{"G"}},
		{Name: Attach, Help: "attach", Defaults: []string{"enter"}},
	}},
	{Name: ScreenFiles, Actions: []Action{
		{Name: Up, Help: "up", Defaults: []string{"k", "up"}},
		{Name: Down, Help: "down", Defaults: []string{"j", "down"}},
		{Name: Top, Help: "top", Defaults: []string{"g"}},
		{Name: Bottom, Help: "bottom", Defaults: []string{"G"}},
		{Name: PageUp, Help: "page up", Defaults: []string{"ctrl+u"}},
		{Name: PageDown, Help: "page down", Defaults: []string{"ctrl+d"}},
		{Name: NextBucket, Help: "bucket", Defaults: []string{"tab"}},
		{Name: PrevBucket, Help: "previous bucket", Defaults: []string{"shift+tab"}},
		{Name: Diff, Help: "diff", Defaults: []string{"enter"}},
		{Name: Edit, Help: "edit", Defaults: []string{"e"}},
		{Name: Refresh, Help: "refresh", Defaults: []string{"r"}},
		{Name: Close, Help: "close", Defaults: []string{"q"}, Required: true},
	}},
	{Name: ScreenBranches, Actions: []Action{
		{Name: Up, Help: "up", Defaults: []string{"k", "up"}},
		{Name: Down, Help: "down", Defaults: []string{"j", "down"}},
		{Name: Switch, Help: "switch", Defaults: []string{"enter"}},
		{Name: Close, Help: "close", Defaults: []string{"q"}, Required: true},
	}},
	{Name: ScreenConfirm, Actions: []Action{
		{Name: Remove, Help: "remove", Defaults: []string{"y"}, Required: true},
		{Name: RemoveBranch, Help: "remove and delete branch", Label: "shift-B", Defaults: []string{"B"}},
		{Name: Force, Help: "force", Label: "shift-F", Defaults: []string{"F"}},
		{Name: Diff, Help: "review diff", Defaults: []string{"d"}},
	}},
	{Name: ScreenDiff, Actions: []Action{
		{Name: Open, Help: "open in $PAGER", Defaults: []string{"enter"}},
		{Name: NextRepo, Help: "cycle repo", Defaults: []string{"tab"}},
		{Name: StatOnly, Help: "stat only", Defaults: []string{"s"}},
	}},
	{Name: ScreenSetupLog, Actions: []Action{
		{Name: Rerun, Help: "re-run setup for this repo", Defaults: []string{"r"}},
		{Name: RerunAll, Help: "re-run all", Defaults: []string{"R"}},
	}},
	{Name: ScreenProgress, Actions: []Action{
		{Name: Background, Help: "background", Defaults: []string{"b"}},
	}},
}

// fixed are the keys no table may take: esc backs out of every screen and
// ctrl+c always quits, so neither can be rebound away.
var fixed = []string{"esc", "ctrl+c"}

// Bindings is the resolved key list per screen and action. The zero value
// reads as the defaults, so a caller holding no config still gets keys.
type Bindings map[ScreenName]map[ActionName][]string

// Problem is one finding from Resolve, keyed keys.<screen>.<action>.
type Problem struct {
	Key     string
	Message string
	Warning bool
}

// Reserved maps a screen to keys something outside its table answers first,
// each naming what takes it, such as files_key in the files popup.
type Reserved map[ScreenName]map[string]string

// Default returns a fresh copy of every screen's default bindings.
func Default() Bindings {
	b, _ := Resolve(nil, nil)
	return b
}

// defaults is what a nil Bindings reads, resolved once.
var defaults = Default()

// Keys returns one action's resolved keys, panicking on an undeclared one.
func (b Bindings) Keys(screen ScreenName, action ActionName) []string {
	if b == nil {
		b = defaults
	}
	keys, ok := b[screen][action]
	if !ok {
		panic(fmt.Sprintf("keymap: no action %s.%s", screen, action))
	}
	return keys
}

// Label is the keys help shows for one action: its default label while the
// defaults hold, else every bound key joined by "/", or "" when unbound.
func (b Bindings) Label(screen ScreenName, action ActionName) string {
	keys, label := b.labeled(screen, action)
	if label != "" || len(keys) == 0 {
		return label
	}
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = display(k)
	}
	return strings.Join(names, "/")
}

// ShortLabel is Label naming only the first key bound, for a footer entry
// that already pairs two actions, such as a move hint.
func (b Bindings) ShortLabel(screen ScreenName, action ActionName) string {
	keys, label := b.labeled(screen, action)
	if label != "" || len(keys) == 0 {
		return label
	}
	return display(keys[0])
}

// labeled returns an action's keys, and its default label while defaults hold.
func (b Bindings) labeled(screen ScreenName, action ActionName) ([]string, string) {
	keys := b.Keys(screen, action)
	if a := Lookup(screen, action); a.Label != "" && slices.Equal(keys, a.Defaults) {
		return keys, a.Label
	}
	return keys, ""
}

// FromTmux spells a tmux-notation key the way Bubble Tea names the same press.
func FromTmux(tmuxKey string) string {
	switch {
	case strings.HasPrefix(tmuxKey, "M-"):
		return "alt+" + tmuxKey[2:]
	case strings.HasPrefix(tmuxKey, "C-"):
		return "ctrl+" + tmuxKey[2:]
	}
	return strings.ToLower(tmuxKey)
}

// display spells a key name the way help text does: modifiers joined with a
// hyphen, as in ctrl-u, and the space bar as space.
func display(k string) string {
	return displayModifiers.Replace(strings.Replace(k, " ", "space", 1))
}

var displayModifiers = strings.NewReplacer("ctrl+", "ctrl-", "alt+", "alt-", "shift+", "shift-")

// Resolve merges the user's tables over the defaults and reports every bad
// name, bad key, collision and wrongly emptied action. A reserved key refuses
// a user binding and takes it from a default, with a warning.
func Resolve(user Tables, reserved Reserved) (Bindings, []Problem) {
	var problems []Problem
	for _, name := range slices.Sorted(maps.Keys(user)) {
		if screenNamed(name) == nil {
			problems = append(problems, Problem{Key: "keys." + Segment(string(name)), Message: "is not a key table; use " + screenList()})
		}
	}
	out := Bindings{}
	for _, s := range screens {
		keys, p := resolveScreen(s, user[s.Name], reserved[s.Name])
		out[s.Name] = keys
		problems = append(problems, p...)
	}
	return out, append(problems, crossScreenClashes(out, user)...)
}

// ref names one action on one screen.
type ref struct {
	screen ScreenName
	action ActionName
}

// surfaces lists the screens that also answer another table's keys, with
// every action they match and the fixed keys handled first, so a key shared
// across tables on one surface is caught.
var surfaces = []struct {
	name    string
	actions []ref
	fixed   []string
}{
	{"remove confirmation", slices.Concat(screenRefs(ScreenConfirm), previewScroll), nil},
	{"diff screen", slices.Concat(screenRefs(ScreenDiff), previewScroll), nil},
	{"setup log", slices.Concat(screenRefs(ScreenSetupLog), previewScroll, []ref{{ScreenDashboard, Attach}}), nil},
	// The maximized preview's list also covers help, which closes on help and
	// pages with the preview's scroll keys.
	{"maximized preview", append(screenRefs(ScreenPreview), ref{ScreenDashboard, Help}), nil},
	{"creation progress", slices.Concat(screenRefs(ScreenProgress), []ref{{ScreenDashboard, Up}, {ScreenDashboard, Down}}, previewScroll), nil},
	{"workspace picker", []ref{{ScreenDashboard, Up}, {ScreenDashboard, Down}, {ScreenDashboard, Filter}}, []string{"enter", "pgup", "pgdown"}},
}

// previewScroll is the preview's scroll pair, which every modal pages with.
var previewScroll = []ref{{ScreenPreview, ScrollUp}, {ScreenPreview, ScrollDown}}

// screenRefs is every action a screen declares.
func screenRefs(screen ScreenName) []ref {
	var refs []ref
	for _, a := range screenNamed(screen).Actions {
		refs = append(refs, ref{screen, a.Name})
	}
	return refs
}

// crossScreenClashes reports a key two tables share on one surface, which
// answers only the first. Defaults never clash, so each report is a user key.
func crossScreenClashes(b Bindings, user Tables) []Problem {
	var problems []Problem
	for _, s := range surfaces {
		owner := map[string]ref{}
		for _, r := range s.actions {
			for _, k := range b[r.screen][r.action] {
				if slices.Contains(s.fixed, k) {
					problems = append(problems, Problem{
						Key:     keyPath(r.screen, r.action),
						Message: fmt.Sprintf("%q is the %s's own key, so it never reaches %s", display(k), s.name, r.action),
					})
					continue
				}
				other, taken := owner[k]
				if !taken {
					owner[k] = r
					continue
				}
				if other.screen == r.screen {
					continue
				}
				at, with := r, other
				if _, set := user[r.screen][r.action]; !set {
					at, with = other, r
				}
				problems = append(problems, Problem{
					Key:     keyPath(at.screen, at.action),
					Message: fmt.Sprintf("%q is also %s.%s, and the %s answers both", display(k), with.screen, with.action, s.name),
				})
			}
		}
	}
	return problems
}

// resolveScreen applies one [keys.<screen>] table in the order its screen
// declares actions, so which of two colliding settings is reported is stable.
func resolveScreen(s Screen, user map[ActionName][]string, reserved map[string]string) (map[ActionName][]string, []Problem) {
	var problems []Problem
	for _, name := range slices.Sorted(maps.Keys(user)) {
		if s.action(name) == nil {
			problems = append(problems, Problem{Key: "keys." + string(s.Name) + "." + Segment(string(name)), Message: fmt.Sprintf("is not an action on the %s screen", s.Name)})
		}
	}

	out := map[ActionName][]string{}
	owner := map[string]ActionName{} // a key the user set, and the action it went to
	for _, a := range s.Actions {
		keys, set := user[a.Name]
		if !set {
			continue
		}
		var kept []string
		for _, k := range keys {
			k = normalize(k)
			switch {
			case slices.Contains(fixed, strings.TrimPrefix(k, "alt+")):
				problems = append(problems, Problem{Key: keyPath(s.Name, a.Name), Message: fmt.Sprintf("%q is fixed and cannot be bound", k)})
			case !valid(k):
				problems = append(problems, Problem{Key: keyPath(s.Name, a.Name), Message: fmt.Sprintf("%q is not a key name; %s", k, keyRule)})
			case reserved[k] != "":
				problems = append(problems, Problem{Key: keyPath(s.Name, a.Name), Message: fmt.Sprintf("%q is %s, which the %s screen answers first", k, reserved[k], s.Name)})
			case owner[k] == a.Name:
			case owner[k] != "":
				problems = append(problems, Problem{Key: keyPath(s.Name, a.Name), Message: fmt.Sprintf("%q is already bound to %s", k, owner[k])})
			default:
				owner[k] = a.Name
				kept = append(kept, k)
			}
		}
		out[a.Name] = kept
		if len(kept) == 0 && a.Unbound != "" && !a.Required {
			problems = append(problems, Problem{Key: keyPath(s.Name, a.Name), Warning: true, Message: "has no key, so " + a.Unbound})
		}
	}

	for _, a := range s.Actions {
		if _, set := user[a.Name]; set {
			continue
		}
		var kept, lost []string
		for _, k := range a.Defaults {
			if other := cmp.Or(reserved[k], string(owner[k])); other != "" {
				lost = append(lost, fmt.Sprintf("%q to %s", k, other))
				continue
			}
			kept = append(kept, k)
		}
		out[a.Name] = kept
		switch {
		case len(lost) == 0:
		case a.Required && len(kept) == 0:
			problems = append(problems, Problem{Key: keyPath(s.Name, a.Name),
				Message: fmt.Sprintf("needs at least one key, but lost its default %s", strings.Join(lost, ", "))})
		default:
			problems = append(problems, Problem{Key: keyPath(s.Name, a.Name), Warning: true, Message: yieldMessage(a, lost, kept)})
		}
	}

	for _, a := range s.Actions {
		if _, set := user[a.Name]; set && a.Required && len(out[a.Name]) == 0 {
			problems = append(problems, Problem{Key: keyPath(s.Name, a.Name), Message: "needs at least one key"})
		}
	}
	return out, problems
}

// yieldMessage explains a default action losing keys to the user's own, and
// what stops working when it has none left.
func yieldMessage(a Action, lost, kept []string) string {
	msg := fmt.Sprintf("lost its default %s", strings.Join(lost, ", "))
	switch {
	case len(kept) > 0:
		return fmt.Sprintf("%s and keeps %q", msg, strings.Join(kept, ", "))
	case a.Unbound != "":
		return msg + ", so " + a.Unbound
	}
	return fmt.Sprintf("%s, so %s has no key", msg, a.Name)
}

// keyPath is a problem's key for one declared action.
func keyPath(screen ScreenName, action ActionName) string {
	return "keys." + string(screen) + "." + string(action)
}

// plainName matches a table or action name safe to print unquoted.
var plainName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Segment quotes a user-written name that is not plain, so a control
// character in it never reaches the terminal raw.
func Segment(name string) string {
	if plainName.MatchString(name) {
		return name
	}
	return strconv.Quote(name)
}

// keyRule states valid in prose for a refused key.
const keyRule = `use one character, a named key such as enter, tab, shift+tab, space, up, pgdown or f1, ctrl+ a letter, or alt+ any of those`

// normalize reads "space", alone or after alt+, as the " " Bubble Tea
// reports for the space bar.
func normalize(k string) string {
	base, alt := strings.CutPrefix(k, "alt+")
	if base == "space" {
		base = " "
	}
	if alt {
		return "alt+" + base
	}
	return base
}

// named is every key Bubble Tea gives a name, spelled as KeyMsg.String()
// reports it, so a name here always matches a real key press.
var named = func() map[string]bool {
	out := map[string]bool{}
	for t := tea.KeyType(-200); t < 200; t++ {
		if s := (tea.Key{Type: t}).String(); s != "" && s != "runes" {
			out[s] = true
		}
	}
	return out
}()

// valid reports whether a normalized key is a single one-cell printable
// character, a named key, or alt+ either.
func valid(k string) bool {
	k = strings.TrimPrefix(k, "alt+")
	if named[k] {
		return true
	}
	r, size := utf8.DecodeRuneInString(k)
	return size == len(k) && r != utf8.RuneError && r != ' ' && unicode.IsPrint(r) &&
		!unicode.In(r, unicode.Mn, unicode.Me) && runewidth.RuneWidth(r) == 1
}

func screenNamed(name ScreenName) *Screen {
	for i := range screens {
		if screens[i].Name == name {
			return &screens[i]
		}
	}
	return nil
}

func (s Screen) action(name ActionName) *Action {
	for i := range s.Actions {
		if s.Actions[i].Name == name {
			return &s.Actions[i]
		}
	}
	return nil
}

// Lookup finds a declared action, panicking like Keys on an unknown one.
func Lookup(screen ScreenName, action ActionName) Action {
	if s := screenNamed(screen); s != nil {
		if a := s.action(action); a != nil {
			return *a
		}
	}
	panic(fmt.Sprintf("keymap: no action %s.%s", screen, action))
}

// screenList names every table, for the unknown table message.
func screenList() string {
	names := make([]string, len(screens))
	for i, s := range screens {
		names[i] = string(s.Name)
	}
	return strings.Join(names, ", ")
}
