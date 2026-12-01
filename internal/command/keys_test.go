package command

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/xexec"
)

func TestKeyConflictReason(t *testing.T) {
	long := strings.Repeat("x", liveCommandMax+5)
	for _, tc := range []struct {
		name, live, want string
	}{
		{"unbound", "", "unbound in tmux"},
		{"short", "display-message hi", "rebound in tmux to display-message hi"},
		{"at the limit", long[:liveCommandMax], "rebound in tmux to " + long[:liveCommandMax]},
		{"truncated", long, "rebound in tmux to " + long[:liveCommandMax-3] + "..."},
		{"control characters", "a\nb\x1bc", "rebound in tmux to a b c"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := (KeyConflict{Setting: "detach_key", Key: "C-]", Live: tc.live}).Reason(); got != tc.want {
				t.Errorf("Reason = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestKeyConflictString(t *testing.T) {
	got := KeyConflict{Setting: "terminal_key", Key: `C-\`, Live: "display-message hi"}.String()
	want := `terminal_key "C-\\" is rebound in tmux to display-message hi`
	if got != want {
		t.Errorf("String = %q, want %q", got, want)
	}
}

func TestSettingForNamesTheSettingOfAnyListedKey(t *testing.T) {
	cfg := &config.Config{DetachKey: config.TmuxKeys{"C-]", "C-q"}, FilesKey: config.TmuxKeys{"M-e"}}
	for key, want := range map[string]string{
		"C-]": "detach_key",
		"C-q": "detach_key",
		"M-e": "files_key",
		"F9":  "unknown",
	} {
		if got := settingFor(cfg, key); got != want {
			t.Errorf("settingFor(%q) = %q, want %q", key, got, want)
		}
	}
}

// keysEnv builds an Env whose conf binds C-] and C-q to detach and whose fake
// tmux answers list-keys with listing, or listErr.
func keysEnv(t *testing.T, listing string, listErr error) (Env, *strings.Builder) {
	t.Helper()
	dir := t.TempDir()
	generated := filepath.Join(dir, "bosun", "tmux.conf")
	noServer := tmux.Client{Socket: "bosun-test", ConfPath: generated, Runner: testutil.FakeRunner(nil)}
	if err := tmux.EnsureConf(context.Background(), noServer, generated, tmux.ConfOptions{DetachKey: []string{"C-]", "C-q"}}); err != nil {
		t.Fatal(err)
	}
	prefix := "tmux -L bosun-test -f " + generated + " "
	runner := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Line: prefix + "list-sessions"}:     {},
		{Line: prefix + "list-keys -T root"}: {Stdout: listing, Err: listErr},
	})
	var stdout strings.Builder
	return Env{
		Cfg:    &config.Config{DetachKey: config.TmuxKeys{"C-]", "C-q"}, FilesKey: config.TmuxKeys{"M-e"}},
		Stdout: &stdout,
		Paths:  paths.Paths{GeneratedTmuxConf: generated, UserTmuxConf: filepath.Join(dir, "config", "tmux.conf")},
		Tmux:   tmux.Client{Socket: "bosun-test", ConfPath: generated, Runner: runner},
	}, &stdout
}

func TestReportKeysCountsEachConflict(t *testing.T) {
	env, stdout := keysEnv(t, "bind-key -T root C-] display-message hi\n", nil)

	if got := reportKeys(context.Background(), env); got != 2 {
		t.Errorf("findings = %d, want 2 (C-] rebound, C-q unbound)\n%s", got, stdout)
	}
	for _, want := range []string{
		`conflict detach_key "C-]" is rebound in tmux to display-message hi`,
		`conflict detach_key "C-q" is unbound in tmux`,
		"check " + env.Paths.UserTmuxConf,
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, stdout)
		}
	}
}

func TestReportKeysCountsAReadErrorOnce(t *testing.T) {
	env, stdout := keysEnv(t, "", &xexec.ExitError{Cmd: "tmux", Code: 1, Stderr: "boom"})

	if got := reportKeys(context.Background(), env); got != 1 {
		t.Errorf("findings = %d, want 1\n%s", got, stdout)
	}
	if !strings.Contains(stdout.String(), "could not read tmux's bindings") {
		t.Errorf("output does not report the read error:\n%s", stdout)
	}
}

func TestReportKeysWithNoConflictHasNoHint(t *testing.T) {
	env, stdout := keysEnv(t, "bind-key -T root C-] detach-client\nbind-key -T root C-q detach-client\n", nil)

	if got := reportKeys(context.Background(), env); got != 0 {
		t.Errorf("findings = %d, want 0\n%s", got, stdout)
	}
	if strings.Contains(stdout.String(), "conflict") || strings.Contains(stdout.String(), "check ") {
		t.Errorf("output names a conflict while bosun still owns every key:\n%s", stdout)
	}
}

// bosun doctor lists the attached keys in order, spelling an empty one as none.
func TestDoctorListsTheAttachedKeys(t *testing.T) {
	env, stdout, _ := testEnv(t, "detach_key = [\"C-]\", \"F9\"]\nlazygit_key = []\n[[repo]]\nname = \"repo\"\npath = \"$HOME/repo\"\n")

	if code := Doctor(context.Background(), env, nil); code != ExitOK {
		t.Fatalf("exit = %d, want 0\n%s", code, stdout)
	}
	out := stdout.String()
	start := strings.Index(out, "\nkeys while attached\n")
	if start < 0 {
		t.Fatalf("no keys section:\n%s", out)
	}
	section := out[start:]
	section = section[:strings.Index(section, "\nnotification")]
	var settings []string
	for _, a := range env.Cfg.AttachedKeys() {
		settings = append(settings, a.Setting)
	}
	last := -1
	for _, s := range settings {
		i := strings.Index(section, "  "+s+" ")
		if i < 0 || i < last {
			t.Errorf("%s missing or out of order:\n%s", s, section)
		}
		last = i
	}
	for _, want := range []string{"detach_key   C-] or F9", "lazygit_key  none"} {
		if !strings.Contains(section, want) {
			t.Errorf("section lacks %q:\n%s", want, section)
		}
	}
}
