package keymap

import (
	"slices"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestDefaultsResolveCleanly(t *testing.T) {
	b, problems := Resolve(nil, nil)
	if len(problems) > 0 {
		t.Fatalf("defaults report problems: %+v", problems)
	}
	for _, s := range screens {
		owner := map[string]ActionName{}
		for _, a := range s.Actions {
			if !slices.Equal(b[s.Name][a.Name], a.Defaults) {
				t.Errorf("%s.%s = %q, want defaults %q", s.Name, a.Name, b[s.Name][a.Name], a.Defaults)
			}
			for _, k := range a.Defaults {
				if !valid(normalize(k)) {
					t.Errorf("%s.%s default %q is not a valid key", s.Name, a.Name, k)
				}
				if other, taken := owner[k]; taken {
					t.Errorf("%s: %q is the default of both %s and %s", s.Name, k, other, a.Name)
				}
				owner[k] = a.Name
			}
		}
	}
}

func TestResolve(t *testing.T) {
	tests := []struct {
		name     string
		user     Tables
		reserved Reserved
		screen   ScreenName
		want     map[ActionName][]string
		problem  string // substring of the one expected problem's key and message
		warning  bool
	}{
		{
			name:   "override replaces the defaults",
			user:   Tables{"dashboard": {"rerun_setup": {"z"}}},
			screen: "dashboard",
			want:   map[ActionName][]string{"rerun_setup": {"z"}, "remove": {"x"}},
		},
		{
			name:    "default yields to a user key",
			user:    Tables{"dashboard": {"rerun_setup": {"N"}}},
			screen:  "dashboard",
			want:    map[ActionName][]string{"rerun_setup": {"N"}, "rename": {}},
			problem: `keys.dashboard.rename: lost its default "N" to rerun_setup, so rename has no key`,
			warning: true,
		},
		{
			name:    "default keeps its other keys",
			user:    Tables{"dashboard": {"rerun_setup": {"k"}}},
			screen:  "dashboard",
			want:    map[ActionName][]string{"up": {"up"}},
			problem: `keys.dashboard.up: lost its default "k" to rerun_setup and keeps "up"`,
			warning: true,
		},
		{
			name:    "two user keys collide",
			user:    Tables{"dashboard": {"diff": {"z"}, "remove": {"z", "X"}}},
			screen:  "dashboard",
			want:    map[ActionName][]string{"diff": {"z"}, "remove": {"X"}},
			problem: `keys.dashboard.remove: "z" is already bound to diff`,
		},
		{
			name:    "unbound remove leaves the error banner stuck",
			user:    Tables{"dashboard": {"remove": {}}},
			screen:  "dashboard",
			want:    map[ActionName][]string{"remove": {}},
			problem: "keys.dashboard.remove: has no key, so the error banner cannot be dismissed",
			warning: true,
		},
		{
			name:    "alt of a fixed key is fixed",
			user:    Tables{"files": {"close": {"alt+esc", "q"}}},
			screen:  "files",
			want:    map[ActionName][]string{"close": {"q"}},
			problem: `keys.files.close: "alt+esc" is fixed`,
		},
		{
			name:   "empty list unbinds",
			user:   Tables{"dashboard": {"rename": {}}},
			screen: "dashboard",
			want:   map[ActionName][]string{"rename": {}},
		},
		{
			name:    "required action emptied",
			user:    Tables{"dashboard": {"quit": {}}},
			screen:  "dashboard",
			problem: "keys.dashboard.quit: needs at least one key",
		},
		{
			name:    "required action loses its last default",
			user:    Tables{"files": {"edit": {"q"}}},
			screen:  "files",
			problem: "keys.files.close: needs at least one key",
		},
		{
			name:    "bad key name",
			user:    Tables{"files": {"edit": {"ctrl+enter"}}},
			screen:  "files",
			want:    map[ActionName][]string{"edit": {}},
			problem: `keys.files.edit: "ctrl+enter" is not a key name`,
		},
		{
			name:    "esc is fixed",
			user:    Tables{"files": {"close": {"esc", "q"}}},
			screen:  "files",
			want:    map[ActionName][]string{"close": {"q"}},
			problem: `keys.files.close: "esc" is fixed`,
		},
		{
			name:    "unknown table",
			user:    Tables{"dashbord": {"rerun_setup": {"z"}}},
			problem: "keys.dashbord: is not a key table",
		},
		{
			name:    "unknown action",
			user:    Tables{"files": {"rerun_setup": {"z"}}},
			problem: "keys.files.rerun_setup: is not an action on the files screen",
		},
		{
			name:    "preview scroll key clashes with a confirm key",
			user:    Tables{"preview": {"scroll_down": {"d"}}},
			problem: `keys.preview.scroll_down: "d" is also confirm.diff, and the remove confirmation answers both`,
		},
		{
			name:    "setup log key clashes with the dashboard's attach",
			user:    Tables{"setup_log": {"rerun": {"enter"}}},
			problem: `keys.setup_log.rerun: "enter" is also dashboard.attach, and the setup log answers both`,
		},
		{
			name:    "dashboard help clashes with a preview key",
			user:    Tables{"dashboard": {"help": {"G"}, "bottom": {"b"}}},
			problem: `keys.dashboard.help: "G" is also preview.live, and the maximized preview answers both`,
		},
		{
			name:     "reserved key refuses a user binding",
			user:     Tables{"files": {"edit": {"alt+e", "o"}}},
			reserved: Reserved{"files": {"alt+e": "files_key"}},
			screen:   "files",
			want:     map[ActionName][]string{"edit": {"o"}},
			problem:  `keys.files.edit: "alt+e" is files_key, which the files screen answers first`,
		},
		{
			name:     "reserved key takes a default",
			reserved: Reserved{"files": {"ctrl+u": "terminal_key"}},
			screen:   "files",
			want:     map[ActionName][]string{"page_up": {}},
			problem:  `keys.files.page_up: lost its default "ctrl+u" to terminal_key, so page_up has no key`,
			warning:  true,
		},
		{
			name:    "picker answers enter before up",
			user:    Tables{"dashboard": {"up": {"pgdown", "k"}}},
			problem: `keys.dashboard.up: "pgdown" is the workspace picker's own key, so it never reaches up`,
		},
		{
			name:    "help closes on help and pages with the preview keys",
			user:    Tables{"preview": {"scroll_up": {"?"}}},
			problem: `keys.preview.scroll_up: "?" is also dashboard.help, and the maximized preview answers both`,
		},
		{
			name:    "creation progress moves with dashboard up",
			user:    Tables{"preview": {"scroll_down": {"j"}}, "dashboard": {"down": {"J"}, "up": {"j"}}},
			problem: "the creation progress answers both",
		},
		{
			name:    "diff screen pages with the preview keys",
			user:    Tables{"preview": {"scroll_down": {"tab"}}},
			problem: `keys.preview.scroll_down: "tab" is also diff.next_repo, and the diff screen answers both`,
		},
		{
			name:    "remove yielded names what stops working",
			user:    Tables{"dashboard": {"rerun_setup": {"x"}}},
			screen:  "dashboard",
			want:    map[ActionName][]string{"remove": {}},
			problem: `keys.dashboard.remove: lost its default "x" to rerun_setup, so the error banner cannot be dismissed`,
			warning: true,
		},
		{
			name:    "unbound scroll key warns",
			user:    Tables{"preview": {"scroll_down": {}}},
			problem: "keys.preview.scroll_down: has no key, so help and the popups cannot page down",
			warning: true,
		},
		{
			name:    "required action yielded says where its key went",
			user:    Tables{"dashboard": {"help": {"q"}}},
			problem: `keys.dashboard.quit: needs at least one key, but lost its default "q" to help`,
		},
		{
			name:   "alt+space",
			user:   Tables{"dashboard": {"rerun_setup": {"alt+space"}}},
			screen: "dashboard",
			want:   map[ActionName][]string{"rerun_setup": {"alt+ "}},
		},
		{
			name:    "control characters in names are quoted",
			user:    Tables{"files": {"\x1b[31m": {"z"}}},
			problem: `keys.files."\x1b[31m": is not an action`,
		},
		{
			name:    "control characters in table names are quoted",
			user:    Tables{"\x1b[2J": {}},
			problem: `keys."\x1b[2J": is not a key table`,
		},
		{
			name:   "space and named keys",
			user:   Tables{"preview": {"scroll_down": {"space", "pgdown", "alt+j"}}},
			screen: "preview",
			want:   map[ActionName][]string{"scroll_down": {" ", "pgdown", "alt+j"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, problems := Resolve(tt.user, tt.reserved)
			for action, want := range tt.want {
				if got := b[tt.screen][action]; !slices.Equal(got, want) {
					t.Errorf("%s.%s = %q, want %q", tt.screen, action, got, want)
				}
			}
			if tt.problem == "" {
				if len(problems) > 0 {
					t.Fatalf("unexpected problems: %+v", problems)
				}
				return
			}
			if len(problems) != 1 {
				t.Fatalf("want one problem %q, got %+v", tt.problem, problems)
			}
			p := problems[0]
			if got := p.Key + ": " + p.Message; !strings.Contains(got, tt.problem) {
				t.Errorf("problem = %q, want it to contain %q", got, tt.problem)
			}
			if p.Warning != tt.warning {
				t.Errorf("warning = %v, want %v", p.Warning, tt.warning)
			}
		})
	}
}

func TestValidKeys(t *testing.T) {
	for _, k := range []string{"a", "G", "?", "/", "enter", "tab", "shift+tab", "pgup", "f12", "ctrl+u", `ctrl+\`, "alt+e", "alt+enter", "space", "delete"} {
		if !valid(normalize(k)) {
			t.Errorf("Valid(%q) = false, want true", k)
		}
	}
	for _, k := range []string{"", "ab", "ctrl+i", "ctrl+m", "C-u", "M-e", "super+a", "alt+", "runes", "\u0301", "界", "\x1b"} {
		if valid(normalize(k)) {
			t.Errorf("Valid(%q) = true, want false", k)
		}
	}
}

func TestLabel(t *testing.T) {
	b := Default()
	if got := b.Label(ScreenDashboard, Up); got != "↑/k" {
		t.Errorf("default up label = %q, want ↑/k", got)
	}
	b, _ = Resolve(Tables{"dashboard": {"up": {"i"}, "rerun_setup": {}}, "preview": {"live": {"space"}}}, nil)
	if got := b.Label(ScreenDashboard, Up); got != "i" {
		t.Errorf("rebound up label = %q, want i", got)
	}
	if got := b.Label(ScreenDashboard, RerunSetup); got != "" {
		t.Errorf("unbound rerun_setup label = %q, want empty", got)
	}
	b, _ = Resolve(Tables{"dashboard": {"up": {"i"}, "rerun_setup": {"alt+space"}}, "preview": {"live": {"space"}}}, nil)
	if got := b.Label(ScreenDashboard, RerunSetup); got != "alt-space" {
		t.Errorf("alt+space label = %q, want alt-space", got)
	}
	if got := b.Label(ScreenPreview, Live); got != "space" {
		t.Errorf("space label = %q, want space", got)
	}
	b, _ = Resolve(Tables{"preview": {"scroll_up": {"alt+shift+up"}}}, nil)
	if got := b.Label(ScreenPreview, ScrollUp); got != "alt-shift-up" {
		t.Errorf("modifier label = %q, want alt-shift-up", got)
	}
}

// Label names every key and ShortLabel only the first, for default labels and unbound
// actions too.
func TestLabelNamesEveryKeyAndShortLabelTheFirst(t *testing.T) {
	b := Default()
	if l, s := b.Label(ScreenDashboard, Up), b.ShortLabel(ScreenDashboard, Up); l != "↑/k" || s != "↑/k" {
		t.Errorf("default up: Label %q, ShortLabel %q, want ↑/k for both", l, s)
	}
	b, _ = Resolve(Tables{"dashboard": {"up": {"i", "alt+up"}, "remove": {"x", "delete"}, "rerun_setup": {}}}, nil)
	for _, c := range []struct {
		action       ActionName
		label, short string
	}{
		{Up, "i/alt-up", "i"},
		{Remove, "x/delete", "x"},
		{RerunSetup, "", ""},
	} {
		if got := b.Label(ScreenDashboard, c.action); got != c.label {
			t.Errorf("Label(%s) = %q, want %q", c.action, got, c.label)
		}
		if got := b.ShortLabel(ScreenDashboard, c.action); got != c.short {
			t.Errorf("ShortLabel(%s) = %q, want %q", c.action, got, c.short)
		}
	}
}

func TestResolveReportsInAStableOrder(t *testing.T) {
	user := Tables{"zeta": {}, "alpha": {}, "files": {"zz": {"a"}, "aa": {"b"}}}
	want := []string{"keys.alpha", "keys.zeta", "keys.files.aa", "keys.files.zz"}
	for range 20 {
		_, problems := Resolve(user, nil)
		var got []string
		for _, p := range problems {
			got = append(got, p.Key)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("problem keys = %q, want %q", got, want)
		}
	}
}

// FromTmux converts every shape the tmux-key allowlist accepts (M-x, C-x, C-\, C-], Fn).
func TestFromTmux(t *testing.T) {
	tests := []struct {
		tmuxKey string
		want    string
	}{
		{"", ""},
		{"M-e", "alt+e"},
		{"M-A", "alt+A"},
		{"M-,", "alt+,"},
		{"M-.", "alt+."},
		{"M-?", "alt+?"},
		{"C-t", "ctrl+t"},
		{`C-\`, `ctrl+\`},
		{"C-]", "ctrl+]"},
		{"F1", "f1"},
		{"F12", "f12"},
	}
	for _, tt := range tests {
		if got := FromTmux(tt.tmuxKey); got != tt.want {
			t.Errorf("FromTmux(%q) = %q, want %q", tt.tmuxKey, got, tt.want)
		}
	}
}

// FromTmux's output equals KeyMsg.String() for the same press.
func TestFromTmuxMatchesBubbleTea(t *testing.T) {
	tests := []struct {
		tmuxKey string
		msg     tea.KeyMsg
	}{
		{"M-e", tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}, Alt: true}},
		{"M-?", tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'?'}, Alt: true}},
		{"C-t", tea.KeyMsg{Type: tea.KeyCtrlT}},
		{`C-\`, tea.KeyMsg{Type: tea.KeyCtrlBackslash}},
		{"C-]", tea.KeyMsg{Type: tea.KeyCtrlCloseBracket}},
		{"F5", tea.KeyMsg{Type: tea.KeyF5}},
	}
	for _, tt := range tests {
		if got, want := FromTmux(tt.tmuxKey), tt.msg.String(); got != want {
			t.Errorf("FromTmux(%q) = %q, want %q (tea's own String())", tt.tmuxKey, got, want)
		}
	}
}

func TestNilBindingsReadDefaults(t *testing.T) {
	var b Bindings
	if got := b.Keys(ScreenDashboard, RerunSetup); !slices.Equal(got, []string{"u"}) {
		t.Errorf("nil Bindings rerun_setup = %q, want [u]", got)
	}
}
