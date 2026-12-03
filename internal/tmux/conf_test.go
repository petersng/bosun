package tmux

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/xexec"
)

// noServerRunner answers list-sessions as an absent server does, so EnsureConf
// writes without a real tmux.
func noServerRunner() xexec.Runner {
	return testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Line: "tmux -L sock -f /dev/null list-sessions"}: {
			Err: &xexec.ExitError{Stderr: "no server running on /tmp/tmux-1000/sock"},
		},
	})
}

// newConfServer starts a server on a generated conf for the two keys, returning
// the client and the (not yet existing) user conf path it sources.
func newConfServer(t *testing.T, detachKey, terminalKey string) (Client, string) {
	t.Helper()
	c := newTestClient(t)
	dir := t.TempDir()
	c.ConfPath = filepath.Join(dir, "tmux.conf")
	userConfPath := filepath.Join(dir, "user.conf")
	if err := EnsureConf(ctx(t), c, c.ConfPath, ConfOptions{DetachKey: []string{detachKey}, TerminalKey: []string{terminalKey}, UserConfPath: userConfPath}); err != nil {
		t.Fatalf("initial EnsureConf: %v", err)
	}
	newSession(t, c, "mysess", 80, 24, "cat")
	return c, userConfPath
}

// liveKeysCarrying returns the sorted root-table keys whose live binding marker claims.
func liveKeysCarrying(t *testing.T, c Client, marker string) []string {
	t.Helper()
	bindings, err := rootBindings(ctx(t), c)
	if err != nil {
		t.Fatalf("rootBindings: %v", err)
	}
	var keys []string
	for key, command := range bindings {
		if markerOf(command) == marker {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// tmux skips a whole conf over one unreadable format or flag, so the default
// binding is proven on a real server.
func TestDefaultPopupBindingLoadsOnARealServer(t *testing.T) {
	c := newTestClient(t)
	dir := t.TempDir()
	c.ConfPath = filepath.Join(dir, "tmux.conf")
	opts := ConfOptions{
		DetachKey:    []string{"C-]"},
		TerminalKey:  []string{"C-\\"},
		Popup:        DefaultPopupSize,
		UserConfPath: filepath.Join(dir, "user.conf"),
	}
	if err := EnsureConf(ctx(t), c, c.ConfPath, opts); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}
	newSession(t, c, "mysess", 80, 24, "cat")

	if got := liveKeysCarrying(t, c, toolMarker(ToolShell)); !slices.Equal(got, []string{"C-\\"}) {
		t.Errorf("live popup keys = %v, want [C-\\]: tmux rejected the generated conf", got)
	}
	if got := liveKeysCarrying(t, c, detachMarker); !slices.Equal(got, []string{"C-]"}) {
		t.Errorf("live detach keys = %v, want [C-]]", got)
	}
}

func TestConfContainsLoadBearingSettings(t *testing.T) {
	conf := renderConf(ConfOptions{DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}, Popup: DefaultPopupSize, UserConfPath: "/home/user/.config/bosun/tmux.conf"})
	lines := strings.Split(strings.TrimRight(conf, "\n"), "\n")

	for _, want := range []string{
		"set -g status off",
		"set -g remain-on-exit on",
		"set -g remain-on-exit-format ''",
		detachBinding("C-]"),
		toolBinding("C-\\", ToolShell, DefaultPopupSize, nil),
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("renderConf() missing the line %q\ngot:\n%s", want, conf)
		}
	}
	// A zero StatusBar must draw nothing at all, not even the rule that
	// only makes sense above a bar job.
	for _, unwanted := range []string{"status-format", "status 3", "━"} {
		if strings.Contains(conf, unwanted) {
			t.Errorf("renderConf() with a zero StatusBar contains %q, want none of the status bar settings\ngot:\n%s", unwanted, conf)
		}
	}

	last := lines[len(lines)-1]
	want := `source-file -q "/home/user/.config/bosun/tmux.conf"`
	if last != want {
		t.Errorf("last line = %q, want %q, so the user's own settings load last and win", last, want)
	}
}

// The PR link and rename popup lines keep their exact bytes;
// TestShellBindingRendersTheDefaultKeyExactly pins the shell line.
func TestPopupLinesKeepTheirBytes(t *testing.T) {
	conf := renderConf(ConfOptions{
		DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}, Popup: DefaultPopupSize,
		PRKey: []string{"M-g"}, PRLinkCommand: []string{"/bin/bosun", "pr-link"},
		RenameKey: []string{"M-n"}, RenameCommand: []string{"/bin/bosun", "rename"},
		UserConfPath: "/u/tmux.conf",
	})
	lines := strings.Split(strings.TrimRight(conf, "\n"), "\n")

	pr := `bind -n 'M-g' if -F '#{m:bosun/*,#{session_name}}' { run-shell -b '"/bin/bosun" "pr-link" "--open" #{q:session_name} #{q:client_name} #{client_width} #{client_height}' }`
	rename := `bind -n 'M-n' if -F '#{m:bosun/*,#{session_name}}' { display-popup -EE -w 60% -h 30% '/bin/bosun' 'rename' }`

	for _, want := range []string{pr, rename} {
		if !slices.Contains(lines, want) {
			t.Errorf("renderConf() missing the pinned line:\nwant %q\ngot:\n%s", want, conf)
		}
	}
}

