package paths

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestResolveDefaults(t *testing.T) {
	p, err := Resolve(env(map[string]string{"HOME": "/home/user"}), "", "")
	if err != nil {
		t.Fatal(err)
	}
	want := Paths{
		Config:            "/home/user/.config/bosun/config.toml",
		UserTmuxConf:      "/home/user/.config/bosun/tmux.conf",
		Home:              "/home/user/.bosun",
		GeneratedTmuxConf: "/home/user/.bosun/tmux.conf",
		Events:            "/home/user/.bosun/events.jsonl",
		EventsRotated:     "/home/user/.bosun/events.jsonl.1",
		Cache:             "/home/user/.bosun/cache",
		Bells:             "/home/user/.bosun/bell",
		UploadSocket:      "/home/user/.bosun/upload.sock",
		UploadLock:        "/home/user/.bosun/upload.lock",
		UploadEnsureLock:  "/home/user/.bosun/upload.lock.ensure",
		UploadLog:         "/home/user/.bosun/upload.log",
		UploadUsed:        "/home/user/.bosun/upload.used",
		Worktrees:         "/home/user/.bosun/worktrees",
	}
	if p != want {
		t.Errorf("got  %+v\nwant %+v", p, want)
	}
}

func TestResolveOverrides(t *testing.T) {
	e := env(map[string]string{
		"HOME": "/home/user", "XDG_CONFIG_HOME": "/cfg", "BOSUN_HOME": "/state/bosun",
	})
	p, err := Resolve(e, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if p.Config != "/cfg/bosun/config.toml" {
		t.Errorf("Config = %q", p.Config)
	}
	if p.Home != "/state/bosun" || p.Worktrees != "/state/bosun/worktrees" {
		t.Errorf("Home = %q Worktrees = %q", p.Home, p.Worktrees)
	}
}

func TestResolveExplicitOverridesWin(t *testing.T) {
	e := env(map[string]string{"HOME": "/home/user", "BOSUN_HOME": "/state/bosun"})
	p, err := Resolve(e, "/tmp/c.toml", "~/elsewhere/wt")
	if err != nil {
		t.Fatal(err)
	}
	if p.Config != "/tmp/c.toml" {
		t.Errorf("Config = %q, want the explicit override", p.Config)
	}
	if p.Worktrees != "/home/user/elsewhere/wt" {
		t.Errorf("Worktrees = %q, want tilde expanded independently of BOSUN_HOME", p.Worktrees)
	}
}

func TestResolveRelativeConfigOverrideBecomesAbsolute(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	p, err := Resolve(env(map[string]string{"HOME": "/home/user"}), "relative-config.toml", "")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "relative-config.toml")
	if p.Config != want {
		t.Errorf("Config = %q, want %q: a relative --config must resolve to an absolute path immediately, not travel as relative text", p.Config, want)
	}
}

// A relative BOSUN_HOME resolves to an absolute path, since agent-exec runs in the
// worktree.
func TestResolveRelativeBosunHomeBecomesAbsolute(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	e := env(map[string]string{"HOME": "/home/user", "BOSUN_HOME": "state"})
	p, err := Resolve(e, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "state"); p.Home != want {
		t.Errorf("Home = %q, want %q: a relative BOSUN_HOME must resolve once, here, not again in every child process", p.Home, want)
	}
	if want := filepath.Join(dir, "state", "worktrees"); p.Worktrees != want {
		t.Errorf("Worktrees = %q, want %q", p.Worktrees, want)
	}
}

func TestResolveMakesEveryFieldAbsolute(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	e := env(map[string]string{"HOME": "home", "XDG_CONFIG_HOME": "cfg", "BOSUN_HOME": "state"})
	p, err := Resolve(e, "c.toml", "wt")
	if err != nil {
		t.Fatal(err)
	}
	v := reflect.ValueOf(p)
	for i := range v.NumField() {
		if got := v.Field(i).String(); !filepath.IsAbs(got) {
			t.Errorf("%s = %q, want an absolute path", v.Type().Field(i).Name, got)
		}
	}
}

func TestResolveNoHome(t *testing.T) {
	if _, err := Resolve(env(nil), "", ""); err == nil {
		t.Fatal("want an error when HOME is unset")
	}
}

func TestExpand(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"~/x", "/home/user/x"},
		{"~", "/home/user"},
		{"/abs", "/abs"},
		{"rel/x", "rel/x"},
		{"~x/y", "~x/y"},
	} {
		if got := Expand(tc.in, "/home/user"); got != tc.want {
			t.Errorf("Expand(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestValidateComponentRejectsAnythingButOneComponent(t *testing.T) {
	for _, tc := range []struct {
		name string
		ok   bool
	}{
		{"email-notifications", true},
		{"Bosun.sock_1", true},
		{"..hidden", true},
		{"", false},
		{".", false},
		{"..", false},
		{"a/b", false},
		{`a\b`, false},
		{"/abs", false},
		{"tab\there", false},
		{"nul\x00byte", false},
	} {
		err := ValidateComponent(tc.name)
		if (err == nil) != tc.ok {
			t.Errorf("ValidateComponent(%q) = %v, want ok = %v", tc.name, err, tc.ok)
		}
		if err != nil && !errors.Is(err, ErrInvalidComponent) {
			t.Errorf("ValidateComponent(%q) = %v, want it to wrap ErrInvalidComponent", tc.name, err)
		}
	}
}

func TestWithin(t *testing.T) {
	for _, tc := range []struct {
		root, path  string
		includeRoot bool
		want        bool
	}{
		{"/a", "/a/b", false, true},
		{"/a", "/a/b/../c", false, true},
		{"/a", "/a", false, false},
		{"/a", "/a/", true, true},
		{"/a", "/ab", true, false},
		{"/a", "/a/../b", true, false},
		{"/a", "/", true, false},
		{"/a", "a/b", true, false},
	} {
		if got := Within(tc.root, tc.path, tc.includeRoot); got != tc.want {
			t.Errorf("Within(%q, %q, %v) = %v, want %v", tc.root, tc.path, tc.includeRoot, got, tc.want)
		}
	}
}
