package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/keymap"
)

// findDiag returns the first diagnostic keyed to key.
func findDiag(ds []Diagnostic, key string) (Diagnostic, bool) {
	for _, d := range ds {
		if d.Key == key {
			return d, true
		}
	}
	return Diagnostic{}, false
}

// hasDiag reports whether any diagnostic keyed to key mentions want.
func hasDiag(ds []Diagnostic, key, want string) bool {
	for _, d := range ds {
		if d.Key == key && strings.Contains(d.Message, want) {
			return true
		}
	}
	return false
}

// writeCfg writes a config and git-looking repoDirs under a temp $HOME.
func writeCfg(t *testing.T, body string, repoDirs ...string) (string, string) {
	t.Helper()
	home := t.TempDir()
	for _, d := range repoDirs {
		if err := os.MkdirAll(filepath.Join(home, d, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(home, "config.toml")
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(body, "$HOME", home)), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, home
}

func TestLoadValid(t *testing.T) {
	path, home := writeCfg(t, `
[[repo]]
name = "backend"
path = "$HOME/backend"

[[repo]]
name = "shared"
path = "$HOME/shared"

[[workspace]]
name    = "app"
repos   = ["backend", "shared"]
primary = "backend"
`, "backend", "shared")

	cfg, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if diag.HasErrors() {
		t.Fatalf("errors = %+v, want none", diag.Errors)
	}
	r, ok := cfg.Repo("backend")
	if !ok {
		t.Fatal("repo backend missing")
	}
	if !r.Declared {
		t.Error("Declared = false, want true for a config-declared repo")
	}
	if !filepath.IsAbs(r.Path) {
		t.Errorf("Path = %q, want absolute", r.Path)
	}
}

func TestLoadWorktreeRootTilde(t *testing.T) {
	path, home := writeCfg(t, "worktree_root = \"~/my-worktrees\"\n")

	cfg, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if diag.HasErrors() {
		t.Fatalf("errors = %+v, want none", diag.Errors)
	}
	want := filepath.Join(home, "my-worktrees")
	if cfg.WorktreeRoot != want {
		t.Errorf("WorktreeRoot = %q, want %q", cfg.WorktreeRoot, want)
	}
}

// An empty worktree_root stays valid, leaving the default to paths.Resolve.
func TestLoadWorktreeRootEmptyStaysValid(t *testing.T) {
	path, home := writeCfg(t, "")

	cfg, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if diag.HasErrors() {
		t.Fatalf("errors = %+v, want none", diag.Errors)
	}
	if cfg.WorktreeRoot != "" {
		t.Errorf("WorktreeRoot = %q, want empty", cfg.WorktreeRoot)
	}
}

func TestLoadErrors(t *testing.T) {
	cases := []struct {
		name, body, wantKey, wantMsg string
	}{
		{"unknown key", "brnch_prefix = \"x/\"\n", "brnch_prefix", "unknown"},
		{"workspace unknown repo", `
[[workspace]]
name  = "app"
repos = ["nope"]
`, "workspace.app.repos", "not declared"},
		{"missing primary", `
[[repo]]
name = "a"
path = "$HOME/a"
[[repo]]
name = "b"
path = "$HOME/b"
[[workspace]]
name  = "app"
repos = ["a", "b"]
`, "workspace.app.primary", "required"},
		{"primary not a member", `
[[repo]]
name = "a"
path = "$HOME/a"
[[workspace]]
name    = "app"
repos   = ["a"]
primary = "b"
`, "workspace.app.primary", "not a member"},
		{"bad regexp", `
[agent.claude]
waiting_patterns = ["("]
`, "agent.claude.waiting_patterns", "invalid"},
		{"bad prompt mode", `
[agent.claude]
prompt_mode = "telepathy"
`, "agent.claude.prompt_mode", "must be"},
		{"argv mode without template", `
[agent.claude]
prompt_mode = "argv"
`, "agent.claude.prompt_args", "required"},
		{"ratio out of range", "preview_ratio = 1.5\n", "preview_ratio", "between"},
		{"negative duration", "poll_interval = \"-2s\"\n", "poll_interval", "positive"},
		{"zero pr interval", "pr_interval = \"0s\"\n", "pr_interval", "positive"},
		{"duplicate repo name", `
[[repo]]
name = "a"
path = "$HOME/a"
[[repo]]
name = "a"
path = "$HOME/b"
`, "repo.a", "duplicate"},
		{"workspace collides with repo", `
[[repo]]
name = "a"
path = "$HOME/a"
[[workspace]]
name  = "a"
repos = ["a"]
`, "workspace.a", "collides"},
		{"popup too narrow", "terminal_width = 5\n", "terminal_width", "between 10 and 100"},
		{"popup taller than the terminal", "terminal_height = 140\n", "terminal_height", "between 10 and 100"},
		{"negative full screen width", "terminal_full_below = -1\n", "terminal_full_below", "columns"},
		{"files popup too narrow", "files_width = 5\n", "files_width", "between 10 and 100"},
		{"files popup taller than the terminal", "files_height = 101\n", "files_height", "between 10 and 100"},
		{"files negative full screen width", "files_full_below = -1\n", "files_full_below", "columns"},
		{"lazygit popup too narrow", "lazygit_width = 5\n", "lazygit_width", "between 10 and 100"},
		{"lazygit negative full screen width", "lazygit_full_below = -1\n", "lazygit_full_below", "columns"},
		{"bad tmux socket", "tmux_socket = \"../evil\"\n", "tmux_socket", "path separator"},
		{"color that is not one", "selected_row_color = \"cornflower\"\n", "selected_row_color", "is not a color"},
		{"unknown detach key", "detach_key = \"Meta-Wibble\"\n", "detach_key", "is not a supported key"},
		{"relative worktree_root", "worktree_root = \"wt\"\n", "worktree_root", "must be absolute"},
		{"filesystem root worktree_root", "worktree_root = \"/\"\n", "worktree_root", "must not be the filesystem root"},
		{"filesystem root worktree_root uncleaned", "worktree_root = \"//..\"\n", "worktree_root", "must not be the filesystem root"},
		{"negative notify cooldown", "notify_cooldown = \"-5s\"\n", "notify_cooldown", "must not be negative"},
		{"notify command with no program", "notify_command = [\"\", \"{slug}\"]\n", "notify_command", "name a program"},
		{"zero topic interval", "topic_interval = \"0s\"\n", "topic_interval", "positive"},
		{"negative topic interval", "topic_interval = \"-1m\"\n", "topic_interval", "positive"},
		{"auto name that is no mode", "auto_name = \"sometimes\"\n", "auto_name", "must be follow"},
		{"merge method gh has no flag for", "merge_method = \"fast-forward\"\n", "merge_method", "must be squash, merge or rebase"},
		{"empty merge method", "merge_method = \"\"\n", "merge_method", "must be squash, merge or rebase"},
		{"label command with an empty first word", `
[agent.claude]
label_cmd = [" ", "{prompt}"]
`, "agent.claude.label_cmd", "name a program"},
		{"empty label command", `
[agent.claude]
label_cmd = []
`, "agent.claude.label_cmd", "name a program"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path, home := writeCfg(t, tc.body, "a", "b")
			_, diag, err := Load(path, home)
			if err != nil {
				t.Fatal(err)
			}
			if !hasDiag(diag.Errors, tc.wantKey, tc.wantMsg) {
				t.Errorf("diagnostics = %+v\nwant key %q containing %q", diag.Errors, tc.wantKey, tc.wantMsg)
			}
		})
	}
}

// A load error points at the key's own line, else its enclosing table's.
func TestLoadErrorLines(t *testing.T) {
	_, diag, err := Load("testdata/lines.toml", "/home/user")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		key      string
		wantLine int
	}{
		{"brnch_prefix", 2},
		{"preview_ratio", 3},
		{"repo.backend.path", 7},
		{"repo.shared.path", 9}, // no path key, so the [[repo]] header anchors it
		{"workspace.app.repos", 14},
		{"agent.claude.prompt_mode", 17},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			d, ok := findDiag(diag.Errors, tc.key)
			if !ok {
				t.Fatalf("no error for %s; errors = %+v", tc.key, diag.Errors)
			}
			if d.Line != tc.wantLine {
				t.Errorf("Line = %d, want %d", d.Line, tc.wantLine)
			}
			if want := fmt.Sprintf("%s:%d", tc.key, tc.wantLine); d.Where() != want {
				t.Errorf("Where() = %q, want %q", d.Where(), want)
			}
		})
	}
}