// A conf path escapes every character tmux's lexer or source-file's glob would act on.
func TestQuoteConfPathEscapesWhatTmuxActsOn(t *testing.T) {
	cases := []struct{ path, want string }{
		{`/a/plain/tmux.conf`, `"/a/plain/tmux.conf"`},
		{`/a/with space/tmux.conf`, `"/a/with space/tmux.conf"`},
		{`/a/o'brien/tmux.conf`, `"/a/o'brien/tmux.conf"`},
		{`/a/hash#dir/tmux.conf`, `"/a/hash#dir/tmux.conf"`},
		{`/a/say"hi"/tmux.conf`, `"/a/say\"hi\"/tmux.conf"`},
		{`/a/$HOME/tmux.conf`, `"/a/\$HOME/tmux.conf"`},
		{`/a/back\slash/tmux.conf`, `"/a/back\\\\slash/tmux.conf"`},
		{`/a/star*/tmux.conf`, `"/a/star\\*/tmux.conf"`},
		{`/a/q?/tmux.conf`, `"/a/q\\?/tmux.conf"`},
		{`/a/[set]/tmux.conf`, `"/a/\\[set]/tmux.conf"`},
	}
	for _, c := range cases {
		if got := quoteConfPath(c.path); got != c.want {
			t.Errorf("quoteConfPath(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}

func TestConfTemplatesTheDetachKey(t *testing.T) {
	conf := renderConf(ConfOptions{DetachKey: []string{"F12"}, TerminalKey: []string{"C-\\"}, UserConfPath: "/home/user/.config/bosun/tmux.conf"})

	if !strings.Contains(conf, detachBinding("F12")) {
		t.Errorf("renderConf(%q, ...) missing %q\ngot:\n%s", "F12", detachBinding("F12"), conf)
	}
	if strings.Contains(conf, "C-]") {
		t.Errorf("renderConf(%q, ...) still contains the default key C-]\ngot:\n%s", "F12", conf)
	}
}

func TestConfOmitsThePopupLineWithoutATerminalKey(t *testing.T) {
	const userConfPath = "/home/user/.config/bosun/tmux.conf"
	withKey := renderConf(ConfOptions{DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}, Popup: DefaultPopupSize, UserConfPath: userConfPath})

	got := renderConf(ConfOptions{DetachKey: []string{"C-]"}, TerminalKey: nil, Popup: DefaultPopupSize, UserConfPath: userConfPath})
	if want := strings.Replace(withKey, toolBinding("C-\\", ToolShell, DefaultPopupSize, nil)+"\n", "", 1); got != want {
		t.Errorf("renderConf with no terminal key =\n%s\nwant\n%s", got, want)
	}
	if strings.Contains(got, "display-popup") {
		t.Errorf("renderConf with no terminal key still binds a popup:\n%s", got)
	}
}

func TestConfBindsEveryDetachKey(t *testing.T) {
	conf := renderConf(ConfOptions{DetachKey: []string{"C-]", "M-q"}, UserConfPath: "/home/user/.config/bosun/tmux.conf"})

	for _, key := range []string{"C-]", "M-q"} {
		if !strings.Contains(conf, detachBinding(key)) {
			t.Errorf("renderConf missing the detach binding for %q\ngot:\n%s", key, conf)
		}
	}
}

func TestConfBindsEveryToolKey(t *testing.T) {
	conf := renderConf(ConfOptions{DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\", "F5"}, Popup: DefaultPopupSize, UserConfPath: "/home/user/.config/bosun/tmux.conf"})

	for _, key := range []string{"C-\\", "F5"} {
		if want := toolBinding(key, ToolShell, DefaultPopupSize, nil); !strings.Contains(conf, want) {
			t.Errorf("renderConf missing the shell binding for %q\ngot:\n%s", key, conf)
		}
	}
}

// A % reaching fmt.Sprintf as a verb renders %! and silently corrupts the conf.
func TestConfLeavesNoFormatVerbUnfilled(t *testing.T) {
	for _, terminalKey := range [][]string{{"C-\\"}, {"F5"}, nil} {
		if conf := renderConf(ConfOptions{DetachKey: []string{"C-]"}, TerminalKey: terminalKey, UserConfPath: "/home/user/.config/bosun/tmux.conf"}); strings.Contains(conf, "%!") {
			t.Errorf("renderConf(%q, %q, ...) holds a bad verb:\n%s", "C-]", terminalKey, conf)
		}
	}
}

// The status bar draws three lines: a blank pad, the rule, then the bar job at the bar's
// interval.
func TestConfDrawsTheStatusBarWhenGivenACommand(t *testing.T) {
	conf := renderConf(ConfOptions{DetachKey: []string{"C-]"}, UserConfPath: "/home/user/.config/bosun/tmux.conf",
		Status: StatusBar{Command: []string{"/usr/local/bin/bosun", "statusline"}, Interval: 5 * time.Second}})

	job := `#('/usr/local/bin/bosun' 'statusline' #{q:session_name})`
	for _, want := range []string{
		"set -g status 3",
		"set -g status-position bottom",
		"set -g status-interval 5",
		"set -g status-style default",
		"set -g status-right ''",
		"set -g window-status-format ''",
		"set -g window-status-current-format ''",
		"set -g status-format[0] ''",
		`set -g status-format[1] "#[fg=blue]` + strings.Repeat("━", statusRuleWidth) + `#[fg=default]"`,
		`set -g status-format[2] "#[align=left]` + job + `"`,
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("renderConf() missing %q\ngot:\n%s", want, conf)
		}
	}
	if strings.Contains(conf, "set -g status off") {
		t.Errorf("renderConf() still turns the status line off:\n%s", conf)
	}
	// status-format[2] is the single source of truth for the bar job now;
	// status-left must not carry a second copy of it.
	for _, unwanted := range []string{"status-left-length", "status-left "} {
		if strings.Contains(conf, unwanted) {
			t.Errorf("renderConf() contains %q, want status-format[2] as the only place the bar job lives\ngot:\n%s", unwanted, conf)
		}
	}
}

// An interval of 0 would stop tmux rerunning the job.
func TestStatusIntervalRoundsUpToWholeSeconds(t *testing.T) {
	for _, c := range []struct {
		interval time.Duration
		want     string
	}{
		{2500 * time.Millisecond, "set -g status-interval 3"},
		{0, "set -g status-interval 1"},
	} {
		conf := renderConf(ConfOptions{DetachKey: []string{"C-]"}, UserConfPath: "/u/tmux.conf", Status: StatusBar{Command: []string{"bosun"}, Interval: c.interval}})
		if !strings.Contains(conf, c.want) {
			t.Errorf("interval %v: missing %q\ngot:\n%s", c.interval, c.want, conf)
		}
	}
}

// quoteConfString and Escape must be exactly what tmux's lexer undoes.
func TestStatusBarCommandSurvivesTmuxsParser(t *testing.T) {
	c := newTestClient(t)
	self := filepath.Join(t.TempDir(), `we ird#h%p'q"d$x\b`, "bosun")
	generatedPath := filepath.Join(t.TempDir(), "tmux.conf")
	c.ConfPath = generatedPath
	bar := StatusBar{Command: []string{self, "statusline"}, Interval: 5 * time.Second}

	if err := EnsureConf(ctx(t), c, generatedPath, ConfOptions{DetachKey: []string{"C-]"}, UserConfPath: filepath.Join(t.TempDir(), "user.conf"), Status: bar}); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}
	newSession(t, c, "mysess", 80, 24, "cat")

	out, err := c.run(ctx(t), "show", "-gv", "status-format[2]")
	if err != nil {
		t.Fatalf("show status-format[2]: %v", err)
	}
	job := "#(" + Escape(xexec.ShellQuote(self)) + " " + Escape(xexec.ShellQuote("statusline")) + " #{q:session_name})"
	want := "#[align=left]" + job
	// tmux 3.5+ expands $VAR in a double-quoted value, consuming the backslash
	// before a $; tmux 3.4 keeps it. Every other character round-trips on both.
	legacy := strings.ReplaceAll(want, "$", `\$`)
	if got := strings.TrimRight(string(out), "\n"); got != want && got != legacy {
		t.Errorf("status-format[2] = %q, want %q (or %q on tmux before 3.5)", got, want, legacy)
	}
}

func TestEnsureConfDrawsThreeStatusLinesWithAPadAboveTheRule(t *testing.T) {
	c := newTestClient(t)
	generatedPath := filepath.Join(t.TempDir(), "tmux.conf")
	c.ConfPath = generatedPath
	bar := StatusBar{Command: []string{"bosun", "statusline"}, Interval: 5 * time.Second}

	if err := EnsureConf(ctx(t), c, generatedPath, ConfOptions{DetachKey: []string{"C-]"}, UserConfPath: filepath.Join(t.TempDir(), "user.conf"), Status: bar}); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}
	newSession(t, c, "mysess", 80, 24, "cat")

	out, err := c.run(ctx(t), "show", "-gv", "status")
	if err != nil {
		t.Fatalf("show status: %v", err)
	}
	if got := strings.TrimRight(string(out), "\n"); got != "3" {
		t.Errorf("status = %q, want %q (three status lines)", got, "3")
	}

	out, err = c.run(ctx(t), "show", "-gv", "status-format[0]")
	if err != nil {
		t.Fatalf("show status-format[0]: %v", err)
	}
	if got := strings.TrimRight(string(out), "\n"); got != "" {
		t.Errorf("status-format[0] = %q, want it blank as the pane's padding row", got)
	}

	out, err = c.run(ctx(t), "show", "-gv", "status-format[1]")
	if err != nil {
		t.Fatalf("show status-format[1]: %v", err)
	}
	if got := strings.TrimRight(string(out), "\n"); got != statusRule() {
		t.Errorf("status-format[1] = %q, want the rule %q", got, statusRule())
	}
}

func TestEnsureConfWritesWhenMissing(t *testing.T) {
	dir := t.TempDir()
	generatedPath := filepath.Join(dir, "tmux.conf")
	c := Client{Socket: "sock", ConfPath: "/dev/null", Runner: noServerRunner()}

	if err := EnsureConf(ctx(t), c, generatedPath, ConfOptions{DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}, UserConfPath: "/home/user/.config/bosun/tmux.conf"}); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}

	got, err := os.ReadFile(generatedPath)
	if err != nil {
		t.Fatalf("reading generated conf: %v", err)
	}
	want := renderConf(ConfOptions{DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}, UserConfPath: "/home/user/.config/bosun/tmux.conf"})
	if string(got) != want {
		t.Errorf("generated conf = %q, want %q", got, want)
	}
}

func TestEnsureConfRewritesWhenContentChanges(t *testing.T) {
	dir := t.TempDir()
	generatedPath := filepath.Join(dir, "tmux.conf")
	c := Client{Socket: "sock", ConfPath: "/dev/null", Runner: noServerRunner()}

	if err := os.WriteFile(generatedPath, []byte(renderConf(ConfOptions{DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}, UserConfPath: "/home/user/.config/bosun/tmux.conf"})), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := EnsureConf(ctx(t), c, generatedPath, ConfOptions{DetachKey: []string{"F12"}, TerminalKey: []string{"C-\\"}, UserConfPath: "/home/user/.config/bosun/tmux.conf"}); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}

	got, err := os.ReadFile(generatedPath)
	if err != nil {
		t.Fatalf("reading generated conf: %v", err)
	}
	want := renderConf(ConfOptions{DetachKey: []string{"F12"}, TerminalKey: []string{"C-\\"}, UserConfPath: "/home/user/.config/bosun/tmux.conf"})
	if string(got) != want {
		t.Errorf("generated conf = %q, want %q, the changed detach key", got, want)
	}
}

func TestEnsureConfDoesNotRewriteIdenticalContent(t *testing.T) {
	dir := t.TempDir()
	generatedPath := filepath.Join(dir, "tmux.conf")
	c := Client{Socket: "sock", ConfPath: "/dev/null", Runner: func(_ context.Context, _, _ string, _ ...string) ([]byte, error) {
		t.Fatal("Runner should not be invoked when content is unchanged")
		return nil, nil
	}}

	if err := os.WriteFile(generatedPath, []byte(renderConf(ConfOptions{DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}, UserConfPath: "/home/user/.config/bosun/tmux.conf"})), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(generatedPath)
	if err != nil {
		t.Fatal(err)
	}

	if err := EnsureConf(ctx(t), c, generatedPath, ConfOptions{DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}, UserConfPath: "/home/user/.config/bosun/tmux.conf"}); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}

	after, err := os.Stat(generatedPath)
	if err != nil {
		t.Fatal(err)
	}
	if !before.ModTime().Equal(after.ModTime()) {
		t.Errorf("ModTime changed from %v to %v, want no rewrite of identical content", before.ModTime(), after.ModTime())
	}
}

