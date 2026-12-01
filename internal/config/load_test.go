package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDecodeFullFixture(t *testing.T) {
	cfg, src, err := Decode("testdata/full.toml")
	if err != nil {
		t.Fatal(err)
	}
	if len(src.Undecoded) != 0 {
		t.Errorf("undecoded keys = %v, want none", src.Undecoded)
	}
	if time.Duration(cfg.PollInterval) != 3*time.Second {
		t.Errorf("PollInterval = %v, want 3s", time.Duration(cfg.PollInterval))
	}
	if !cfg.FetchBeforeCreate {
		t.Error("FetchBeforeCreate = false, want true")
	}
	if len(cfg.Repos) != 2 {
		t.Fatalf("len(Repos) = %d, want 2", len(cfg.Repos))
	}
	if !cfg.Repos[0].SetupDeclared || cfg.Repos[0].Setup[0] != "make deps" {
		t.Errorf("Repos[0] setup = %v declared = %v", cfg.Repos[0].Setup, cfg.Repos[0].SetupDeclared)
	}
	if cfg.Repos[1].SetupDeclared {
		t.Error("Repos[1].SetupDeclared = true, want false so inference can apply")
	}
	claude, ok := cfg.Agents["claude"]
	if !ok {
		t.Fatal("agent claude missing")
	}
	if len(claude.Args) != 2 {
		t.Errorf("claude.Args = %v", claude.Args)
	}
	if claude.Cmd != "" {
		t.Errorf("claude.Cmd = %q, want empty so the preset supplies it", claude.Cmd)
	}
	if cfg.PR.Labels[0] != "needs-review" {
		t.Errorf("PR.Labels = %v", cfg.PR.Labels)
	}
}

func TestDecodeAppliesDefaults(t *testing.T) {
	cfg, _, err := Decode("testdata/minimal.toml")
	if err != nil {
		t.Fatal(err)
	}
	if time.Duration(cfg.PollInterval) != 2*time.Second {
		t.Errorf("PollInterval = %v, want the 2s default", time.Duration(cfg.PollInterval))
	}
	if cfg.PreviewRatio != 0.6 || cfg.TmuxSocket != "bosun" || cfg.DetachKey.String() != "C-]" || cfg.ScanDepth != 2 {
		t.Errorf("defaults not applied: %+v", cfg)
	}
	if cfg.BranchPrefix != "" {
		t.Errorf("BranchPrefix = %q, want empty when unset", cfg.BranchPrefix)
	}
}

