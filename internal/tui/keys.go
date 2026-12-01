package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/key"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/keymap"
	"github.com/petersng/bosun/internal/task"
)

// keyMap is the TUI's keybindings, built once from keymap.Bindings so the
// menu, help and footers agree. Esc is left out of all(): it is contextual.
type keyMap struct {
	Up, Down        key.Binding
	Top, Bottom     key.Binding
	NextWaiting     key.Binding
	NextAttention   key.Binding
	Attach          key.Binding
	MaximizePreview key.Binding
	TogglePreview   key.Binding
	Diff            key.Binding
	SetupLog        key.Binding
	RerunSetup      key.Binding
	OpenPR          key.Binding
	Restart         key.Binding
	Remove          key.Binding
	Refresh         key.Binding
	RefreshPRs      key.Binding
	Expand          key.Binding
	Filter          key.Binding
	Sort            key.Binding
	New             key.Binding
	Rename          key.Binding
	Help            key.Binding
	Quit            key.Binding
	Esc             key.Binding

	// ErrorDetail answers only while the error banner shows, so entries()
	// omits it and the banner names it instead.
	ErrorDetail key.Binding

	// Other screens' keys, omitted from entries(); screenKeys shows the preview's in help.
	PreviewKeys  previewKeys
	ConfirmKeys  confirmKeys
	DiffKeys     diffKeys
	SetupLogKeys setupLogKeys
	ProgressKeys progressKeys
}

// previewKeys are the maximized preview's and `bosun follow`'s keys. The scroll
// pair also pages every modal; Live shares "G" with Bottom, never shown together.
type previewKeys struct {
	ScrollUp, ScrollDown, Live, Attach key.Binding
}

// confirmKeys are the remove confirmation's own keys.
type confirmKeys struct {
	Remove, RemoveBranch, Force, Diff key.Binding
}

// diffKeys are the diff summary screen's own keys.
type diffKeys struct {
	Open, NextRepo, StatOnly key.Binding
}

// setupLogKeys are the setup log screen's own keys.
type setupLogKeys struct {
	Rerun, RerunAll key.Binding
}

// progressKeys are the creation progress screen's own keys.
type progressKeys struct {
	Background key.Binding
}

// esc backs out and ctrl+c quits on every screen; neither is configurable.
const (
	esc   = "esc"
	ctrlC = "ctrl+c"
)

// newKeyMap builds every binding from b; nil b reads as the defaults.
func newKeyMap(b keymap.Bindings) keyMap {
	dash := func(action keymap.ActionName) key.Binding { return bindingFor(b, keymap.ScreenDashboard, action) }
	prev := func(action keymap.ActionName) key.Binding { return bindingFor(b, keymap.ScreenPreview, action) }
	conf := func(action keymap.ActionName) key.Binding { return bindingFor(b, keymap.ScreenConfirm, action) }
	diff := func(action keymap.ActionName) key.Binding { return bindingFor(b, keymap.ScreenDiff, action) }
	setup := func(action keymap.ActionName) key.Binding { return bindingFor(b, keymap.ScreenSetupLog, action) }

	quit := dash(keymap.Quit)
	quit.SetKeys(slices.Concat(quit.Keys(), []string{ctrlC})...)
	quit.SetEnabled(true)

	k := keyMap{
		Up:              dash(keymap.Up),
		Down:            dash(keymap.Down),
		Top:             dash(keymap.Top),
		Bottom:          dash(keymap.Bottom),
		NextWaiting:     dash(keymap.NextWaiting),
		NextAttention:   dash(keymap.NextAttention),
		Attach:          dash(keymap.Attach),
		MaximizePreview: dash(keymap.MaximizePreview),
		TogglePreview:   dash(keymap.TogglePreview),
		Diff:            dash(keymap.Diff),
		SetupLog:        dash(keymap.SetupLog),
		RerunSetup:      dash(keymap.RerunSetup),
		OpenPR:          dash(keymap.OpenPR),
		Restart:         dash(keymap.Restart),
		Remove:          dash(keymap.Remove),
		Refresh:         dash(keymap.Refresh),
		RefreshPRs:      dash(keymap.RefreshPRs),
		Expand:          dash(keymap.Expand),
		Filter:          dash(keymap.Filter),
		Sort:            dash(keymap.Sort),
		New:             dash(keymap.New),
		Rename:          dash(keymap.Rename),
		Help:            dash(keymap.Help),
		Quit:            quit,
		Esc:             key.NewBinding(key.WithKeys(esc), key.WithHelp(esc, "cancel")),
		ErrorDetail:     dash(keymap.ErrorDetail),

		PreviewKeys: previewKeys{
			ScrollUp:   prev(keymap.ScrollUp),
			ScrollDown: prev(keymap.ScrollDown),
			Live:       prev(keymap.Live),
			Attach:     prev(keymap.Attach),
		},
		ConfirmKeys: confirmKeys{
			Remove:       conf(keymap.Remove),
			RemoveBranch: conf(keymap.RemoveBranch),
			Force:        conf(keymap.Force),
			Diff:         conf(keymap.Diff),
		},
		DiffKeys: diffKeys{
			Open:     diff(keymap.Open),
			NextRepo: diff(keymap.NextRepo),
			StatOnly: diff(keymap.StatOnly),
		},
		SetupLogKeys: setupLogKeys{
			Rerun:    setup(keymap.Rerun),
			RerunAll: setup(keymap.RerunAll),
		},
		ProgressKeys: progressKeys{
			Background: bindingFor(b, keymap.ScreenProgress, keymap.Background),
		},
	}
	return k
}