// tmux skips a whole conf over one unknown flag, so remain-on-exit being on
// proves the popup line parsed too.
func TestGeneratedConfLoadsThroughTheFlag(t *testing.T) {
	c, _ := newConfServer(t, "C-]", "C-\\")

	out, err := c.run(ctx(t), "show-options", "-gv", "remain-on-exit")
	if err != nil || strings.TrimSpace(string(out)) != "on" {
		t.Errorf("remain-on-exit = %q, %v, want %q: tmux skipped the generated conf", out, err, "on")
	}
	if got := liveKeysCarrying(t, c, detachMarker); !slices.Equal(got, []string{"C-]"}) {
		t.Errorf("detach keys = %q, want [C-]]", got)
	}
	if got := liveKeysCarrying(t, c, toolMarker(ToolShell)); !slices.Equal(got, []string{"C-\\"}) {
		t.Errorf("popup keys = %q, want [C-\\]", got)
	}
}

// tmux ignores -f once a server runs, so EnsureConf must source-file explicitly.
func TestEnsureConfSourcesAfterChangeWhenServerRunning(t *testing.T) {
	c, userConfPath := newConfServer(t, "C-]", "C-\\")

	if err := EnsureConf(ctx(t), c, c.ConfPath, ConfOptions{DetachKey: []string{"F12"}, TerminalKey: []string{"C-\\"}, UserConfPath: userConfPath}); err != nil {
		t.Fatalf("EnsureConf after detach key change: %v", err)
	}

	if got := liveKeysCarrying(t, c, detachMarker); !slices.Contains(got, "F12") {
		t.Errorf("detach keys = %q, want a live F12 binding after EnsureConf sourced the regenerated file", got)
	}
}

// An awkward user conf path is sourced, so quoteConfPath's escaping is what a real tmux
// applies.
func TestEnsureConfSourcesAnAwkwardUserConfPath(t *testing.T) {
	c := newTestClient(t)
	userDir := filepath.Join(t.TempDir(), `my "$conf" [set]`)
	if err := os.MkdirAll(userDir, 0o700); err != nil {
		t.Fatal(err)
	}
	userConfPath := filepath.Join(userDir, "tmux.conf")
	if err := os.WriteFile(userConfPath, []byte("set -g @bosun_probe loaded\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	generatedPath := filepath.Join(t.TempDir(), "tmux.conf")
	c.ConfPath = generatedPath

	if err := EnsureConf(ctx(t), c, generatedPath, ConfOptions{DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}, UserConfPath: userConfPath}); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}
	newSession(t, c, "mysess", 80, 24, "cat")

	out, err := c.run(ctx(t), "show", "-gv", "@bosun_probe")
	if err != nil || strings.TrimSpace(string(out)) != "loaded" {
		t.Errorf("@bosun_probe = %q, %v, want %q: tmux never sourced %s", out, err, "loaded", userConfPath)
	}
}

// source-file only adds bindings, so the old key must be retracted explicitly.
func TestEnsureConfUnbindsStaleDetachKeyAfterRebind(t *testing.T) {
	c, userConfPath := newConfServer(t, "C-]", "C-\\")

	if err := EnsureConf(ctx(t), c, c.ConfPath, ConfOptions{DetachKey: []string{"F12"}, TerminalKey: []string{"C-\\"}, UserConfPath: userConfPath}); err != nil {
		t.Fatalf("EnsureConf rebind: %v", err)
	}

	if got := liveKeysCarrying(t, c, detachMarker); !slices.Equal(got, []string{"F12"}) {
		t.Errorf("detach keys = %q, want only [F12] after rebinding from C-]", got)
	}
	if got := liveKeysCarrying(t, c, toolMarker(ToolShell)); !slices.Equal(got, []string{"C-\\"}) {
		t.Errorf("popup keys = %q, want [C-\\] untouched by a detach key change", got)
	}
}

func TestEnsureConfUnbindsADroppedDetachKey(t *testing.T) {
	c, userConfPath := newConfServer(t, "C-]", "C-\\")
	opts := ConfOptions{DetachKey: []string{"C-]", "M-q"}, TerminalKey: []string{"C-\\"}, UserConfPath: userConfPath}
	if err := EnsureConf(ctx(t), c, c.ConfPath, opts); err != nil {
		t.Fatalf("EnsureConf with two detach keys: %v", err)
	}
	if got := liveKeysCarrying(t, c, detachMarker); !slices.Equal(got, []string{"C-]", "M-q"}) {
		t.Fatalf("detach keys = %q, want [C-] M-q]", got)
	}

	opts.DetachKey = []string{"M-q"}
	if err := EnsureConf(ctx(t), c, c.ConfPath, opts); err != nil {
		t.Fatalf("EnsureConf with one detach key: %v", err)
	}

	if got := liveKeysCarrying(t, c, detachMarker); !slices.Equal(got, []string{"M-q"}) {
		t.Errorf("detach keys = %q, want only [M-q] after dropping C-]", got)
	}
}

// The old terminal key is unbound, whether terminal_key changed or was cleared after
// colliding with detach_key.
func TestEnsureConfUnbindsTheOldTerminalKey(t *testing.T) {
	cases := []struct {
		name string
		next []string
		want []string
	}{
		{name: "changed", next: []string{"F5"}, want: []string{"F5"}},
		{name: "cleared"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, userConfPath := newConfServer(t, "C-]", "C-\\")

			if err := EnsureConf(ctx(t), c, c.ConfPath, ConfOptions{DetachKey: []string{"C-]"}, TerminalKey: tc.next, UserConfPath: userConfPath}); err != nil {
				t.Fatalf("EnsureConf with terminal key %q: %v", tc.next, err)
			}

			if got := liveKeysCarrying(t, c, toolMarker(ToolShell)); !slices.Equal(got, tc.want) {
				t.Errorf("popup keys = %q, want %q", got, tc.want)
			}
			if got := liveKeysCarrying(t, c, detachMarker); !slices.Equal(got, []string{"C-]"}) {
				t.Errorf("detach keys = %q, want [C-]] untouched", got)
			}
		})
	}
}

// Both keys stay in the new conf, so neither is stale, though both run detach-client.
func TestEnsureConfSwapsTheTwoKeys(t *testing.T) {
	c, userConfPath := newConfServer(t, "C-]", "C-\\")

	if err := EnsureConf(ctx(t), c, c.ConfPath, ConfOptions{DetachKey: []string{"C-\\"}, TerminalKey: []string{"C-]"}, UserConfPath: userConfPath}); err != nil {
		t.Fatalf("EnsureConf swap: %v", err)
	}

	if got := liveKeysCarrying(t, c, detachMarker); !slices.Equal(got, []string{"C-\\"}) {
		t.Errorf("detach keys = %q, want [C-\\] after the swap", got)
	}
	if got := liveKeysCarrying(t, c, toolMarker(ToolShell)); !slices.Equal(got, []string{"C-]"}) {
		t.Errorf("popup keys = %q, want [C-]] after the swap", got)
	}
}

// The user's binding also runs detach-client, so only the popup marker tells it apart.
func TestEnsureConfLeavesAUsersOwnBindingOnTheOldTerminalKey(t *testing.T) {
	c, userConfPath := newConfServer(t, "C-]", "C-\\")
	userBinding := "bind -n 'C-\\' if -F '#{==:#{session_name},scratch}' detach-client\n"
	if err := os.WriteFile(userConfPath, []byte(userBinding), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := EnsureConf(ctx(t), c, c.ConfPath, ConfOptions{DetachKey: []string{"C-]"}, TerminalKey: []string{"F5"}, UserConfPath: userConfPath}); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}

	bindings, err := rootBindings(ctx(t), c)
	if err != nil {
		t.Fatalf("rootBindings: %v", err)
	}
	if command := bindings["C-\\"]; !strings.Contains(command, "scratch") {
		t.Errorf("C-\\ binding = %q, want the user's own if-shell left bound", command)
	}
	if got := liveKeysCarrying(t, c, toolMarker(ToolShell)); !slices.Equal(got, []string{"F5"}) {
		t.Errorf("popup keys = %q, want [F5]", got)
	}
}

func TestEnsureConfRebindIsIdempotent(t *testing.T) {
	c, userConfPath := newConfServer(t, "C-]", "C-\\")

	if err := EnsureConf(ctx(t), c, c.ConfPath, ConfOptions{DetachKey: []string{"F12"}, TerminalKey: []string{"C-\\"}, UserConfPath: userConfPath}); err != nil {
		t.Fatalf("EnsureConf rebind: %v", err)
	}
	if err := EnsureConf(ctx(t), c, c.ConfPath, ConfOptions{DetachKey: []string{"F12"}, TerminalKey: []string{"C-\\"}, UserConfPath: userConfPath}); err != nil {
		t.Fatalf("EnsureConf rebind repeated with the same key: %v", err)
	}

	if got := liveKeysCarrying(t, c, detachMarker); !slices.Equal(got, []string{"F12"}) {
		t.Errorf("detach keys = %q, want exactly [F12] after a repeated identical call", got)
	}
}