func TestDecodeReportsUnknownKeys(t *testing.T) {
	path := t.TempDir() + "/c.toml"
	if err := os.WriteFile(path, []byte("brnch_prefix = \"you/\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, src, err := Decode(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(src.Undecoded) != 1 || src.Undecoded[0] != "brnch_prefix" {
		t.Errorf("undecoded = %v, want [brnch_prefix]", src.Undecoded)
	}
}

// Key lines are found for scalars, named and nameless array entries, dotted keys and
// multi-line strings.
func TestScanKeyLines(t *testing.T) {
	lines := scanKeyLines(`preview_ratio = 0.5
agent.claude.prompt_mode = "argv"

[[repo]]
name = "backend"
path = "/tmp/backend"

[[repo]]
path = "/tmp/nameless"

[pr]
labels = ["x"]
body_template = """
preview_ratio = 9
[[repo]]
"""
`)
	want := map[string]int{
		"preview_ratio":            1,
		"agent.claude.prompt_mode": 2,
		"repo.backend":             4,
		"repo.backend.name":        5,
		"repo.backend.path":        6,
		"repo":                     8, // the nameless entry, all a bare key can mean
		"repo.path":                9,
		"pr":                       11,
		"pr.labels":                12,
		"pr.body_template":         13,
	}
	for key, wantLine := range want {
		if lines[key] != wantLine {
			t.Errorf("line of %s = %d, want %d", key, lines[key], wantLine)
		}
	}
	if line, ok := lines["pr.preview_ratio"]; ok {
		t.Errorf("key inside a multi-line string registered at line %d", line)
	}
}

func TestDecodeBadDuration(t *testing.T) {
	path := t.TempDir() + "/c.toml"
	if err := os.WriteFile(path, []byte("poll_interval = \"soon\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Decode(path); err == nil {
		t.Fatal("want an error for an undecodable duration")
	}
}

// Root keys decode from a string or a list, and any other shape is a decode error.
func TestDecodeRootKeysTakeAStringOrAList(t *testing.T) {
	cases := []struct {
		name, body string
		want       TmuxKeys
		wantErr    bool
	}{
		{name: "string", body: "detach_key = \"M-q\"\n", want: TmuxKeys{"M-q"}},
		{name: "list", body: "detach_key = [\"C-]\", \"M-q\"]\n", want: TmuxKeys{"C-]", "M-q"}},
		{name: "empty list", body: "detach_key = []\n", want: TmuxKeys{}},
		{name: "non-string item", body: "detach_key = [\"C-]\", 1]\n", wantErr: true},
		{name: "number", body: "detach_key = 1\n", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := t.TempDir() + "/c.toml"
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, _, err := Decode(path)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("DetachKey = %q, want a decode error", cfg.DetachKey)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(cfg.DetachKey, tc.want) {
				t.Errorf("DetachKey = %q, want %q", cfg.DetachKey, tc.want)
			}
		})
	}
}

func TestDecodeMissingFile(t *testing.T) {
	if _, _, err := Decode("testdata/does-not-exist.toml"); err == nil {
		t.Fatal("want an error for a missing config file")
	}
}

// Every Repo FooDeclared field has a matching repoPresence Foo.
func TestRepoPresenceCoversDeclaredFields(t *testing.T) {
	repoType := reflect.TypeOf(Repo{})
	presenceType := reflect.TypeOf(repoPresence{})
	for i := 0; i < repoType.NumField(); i++ {
		name := repoType.Field(i).Name
		base, ok := strings.CutSuffix(name, "Declared")
		if !ok || base == "" {
			continue
		}
		if _, found := presenceType.FieldByName(base); !found {
			t.Errorf("Repo.%s has no matching repoPresence.%s field", name, base)
		}
	}
}

func TestPRStatusDefaultsOnAtTenSeconds(t *testing.T) {
	d := Defaults()
	if !d.PRStatus || time.Duration(d.PRInterval) != 10*time.Second {
		t.Errorf("PRStatus = %v, PRInterval = %v, want true and 10s", d.PRStatus, time.Duration(d.PRInterval))
	}
}

func TestSelectedRowColorDefaultsToDarkPurple(t *testing.T) {
	if got := Defaults().SelectedRowColor; got != "54" {
		t.Errorf("SelectedRowColor = %q, want %q", got, "54")
	}
}

// A selected_row_color setting decodes over the default, "none" included.
func TestSelectedRowColorDecodesOnTopOfTheDefault(t *testing.T) {
	path, home := writeCfg(t, "selected_row_color = \"none\"\n")
	cfg, _, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SelectedRowColor != ColorNone {
		t.Errorf("SelectedRowColor = %q, want %q", cfg.SelectedRowColor, ColorNone)
	}
}

// PR status settings decode over the defaults, including false, which is a zero value.
func TestPRStatusDecodesOnTopOfTheDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("pr_status = false\npr_interval = \"30s\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := Load(path, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PRStatus || time.Duration(cfg.PRInterval) != 30*time.Second {
		t.Errorf("PRStatus = %v, PRInterval = %v, want false and 30s", cfg.PRStatus, time.Duration(cfg.PRInterval))
	}
}

// Notify settings decode over the defaults, including false and a zero cooldown, and only
// the program word is expanded.
func TestNotifyDecodesOnTopOfTheDefaults(t *testing.T) {
	path, home := writeCfg(t, "notify = false\nnotify_cooldown = \"0s\"\nnotify_command = [\"~/bin/ping\", \"~/{slug}\"]\n")
	cfg, _, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Notify {
		t.Error("Notify = true, want the file's false")
	}
	if time.Duration(cfg.NotifyCooldown) != 0 {
		t.Errorf("NotifyCooldown = %v, want 0", time.Duration(cfg.NotifyCooldown))
	}
	if want := filepath.Join(home, "bin/ping"); cfg.NotifyCommand[0] != want {
		t.Errorf("NotifyCommand[0] = %q, want %q expanded", cfg.NotifyCommand[0], want)
	}
	if cfg.NotifyCommand[1] != "~/{slug}" {
		t.Errorf("NotifyCommand[1] = %q, want it left as written", cfg.NotifyCommand[1])
	}
}

func TestNotifyDefaultsOn(t *testing.T) {
	d := Defaults()
	if !d.Notify || time.Duration(d.NotifyCooldown) != 5*time.Second {
		t.Errorf("Notify = %v, NotifyCooldown = %v, want true and 5s", d.Notify, time.Duration(d.NotifyCooldown))
	}
	if len(d.NotifyCommand) != 0 {
		t.Errorf("NotifyCommand = %v, want none until the user sets one", d.NotifyCommand)
	}
}