// bindingFor builds one action's binding from the keymap table. An action with
// no keys is disabled, which keeps it off the menu, help and every footer.
func bindingFor(b keymap.Bindings, screen keymap.ScreenName, action keymap.ActionName) key.Binding {
	keys := b.Keys(screen, action)
	if len(keys) == 0 {
		return key.NewBinding(key.WithDisabled())
	}
	return key.NewBinding(key.WithKeys(keys...), key.WithHelp(b.Label(screen, action), keymap.Lookup(screen, action).Help))
}

// bindingsFor is cfg's resolved bindings, or nil (the defaults) without a config.
func bindingsFor(cfg *config.Config) keymap.Bindings {
	if cfg == nil {
		return nil
	}
	return cfg.Bindings
}

// moveHint names a screen's up and down keys for a footer: glyph while both
// keep their defaults, else the bound labels joined by "/".
func moveHint(b keymap.Bindings, screen keymap.ScreenName, glyph string) string {
	var labels []string
	same := true
	for _, action := range []keymap.ActionName{keymap.Up, keymap.Down} {
		same = same && slices.Equal(b.Keys(screen, action), keymap.Lookup(screen, action).Defaults)
		if l := b.ShortLabel(screen, action); l != "" {
			labels = append(labels, l)
		}
	}
	if same {
		return glyph
	}
	return strings.Join(labels, "/")
}

// hint spells b as "key desc" for a footer, or "" when b is unbound.
func hint(b key.Binding) string {
	return hintAs(b, b.Help().Desc)
}

// hintAs is hint with the footer's own wording in place of b's description.
func hintAs(b key.Binding, desc string) string {
	if !b.Enabled() {
		return ""
	}
	return b.Help().Key + " " + desc
}

// keyPhrase formats b's key into format, or "" when b is unbound, so the
// clause naming it drops out.
func keyPhrase(b key.Binding, format string) string {
	if !b.Enabled() {
		return ""
	}
	return fmt.Sprintf(format, b.Help().Key)
}

// hints joins the non-empty footer parts with the footer's gap.
func hints(parts ...string) string {
	return joinPresent(menuSeparator, parts...)
}

// joinPresent joins the non-empty parts with sep.
func joinPresent(sep string, parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), sep)
}

// menuEntry pairs a binding with the task.Action gating it, so the dashboard
// and CLI refuse the same things. The zero Action never refuses.
type menuEntry struct {
	binding key.Binding
	action  task.Action

	// helpOnly keeps a binding off the key menu: movement explains itself, and
	// keyMenu appends help on its own.
	helpOnly bool
}

// entries lists every dashboard binding in display order; past the movement
// keys that is the menu's priority, dropped from the end when narrow. Remove is
// ungated so it stays the remedy in every degraded state.
func (k keyMap) entries() []menuEntry {
	return []menuEntry{
		{binding: k.Up, helpOnly: true}, {binding: k.Down, helpOnly: true},
		{binding: k.Top, helpOnly: true}, {binding: k.Bottom, helpOnly: true},
		{binding: k.Attach, action: task.ActionAttach},
		{binding: k.Diff, action: task.ActionDiff},
		{binding: k.Remove},
		{binding: k.New}, {binding: k.Filter}, {binding: k.NextWaiting}, {binding: k.NextAttention},
		{binding: k.Expand},
		{binding: k.Rename, action: task.ActionRename},
		{binding: k.SetupLog, action: task.ActionSetupLog},
		{binding: k.RerunSetup, action: task.ActionRerunSetup},
		{binding: k.Restart, action: task.ActionRestart},
		{binding: k.OpenPR}, {binding: k.Sort},
		{binding: k.MaximizePreview}, {binding: k.TogglePreview}, {binding: k.Refresh}, {binding: k.RefreshPRs},
		{binding: k.Quit}, {binding: k.Help, helpOnly: true},
	}
}

// all returns every dashboard binding in display order.
func (k keyMap) all() []key.Binding {
	entries := k.entries()
	out := make([]key.Binding, len(entries))
	for i, e := range entries {
		out[i] = e.binding
	}
	return out
}

// screenKeys names the screen and the keys help shows for it.
func (k keyMap) screenKeys(s screen) (name string, bindings []key.Binding) {
	if s == screenPreviewMax {
		return "maximized preview", []key.Binding{
			k.PreviewKeys.ScrollUp, k.PreviewKeys.ScrollDown, k.PreviewKeys.Live, k.PreviewKeys.Attach, k.Esc,
		}
	}
	return "dashboard", k.all()
}