// A stale key bound to a foreign command with no bosun marker must survive.
func TestUnbindStaleKeysLeavesAKeyWithoutItsMarker(t *testing.T) {
	c := newTestClient(t)
	newSession(t, c, "mysess", 80, 24, "cat")
	const foreignCommand = "display-message hi"
	if _, err := c.run(ctx(t), "bind-key", "-n", "C-]", "display-message", "hi"); err != nil {
		t.Fatalf("bind-key: %v", err)
	}

	previous := []ownedBinding{{key: "C-]", marker: detachMarker}, {key: "C-\\", marker: toolMarker(ToolShell)}}
	if err := unbindStaleKeys(ctx(t), c, previous, nil); err != nil {
		t.Errorf("unbindStaleKeys = %v, want nil when no key carries its marker", err)
	}

	bindings, err := rootBindings(ctx(t), c)
	if err != nil {
		t.Fatalf("rootBindings: %v", err)
	}
	if got := bindings["C-]"]; got != foreignCommand {
		t.Errorf("C-] binding = %q, want the foreign binding %q left untouched", got, foreignCommand)
	}
}

// Bindings read back from quoted and bare keys alike, since older confs wrote keys
// unquoted.
func TestConfBindingsReadsQuotedAndBareKeys(t *testing.T) {
	got := confBindings(renderConf(ConfOptions{DetachKey: []string{"F12"}, TerminalKey: []string{"C-\\"}, UserConfPath: "/home/user/.config/bosun/tmux.conf"}))
	want := []ownedBinding{{key: "F12", marker: detachMarker}, {key: "C-\\", marker: toolMarker(ToolShell)}}
	if !slices.Equal(got, want) {
		t.Errorf("confBindings(rendered conf) = %+v, want %+v", got, want)
	}

	got = confBindings("set -g status off\nbind -n C-] detach-client\nsource-file -q \"/x\"\n")
	want = []ownedBinding{{key: "C-]", marker: detachMarker}}
	if !slices.Equal(got, want) {
		t.Errorf("confBindings(bare key conf) = %+v, want %+v", got, want)
	}
}

func TestConfBindingsSkipsForeignContent(t *testing.T) {
	for _, conf := range []string{"", "set -g status off\n", "not a tmux conf at all", "bind -n F5 display-message hi\n"} {
		if got := confBindings(conf); len(got) != 0 {
			t.Errorf("confBindings(%q) = %+v, want none", conf, got)
		}
	}
}

// The shell marker claims its line in list-keys' spelling, though the line also holds
// detach-client.
func TestMarkerOfLetsTheShellMarkerClaimItsLine(t *testing.T) {
	cases := []struct{ command, want string }{
		{`if-shell -F "#{m:bosun/*/shell,#{session_name}}" { if-shell -F "#{==:#{window_name},shell}" { detach-client } { new-window -S -c "#{session_path}" -n shell ; set-option -w remain-on-exit off } }`, toolMarker(ToolShell)},
		// A terminal line from before the tools session opens no window.
		{`if-shell -F "#{m:bosun/*/shell,#{session_name}}" detach-client { if-shell -F "#{m:bosun/*,#{session_name}}" { display-popup -EE -h "80%" -w "80%" /bin/sh -c "cd /" } }`, detachMarker},
		{"detach-client", detachMarker},
		{`if-shell -F "#{==:#{session_name},scratch}" "display-message hi"`, ""},
	}
	for _, c := range cases {
		if got := markerOf(c.command); got != c.want {
			t.Errorf("markerOf(%q) = %q, want %q", c.command, got, c.want)
		}
	}
}

func TestParseRootBindingSkipsUnparseableLines(t *testing.T) {
	for _, line := range []string{"", "not a binding line", "bind-key -T prefix c new-window"} {
		if _, _, ok := parseRootBinding(line); ok {
			t.Errorf("parseRootBinding(%q) ok = true, want false", line)
		}
	}

	key, command, ok := parseRootBinding("bind-key -T root F12                       detach-client")
	if !ok || key != "F12" || command != "detach-client" {
		t.Errorf("parseRootBinding(...) = %q, %q, %v, want %q, %q, true", key, command, ok, "F12", "detach-client")
	}
}

// list-keys prints C-\ doubled; unbind-key needs it single.
func TestParseRootBindingUndoublesABackslashKey(t *testing.T) {
	key, command, ok := parseRootBinding(`bind-key -T root C-\\                      if-shell -F "#{m:bosun/*/shell,#{session_name}}" detach-client`)
	want := `if-shell -F "#{m:bosun/*/shell,#{session_name}}" detach-client`
	if !ok || key != "C-\\" || command != want {
		t.Errorf("parseRootBinding(...) = %q, %q, %v, want %q, %q, true", key, command, ok, "C-\\", want)
	}
}

func TestConfBindsBothCycleKeys(t *testing.T) {
	conf := renderConf(ConfOptions{DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}, NextKey: []string{"M-."}, PrevKey: []string{"M-,"},
		Popup: DefaultPopupSize, UserConfPath: "/home/user/.config/bosun/tmux.conf"})
	lines := strings.Split(strings.TrimRight(conf, "\n"), "\n")

	for _, want := range []string{switchBinding("M-.", nextSession), switchBinding("M-,", prevSession)} {
		if !slices.Contains(lines, want) {
			t.Errorf("renderConf() missing the line %q\ngot:\n%s", want, conf)
		}
	}
}

func TestConfOmitsTheCycleLinesWithoutTheirKeys(t *testing.T) {
	const userConfPath = "/home/user/.config/bosun/tmux.conf"
	withBoth := renderConf(ConfOptions{DetachKey: []string{"C-]"}, NextKey: []string{"M-."}, PrevKey: []string{"M-,"}, UserConfPath: userConfPath})

	got := renderConf(ConfOptions{DetachKey: []string{"C-]"}, NextKey: []string{"M-."}, UserConfPath: userConfPath})
	if want := strings.Replace(withBoth, "\n"+switchBinding("M-,", prevSession), "", 1); got != want {
		t.Errorf("renderConf with no prev key =\n%s\nwant\n%s", got, want)
	}

	if neither := renderConf(ConfOptions{DetachKey: []string{"C-]"}, UserConfPath: userConfPath}); strings.Contains(neither, "switch-client") {
		t.Errorf("renderConf with no cycle keys still binds one:\n%s", neither)
	}
}

// A cycle line holds toolMarker(ToolShell)'s text and must still read as a cycle binding.
func TestMarkerOfLetsTheSwitchMarkerClaimItsLine(t *testing.T) {
	command := `if-shell -F "#{m:bosun/*,#{session_name}}" { switch-client -n ; if-shell -F "#{m:bosun/*/shell,#{session_name}}" { switch-client -n } }`
	if got := markerOf(command); got != switchMarker {
		t.Errorf("markerOf(%q) = %q, want %q", command, got, switchMarker)
	}
}

// The old cycle keys are unbound, whether next_key changed or prev_key was cleared after
// its default collided.
func TestEnsureConfUnbindsTheOldCycleKeys(t *testing.T) {
	cases := []struct {
		name             string
		next, prev, want []string
	}{
		{name: "changed", next: []string{"M-/"}, prev: []string{"M-,"}, want: []string{"M-,", "M-/"}},
		{name: "cleared", next: []string{"M-."}, want: []string{"M-."}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t)
			dir := t.TempDir()
			c.ConfPath = filepath.Join(dir, "tmux.conf")
			userConfPath := filepath.Join(dir, "user.conf")
			opts := ConfOptions{DetachKey: []string{"C-]"}, NextKey: []string{"M-."}, PrevKey: []string{"M-,"}, UserConfPath: userConfPath}
			if err := EnsureConf(ctx(t), c, c.ConfPath, opts); err != nil {
				t.Fatalf("initial EnsureConf: %v", err)
			}
			newSession(t, c, "mysess", 80, 24, "cat")

			opts.NextKey, opts.PrevKey = tc.next, tc.prev
			if err := EnsureConf(ctx(t), c, c.ConfPath, opts); err != nil {
				t.Fatalf("EnsureConf with cycle keys %q and %q: %v", tc.next, tc.prev, err)
			}

			if got := liveKeysCarrying(t, c, switchMarker); !slices.Equal(got, tc.want) {
				t.Errorf("cycle keys = %q, want %q", got, tc.want)
			}
			if got := liveKeysCarrying(t, c, detachMarker); !slices.Equal(got, []string{"C-]"}) {
				t.Errorf("detach keys = %q, want [C-]] untouched", got)
			}
		})
	}
}

// run-shell expands formats, so the command learns the session and client to
// size and open the popup on.
func TestPRLinkBindingOpensAPopupInBosunSessions(t *testing.T) {
	conf := renderConf(ConfOptions{
		DetachKey: []string{"C-]"}, PRKey: []string{"M-g"}, PRLinkCommand: []string{"/usr/local/bin/bosun", PRLinkSubcommand},
		UserConfPath: "/home/user/.config/bosun/tmux.conf",
	})

	want := `bind -n 'M-g' if -F '#{m:bosun/*,#{session_name}}' { run-shell -b '"/usr/local/bin/bosun" "pr-link" "--open" #{q:session_name} #{q:client_name} #{client_width} #{client_height}' }`
	if !strings.Contains(conf, want) {
		t.Errorf("conf is missing the pull request binding:\nwant %q\ngot:\n%s", want, conf)
	}
}

