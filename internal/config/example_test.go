package config

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// exampleConfig is the commented config the README points new users at.
const exampleConfig = "../../docs/config.example.toml"

// exampleSetting matches a commented-out setting or table header, not prose.
var exampleSetting = regexp.MustCompile(`(?m)^# ((?:[a-z_]+\s*=|\[).*)$`)

// exampleUnset lists settings shown with a sample value, their default being empty or computed.
var exampleUnset = map[string]bool{
	"worktree_root": true, "setup_timeout": true, "editor": true, "notify_command": true,
	"scan_roots": true, "scan_ignore": true,
	"repo": true, "workspace": true, "agent": true, "keys": true, "pr": true,
}

// loadExample loads the example with every commented setting enabled.
func loadExample(t *testing.T) (*Config, Diagnostics, string) {
	t.Helper()
	data, err := os.ReadFile(exampleConfig)
	if err != nil {
		t.Fatal(err)
	}
	enabled := exampleSetting.ReplaceAllString(string(data), "$1")
	home := t.TempDir()
	for _, repo := range []string{"api", "web"} {
		if err := os.MkdirAll(filepath.Join(home, "code", repo, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(enabled), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, diag, enabled
}

func TestExampleConfigLoadsAsCopied(t *testing.T) {
	_, diag, err := Load(exampleConfig, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(diag.Errors)+len(diag.Warnings) > 0 {
		t.Errorf("diagnostics = %+v", diag)
	}
}

func TestExampleConfigLoadsWithEverySettingEnabled(t *testing.T) {
	if _, diag, _ := loadExample(t); len(diag.Errors)+len(diag.Warnings) > 0 {
		t.Errorf("diagnostics = %+v", diag)
	}
}

// The example config shows every setting at its default, and a setting missing from it
// fails.
func TestExampleConfigShowsEverySettingAtItsDefault(t *testing.T) {
	cfg, _, enabled := loadExample(t)
	defaults := Defaults()
	got, want := reflect.ValueOf(*cfg), reflect.ValueOf(defaults)
	for i := range got.NumField() {
		field := got.Type().Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("toml"), ",")
		if name == "" || name == "-" {
			continue
		}
		named := regexp.MustCompile(`(?m)^(\[\[?)?` + name + `[\s=.\]]`)
		if !named.MatchString(enabled) {
			t.Errorf("example never sets %s", name)
			continue
		}
		if !exampleUnset[name] && !reflect.DeepEqual(got.Field(i).Interface(), want.Field(i).Interface()) {
			t.Errorf("example sets %s = %v, want the default %v", name, got.Field(i).Interface(), want.Field(i).Interface())
		}
	}
}