// The files popup defaults to the shell popup's size and M-e.
func TestFilesPopupDefaults(t *testing.T) {
	d := Defaults()
	if d.FilesKey.String() != "M-e" {
		t.Errorf("FilesKey = %q, want %q", d.FilesKey, "M-e")
	}
	if d.FilesWidth != 90 || d.FilesHeight != 90 || d.FilesFullBelow != 100 {
		t.Errorf("FilesWidth, FilesHeight, FilesFullBelow = %d, %d, %d, want 90, 90, 100",
			d.FilesWidth, d.FilesHeight, d.FilesFullBelow)
	}
	if d.LazygitWidth != 90 || d.LazygitHeight != 90 || d.LazygitFullBelow != 100 {
		t.Errorf("LazygitWidth, LazygitHeight, LazygitFullBelow = %d, %d, %d, want 90, 90, 100",
			d.LazygitWidth, d.LazygitHeight, d.LazygitFullBelow)
	}
}

// The auto_name setting takes every mode or a bool, and each bad spelling fails with its
// own error.
func TestAutoNameDecodesAModeOrABool(t *testing.T) {
	if got := Defaults().AutoName; got != AutoNameFollow {
		t.Errorf("default AutoName = %q, want follow", got)
	}
	cases := []struct {
		body        string
		want        AutoName
		wantErr     bool
		wantInvalid bool
	}{
		{body: "auto_name = true\n", want: AutoNameFollow},
		{body: "auto_name = false\n", want: AutoNameOff},
		{body: "auto_name = \"follow\"\n", want: AutoNameFollow},
		{body: "auto_name = \"suggest\"\n", want: AutoNameSuggest},
		{body: "auto_name = \"title\"\n", want: AutoNameTitle},
		{body: "auto_name = \"off\"\n", want: AutoNameOff},
		{body: "auto_name = \"always\"\n", wantInvalid: true},
		{body: "auto_name = 1\n", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(strings.TrimSpace(tc.body), func(t *testing.T) {
			path, home := writeCfg(t, tc.body)
			cfg, diag, err := Load(path, home)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("AutoName = %q, want a decode error", cfg.AutoName)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantInvalid {
				if !hasDiag(diag.Errors, "auto_name", "must be follow, suggest, title or false") {
					t.Errorf("errors = %+v, want auto_name refused", diag.Errors)
				}
				return
			}
			if diag.HasErrors() {
				t.Fatalf("errors = %+v, want none", diag.Errors)
			}
			if cfg.AutoName != tc.want {
				t.Errorf("AutoName = %q, want %q", cfg.AutoName, tc.want)
			}
		})
	}
}

// Every auto_name mode but off labels, and only follow and suggest run topic checks.
func TestAutoNameModesLabelAndCheck(t *testing.T) {
	for mode, want := range map[AutoName][2]bool{
		AutoNameFollow:  {true, true},
		AutoNameSuggest: {true, true},
		AutoNameTitle:   {true, false},
		AutoNameOff:     {false, false},
		"":              {false, false},
	} {
		if got := [2]bool{mode.Labels(), mode.ChecksTopic()}; got != want {
			t.Errorf("%q: Labels, ChecksTopic = %v, want %v", mode, got, want)
		}
	}
}

// The topic interval defaults to half an hour, and its key overrides it.
func TestTopicIntervalDefaultsToHalfAnHour(t *testing.T) {
	if got := time.Duration(Defaults().TopicInterval); got != 30*time.Minute {
		t.Errorf("default TopicInterval = %v, want 30m", got)
	}
	path, home := writeCfg(t, "topic_interval = \"10m\"\n")
	cfg, _, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if got := time.Duration(cfg.TopicInterval); got != 10*time.Minute {
		t.Errorf("TopicInterval = %v, want 10m", got)
	}
}

// An unset label_model (nil) decodes apart from an empty one, which turns checks off.
func TestAgentLabelSettingsDecode(t *testing.T) {
	path, home := writeCfg(t, `
[agent.claude]
label_model = "sonnet"
[agent.gemini]
label_model = ""
label_cmd   = ["gemini", "-m", "{model}", "-p", "{prompt}"]
[agent.codex]
args = ["--full-auto"]
`)
	cfg, diag, err := Load(path, home)
	if err != nil {
		t.Fatal(err)
	}
	if diag.HasErrors() {
		t.Fatalf("errors = %+v, want none", diag.Errors)
	}
	if m := cfg.Agents["claude"].LabelModel; m == nil || *m != "sonnet" {
		t.Errorf("claude LabelModel = %v, want sonnet", m)
	}
	if m := cfg.Agents["gemini"].LabelModel; m == nil || *m != "" {
		t.Errorf("gemini LabelModel = %v, want an empty model, not unset", m)
	}
	if got, want := cfg.Agents["gemini"].LabelCmd, []string{"gemini", "-m", "{model}", "-p", "{prompt}"}; !slices.Equal(got, want) {
		t.Errorf("gemini LabelCmd = %q, want %q", got, want)
	}
	if m := cfg.Agents["codex"].LabelModel; m != nil {
		t.Errorf("codex LabelModel = %q, want nil when unset", *m)
	}
}