// assertBindingNeedsBothKeyAndCommand proves a popup binding is omitted, not
// half-rendered, when fields leaves its key or command unset.
func assertBindingNeedsBothKeyAndCommand(t *testing.T, opts ConfOptions, subcommand string, fields func(*ConfOptions) (*[]string, *[]string)) {
	t.Helper()
	opts.UserConfPath = "/u/tmux.conf"
	bound, _ := fields(&opts)
	key := (*bound)[0]
	for _, missing := range []string{"key", "command"} {
		t.Run("no "+missing, func(t *testing.T) {
			o := opts
			k, command := fields(&o)
			if missing == "key" {
				*k = nil
			} else {
				*command = nil
			}
			if conf := renderConf(o); strings.Contains(conf, subcommand) || strings.Contains(conf, key) {
				t.Errorf("conf renders a binding it cannot complete:\n%s", conf)
			}
		})
	}
}

func TestPRLinkBindingNeedsBothKeyAndCommand(t *testing.T) {
	assertBindingNeedsBothKeyAndCommand(t,
		ConfOptions{DetachKey: []string{"C-]"}, PRKey: []string{"M-g"}, PRLinkCommand: []string{"bosun", PRLinkSubcommand}},
		PRLinkSubcommand, func(o *ConfOptions) (*[]string, *[]string) { return &o.PRKey, &o.PRLinkCommand })
}

// A path hook quoting refuses ($) falls back to the shared popup, whose args
// are not format expanded, so a doubled # would reach exec and the popup would
// open empty and close silently.
func TestPRLinkBindingLeavesTheBinaryPathLiteral(t *testing.T) {
	conf := renderConf(ConfOptions{
		DetachKey: []string{"C-]"}, PRKey: []string{"M-g"}, PRLinkCommand: []string{"/home/a b/bo#un$", PRLinkSubcommand},
		UserConfPath: "/u/tmux.conf",
	})

	if strings.Contains(conf, "%!") {
		t.Errorf("binding has a formatting verb error:\n%s", conf)
	}
	if !strings.Contains(conf, "display-popup -E -w 90% -h 90% '/home/a b/bo#un$'") {
		t.Errorf("the path is not quoted as written:\n%s", conf)
	}
	if strings.Contains(conf, "bo##un") {
		t.Errorf("the # was doubled, so exec will miss the file:\n%s", conf)
	}
}

// One unknown flag makes tmux skip the whole conf silently, so it must load on real tmux.
func TestGeneratedConfWithPRLinkLoads(t *testing.T) {
	c := newTestClient(t)
	dir := t.TempDir()
	c.ConfPath = filepath.Join(dir, "tmux.conf")
	opts := ConfOptions{
		DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}, PRKey: []string{"M-g"},
		PRLinkCommand: []string{"/usr/local/bin/bosun", PRLinkSubcommand},
		UserConfPath:  filepath.Join(dir, "user.conf"),
	}
	if err := EnsureConf(ctx(t), c, c.ConfPath, opts); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}
	newSession(t, c, "mysess", 80, 24, "cat")

	out, err := c.run(ctx(t), "show-options", "-gv", "remain-on-exit")
	if err != nil || strings.TrimSpace(string(out)) != "on" {
		t.Fatalf("remain-on-exit = %q, %v: tmux skipped the generated conf", out, err)
	}
	if got := liveKeysCarrying(t, c, prLinkMarker); !slices.Equal(got, []string{"M-g"}) {
		t.Errorf("pull request keys = %q, want [M-g]", got)
	}
	// The shell popup must still be told apart from this one, since both open
	// a display-popup.
	if got := liveKeysCarrying(t, c, toolMarker(ToolShell)); !slices.Equal(got, []string{"C-\\"}) {
		t.Errorf("shell popup keys = %q, want [C-\\]", got)
	}
	if got := liveKeysCarrying(t, c, detachMarker); !slices.Equal(got, []string{"C-]"}) {
		t.Errorf("detach keys = %q, want [C-]]", got)
	}
}

// assertUnbindsTheOldKey checks a popup key under marker goes stale on a live
// server both when moved to next and when cleared, while untouched keep their keys.
func assertUnbindsTheOldKey(t *testing.T, opts ConfOptions, marker string, key func(*ConfOptions) *[]string, next string, untouched []ownedBinding) {
	t.Helper()
	from := (*key(&opts))[0]
	for _, tc := range []struct {
		name      string
		key, want []string
	}{
		{name: "changed", key: []string{next}, want: []string{next}},
		{name: "cleared"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t)
			dir := t.TempDir()
			c.ConfPath = filepath.Join(dir, "tmux.conf")
			o := opts
			o.UserConfPath = filepath.Join(dir, "user.conf")
			if err := EnsureConf(ctx(t), c, c.ConfPath, o); err != nil {
				t.Fatalf("initial EnsureConf: %v", err)
			}
			newSession(t, c, "mysess", 80, 24, "cat")

			if got := liveKeysCarrying(t, c, marker); !slices.Equal(got, []string{from}) {
				t.Fatalf("keys carrying %q = %q, want [%s]: tmux rejected the generated conf", marker, got, from)
			}

			*key(&o) = tc.key
			if err := EnsureConf(ctx(t), c, c.ConfPath, o); err != nil {
				t.Fatalf("EnsureConf with key %q: %v", tc.key, err)
			}

			if got := liveKeysCarrying(t, c, marker); !slices.Equal(got, tc.want) {
				t.Errorf("keys carrying %q = %q, want %q", marker, got, tc.want)
			}
			for _, b := range untouched {
				if got := liveKeysCarrying(t, c, b.marker); !slices.Equal(got, []string{b.key}) {
					t.Errorf("keys carrying %q = %q, want [%s] untouched", b.marker, got, b.key)
				}
			}
		})
	}
}

func TestEnsureConfUnbindsTheOldPRKey(t *testing.T) {
	opts := ConfOptions{
		DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}, PRKey: []string{"M-g"},
		PRLinkCommand: []string{"/usr/local/bin/bosun", PRLinkSubcommand},
	}
	assertUnbindsTheOldKey(t, opts, prLinkMarker, func(o *ConfOptions) *[]string { return &o.PRKey }, "M-/",
		[]ownedBinding{{key: "C-]", marker: detachMarker}, {key: "C-\\", marker: toolMarker(ToolShell)}})
}

// The rename binding is spelled out by hand so any change to its parts shows as a diff.
func TestRenameBindingOpensAPopupInBosunSessions(t *testing.T) {
	conf := renderConf(ConfOptions{
		DetachKey: []string{"C-]"}, RenameKey: []string{"M-n"}, RenameCommand: []string{"/usr/local/bin/bosun", RenameSubcommand},
		UserConfPath: "/home/user/.config/bosun/tmux.conf",
	})

	want := `bind -n 'M-n' if -F '#{m:bosun/*,#{session_name}}' { display-popup -EE -w 60% -h 30% '/usr/local/bin/bosun' 'rename' }`
	if !strings.Contains(conf, want) {
		t.Errorf("conf is missing the rename binding:\nwant %q\ngot:\n%s", want, conf)
	}
}

func TestRenameBindingNeedsBothKeyAndCommand(t *testing.T) {
	assertBindingNeedsBothKeyAndCommand(t,
		ConfOptions{DetachKey: []string{"C-]"}, RenameKey: []string{"M-n"}, RenameCommand: []string{"bosun", RenameSubcommand}},
		RenameSubcommand, func(o *ConfOptions) (*[]string, *[]string) { return &o.RenameKey, &o.RenameCommand })
}

// tmux's own status-left menu holds a rename entry, so the session test must pair with it.
func TestMarkerOfLetsTheRenameMarkerClaimItsLine(t *testing.T) {
	cases := []struct{ command, want string }{
		{`if -F "#{m:bosun/*,#{session_name}}" { display-popup -EE -w 60% -h 30% /usr/local/bin/bosun rename }`, renameMarker},
		{`display-menu -T "#[align=centre]#{session_name}" -t = -x M -y W Next n { switch-client -n } ` +
			`Rename n { command-prompt -I "#S" { rename-session "%%" } } '' "New Session" s { new-session }`, ""},
	}
	for _, c := range cases {
		if got := markerOf(c.command); got != c.want {
			t.Errorf("markerOf(%q) = %q, want %q", c.command, got, c.want)
		}
	}
}

// An unclaimed line would leave the old key bound to the popup forever.
func TestConfBindingsClaimsTheRenameKey(t *testing.T) {
	conf := renderConf(ConfOptions{DetachKey: []string{"C-]"}, RenameKey: []string{"M-n"},
		RenameCommand: []string{"/usr/local/bin/bosun", RenameSubcommand}, UserConfPath: "/u/tmux.conf"})

	want := []ownedBinding{{key: "C-]", marker: detachMarker}, {key: "M-n", marker: renameMarker}}
	if got := confBindings(conf); !slices.Equal(got, want) {
		t.Errorf("confBindings(rendered conf) = %+v, want %+v", got, want)
	}
}

func TestEnsureConfUnbindsTheOldRenameKey(t *testing.T) {
	opts := ConfOptions{
		DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}, PRKey: []string{"M-g"}, RenameKey: []string{"M-n"},
		PRLinkCommand: []string{"/usr/local/bin/bosun", PRLinkSubcommand},
		RenameCommand: []string{"/usr/local/bin/bosun", RenameSubcommand},
	}
	assertUnbindsTheOldKey(t, opts, renameMarker, func(o *ConfOptions) *[]string { return &o.RenameKey }, "M-/",
		[]ownedBinding{{key: "M-g", marker: prLinkMarker}, {key: "C-\\", marker: toolMarker(ToolShell)}})
}