// A dotted key with no table to fall back to reports line zero.
func TestLoadErrorLineUnknownReportsZero(t *testing.T) {
	path, home := writeCfg(t, "agent.claude.prompt_mode = \"argv\"\n")

	_, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	d, ok := findDiag(diag.Errors, "agent.claude.prompt_args")
	if !ok {
		t.Fatalf("no error for agent.claude.prompt_args; errors = %+v", diag.Errors)
	}
	if d.Line != 0 {
		t.Errorf("Line = %d, want 0", d.Line)
	}
	if d.Where() != "agent.claude.prompt_args" {
		t.Errorf("Where() = %q, want the bare key", d.Where())
	}
}

// The tmux key pattern accepts its allowlist and what legacyKeyPattern still accepts.
func TestTmuxKeyPattern(t *testing.T) {
	cases := []struct {
		key             string
		allowed, legacy bool
	}{
		{"C-]", true, true},
		{`C-\`, true, false},
		{"C-a", true, true},
		{"C-y", true, true},
		{"M-t", true, true},
		{"M-g", true, true},
		{"M-A", true, true},
		{"M-0", true, true},
		{"M-]", true, true},
		{"M--", true, true},
		{"F1", true, true},
		{"F12", true, true},
		{"C-[", false, true},
		{"C-c", false, true},
		{"C-d", false, true},
		{"C-h", false, true},
		{"C-i", false, true},
		{"C-j", false, true},
		{"C-m", false, true},
		{"C-q", false, true},
		{"C-s", false, true},
		{"C-z", false, true},
		{"C-A", false, true},
		{"C-0", false, true},
		{"C-/", false, true},
		{"C-;", false, false},
		{"C-'", false, false},
		{"M-;", false, false},
		{"M-'", false, false},
		{`M-\`, false, false},
		{"F13", false, false},
		{"Meta-Wibble", false, false},
		{"", false, false},
	}
	for _, tc := range cases {
		if got := tmuxKeyPattern.MatchString(tc.key); got != tc.allowed {
			t.Errorf("tmuxKeyPattern.MatchString(%q) = %v, want %v", tc.key, got, tc.allowed)
		}
		if got := legacyKeyPattern.MatchString(tc.key); got != tc.legacy {
			t.Errorf("legacyKeyPattern.MatchString(%q) = %v, want %v", tc.key, got, tc.legacy)
		}
	}
}

// Color settings accept "none", 0 to 255 and hex spellings, and reject anything past 255.
func TestValidColor(t *testing.T) {
	cases := []struct {
		color string
		want  bool
	}{
		{"none", true},
		{"0", true},
		{"4", true},
		{"255", true},
		{"#abc", true},
		{"#A1b2C3", true},
		{"256", false},
		{"999", false},
		{"-1", false},
		{"#ab", false},
		{"#abcd", false},
		{"cornflower", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := validColor(tc.color); got != tc.want {
			t.Errorf("validColor(%q) = %v, want %v", tc.color, got, tc.want)
		}
	}
}

// Load errors on some tmux key problems and only warns on others.
func TestLoadValidatesTheTmuxKeys(t *testing.T) {
	cases := []struct {
		name, body string
		// errKey and warnKey name the expected error and warning; empty expects none.
		errKey, warnKey, msg string
		wantTerminalKey      string
		wantDeclared         bool
	}{
		{"default terminal key", "", "", "", "", `C-\`, false},
		{"escape byte", "terminal_key = \"C-[\"\n", "terminal_key", "", "not a supported key", "", true},
		{"enter", "terminal_key = \"C-m\"\n", "terminal_key", "", "not a supported key", "", true},
		{"interrupt", "terminal_key = \"C-c\"\n", "terminal_key", "", "not a supported key", "", true},
		{"tab", "terminal_key = \"C-i\"\n", "terminal_key", "", "not a supported key", "", true},
		{"meta chord", "terminal_key = \"M-t\"\n", "", "", "", "M-t", true},
		{"function key", "terminal_key = \"F12\"\n", "", "", "", "F12", true},
		{"C-] beside another detach key", "detach_key = \"F12\"\nterminal_key = \"C-]\"\n", "", "", "", "C-]", true},
		{"legacy detach key", "detach_key = \"C-h\"\n", "", "detach_key", "may not fire", `C-\`, false},
		{"explicit collision", "terminal_key = \"C-]\"\n", "terminal_key", "", `must differ from detach_key "C-]"`, "", true},
		{"default collision", "detach_key = 'C-\\'\n", "", "terminal_key", "nothing is bound to it", "", false},
		{"unbound", "terminal_key = []\n", "", "", "", "", true},
		{"two keys", "terminal_key = ['C-\\', \"M-t\"]\n", "", "", "", `C-\ or M-t`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path, home := writeCfg(t, tc.body)
			cfg, diag, err := Load(path, home)
			if err != nil {
				t.Fatal(err)
			}
			wantErrors, wantWarnings := 0, 0
			if tc.errKey != "" {
				wantErrors = 1
				if !hasDiag(diag.Errors, tc.errKey, tc.msg) {
					t.Errorf("errors = %+v, want one on %s mentioning %q", diag.Errors, tc.errKey, tc.msg)
				}
			}
			if tc.warnKey != "" {
				wantWarnings = 1
				if !hasDiag(diag.Warnings, tc.warnKey, tc.msg) {
					t.Errorf("warnings = %+v, want one on %s mentioning %q", diag.Warnings, tc.warnKey, tc.msg)
				}
			}
			if len(diag.Errors) != wantErrors || len(diag.Warnings) != wantWarnings {
				t.Errorf("errors = %+v, warnings = %+v, want %d and %d", diag.Errors, diag.Warnings, wantErrors, wantWarnings)
			}
			if cfg.TerminalKey.String() != tc.wantTerminalKey {
				t.Errorf("TerminalKey = %q, want %q", cfg.TerminalKey, tc.wantTerminalKey)
			}
			if got := cfg.declared["terminal_key"]; got != tc.wantDeclared {
				t.Errorf("declared[terminal_key] = %v, want %v", got, tc.wantDeclared)
			}
		})
	}
}

// repoNameCfg writes one [[repo]] named exactly spelled on line 2.
func repoNameCfg(t *testing.T, spelled string) (string, string) {
	t.Helper()
	return writeCfg(t, "[[repo]]\nname = "+spelled+"\npath = \"$HOME/r\"\n", "r")
}

// A repo name that is not one path component is refused, naming the key, line and rule.
func TestLoadRejectsARepoNameThatIsNotOnePathComponent(t *testing.T) {
	// wantLine is 0 where the file escapes the name, so scanKeyLines cannot place it.
	cases := []struct {
		name        string // subtest name, since a repo name can carry a control character
		spelled     string // the name as the file spells it
		repoName    string // the same name after decoding
		wantProblem string
		wantLine    int
	}{
		{"slash", `"a/b"`, "a/b", "path separator", 2},
		{"parent traversal", `"../evil"`, "../evil", "path separator", 2},
		{"current directory", `"."`, ".", "relative directory reference", 2},
		{"parent directory", `".."`, "..", "relative directory reference", 2},
		{"leading dash", `"-rf"`, "-rf", "starts with a dash", 2},
		{"backslash", `"a\\b"`, `a\b`, "path separator", 0},
		{"newline", `"a\nb"`, "a\nb", "control character", 0},
		{"nul", "\"a\\u0000b\"", "a\x00b", "control character", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path, home := repoNameCfg(t, tc.spelled)
			cfg, diag, err := Load(path, home)
			if err != nil {
				t.Fatal(err)
			}
			key := "repo." + tc.repoName + ".name"
			d, ok := findDiag(diag.Errors, key)
			if !ok {
				t.Fatalf("no error for %q; errors = %+v", key, diag.Errors)
			}
			if d.Line != tc.wantLine {
				t.Errorf("Line = %d, want %d", d.Line, tc.wantLine)
			}
			if !strings.Contains(d.Message, tc.wantProblem) {
				t.Errorf("message = %q, want it to name the problem %q", d.Message, tc.wantProblem)
			}
			if !strings.Contains(d.Message, "single path component") {
				t.Errorf("message = %q, want it to say a repo name is a single path component", d.Message)
			}
			if strings.Contains(d.Message, "environment variable") {
				t.Errorf("message = %q, want the rejection stated in terms of paths, not environment variables", d.Message)
			}
			if _, ok := cfg.Repo(tc.repoName); ok {
				t.Errorf("repo %q survived validation, want it dropped", tc.repoName)
			}
		})
	}
}

// A repo name with a space is one path component and loads, though agent.RepoEnvName
// rejects it.
func TestLoadAcceptsARepoNameThatIsOnePathComponent(t *testing.T) {
	for _, name := range []string{"backend", "acme-api", "index.services", "Backend_2", "a b", "a-.b"} {
		t.Run(name, func(t *testing.T) {
			path, home := repoNameCfg(t, strconv.Quote(name))
			cfg, diag, err := Load(path, home)
			if err != nil {
				t.Fatal(err)
			}
			if diag.HasErrors() {
				t.Fatalf("errors = %+v, want none", diag.Errors)
			}
			if _, ok := cfg.Repo(name); !ok {
				t.Errorf("repo %q was dropped, want it kept", name)
			}
		})
	}
}

func TestLoadWarnsOnUnreachableRepo(t *testing.T) {
	path, home := writeCfg(t, `
[[repo]]
name = "gone"
path = "$HOME/not-there"

[[repo]]
name = "here"
path = "$HOME/here"
`, "here")

	cfg, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if diag.HasErrors() {
		t.Fatalf("errors = %+v, want warnings only", diag.Errors)
	}
	if len(diag.Warnings) != 1 {
		t.Fatalf("warnings = %+v, want exactly one", diag.Warnings)
	}
	if _, ok := cfg.Repo("gone"); ok {
		t.Error("unreachable repo is still present, want it dropped")
	}
	if _, ok := cfg.Repo("here"); !ok {
		t.Error("reachable repo was dropped")
	}
}

func TestLoadWarnsOnNonGitPath(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "plain"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "config.toml")
	body := "[[repo]]\nname = \"plain\"\npath = \"" + filepath.Join(home, "plain") + "\"\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if len(diag.Warnings) != 1 || !strings.Contains(diag.Warnings[0].Message, "not a git repository") {
		t.Errorf("warnings = %+v", diag.Warnings)
	}
}

// A ready pattern needing a literal space before $ warns, since captured lines lose
// trailing spaces.
func TestLoadWarnsOnUnstrippableReadyPattern(t *testing.T) {
	path, home := writeCfg(t, `
[agent.custom]
cmd = "custom"
prompt_mode = "send_keys"
ready_pattern = "> $"
`)
	cfg, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if diag.HasErrors() {
		t.Fatalf("errors = %+v, want warnings only: the config must still load", diag.Errors)
	}
	if !hasDiag(diag.Warnings, "agent.custom.ready_pattern", "tmux strips trailing spaces") {
		t.Errorf("warnings = %+v, want one on agent.custom.ready_pattern naming that tmux strips trailing spaces", diag.Warnings)
	}
	if a, ok := cfg.Agents["custom"]; !ok || a.ReadyPattern != "> $" {
		t.Errorf("agent = %+v, want it still present and usable with its own pattern", cfg.Agents["custom"])
	}
}

// A ready pattern using the optional \s* form loads without a warning.
func TestLoadNoWarningForCorrectedReadyPattern(t *testing.T) {
	path, home := writeCfg(t, `
[agent.custom]
cmd           = "custom"
prompt_mode   = "send_keys"
ready_pattern = ">\\s*$"
`)
	_, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if len(diag.Warnings) != 0 {
		t.Errorf("warnings = %+v, want none for the \\s* form", diag.Warnings)
	}
}

func TestLoadNoWarningWhenSpaceNotBeforeAnchor(t *testing.T) {
	path, home := writeCfg(t, `
[agent.custom]
waiting_patterns = ["Add .* to the chat here$"]
`)
	_, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if len(diag.Warnings) != 0 {
		t.Errorf("warnings = %+v, want none: the space is not immediately before the anchor", diag.Warnings)
	}
}

// A space inside a character class such as "[> ]" is optional, so it draws no warning.
func TestLoadNoWarningForSpaceInsideCharacterClass(t *testing.T) {
	path, home := writeCfg(t, `
[agent.custom]
busy_patterns = ["[> ]$"]
`)
	_, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if len(diag.Warnings) != 0 {
		t.Errorf("warnings = %+v, want none for a character class", diag.Warnings)
	}
}

// Busy and waiting patterns needing a trailing space warn too.
func TestLoadWarnsOnUnstrippableBusyOrWaitingPattern(t *testing.T) {
	path, home := writeCfg(t, `
[agent.custom]
busy_patterns    = ["busy: $"]
waiting_patterns = ["waiting: $"]
`)
	_, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	wantKeys := map[string]bool{
		"agent.custom.busy_patterns":    false,
		"agent.custom.waiting_patterns": false,
	}
	for _, d := range diag.Warnings {
		if _, ok := wantKeys[d.Key]; ok {
			wantKeys[d.Key] = true
		}
	}
	for key, found := range wantKeys {
		if !found {
			t.Errorf("no warning for %s; warnings = %+v", key, diag.Warnings)
		}
	}
}

func TestLoadWorkspaceDropsOnUnreachableMember(t *testing.T) {
	path, home := writeCfg(t, `
[[repo]]
name = "gone"
path = "$HOME/not-there"

[[repo]]
name = "here"
path = "$HOME/here"

[[workspace]]
name  = "both"
repos = ["gone", "here"]

[[workspace]]
name  = "justhere"
repos = ["here"]
`, "here")

	cfg, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if diag.HasErrors() {
		t.Fatalf("errors = %+v, want none", diag.Errors)
	}
	if !hasDiag(diag.Warnings, "workspace.both", "unavailable") {
		t.Errorf("warnings = %+v, want one for workspace.both naming the unavailable repo", diag.Warnings)
	}
	if _, ok := cfg.Workspace("both"); ok {
		t.Error("workspace with an unreachable member is still present, want it dropped")
	}
	if _, ok := cfg.Workspace("justhere"); !ok {
		t.Error("workspace with no unreachable member was dropped, want it kept")
	}
}

func TestLoadWorkspaceDropsOnUnreachablePrimary(t *testing.T) {
	path, home := writeCfg(t, `
[[repo]]
name = "gone"
path = "$HOME/not-there"

[[repo]]
name = "here"
path = "$HOME/here"

[[workspace]]
name    = "app"
repos   = ["gone", "here"]
primary = "gone"
`, "here")

	cfg, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if diag.HasErrors() {
		t.Fatalf("errors = %+v, want none", diag.Errors)
	}
	if !hasDiag(diag.Warnings, "workspace.app", "unavailable") {
		t.Errorf("warnings = %+v, want one for workspace.app naming the unavailable primary", diag.Warnings)
	}
	if _, ok := cfg.Workspace("app"); ok {
		t.Error("workspace with an unreachable primary is still present, want it dropped")
	}
}

func TestLoadWorkspaceCollisionWithUnreachableRepoStillErrors(t *testing.T) {
	path, home := writeCfg(t, `
[[repo]]
name = "gone"
path = "$HOME/not-there"

[[workspace]]
name  = "gone"
repos = ["gone"]
`)

	_, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if !hasDiag(diag.Errors, "workspace.gone", "collides") {
		t.Errorf("errors = %+v, want a collision error for workspace.gone even though its repo is unreachable", diag.Errors)
	}
}

func TestLoadWorkspaceUnrelatedToUnreachableRepoSurvives(t *testing.T) {
	path, home := writeCfg(t, `
[[repo]]
name = "gone"
path = "$HOME/not-there"

[[repo]]
name = "here"
path = "$HOME/here"

[[workspace]]
name  = "justhere"
repos = ["here"]
`, "here")

	cfg, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if diag.HasErrors() {
		t.Fatalf("errors = %+v, want none", diag.Errors)
	}
	if _, ok := cfg.Workspace("justhere"); !ok {
		t.Error("workspace not referencing the unreachable repo was dropped, want it intact")
	}
}

func TestLoadWorkspaceWithUndeclaredMemberSurvives(t *testing.T) {
	path, home := writeCfg(t, `
[[workspace]]
name  = "app"
repos = ["nope"]
`)

	cfg, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if !hasDiag(diag.Errors, "workspace.app.repos", "not declared") {
		t.Errorf("errors = %+v, want workspace.app.repos naming the undeclared repo", diag.Errors)
	}
	if _, ok := cfg.Workspace("app"); !ok {
		t.Error("workspace referencing an undeclared repo was dropped, want it kept so doctor can report the error")
	}
}

func TestLoadWorkspaceWithEmptyReposDropped(t *testing.T) {
	path, home := writeCfg(t, `
[[workspace]]
name  = "app"
repos = []
`)

	cfg, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if !hasDiag(diag.Errors, "workspace.app.repos", "must list at least one repo") {
		t.Errorf("errors = %+v, want workspace.app.repos requiring at least one repo", diag.Errors)
	}
	if _, ok := cfg.Workspace("app"); ok {
		t.Error("workspace with an empty repos list is still present, want it dropped")
	}
}

func TestLoadWorkspaceWithEmptyNameDropped(t *testing.T) {
	path, home := writeCfg(t, `
[[workspace]]
repos = ["nope"]
`)

	cfg, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if !hasDiag(diag.Errors, "workspace", "every workspace needs a name") {
		t.Errorf("errors = %+v, want a workspace error for the missing name", diag.Errors)
	}
	if len(cfg.Workspaces) != 0 {
		t.Errorf("Workspaces = %+v, want the nameless workspace dropped", cfg.Workspaces)
	}
}

// Scan roots expand, and a missing root warns on its own key.
func TestScanRootsExpandAndReportUnreachable(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "code"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := Defaults()
	cfg.ScanRoots = []string{"~/code", "~/gone"}

	var diag Diagnostics
	validateScalars(&cfg, home, &diag)

	gone := filepath.Join(home, "gone")
	for i, want := range []string{filepath.Join(home, "code"), gone} {
		if cfg.ScanRoots[i] != want {
			t.Errorf("scan root %d = %q, want %q: a leading ~ must expand or discovery silently finds nothing",
				i, cfg.ScanRoots[i], want)
		}
	}
	if diag.HasErrors() {
		t.Fatalf("errors = %+v, want the missing root to warn, not brick the config", diag.Errors)
	}
	if !hasDiag(diag.Warnings, "scan_roots", gone+" is unreachable") {
		t.Errorf("warnings = %+v, want one on scan_roots naming %s as unreachable", diag.Warnings, gone)
	}
}

// Cycle keys error on a declared collision and warn on a default one.
func TestLoadValidatesTheCycleKeys(t *testing.T) {
	cases := []struct {
		name, body           string
		errKey, warnKey, msg string
		wantNext, wantPrev   string
	}{
		{"defaults", "", "", "", "", "M-.", "M-,"},
		{"both set", "next_key = \"M-]\"\nprev_key = \"M-[\"\n", "", "", "", "M-]", "M-["},
		{"escape byte", "next_key = \"C-[\"\n", "next_key", "", "not a supported key", "", "M-,"},
		{"declared collision", "prev_key = \"M-.\"\n", "prev_key", "", `must differ from next_key "M-."`, "M-.", ""},
		{"default collision", "detach_key = \"M-,\"\n", "", "prev_key", "nothing is bound to it", "M-.", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path, home := writeCfg(t, tc.body)
			cfg, diag, err := Load(path, home)
			if err != nil {
				t.Fatal(err)
			}
			wantErrors, wantWarnings := 0, 0
			if tc.errKey != "" {
				wantErrors = 1
				if !hasDiag(diag.Errors, tc.errKey, tc.msg) {
					t.Errorf("errors = %+v, want one on %s mentioning %q", diag.Errors, tc.errKey, tc.msg)
				}
			}
			if tc.warnKey != "" {
				wantWarnings = 1
				if !hasDiag(diag.Warnings, tc.warnKey, tc.msg) {
					t.Errorf("warnings = %+v, want one on %s mentioning %q", diag.Warnings, tc.warnKey, tc.msg)
				}
			}
			if len(diag.Errors) != wantErrors || len(diag.Warnings) != wantWarnings {
				t.Errorf("errors = %+v, warnings = %+v, want %d and %d", diag.Errors, diag.Warnings, wantErrors, wantWarnings)
			}
			if cfg.NextKey.String() != tc.wantNext || cfg.PrevKey.String() != tc.wantPrev {
				t.Errorf("NextKey, PrevKey = %q, %q, want %q, %q", cfg.NextKey, cfg.PrevKey, tc.wantNext, tc.wantPrev)
			}
		})
	}
}

// rootKeyCase is a config body and its expected lone error or warning (or
// none) mentioning msg, plus the loaded keys as TmuxKeys.String joins them.
type rootKeyCase struct {
	name, body           string
	errKey, warnKey, msg string
	want                 string
}

// runRootKeyCases checks each case's diagnostics and that field reads want.
func runRootKeyCases(t *testing.T, field string, key func(*Config) TmuxKeys, cases []rootKeyCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path, home := writeCfg(t, tc.body)
			cfg, diag, err := Load(path, home)
			if err != nil {
				t.Fatal(err)
			}
			wantErrors, wantWarnings := 0, 0
			if tc.errKey != "" {
				wantErrors = 1
				if !hasDiag(diag.Errors, tc.errKey, tc.msg) {
					t.Errorf("errors = %+v, want one on %s mentioning %q", diag.Errors, tc.errKey, tc.msg)
				}
			}
			if tc.warnKey != "" {
				wantWarnings = 1
				if !hasDiag(diag.Warnings, tc.warnKey, tc.msg) {
					t.Errorf("warnings = %+v, want one on %s mentioning %q", diag.Warnings, tc.warnKey, tc.msg)
				}
			}
			if len(diag.Errors) != wantErrors || len(diag.Warnings) != wantWarnings {
				t.Errorf("errors = %+v, warnings = %+v, want %d and %d", diag.Errors, diag.Warnings, wantErrors, wantWarnings)
			}
			if got := key(cfg).String(); got != tc.want {
				t.Errorf("%s = %q, want %q", field, got, tc.want)
			}
		})
	}
}

// The detach key validates in its list form too, empty and duplicate lists included.
func TestLoadValidatesTheDetachKey(t *testing.T) {
	runRootKeyCases(t, "DetachKey", func(c *Config) TmuxKeys { return c.DetachKey }, []rootKeyCase{
		{"default", "", "", "", "", "C-]"},
		{"list", "detach_key = [\"C-]\", \"M-q\"]\n", "", "", "", "C-] or M-q"},
		{"unsupported entry", "detach_key = [\"C-]\", \"Meta-Wibble\"]\n", "detach_key", "", `"Meta-Wibble" is not a supported key`, "C-]"},
		{"legacy entry", "detach_key = [\"C-]\", \"C-h\"]\n", "", "detach_key", `"C-h" may not fire`, "C-] or C-h"},
		{"listed twice", "detach_key = [\"C-]\", \"C-]\"]\n", "detach_key", "", `lists "C-]" twice`, "C-]"},
		{"empty", "detach_key = []\n", "detach_key", "", "must name at least one key", ""},
		{"second key on a default", "detach_key = [\"C-]\", \"M-e\"]\n", "", "files_key", `the default "M-e" is also detach_key`, "C-] or M-e"},
	})
}

func TestLoadValidatesThePRKey(t *testing.T) {
	runRootKeyCases(t, "PRKey", func(c *Config) TmuxKeys { return c.PRKey }, []rootKeyCase{
		{"default", "", "", "", "", "M-g"},
		{"set", "pr_key = \"M-b\"\n", "", "", "", "M-b"},
		{"escape byte", "pr_key = \"C-[\"\n", "pr_key", "", "not a supported key", ""},
		{"declared collision", "pr_key = \"M-,\"\n", "pr_key", "", `must differ from prev_key "M-,"`, ""},
		{"default collision", "detach_key = \"M-g\"\n", "", "pr_key", "nothing is bound to it", ""},
		{"listed twice", "pr_key = [\"M-b\", \"M-b\"]\n", "pr_key", "", `lists "M-b" twice`, "M-b"},
		{"unbound", "pr_key = []\n", "", "", "", ""},
	})
}

func TestLoadValidatesTheRenameKey(t *testing.T) {
	runRootKeyCases(t, "RenameKey", func(c *Config) TmuxKeys { return c.RenameKey }, []rootKeyCase{
		{"default", "", "", "", "", "M-n"},
		{"set", "rename_key = \"M-t\"\n", "", "", "", "M-t"},
		{"escape byte", "rename_key = \"C-[\"\n", "rename_key", "", "is not a supported key, " + keyRule, ""},
		{"collides with detach_key", "rename_key = \"C-]\"\n", "rename_key", "", `must differ from detach_key "C-]"`, ""},
		{"collides with terminal_key", "rename_key = 'C-\\'\n", "rename_key", "", `must differ from terminal_key "C-\\"`, ""},
		{"collides with next_key", "rename_key = \"M-.\"\n", "rename_key", "", `must differ from next_key "M-."`, ""},
		{"collides with prev_key", "rename_key = \"M-,\"\n", "rename_key", "", `must differ from prev_key "M-,"`, ""},
		{"collides with pr_key", "rename_key = \"M-g\"\n", "rename_key", "", `must differ from pr_key "M-g"`, ""},
		{"default collision", "detach_key = \"M-n\"\n", "", "rename_key", "nothing is bound to it", ""},
	})
}

func TestLoadValidatesTheFilesKey(t *testing.T) {
	runRootKeyCases(t, "FilesKey", func(c *Config) TmuxKeys { return c.FilesKey }, []rootKeyCase{
		{"default", "", "", "", "", "M-e"},
		{"set", "files_key = \"M-f\"\n", "", "", "", "M-f"},
		{"outside allowlist", "files_key = \"C-c\"\n", "files_key", "", "is not a supported key, " + keyRule, ""},
		{"collides with rename_key", "files_key = \"M-n\"\n", "files_key", "", `must differ from rename_key "M-n"`, ""},
		{"default collision", "rename_key = \"M-e\"\n", "", "files_key", "nothing is bound to it", ""},
		{"default collision with a second detach key", "detach_key = [\"C-]\", \"M-e\"]\n", "", "files_key", "nothing is bound to it", ""},
	})
}

func TestLoadValidatesTheLazygitKey(t *testing.T) {
	runRootKeyCases(t, "LazygitKey", func(c *Config) TmuxKeys { return c.LazygitKey }, []rootKeyCase{
		{"default", "", "", "", "", "M-l"},
		{"set", "lazygit_key = \"M-y\"\n", "", "", "", "M-y"},
		{"outside allowlist", "lazygit_key = \"C-c\"\n", "lazygit_key", "", "is not a supported key, " + keyRule, ""},
		{"collides with files_key", "lazygit_key = \"M-e\"\n", "lazygit_key", "", `must differ from files_key "M-e"`, ""},
		{"default collision", "files_key = \"M-l\"\n", "", "lazygit_key", "nothing is bound to it", ""},
	})
}

func TestLoadValidatesTheUploadKey(t *testing.T) {
	runRootKeyCases(t, "UploadKey", func(c *Config) TmuxKeys { return c.UploadKey }, []rootKeyCase{
		{"default", "", "", "", "", "M-u"},
		{"set", "upload_key = \"M-y\"\n", "", "", "", "M-y"},
		{"list", "upload_key = [\"M-u\", \"F5\"]\n", "", "", "", "M-u or F5"},
		{"outside allowlist", "upload_key = \"C-c\"\n", "upload_key", "", "is not a supported key, " + keyRule, ""},
		{"collides with lazygit_key", "upload_key = \"M-l\"\n", "upload_key", "", `must differ from lazygit_key "M-l"`, ""},
		{"default collision", "lazygit_key = \"M-u\"\n", "", "upload_key", "nothing is bound to it", ""},
		{"unbound", "upload_key = []\n", "", "", "", ""},
	})
}

func TestLoadValidatesTheActKey(t *testing.T) {
	runRootKeyCases(t, "ActKey", func(c *Config) TmuxKeys { return c.ActKey }, []rootKeyCase{
		{"default", "", "", "", "", "M-a"},
		{"set", "act_key = \"M-y\"\n", "", "", "", "M-y"},
		{"outside allowlist", "act_key = \"C-c\"\n", "act_key", "", "is not a supported key, " + keyRule, ""},
		{"collides with upload_key", "act_key = \"M-u\"\n", "act_key", "", `must differ from upload_key "M-u"`, ""},
		{"default collision", "upload_key = \"M-a\"\n", "", "act_key", "nothing is bound to it", ""},
		{"unbound", "act_key = []\n", "", "", "", ""},
	})
}

// The help key validates like the other root keys, its M-? default included.
func TestLoadValidatesTheHelpKey(t *testing.T) {
	runRootKeyCases(t, "HelpKey", func(c *Config) TmuxKeys { return c.HelpKey }, []rootKeyCase{
		{"default", "", "", "", "", "M-?"},
		{"set", "help_key = \"F1\"\n", "", "", "", "F1"},
		{"outside allowlist", "help_key = \"C-?\"\n", "help_key", "", "is not a supported key, " + keyRule, ""},
		{"collides with act_key", "help_key = \"M-a\"\n", "help_key", "", `must differ from act_key "M-a"`, ""},
		{"default collision", "act_key = \"M-?\"\n", "", "help_key", "nothing is bound to it", ""},
		{"question mark on another key", "pr_key = \"M-?\"\nhelp_key = \"M-h\"\n", "", "", "", "M-h"},
	})
}

// The flag key validates like the other root keys, its M-x default included.
func TestLoadValidatesTheFlagKey(t *testing.T) {
	runRootKeyCases(t, "FlagKey", func(c *Config) TmuxKeys { return c.FlagKey }, []rootKeyCase{
		{"default", "", "", "", "", "M-x"},
		{"set", "flag_key = \"F2\"\n", "", "", "", "F2"},
		{"collides with help_key", "flag_key = \"M-?\"\n", "flag_key", "", `must differ from help_key "M-?"`, ""},
		{"default collision", "help_key = \"M-x\"\n", "", "flag_key", "nothing is bound to it", ""},
		{"unbound", "flag_key = []\n", "", "", "", ""},
	})
}

// The PR refresh key validates like the other root keys, its M-r default included.
func TestLoadValidatesThePRRefreshKey(t *testing.T) {
	runRootKeyCases(t, "PRRefreshKey", func(c *Config) TmuxKeys { return c.PRRefreshKey }, []rootKeyCase{
		{"default", "", "", "", "", "M-r"},
		{"set", "pr_refresh_key = \"F3\"\n", "", "", "", "F3"},
		{"collides with flag_key", "pr_refresh_key = \"M-x\"\n", "pr_refresh_key", "", `must differ from flag_key "M-x"`, ""},
		{"default collision", "flag_key = \"M-r\"\n", "", "pr_refresh_key", "nothing is bound to it", ""},
		{"unbound", "pr_refresh_key = []\n", "", "", "", ""},
	})
}

// Every merge method decodes, and squash is the default.
func TestMergeMethodDecodesEachMethod(t *testing.T) {
	if got := Defaults().MergeMethod; got != gh.MergeSquash {
		t.Errorf("default MergeMethod = %q, want %q", got, gh.MergeSquash)
	}
	for _, method := range gh.MergeMethods {
		path, home := writeCfg(t, "merge_method = \""+method+"\"\n")
		cfg, diag, err := Load(path, home)
		if err != nil {
			t.Fatal(err)
		}
		if len(diag.Errors)+len(diag.Warnings) > 0 {
			t.Errorf("merge_method %q: diagnostics = %+v", method, diag)
		}
		if cfg.MergeMethod != method {
			t.Errorf("MergeMethod = %q, want %q", cfg.MergeMethod, method)
		}
	}
}

// The upload URL base accepts only http(s) with a host, trimming one trailing slash.
func TestLoadValidatesTheUploadURLBase(t *testing.T) {
	cases := []struct {
		name, value, want string
	}{
		{"default", "", "http://localhost:7780"},
		{"https", "https://files.example.com", "https://files.example.com"},
		{"trailing slash", "http://localhost:9000/", "http://localhost:9000"},
		{"path", "https://example.com/bosun/", "https://example.com/bosun"},
		{"no scheme", "localhost:7780", ""},
		{"other scheme", "ftp://localhost", ""},
		{"no host", "http://", ""},
		{"relative", "/u", ""},
		{"query", "http://localhost:7780?x=1", ""},
		{"empty query", "http://localhost:7780?", ""},
		{"fragment", "http://localhost:7780#top", ""},
		{"unparseable", "http://[::1", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := ""
			if tc.value != "" {
				body = fmt.Sprintf("upload_url_base = %q\n", tc.value)
			}
			path, home := writeCfg(t, body)
			cfg, diag, err := Load(path, home)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if len(diag.Errors) != 1 || !hasDiag(diag.Errors, "upload_url_base", "is not a base URL") {
					t.Errorf("errors = %+v, want one on upload_url_base", diag.Errors)
				}
				return
			}
			if diag.HasErrors() {
				t.Fatalf("errors = %+v, want none", diag.Errors)
			}
			if cfg.UploadURLBase != tc.want {
				t.Errorf("UploadURLBase = %q, want %q", cfg.UploadURLBase, tc.want)
			}
		})
	}
}

func TestLoadTrimsEditor(t *testing.T) {
	path, home := writeCfg(t, "editor = \"  code --wait  \"\n")
	cfg, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if diag.HasErrors() {
		t.Fatalf("errors = %+v, want none: editor takes no value beyond trimming", diag.Errors)
	}
	if cfg.Editor != "code --wait" {
		t.Errorf("Editor = %q, want %q trimmed", cfg.Editor, "code --wait")
	}
}

// The editor defaults empty, leaving the $VISUAL/$EDITOR fallback to the popup.
func TestLoadEditorDefaultsEmpty(t *testing.T) {
	path, home := writeCfg(t, "")
	cfg, _, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Editor != "" {
		t.Errorf("Editor = %q, want empty by default", cfg.Editor)
	}
}

// Load raises each [keys] diagnostic class and resolves the tables into Bindings.
func TestLoadResolvesTheKeyTables(t *testing.T) {
	cfg, diag, err := Load("testdata/keys.toml", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wantErrors := []Diagnostic{
		{Key: "keys.bogus", Line: 10},
		{Key: "keys.dashboard.launch", Line: 5},
		{Key: "keys.files.edit", Line: 8},
	}
	wantWarnings := []Diagnostic{
		{Key: "keys.dashboard.remove", Line: 2},
	}
	for _, set := range []struct {
		name      string
		got, want []Diagnostic
	}{{"errors", diag.Errors, wantErrors}, {"warnings", diag.Warnings, wantWarnings}} {
		if len(set.got) != len(set.want) {
			t.Errorf("%s = %+v, want %d", set.name, set.got, len(set.want))
		}
		for _, w := range set.want {
			if d, ok := findDiag(set.got, w.Key); !ok || d.Line != w.Line {
				t.Errorf("%s = %+v, want %s on line %d", set.name, set.got, w.Key, w.Line)
			}
		}
	}
	if msg := `lost its default "x" to rerun_setup, so the error banner cannot be dismissed`; !hasDiag(diag.Warnings, "keys.dashboard.remove", msg) {
		t.Errorf("warnings = %+v, want keys.dashboard.remove mentioning %q", diag.Warnings, msg)
	}
	if !hasDiag(diag.Errors, "keys.files.edit", `"F2" is not a key name`) {
		t.Errorf("errors = %+v, want the bad key named on keys.files.edit", diag.Errors)
	}
	for _, tc := range []struct {
		action keymap.ActionName
		want   []string
	}{
		{keymap.RerunSetup, []string{"x"}},
		{keymap.Remove, nil},
		{keymap.Rename, nil},
	} {
		if got := cfg.Bindings.Keys(keymap.ScreenDashboard, tc.action); !slices.Equal(got, tc.want) {
			t.Errorf("dashboard %s = %q, want %q", tc.action, got, tc.want)
		}
	}
}

func TestLoadWithoutKeysBindsTheDefaults(t *testing.T) {
	path, home := writeCfg(t, "")
	cfg, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if len(diag.Errors)+len(diag.Warnings) != 0 {
		t.Errorf("errors = %+v, warnings = %+v, want none", diag.Errors, diag.Warnings)
	}
	if !reflect.DeepEqual(cfg.Bindings, keymap.Default()) {
		t.Errorf("Bindings = %v, want keymap.Default()", cfg.Bindings)
	}
}

// The files popup keys are reserved, and a moved root key frees its old spelling.
func TestLoadReservesTheFilesPopupKeys(t *testing.T) {
	cases := []struct {
		name, body, key, want string
		warning               bool
	}{
		{name: "defaults"},
		{name: "files_key", body: "[keys.files]\nedit = [\"alt+e\"]\n", key: "keys.files.edit", want: `"alt+e" is files_key`},
		{name: "detach_key", body: "[keys.files]\nrefresh = [\"ctrl+]\"]\n", key: "keys.files.refresh", want: `"ctrl+]" is detach_key`},
		{name: "second detach_key", body: "detach_key = [\"C-]\", \"M-q\"]\n[keys.files]\nedit = [\"alt+q\"]\n", key: "keys.files.edit", want: `"alt+q" is detach_key`},
		{name: "terminal_key", body: "[keys.files]\nedit = [\"ctrl+\\\\\"]\n", key: "keys.files.edit", want: "is terminal_key"},
		{name: "lazygit_key", body: "[keys.files]\nedit = [\"alt+l\"]\n", key: "keys.files.edit", want: `"alt+l" is lazygit_key`},
		{name: "root key on a default", body: "terminal_key = \"C-u\"\n", key: "keys.files.page_up", want: `lost its default "ctrl+u" to terminal_key`, warning: true},
		{name: "moved files_key", body: "files_key = \"M-f\"\n[keys.files]\nedit = [\"alt+e\"]\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path, home := writeCfg(t, tc.body)
			_, diag, err := Load(path, home)
			if err != nil {
				t.Fatal(err)
			}
			got, other := diag.Errors, diag.Warnings
			if tc.warning {
				got, other = other, got
			}
			if len(other) != 0 {
				t.Errorf("unexpected diagnostics %+v", other)
			}
			if tc.want == "" {
				if len(got) != 0 {
					t.Errorf("diagnostics = %+v, want none", got)
				}
				return
			}
			if !hasDiag(got, tc.key, tc.want) || len(got) != 1 {
				t.Errorf("diagnostics = %+v, want one on %s containing %q", got, tc.key, tc.want)
			}
		})
	}
}

// Each malformed [keys] table shape is a diagnostic, not a decode error.
func TestLoadNamesMalformedKeyTables(t *testing.T) {
	cases := []struct{ name, body, key, want string }{
		{"keys is a string", "keys = \"x\"\n", "keys", "must be a table of [keys.<screen>] tables"},
		{"screen is a string", "[keys]\ndashboard = \"stop\"\n", "keys.dashboard", "must be a table of actions"},
		{"array of tables", "[[keys.dashboard]]\nrerun_setup = [\"z\"]\n", "keys.dashboard", "must be a table of actions"},
		{"action is a string", "[keys.dashboard]\nrerun_setup = \"z\"\n", "keys.dashboard.rerun_setup", "must be a list of key names"},
		{"action lists a number", "[keys.dashboard]\nrerun_setup = [1]\n", "keys.dashboard.rerun_setup", "must be a list of key names"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path, home := writeCfg(t, tc.body)
			_, diag, err := Load(path, home)
			if err != nil {
				t.Fatal(err)
			}
			if len(diag.Errors) != 1 || !hasDiag(diag.Errors, tc.key, tc.want) {
				t.Errorf("errors = %+v, want one on %s containing %q", diag.Errors, tc.key, tc.want)
			}
		})
	}
}

// AttachedKeys lists every setting with detach first, unbound settings included,
// each with a description.
func TestAttachedKeysListsEverySettingDetachFirst(t *testing.T) {
	cfg := Config{
		DetachKey:   TmuxKeys{"C-]", "C-q"},
		TerminalKey: TmuxKeys{`C-\`},
		NextKey:     TmuxKeys{"M-."},
		PrevKey:     TmuxKeys{"M-,"},
		PRKey:       TmuxKeys{"M-g"},
		RenameKey:   TmuxKeys{"M-n"},
		FilesKey:    TmuxKeys{"M-e"},
		HelpKey:     TmuxKeys{"M-?"},
	}
	want := []AttachedKey{
		{Setting: "detach_key", Keys: TmuxKeys{"C-]", "C-q"}},
		{Setting: "terminal_key", Keys: TmuxKeys{`C-\`}},
		{Setting: "next_key", Keys: TmuxKeys{"M-."}},
		{Setting: "prev_key", Keys: TmuxKeys{"M-,"}},
		{Setting: "pr_key", Keys: TmuxKeys{"M-g"}},
		{Setting: "rename_key", Keys: TmuxKeys{"M-n"}},
		{Setting: "files_key", Keys: TmuxKeys{"M-e"}},
		{Setting: "lazygit_key"},
		{Setting: "upload_key"},
		{Setting: "act_key"},
		{Setting: "help_key", Keys: TmuxKeys{"M-?"}},
		{Setting: "flag_key"},
		{Setting: "pr_refresh_key"},
	}
	got := cfg.AttachedKeys()
	for i, a := range got {
		if a.Description == "" {
			t.Errorf("%s has no description", a.Setting)
		}
		got[i].Description = ""
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AttachedKeys =\n%+v\nwant\n%+v", got, want)
	}
}