// run-shell opens the popup sized to the link, as for the branches popup.
func TestUploadLinkBindingOpensAFittedPopupInBosunSessions(t *testing.T) {
	conf := renderConf(ConfOptions{
		DetachKey: []string{"C-]"}, UploadKey: []string{"M-u"}, UploadLinkCommand: []string{"/usr/local/bin/bosun", UploadLinkSubcommand},
		UserConfPath: "/home/user/.config/bosun/tmux.conf",
	})

	want := `bind -n 'M-u' if -F '#{m:bosun/*,#{session_name}}' { run-shell -b '"/usr/local/bin/bosun" "upload-link" "--open" #{q:session_name} #{q:client_name} #{client_width} #{client_height}' }`
	if !strings.Contains(conf, want) {
		t.Errorf("conf is missing the upload binding:\nwant %q\ngot:\n%s", want, conf)
	}
}

func TestUploadLinkBindingNeedsBothKeyAndCommand(t *testing.T) {
	assertBindingNeedsBothKeyAndCommand(t,
		ConfOptions{DetachKey: []string{"C-]"}, UploadKey: []string{"M-u"}, UploadLinkCommand: []string{"bosun", UploadLinkSubcommand}},
		UploadLinkSubcommand, func(o *ConfOptions) (*[]string, *[]string) { return &o.UploadKey, &o.UploadLinkCommand })
}

// tmux's own status menus open in any session and must never be claimed.
func TestMarkerOfLetsTheUploadMarkerClaimItsLine(t *testing.T) {
	cases := []struct{ command, want string }{
		{`if -F "#{m:bosun/*,#{session_name}}" { display-popup -E -w 90% -h 90% /usr/local/bin/bosun upload-link }`, uploadLinkMarker},
		{`if -F '#{m:bosun/*,#{session_name}}' { run-shell -b '"/usr/local/bin/bosun" "upload-link" "--open" #{q:session_name} #{q:client_name} #{client_width} #{client_height}' }`, uploadLinkMarker},
		{`display-menu -T "#[align=centre]#{window_index}:#{window_name}" -t = -x W -y W Kill X { kill-window } ` +
			`Rename n { command-prompt -F -I "#W" { rename-window -t "#{window_id}" "%%" } } '' "New At End" W { new-window }`, ""},
		{`display-menu -T "#[align=centre]#{session_name}" -t = -x M -y W Next n { switch-client -n } ` +
			`Rename n { command-prompt -I "#S" { rename-session "%%" } } '' "New Session" s { new-session }`, ""},
	}
	for _, c := range cases {
		if got := markerOf(c.command); got != c.want {
			t.Errorf("markerOf(%q) = %q, want %q", c.command, got, c.want)
		}
	}
}

func TestConfBindingsClaimsTheUploadKey(t *testing.T) {
	conf := renderConf(ConfOptions{DetachKey: []string{"C-]"}, UploadKey: []string{"M-u", "M-U"},
		UploadLinkCommand: []string{"/usr/local/bin/bosun", UploadLinkSubcommand}, UserConfPath: "/u/tmux.conf"})

	want := []ownedBinding{{key: "C-]", marker: detachMarker}, {key: "M-u", marker: uploadLinkMarker}, {key: "M-U", marker: uploadLinkMarker}}
	if got := confBindings(conf); !slices.Equal(got, want) {
		t.Errorf("confBindings(rendered conf) = %+v, want %+v", got, want)
	}
}

func TestEnsureConfUnbindsTheOldUploadKey(t *testing.T) {
	opts := ConfOptions{
		DetachKey: []string{"C-]"}, PRKey: []string{"M-g"}, RenameKey: []string{"M-n"}, UploadKey: []string{"M-u"},
		PRLinkCommand:     []string{"/usr/local/bin/bosun", PRLinkSubcommand},
		RenameCommand:     []string{"/usr/local/bin/bosun", RenameSubcommand},
		UploadLinkCommand: []string{"/usr/local/bin/bosun", UploadLinkSubcommand},
	}
	assertUnbindsTheOldKey(t, opts, uploadLinkMarker, func(o *ConfOptions) *[]string { return &o.UploadKey }, "M-/",
		[]ownedBinding{{key: "M-g", marker: prLinkMarker}, {key: "M-n", marker: renameMarker}})
}

// tmux shows a run-shell's output or failure in the current pane, so the serve
// line must be silent and succeed; an unquotable path renders no line at all.
func TestConfStartsTheUploadServer(t *testing.T) {
	cases := []struct {
		name string
		argv []string
		want string
	}{
		{name: "plain", argv: []string{"/usr/local/bin/bosun", ServeSubcommand}, want: `run-shell -b '"/usr/local/bin/bosun" "serve" >/dev/null 2>&1 || true'`},
		{name: "space and hash", argv: []string{"/home/a b/bo#un", ServeSubcommand}, want: `run-shell -b '"/home/a b/bo##un" "serve" >/dev/null 2>&1 || true'`},
		{name: "quote", argv: []string{"/home/o'brien/bosun", ServeSubcommand}},
		{name: "empty"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conf := renderConf(ConfOptions{DetachKey: []string{"C-]"}, ServeCommand: tc.argv, UserConfPath: "/u/tmux.conf"})
			lines := strings.Split(conf, "\n")
			if tc.want != "" && !slices.Contains(lines, tc.want) {
				t.Errorf("conf is missing the serve line:\nwant %q\ngot:\n%s", tc.want, conf)
			}
			if tc.want == "" && strings.Contains(conf, "run-shell") {
				t.Errorf("conf starts a server it cannot quote:\n%s", conf)
			}
		})
	}
}

// The stub serve prints and fails, which must not put the current pane into view mode.
func TestGeneratedConfWithUploadLoads(t *testing.T) {
	c := newTestClient(t)
	dir := t.TempDir()
	c.ConfPath = filepath.Join(dir, "tmux.conf")
	started := filepath.Join(dir, "started")
	serve := filepath.Join(dir, "serve")
	if err := os.WriteFile(serve, []byte("#!/bin/sh\necho \"$1\" > "+started+"\necho boom\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	opts := ConfOptions{
		DetachKey: []string{"C-]"}, UploadKey: []string{"M-u"},
		UploadLinkCommand: []string{"/usr/local/bin/bosun", UploadLinkSubcommand},
		ServeCommand:      []string{serve, ServeSubcommand},
		UserConfPath:      filepath.Join(dir, "user.conf"),
	}
	if err := EnsureConf(ctx(t), c, c.ConfPath, opts); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}
	newSession(t, c, "mysess", 80, 24, "cat")

	out, err := c.run(ctx(t), "show-options", "-gv", "remain-on-exit")
	if err != nil || strings.TrimSpace(string(out)) != "on" {
		t.Fatalf("remain-on-exit = %q, %v: tmux skipped the generated conf", out, err)
	}
	if got := liveKeysCarrying(t, c, uploadLinkMarker); !slices.Equal(got, []string{"M-u"}) {
		t.Errorf("upload keys = %q, want [M-u]", got)
	}
	testutil.WaitUntil(t, 5*time.Second, "the conf never started the upload server", func() bool {
		got, err := os.ReadFile(started)
		return err == nil && strings.TrimSpace(string(got)) == ServeSubcommand
	})

	if err := os.Remove(started); err != nil {
		t.Fatal(err)
	}
	if _, err := c.run(ctx(t), "source-file", c.ConfPath); err != nil {
		t.Fatalf("reloading the conf: %v", err)
	}
	testutil.WaitUntil(t, 5*time.Second, "the reload never started the upload server", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		out, err := c.run(ctx(t), "display-message", "-p", "-t", "=mysess:", "#{pane_mode}")
		if err != nil || strings.TrimSpace(string(out)) != "" {
			t.Fatalf("pane_mode = %q, %v, want the failed serve kept out of the pane", out, err)
		}
	}
}

// tmux sends OSC 8 and OSC 52 only to terminals it believes support them, which
// by default is almost none.
func TestGeneratedConfDeclaresHyperlinksAndClipboard(t *testing.T) {
	conf := renderConf(ConfOptions{DetachKey: []string{"C-]"}, UserConfPath: "/u/tmux.conf"})

	if want := `set -as terminal-features ",*:hyperlinks:clipboard"`; !strings.Contains(conf, want) {
		t.Errorf("conf does not declare hyperlink and clipboard support:\nwant %q\ngot:\n%s", want, conf)
	}
}

// findBindLine returns renderConf's "bind -n '<key>' ..." line for key.
func findBindLine(t *testing.T, conf, key string) string {
	t.Helper()
	prefix := "bind -n " + quoteKey(key) + " "
	for _, line := range strings.Split(conf, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	t.Fatalf("no bind line for key %q in:\n%s", key, conf)
	return ""
}

// A tool binding closes on its own window, switches from another, and opens a popup from a
// task.
func TestToolBindingSwitchesInAShellAndOpensAPopupInATask(t *testing.T) {
	conf := renderConf(ConfOptions{
		DetachKey: []string{"C-]"}, FilesKey: []string{"M-e"}, FilesCommand: []string{"/bin/bosun", FilesSubcommand}, FilesPopup: DefaultPopupSize,
		UserConfPath: "/u/tmux.conf",
	})
	line := findBindLine(t, conf, "M-e")

	for _, want := range []string{
		sessionMatch(shellGlob),
		"if -F '#{==:#{window_name},files}' { " + closeTools + " }",
		"new-window -S -n files -c '#{session_path}' '/bin/bosun' 'files' ; set-option -w remain-on-exit off",
		"kill-window -t :=lazygit",
		sessionMatch(taskGlob),
		"display-popup -EE -w 90% -h 90%",
		"-w 100% -h 100%",
		"' sh '/bin/bosun' 'files'",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("files binding line missing %q:\n%s", want, line)
		}
	}
	if open := openTool(ToolFiles, nil); strings.Contains(open, "kill-window -t :=files") {
		t.Errorf("opening files ends its own window: %s", open)
	}
}

func TestEachToolPopupTakesItsOwnSize(t *testing.T) {
	conf := renderConf(ConfOptions{
		DetachKey: []string{"C-]"}, FilesKey: []string{"M-e"}, LazygitKey: []string{"M-l"},
		FilesCommand: []string{"/bin/bosun", FilesSubcommand}, LazygitCommand: []string{"/bin/bosun", LazygitSubcommand},
		FilesPopup: PopupSize{WidthPercent: 80, HeightPercent: 70}, LazygitPopup: PopupSize{WidthPercent: 50, HeightPercent: 40},
		UserConfPath: "/u/tmux.conf",
	})
	for key, want := range map[string]string{"M-e": "-w 80% -h 70%", "M-l": "-w 50% -h 40%"} {
		if line := findBindLine(t, conf, key); !strings.Contains(line, want) {
			t.Errorf("%s binding missing %q:\n%s", key, want, line)
		}
	}
}

func TestFilesBindingNeedsBothKeyAndCommand(t *testing.T) {
	assertBindingNeedsBothKeyAndCommand(t,
		ConfOptions{DetachKey: []string{"C-]"}, FilesKey: []string{"M-e"}, FilesCommand: []string{"bosun", FilesSubcommand}, FilesPopup: DefaultPopupSize},
		toolMarker(ToolFiles), func(o *ConfOptions) (*[]string, *[]string) { return &o.FilesKey, &o.FilesCommand })
}

func TestLazygitBindingNeedsBothKeyAndCommand(t *testing.T) {
	assertBindingNeedsBothKeyAndCommand(t,
		ConfOptions{DetachKey: []string{"C-]"}, LazygitKey: []string{"M-l"}, LazygitCommand: []string{"bosun", LazygitSubcommand}},
		toolMarker(ToolLazygit), func(o *ConfOptions) (*[]string, *[]string) { return &o.LazygitKey, &o.LazygitCommand })
}

// Every tool binding closes a popup and names the other tools, so only its own
// window may claim it, even under a dotfiles or actions binary path.
func TestEveryLiveBindingReadsAsItsOwnKind(t *testing.T) {
	c := newTestClient(t)
	c.ConfPath = filepath.Join(t.TempDir(), "tmux.conf")
	self := "/home/u/dotfiles/actions/bosun"
	opts := ConfOptions{
		DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}, FilesKey: []string{"M-e"}, LazygitKey: []string{"M-l"},
		NextKey: []string{"M-."}, PrevKey: []string{"M-,"}, PRKey: []string{"M-g"}, RenameKey: []string{"M-n"},
		UploadKey: []string{"M-u"}, ActKey: []string{"M-a"}, HelpKey: []string{"M-?"},
		FilesCommand: []string{self, FilesSubcommand}, LazygitCommand: []string{self, LazygitSubcommand},
		PRLinkCommand: []string{self, PRLinkSubcommand}, RenameCommand: []string{self, RenameSubcommand},
		UploadLinkCommand: []string{self, UploadLinkSubcommand}, ActionsCommand: []string{self, ActionsSubcommand},
		SessionHelpCommand: []string{self, SessionHelpSubcommand}, NotifyCommand: []string{self, "notify"},
		Status: StatusBar{Command: []string{self, "statusline"}, ActionsCommand: []string{self, "statusline", "--actions"}, Interval: 5 * time.Second},
		Popup:  DefaultPopupSize, FilesPopup: DefaultPopupSize, LazygitPopup: DefaultPopupSize, UserConfPath: filepath.Join(t.TempDir(), "user.conf"),
	}
	if err := EnsureConf(ctx(t), c, c.ConfPath, opts); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}
	newSession(t, c, "mysess", 80, 24, "cat")

	for marker, want := range map[string]string{
		detachMarker:            "C-]",
		toolMarker(ToolShell):   "C-\\",
		toolMarker(ToolFiles):   "M-e",
		toolMarker(ToolLazygit): "M-l",
		prLinkMarker:            "M-g",
		renameMarker:            "M-n",
		uploadLinkMarker:        "M-u",
		actionsMarker:           "M-a",
		sessionHelpMarker:       "M-?",
	} {
		if got := liveKeysCarrying(t, c, marker); !slices.Equal(got, []string{want}) {
			t.Errorf("live keys read as %q = %q, want [%s]", marker, got, want)
		}
	}
	if got := liveKeysCarrying(t, c, switchMarker); !slices.Equal(got, []string{"M-,", "M-."}) {
		t.Errorf("live cycle keys = %q, want [M-, M-.]", got)
	}
	if got := shadowedKeys(t, c); len(got) != 0 {
		t.Errorf("ShadowedKeys = %+v, want none on a freshly loaded conf", got)
	}
}

func TestEnsureConfUnbindsTheOldFilesKey(t *testing.T) {
	opts := ConfOptions{
		DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}, RenameKey: []string{"M-n"}, FilesKey: []string{"M-e"}, LazygitKey: []string{"M-l"},
		RenameCommand:  []string{"/usr/local/bin/bosun", RenameSubcommand},
		FilesCommand:   []string{"/usr/local/bin/bosun", FilesSubcommand},
		LazygitCommand: []string{"/usr/local/bin/bosun", LazygitSubcommand},
		FilesPopup:     DefaultPopupSize,
	}
	assertUnbindsTheOldKey(t, opts, toolMarker(ToolFiles), func(o *ConfOptions) *[]string { return &o.FilesKey }, "M-s",
		[]ownedBinding{{key: "M-n", marker: renameMarker}, {key: "C-\\", marker: toolMarker(ToolShell)}, {key: "M-l", marker: toolMarker(ToolLazygit)}})
}

// shadowedKeys runs ShadowedKeys against c's generated conf.
func shadowedKeys(t *testing.T, c Client) []ShadowedKey {
	t.Helper()
	shadowed, err := ShadowedKeys(ctx(t), c, c.ConfPath)
	if err != nil {
		t.Fatalf("ShadowedKeys: %v", err)
	}
	return shadowed
}

func TestShadowedKeysFindsNothingOnAFreshConf(t *testing.T) {
	c, _ := newConfServer(t, "C-]", "C-\\")

	if got := shadowedKeys(t, c); len(got) != 0 {
		t.Errorf("ShadowedKeys = %+v, want none on a freshly loaded conf", got)
	}
}

func TestShadowedKeysReportsARebindAndAnUnbind(t *testing.T) {
	cases := []struct {
		name     string
		command  []string
		wantLive string
	}{
		{name: "rebound", command: []string{"bind-key", "-n", "C-]", "display-message", "hi"}, wantLive: "display-message"},
		{name: "unbound", command: []string{"unbind-key", "-n", "C-]"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newConfServer(t, "C-]", "C-\\")
			if _, err := c.run(ctx(t), tc.command...); err != nil {
				t.Fatalf("%v: %v", tc.command, err)
			}
			if _, err := c.run(ctx(t), "bind-key", "-n", "F9", "display-message", "mine"); err != nil {
				t.Fatalf("binding F9: %v", err)
			}

			got := shadowedKeys(t, c)
			if len(got) != 1 || got[0].Key != "C-]" {
				t.Fatalf("ShadowedKeys = %+v, want only C-]", got)
			}
			if tc.wantLive == "" && got[0].Live != "" {
				t.Errorf("Live = %q, want empty for an unbound key", got[0].Live)
			}
			if !strings.Contains(got[0].Live, tc.wantLive) {
				t.Errorf("Live = %q, want it to contain %q", got[0].Live, tc.wantLive)
			}
		})
	}
}

func TestShadowedKeysHasNothingToCompareWithoutAServerOrConf(t *testing.T) {
	t.Run("no server", func(t *testing.T) {
		c := newTestClient(t)
		confPath := filepath.Join(t.TempDir(), "tmux.conf")
		conf := renderConf(ConfOptions{DetachKey: []string{"C-]"}, TerminalKey: []string{"C-\\"}})
		if err := os.WriteFile(confPath, []byte(conf), 0o600); err != nil {
			t.Fatal(err)
		}

		if got, err := ShadowedKeys(ctx(t), c, confPath); got != nil || err != nil {
			t.Errorf("ShadowedKeys = %+v, %v, want nil, nil with no server", got, err)
		}
	})
	t.Run("no conf", func(t *testing.T) {
		c, _ := newConfServer(t, "C-]", "C-\\")
		missing := filepath.Join(t.TempDir(), "missing.conf")

		if got, err := ShadowedKeys(ctx(t), c, missing); got != nil || err != nil {
			t.Errorf("ShadowedKeys = %+v, %v, want nil, nil with no generated conf", got, err)
		}
	})
}

func TestConfDrawsTheActionsLineUnderTheBar(t *testing.T) {
	conf := renderConf(ConfOptions{DetachKey: []string{"C-]"}, UserConfPath: "/u/tmux.conf",
		Status: StatusBar{Command: []string{"/usr/local/bin/bosun", "statusline"}, ActionsCommand: []string{"/home/a b/bo#un", "statusline", "--actions"}, Interval: 5 * time.Second}})

	lines := strings.Split(conf, "\n")
	for _, want := range []string{
		"set -g status 4",
		"set -g status-format[0] ''",
		`set -g status-format[2] "#[align=left]#('/usr/local/bin/bosun' 'statusline' #{q:session_name})"`,
		`set -g status-format[3] "#[align=left]#('/home/a b/bo##un' 'statusline' '--actions' #{client_width} #{q:session_name})"`,
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("renderConf() missing the line %q\ngot:\n%s", want, conf)
		}
	}
	if strings.Contains(conf, "set -g status 3") {
		t.Errorf("renderConf() still draws three status lines:\n%s", conf)
	}
}

func TestConfDrawsNoActionsLineWithoutItsCommand(t *testing.T) {
	conf := renderConf(ConfOptions{DetachKey: []string{"C-]"}, UserConfPath: "/u/tmux.conf",
		Status: StatusBar{Command: []string{"/usr/local/bin/bosun", "statusline"}, Interval: 5 * time.Second}})

	if !strings.Contains(conf, "set -g status 3\n") || strings.Contains(conf, "status-format[3]") || strings.Contains(conf, "client_width") {
		t.Errorf("renderConf() without an actions command changed the bar:\n%s", conf)
	}
}

func TestEnsureConfDrawsTheActionsLine(t *testing.T) {
	c := newTestClient(t)
	dir := t.TempDir()
	c.ConfPath = filepath.Join(dir, "tmux.conf")
	bar := StatusBar{Command: []string{"bosun", "statusline"}, ActionsCommand: []string{"bosun", "statusline", "--actions"}, Interval: 5 * time.Second}
	if err := EnsureConf(ctx(t), c, c.ConfPath, ConfOptions{DetachKey: []string{"C-]"}, UserConfPath: filepath.Join(dir, "user.conf"), Status: bar}); err != nil {
		t.Fatalf("EnsureConf: %v", err)
	}
	newSession(t, c, "mysess", 80, 24, "cat")

	for option, want := range map[string]string{
		"status":           "4",
		"status-format[3]": "#[align=left]#('bosun' 'statusline' '--actions' #{client_width} #{q:session_name})",
	} {
		out, err := c.run(ctx(t), "show", "-gv", option)
		if got := strings.TrimRight(string(out), "\n"); err != nil || got != want {
			t.Errorf("%s = %q, %v, want %q", option, got, err, want)
		}
	}
}

func TestActionsAndHelpBindingsOpenPopupsInBosunSessions(t *testing.T) {
	conf := renderConf(ConfOptions{
		DetachKey: []string{"C-]"},
		ActKey:    []string{"M-a"}, ActionsCommand: []string{"/usr/local/bin/bosun", ActionsSubcommand},
		HelpKey: []string{"M-?"}, SessionHelpCommand: []string{"/usr/local/bin/bosun", SessionHelpSubcommand},
		UserConfPath: "/u/tmux.conf",
	})

	lines := strings.Split(conf, "\n")
	for _, want := range []string{
		`bind -n 'M-a' if -F '#{m:bosun/*,#{session_name}}' { if-shell '! "/usr/local/bin/bosun" "actions" "--direct" #{q:session_name} >/dev/null 2>&1' { run-shell -b '"/usr/local/bin/bosun" "actions" "--open" #{q:session_name} #{q:client_name} #{client_width} #{client_height}' } }`,
		`bind -n 'M-?' if -F '#{m:bosun/*,#{session_name}}' { display-popup -E -w 90% -h 90% '/usr/local/bin/bosun' 'session-help' }`,
	} {
		if !slices.Contains(lines, want) {
			t.Errorf("conf is missing the line %q\ngot:\n%s", want, conf)
		}
	}
}

func TestActionsBindingNeedsBothKeyAndCommand(t *testing.T) {
	assertBindingNeedsBothKeyAndCommand(t,
		ConfOptions{DetachKey: []string{"C-]"}, ActKey: []string{"M-a"}, ActionsCommand: []string{"bosun", ActionsSubcommand}},
		ActionsSubcommand, func(o *ConfOptions) (*[]string, *[]string) { return &o.ActKey, &o.ActionsCommand })
}

func TestSessionHelpBindingNeedsBothKeyAndCommand(t *testing.T) {
	assertBindingNeedsBothKeyAndCommand(t,
		ConfOptions{DetachKey: []string{"C-]"}, HelpKey: []string{"M-?"}, SessionHelpCommand: []string{"bosun", SessionHelpSubcommand}},
		SessionHelpSubcommand, func(o *ConfOptions) (*[]string, *[]string) { return &o.HelpKey, &o.SessionHelpCommand })
}

// The actions and help lines are told apart even under a binary path naming the other's
// subcommand.
func TestMarkerOfTellsTheActionsAndHelpLinesApart(t *testing.T) {
	popup := `if -F "#{m:bosun/*,#{session_name}}" { display-popup -E -w 90%% -h 90%% %s }`
	cases := []struct{ command, want string }{
		{fmt.Sprintf(popup, "/usr/local/bin/bosun actions"), actionsMarker},
		{fmt.Sprintf(popup, "/usr/local/bin/bosun session-help"), sessionHelpMarker},
		{fmt.Sprintf(popup, "/home/u/actions/bosun session-help"), sessionHelpMarker},
		{fmt.Sprintf(popup, "/home/u/actions/bosun upload-link"), uploadLinkMarker},
		{fmt.Sprintf(popup, "/home/u/actions/bosun pr-link"), prLinkMarker},
		{`display-menu -T "#[align=centre]#{session_name}" -t = -x M -y W Next n { switch-client -n } ` +
			`Rename n { command-prompt -I "#S" { rename-session "%%" } } '' "New Session" s { new-session }`, ""},
		{`display-popup -E -w 90% -h 90% /usr/local/bin/bosun actions`, ""},
	}
	for _, c := range cases {
		if got := markerOf(c.command); got != c.want {
			t.Errorf("markerOf(%q) = %q, want %q", c.command, got, c.want)
		}
	}
}

func TestConfBindingsClaimsTheActAndHelpKeys(t *testing.T) {
	conf := renderConf(ConfOptions{DetachKey: []string{"C-]"},
		ActKey: []string{"M-a"}, ActionsCommand: []string{"/usr/local/bin/bosun", ActionsSubcommand},
		HelpKey: []string{"M-?"}, SessionHelpCommand: []string{"/usr/local/bin/bosun", SessionHelpSubcommand},
		UserConfPath: "/u/tmux.conf"})

	want := []ownedBinding{{key: "C-]", marker: detachMarker}, {key: "M-a", marker: actionsMarker}, {key: "M-?", marker: sessionHelpMarker}}
	if got := confBindings(conf); !slices.Equal(got, want) {
		t.Errorf("confBindings(rendered conf) = %+v, want %+v", got, want)
	}
}

// actAndHelpOptions binds every bosun-session popup, so each retraction test
// proves the others keep their keys.
func actAndHelpOptions() ConfOptions {
	return ConfOptions{
		DetachKey: []string{"C-]"}, PRKey: []string{"M-g"}, UploadKey: []string{"M-u"}, ActKey: []string{"M-a"}, HelpKey: []string{"M-?"},
		PRLinkCommand:      []string{"/usr/local/bin/bosun", PRLinkSubcommand},
		UploadLinkCommand:  []string{"/usr/local/bin/bosun", UploadLinkSubcommand},
		ActionsCommand:     []string{"/usr/local/bin/bosun", ActionsSubcommand},
		SessionHelpCommand: []string{"/usr/local/bin/bosun", SessionHelpSubcommand},
	}
}

func TestEnsureConfUnbindsTheOldActKey(t *testing.T) {
	assertUnbindsTheOldKey(t, actAndHelpOptions(), actionsMarker, func(o *ConfOptions) *[]string { return &o.ActKey }, "M-/",
		[]ownedBinding{{key: "M-g", marker: prLinkMarker}, {key: "M-u", marker: uploadLinkMarker}, {key: "M-?", marker: sessionHelpMarker}})
}

// M-?'s list-keys spelling must read back as the bound key for the unbind to find it.
func TestEnsureConfUnbindsTheOldHelpKey(t *testing.T) {
	assertUnbindsTheOldKey(t, actAndHelpOptions(), sessionHelpMarker, func(o *ConfOptions) *[]string { return &o.HelpKey }, "M-/",
		[]ownedBinding{{key: "M-g", marker: prLinkMarker}, {key: "M-u", marker: uploadLinkMarker}, {key: "M-a", marker: actionsMarker}})
}
