package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/command"
	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/notify"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/tmux"
)

// hermeticHome points HOME, XDG_CONFIG_HOME and BOSUN_HOME at temp dirs and
// clears PATH, so tests never depend on the host machine.
func hermeticHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("BOSUN_HOME", filepath.Join(home, ".bosun"))
	t.Setenv("PATH", "")
}

// fakeTmux answers as a sessionless tmux server that accepts every new one.
const fakeTmux = `#!/bin/sh
for a in "$@"; do
	case "$a" in
	new-session|new-window) echo '%0'; exit 0 ;;
	has-session|list-panes|list-sessions) echo 'no server running on /tmp/bosun-fake-tmux' >&2; exit 1 ;;
	esac
done
exit 0
`

// pathWithFakeTmux leaves PATH holding real git and true plus fakeTmux. A real
// tmux would run Self, the test binary, and rerun the suite inside it.
func pathWithFakeTmux(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	for _, name := range []string{"git", "true"} {
		real, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("%s not installed", name)
		}
		if err := os.Symlink(real, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(fakeTmux), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
}

func emptyConfig(t *testing.T) string {
	t.Helper()
	return writeConfig(t, "")
}

func TestRunVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--version"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if stdout.Len() == 0 {
		t.Error("stdout is empty, want a version string")
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

func TestRunUnknownCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"nope"}, &stdout, &stderr); code != 2 {
		t.Fatalf("exit code = %d, want 2 for a usage error", code)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty on a usage error", stdout.String())
	}
}

// Usage lists every visible command and no hidden one, staying in sync with
// commandSpecs.
func TestUsageListsEveryVisibleCommandAndNoHiddenOne(t *testing.T) {
	for _, spec := range commandSpecs {
		listed := regexp.MustCompile(`(?m)^  ` + regexp.QuoteMeta(spec.name) + ` `).MatchString(usage)
		if listed == spec.hidden {
			t.Errorf("%s: listed in usage = %v, want %v", spec.name, listed, !spec.hidden)
		}
	}
}

// bosun shell with no task reaches its own usage error.
func TestRunDispatchesShell(t *testing.T) {
	hermeticHome(t)
	cfgPath := emptyConfig(t)

	var stdout, stderr bytes.Buffer
	code := run([]string{"--config", cfgPath, "shell"}, &stdout, &stderr)
	if code != command.ExitUsage || !strings.Contains(stderr.String(), "usage: bosun shell <task>") {
		t.Errorf("exit %d, stderr %q, want bosun shell's own usage error", code, stderr.String())
	}
}

// The CLI and dashboard both see $TMUX, which is how they refuse to nest inside
// bosun's own server.
func TestBuildEnvReadsTMUXFromTheEnvironment(t *testing.T) {
	hermeticHome(t)
	cfgPath := emptyConfig(t)
	const tmuxVar = "/tmp/tmux-1000/bosun,4242,0"
	t.Setenv("TMUX", tmuxVar)

	env, code, ok := buildEnv(globalFlags{configOverride: cfgPath}, io.Discard, io.Discard)
	if !ok {
		t.Fatalf("buildEnv failed: exit %d", code)
	}
	if env.TmuxVar != tmuxVar {
		t.Errorf("TmuxVar = %q, want %q", env.TmuxVar, tmuxVar)
	}
	if got := dashboardDeps(env).TmuxVar; got != tmuxVar {
		t.Errorf("dashboard TmuxVar = %q, want the caller's $TMUX %q", got, tmuxVar)
	}
}

// A missing --config does not stop the relay, whose failure is about its fifo.
func TestRunPreviewRelayIsHiddenAndLoadsNoConfig(t *testing.T) {
	hermeticHome(t)
	if _, ok := commandLookup[preview.RelayCommand]; ok || strings.Contains(usage, preview.RelayCommand) {
		t.Errorf("%s is advertised, want it hidden like agent-exec", preview.RelayCommand)
	}

	missingConfig := filepath.Join(t.TempDir(), "absent.toml")
	missingFifo := filepath.Join(t.TempDir(), "absent.fifo")
	var stdout, stderr bytes.Buffer
	code := run([]string{"--config", missingConfig, preview.RelayCommand, missingFifo}, &stdout, &stderr)
	if code != command.ExitFailure || !strings.Contains(stderr.String(), missingFifo) {
		t.Fatalf("exit %d, stderr %q, want the relay's own failure to open %s", code, stderr.String(), missingFifo)
	}

	stderr.Reset()
	if code := run([]string{preview.RelayCommand}, &stdout, &stderr); code != command.ExitUsage {
		t.Errorf("exit %d with no fifo argument, want a usage error; stderr %q", code, stderr.String())
	}
}

// Tmux-run subcommands stay out of usage and write no diagnostics, since tmux
// displays their output.
func TestTmuxRunCommandsAreHiddenAndSilentOnStderr(t *testing.T) {
	hermeticHome(t)
	for _, name := range []string{command.StatusLineCommand, notify.Command, command.ServeCommand} {
		t.Run(name, func(t *testing.T) {
			if strings.Contains(usage, name) {
				t.Errorf("%s is advertised, want it hidden", name)
			}
			missingConfig := filepath.Join(t.TempDir(), "absent.toml")
			var stdout, stderr bytes.Buffer
			run([]string{"--config", missingConfig, name, "bosun/nope"}, &stdout, &stderr)
			if stderr.Len() != 0 {
				t.Errorf("stderr = %q, want nothing", stderr.String())
			}
		})
	}
}

// --config works on either side of the subcommand, while a valueless flag or a
// nonexistent path fails every command but doctor.
func TestRunConfigFlagPlacement(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("BOSUN_HOME", filepath.Join(home, ".bosun"))

	// Only a fake git, so doctor reports a fixed number of findings on any host.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	goodConfig := filepath.Join(t.TempDir(), "good.toml")
	if err := os.WriteFile(goodConfig, []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	missingConfig := filepath.Join(t.TempDir(), "missing.toml")

	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStderr bool // false means the message, if any, is on stdout
		wantSubstr string
	}{
		{
			name:       "config path doctor as separate arguments",
			args:       []string{"--config", goodConfig, "doctor"},
			wantCode:   1, // git found, tmux/gh/all presets missing on the fake PATH
			wantStderr: false,
			wantSubstr: "config " + goodConfig,
		},
		{
			name:       "config equals path doctor joined by equals",
			args:       []string{"--config=" + goodConfig, "doctor"},
			wantCode:   1,
			wantStderr: false,
			wantSubstr: "config " + goodConfig,
		},
		{
			name:       "config with no value",
			args:       []string{"--config"},
			wantCode:   2,
			wantStderr: true,
			wantSubstr: "requires a path",
		},
		{
			name:       "config placed after doctor",
			args:       []string{"doctor", "--config", goodConfig},
			wantCode:   1,
			wantStderr: false,
			wantSubstr: "config " + goodConfig,
		},
		{
			name:       "config placed after ls",
			args:       []string{"ls", "--config", goodConfig},
			wantCode:   0,
			wantStderr: false,
			wantSubstr: "WORKTREE",
		},
		{
			name:       "config placed after agents with its own json flag",
			args:       []string{"agents", "--config", goodConfig, "--json"},
			wantCode:   0,
			wantStderr: false,
			wantSubstr: `"name"`,
		},
		{
			name:       "unknown global flag",
			args:       []string{"--wat", "doctor"},
			wantCode:   2,
			wantStderr: true,
			wantSubstr: "unknown command",
		},
		{
			name:       "config at a path that does not exist refuses every command but doctor",
			args:       []string{"--config", missingConfig, "ls"},
			wantCode:   3,
			wantStderr: true,
			wantSubstr: missingConfig,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tt.args, &stdout, &stderr)
			if code != tt.wantCode {
				t.Fatalf("exit = %d, want %d\nstdout:\n%s\nstderr:\n%s", code, tt.wantCode, &stdout, &stderr)
			}
			got, quiet := stdout.String(), &stderr
			if tt.wantStderr {
				got, quiet = stderr.String(), &stdout
			}
			if !strings.Contains(got, tt.wantSubstr) {
				t.Errorf("output = %q, want substring %q", got, tt.wantSubstr)
			}
			if quiet.Len() != 0 {
				t.Errorf("other stream = %q, want empty", quiet.String())
			}
		})
	}
}

// ls runs end to end through run(), catching buildEnv wiring mistakes.
func TestRunLsDispatchesEndToEnd(t *testing.T) {
	hermeticHome(t)
	cfgPath := emptyConfig(t)

	var stdout, stderr bytes.Buffer
	code := run([]string{"--config", cfgPath, "ls", "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, &stderr)
	}
	if stdout.String() != "[]\n" {
		t.Errorf("stdout = %q, want %q", stdout.String(), "[]\n")
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

// Every global flag is accepted before the subcommand.
func TestRunGlobalFlagsAcceptedBeforeSubcommand(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"no-color", []string{"--no-color", "ls", "--json"}},
		{"quiet", []string{"--quiet", "ls", "--json"}},
		{"verbose", []string{"--verbose", "ls", "--json"}},
		{"socket separate argument", []string{"--socket", "bosun-test", "ls", "--json"}},
		{"socket equals value", []string{"--socket=bosun-test", "ls", "--json"}},
		{"refresh", []string{"--refresh", "ls", "--json"}},
		{"combined", []string{"--no-color", "--quiet", "--verbose", "--socket", "x", "--refresh", "ls", "--json"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hermeticHome(t)
			cfgPath := emptyConfig(t)
			args := append([]string{"--config", cfgPath}, tt.args...)

			var stdout, stderr bytes.Buffer
			if code := run(args, &stdout, &stderr); code != 0 {
				t.Fatalf("exit = %d, want 0\nstdout: %s\nstderr: %s", code, &stdout, &stderr)
			}
			if stdout.String() != "[]\n" {
				t.Errorf("stdout = %q, want %q", stdout.String(), "[]\n")
			}
		})
	}
}

// `doctor --fix --quiet` and similar spellings are not usage errors.
func TestRunGlobalFlagsAcceptedAfterSubcommand(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"no-color", []string{"ls", "--no-color"}},
		{"quiet", []string{"ls", "--quiet"}},
		{"verbose", []string{"ls", "--verbose"}},
		{"socket", []string{"ls", "--socket", "bosun-test"}},
		{"refresh", []string{"ls", "--refresh"}},
		{"json after its own command flag", []string{"ls", "--sort", "status", "--json"}},
		{"global between two command flags", []string{"ls", "--sort", "status", "--quiet", "--json"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hermeticHome(t)
			cfgPath := emptyConfig(t)
			args := append([]string{"--config", cfgPath}, tt.args...)

			var stdout, stderr bytes.Buffer
			if code := run(args, &stdout, &stderr); code != command.ExitOK {
				t.Fatalf("exit = %d, want 0\nstdout: %s\nstderr: %s", code, &stdout, &stderr)
			}
			if stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty", stderr.String())
			}
		})
	}
}

func TestRunDoctorFixQuietNeedsNoFlagReordering(t *testing.T) {
	hermeticHome(t)
	cfgPath := emptyConfig(t)

	var stdout, stderr bytes.Buffer
	code := run([]string{"--config", cfgPath, "doctor", "--fix", "--quiet"}, &stdout, &stderr)
	if code == command.ExitUsage {
		t.Fatalf("exit = %d, want anything but a usage error\nstdout: %s\nstderr: %s", code, &stdout, &stderr)
	}
	if !strings.Contains(stdout.String(), "finding(s)") {
		t.Errorf("stdout = %q, want doctor's own report", stdout.String())
	}
}

// --socket rejects a path separator, keeping the server under /tmp/tmux-$UID.
func TestRunSocketRejectsAPathSeparator(t *testing.T) {
	hermeticHome(t)
	cfgPath := emptyConfig(t)

	var stdout, stderr bytes.Buffer
	code := run([]string{"--config", cfgPath, "--socket", "../../tmp/evil", "ls"}, &stdout, &stderr)
	if code != command.ExitUsage {
		t.Fatalf("exit = %d, want %d\nstdout: %s\nstderr: %s", code, command.ExitUsage, &stdout, &stderr)
	}
	if !strings.Contains(stderr.String(), "--socket") {
		t.Errorf("stderr = %q, want the flag named", stderr.String())
	}
}

func TestRunNoColorGrandfatheredOnLs(t *testing.T) {
	hermeticHome(t)
	cfgPath := emptyConfig(t)

	var stdout, stderr bytes.Buffer
	code := run([]string{"--config", cfgPath, "ls", "--no-color", "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit = %d, want 0\nstdout: %s\nstderr: %s", code, &stdout, &stderr)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

// --json works on either side of the subcommand, and with no subcommand it is a
// usage error.
func TestRunJSONWorksOnEitherSide(t *testing.T) {
	for _, args := range [][]string{{"--json", "ls"}, {"ls", "--json"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			hermeticHome(t)
			cfgPath := emptyConfig(t)

			var stdout, stderr bytes.Buffer
			code := run(append([]string{"--config", cfgPath}, args...), &stdout, &stderr)
			if code != command.ExitOK {
				t.Fatalf("exit = %d, want 0\nstderr: %s", code, &stderr)
			}
			if stdout.String() != "[]\n" {
				t.Errorf("stdout = %q, want %q", stdout.String(), "[]\n")
			}
		})
	}

	var stdout, stderr bytes.Buffer
	if code := run([]string{"--json"}, &stdout, &stderr); code != command.ExitUsage {
		t.Fatalf("bare --json exit = %d, want %d\nstderr: %s", code, command.ExitUsage, &stderr)
	}
	if !strings.Contains(stderr.String(), "bosun ls --json") {
		t.Errorf("stderr = %q, want it to suggest a command", stderr.String())
	}
}

// gitRepoWithOneCommit creates a real repo at dir, isolated from host git config.
func gitRepoWithOneCommit(t *testing.T, dir string) {
	t.Helper()
	testutil.NewGitRepo(t, dir, map[string]string{"f.txt": "x\n"})
}

// --no-color reaches render.Table.
func TestRunNoColorGlobalSuppressesColor(t *testing.T) {
	// PATH keeps real git and true; only HOME-rooted state needs isolating.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("BOSUN_HOME", filepath.Join(home, ".bosun"))
	pathWithFakeTmux(t)

	repoDir := filepath.Join(t.TempDir(), "repo")
	gitRepoWithOneCommit(t, repoDir)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cfg := fmt.Sprintf(`default_agent = "test"
default_base = "main"

[[repo]]
name = "repo"
path = %q

[agent.test]
cmd = "true"
prompt_mode = "argv"
prompt_args = ["{prompt}"]
`, repoDir)
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	var setupOut, setupErr bytes.Buffer
	if code := run([]string{"--config", cfgPath, "new", "repo", "t1", "--no-setup"}, &setupOut, &setupErr); code != 0 {
		t.Fatalf("setup: new exited %d: %s", code, &setupErr)
	}

	if withColor := lsOnATerminal(t, "--config", cfgPath, "ls"); !strings.ContainsRune(withColor, '\x1b') {
		t.Fatalf("baseline ls on a terminal has no escape byte, want color on:\n%q", withColor)
	}
	if withoutColor := lsOnATerminal(t, "--no-color", "--config", cfgPath, "ls"); strings.ContainsRune(withoutColor, '\x1b') {
		t.Errorf("ls with global --no-color on a terminal still has an escape byte:\n%q", withoutColor)
	}
}

// The dashboard gets the same color decision as `ls`, --no-color and NO_COLOR included.
func TestDashboardDepsTakeTheCLIsColourAnswer(t *testing.T) {
	hermeticHome(t)
	t.Setenv("NO_COLOR", "") // never the host's own setting
	cfgPath := emptyConfig(t)

	noColor := func(gf globalFlags) bool {
		gf.configOverride = cfgPath
		env, code, ok := buildEnv(gf, io.Discard, io.Discard)
		if !ok {
			t.Fatalf("buildEnv failed: exit %d", code)
		}
		env.StdoutTTY = true
		return dashboardDeps(env).NoColor
	}

	if dashboardDeps(mustEnv(t, cfgPath)).Bell == nil {
		t.Error("the dashboard is built with no Bell: a task wanting attention would never sound")
	}
	if noColor(globalFlags{}) {
		t.Error("the dashboard is built with color off on a terminal nothing asked to keep plain")
	}
	if !noColor(globalFlags{noColor: true}) {
		t.Error("global --no-color does not reach the dashboard: every STATUS cell would still be painted")
	}
	t.Setenv("NO_COLOR", "1")
	if !noColor(globalFlags{}) {
		t.Error("NO_COLOR does not reach the dashboard: every STATUS cell would still be painted")
	}
}

// A gh installed while the dashboard runs is found on a later load, and once
// found it is never looked up again.
func TestPRStatusDepsRetriesTheGhLookupUntilFound(t *testing.T) {
	hermeticHome(t)
	env := mustEnv(t, emptyConfig(t))
	env.Cfg.PRStatus = true
	lookups, installed := 0, false
	env.LookPath = func(string) (string, error) {
		lookups++
		if !installed {
			return "", exec.ErrNotFound
		}
		return "/usr/bin/gh", nil
	}

	deps := prStatusDeps(env)
	if deps().Fetch != nil {
		t.Fatal("Fetch is set with gh missing")
	}
	installed = true
	if deps().Fetch == nil {
		t.Fatal("Fetch is still nil after gh was installed")
	}
	before := lookups
	deps()
	if lookups != before {
		t.Errorf("gh looked up %d more times after it was found, want 0", lookups-before)
	}
}

// --quiet silences config warnings on stderr without changing stdout.
func TestRunQuietSuppressesConfigWarning(t *testing.T) {
	hermeticHome(t)
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	// An unreachable repo path is only a warning, so ls still runs.
	cfg := fmt.Sprintf(`[[repo]]
name = "gone"
path = %q
`, filepath.Join(t.TempDir(), "does-not-exist"))
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	var loudOut, loudErr bytes.Buffer
	if code := run([]string{"--config", cfgPath, "ls", "--json"}, &loudOut, &loudErr); code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, &loudErr)
	}
	if !strings.Contains(loudErr.String(), "repo.gone") {
		t.Fatalf("stderr = %q, want it to report the dropped-repo warning without --quiet", loudErr.String())
	}

	var quietOut, quietErr bytes.Buffer
	if code := run([]string{"--quiet", "--config", cfgPath, "ls", "--json"}, &quietOut, &quietErr); code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, &quietErr)
	}
	if strings.Contains(quietErr.String(), "repo.gone") {
		t.Errorf("stderr = %q, want --quiet to suppress the config warning", quietErr.String())
	}
	if quietOut.String() != loudOut.String() {
		t.Errorf("stdout differs between quiet and loud runs: %q vs %q", quietOut.String(), loudOut.String())
	}
}

// --history returns real results on an empty log in both shapes.
func TestRunHistoryReturnsRealResults(t *testing.T) {
	tests := []struct {
		name          string
		args          []string
		wantSubstring string
	}{
		{"table shape", []string{"ls", "--history"}, "TASK"},
		{"json shape", []string{"ls", "--history", "--json"}, "[]\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hermeticHome(t)
			cfgPath := emptyConfig(t)
			args := append([]string{"--config", cfgPath}, tt.args...)

			var stdout, stderr bytes.Buffer
			code := run(args, &stdout, &stderr)
			if code != command.ExitOK {
				t.Fatalf("exit = %d, want %d\nstdout: %s\nstderr: %s", code, command.ExitOK, &stdout, &stderr)
			}
			if !strings.Contains(stdout.String(), tt.wantSubstring) {
				t.Errorf("stdout = %q, want it to contain %q", stdout.String(), tt.wantSubstring)
			}
			if stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty (no events, nothing malformed)", stderr.String())
			}
		})
	}
}

// writeConfigWithRepo writes a config declaring repo "repo" at repoDir and agent
// "test", plus extra lines.
func writeConfigWithRepo(t *testing.T, repoDir, extra string) string {
	t.Helper()
	return writeConfig(t, fmt.Sprintf(`%sdefault_agent = "test"
default_base = "main"

[[repo]]
name = "repo"
path = %q

[agent.test]
cmd = "true"
prompt_mode = "argv"
prompt_args = ["{prompt}"]
`, extra, repoDir))
}

func mustExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Errorf("expected %s to exist: %v", path, err)
	}
}

func mustNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err == nil {
		t.Errorf("expected %s not to exist", path)
	}
}

// A configured worktree_root is where new tasks land, not the default under
// BOSUN_HOME.
func TestRunWorktreeRootFromConfigOverridesDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("BOSUN_HOME", filepath.Join(home, ".bosun"))
	pathWithFakeTmux(t)

	repoDir := filepath.Join(t.TempDir(), "repo")
	gitRepoWithOneCommit(t, repoDir)
	customRoot := filepath.Join(t.TempDir(), "custom-worktrees")
	cfgPath := writeConfigWithRepo(t, repoDir, fmt.Sprintf("worktree_root = %q\n", customRoot))

	var stdout, stderr bytes.Buffer
	if code := run([]string{"--config", cfgPath, "new", "repo", "t1", "--no-setup"}, &stdout, &stderr); code != 0 {
		t.Fatalf("new exited %d: %s", code, &stderr)
	}

	mustExist(t, filepath.Join(customRoot, "t1"))
	mustNotExist(t, filepath.Join(home, ".bosun", "worktrees", "t1"))
}

// `bosun path` reports where the task actually landed.
func TestRunPathReportsConfiguredWorktreeRoot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("BOSUN_HOME", filepath.Join(home, ".bosun"))
	pathWithFakeTmux(t)

	repoDir := filepath.Join(t.TempDir(), "repo")
	gitRepoWithOneCommit(t, repoDir)
	customRoot := filepath.Join(t.TempDir(), "custom-worktrees")
	cfgPath := writeConfigWithRepo(t, repoDir, fmt.Sprintf("worktree_root = %q\n", customRoot))

	var setupOut, setupErr bytes.Buffer
	if code := run([]string{"--config", cfgPath, "new", "repo", "t1", "--no-setup"}, &setupOut, &setupErr); code != 0 {
		t.Fatalf("setup: new exited %d: %s", code, &setupErr)
	}

	var stdout, stderr bytes.Buffer
	if code := run([]string{"--config", cfgPath, "path", "t1"}, &stdout, &stderr); code != 0 {
		t.Fatalf("path exited %d: %s", code, &stderr)
	}
	want := filepath.Join(customRoot, "t1") + "\n"
	if stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
}

// With no worktree_root, tasks land under BOSUN_HOME, covering the second Resolve
// call.
func TestRunNoWorktreeRootDefaultsToBosunHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	bosunHome := filepath.Join(home, ".bosun")
	t.Setenv("BOSUN_HOME", bosunHome)
	pathWithFakeTmux(t)

	repoDir := filepath.Join(t.TempDir(), "repo")
	gitRepoWithOneCommit(t, repoDir)
	cfgPath := writeConfigWithRepo(t, repoDir, "")

	var stdout, stderr bytes.Buffer
	if code := run([]string{"--config", cfgPath, "new", "repo", "t1", "--no-setup"}, &stdout, &stderr); code != 0 {
		t.Fatalf("new exited %d: %s", code, &stderr)
	}
	mustExist(t, filepath.Join(bosunHome, "worktrees", "t1"))
}

// A tilde expands against HOME, never BOSUN_HOME.
func TestRunWorktreeRootTildeExpandsAgainstHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	elsewhereBosunHome := t.TempDir() // deliberately unrelated to home
	t.Setenv("BOSUN_HOME", elsewhereBosunHome)
	pathWithFakeTmux(t)

	repoDir := filepath.Join(t.TempDir(), "repo")
	gitRepoWithOneCommit(t, repoDir)
	cfgPath := writeConfigWithRepo(t, repoDir, "worktree_root = \"~/my-worktrees\"\n")

	var stdout, stderr bytes.Buffer
	if code := run([]string{"--config", cfgPath, "new", "repo", "t1", "--no-setup"}, &stdout, &stderr); code != 0 {
		t.Fatalf("new exited %d: %s", code, &stderr)
	}
	mustExist(t, filepath.Join(home, "my-worktrees", "t1"))
	mustNotExist(t, filepath.Join(elsewhereBosunHome, "worktrees", "t1"))
}

// BOSUN_HOME places worktrees when worktree_root is unset.
func TestRunBosunHomeGovernsDefaultWorktreeRoot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	customBosunHome := t.TempDir() // deliberately unrelated to home
	t.Setenv("BOSUN_HOME", customBosunHome)
	pathWithFakeTmux(t)

	repoDir := filepath.Join(t.TempDir(), "repo")
	gitRepoWithOneCommit(t, repoDir)
	cfgPath := writeConfigWithRepo(t, repoDir, "")

	var stdout, stderr bytes.Buffer
	if code := run([]string{"--config", cfgPath, "new", "repo", "t1", "--no-setup"}, &stdout, &stderr); code != 0 {
		t.Fatalf("new exited %d: %s", code, &stderr)
	}
	mustExist(t, filepath.Join(customBosunHome, "worktrees", "t1"))
}

// writeConfig writes body as config.toml with no repo and returns its path.
func writeConfig(t *testing.T, body string) string {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfgPath
}

// A relative worktree_root exits 3 from every command but doctor.
func TestRunRelativeWorktreeRootExitsConfigError(t *testing.T) {
	hermeticHome(t)
	cfgPath := writeConfig(t, "worktree_root = \"wt\"\n")

	var stdout, stderr bytes.Buffer
	code := run([]string{"--config", cfgPath, "ls"}, &stdout, &stderr)
	if code != command.ExitConfig {
		t.Fatalf("exit = %d, want %d\nstdout: %s\nstderr: %s", code, command.ExitConfig, &stdout, &stderr)
	}
	if !strings.Contains(stderr.String(), "worktree_root") || !strings.Contains(stderr.String(), "must be absolute") {
		t.Errorf("stderr = %q, want the worktree_root diagnostic", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
}

// bosun doctor reports a relative worktree_root and still runs its later sections.
func TestRunDoctorReportsRelativeWorktreeRootAndContinues(t *testing.T) {
	hermeticHome(t)
	cfgPath := writeConfig(t, "worktree_root = \"wt\"\n")

	var stdout, stderr bytes.Buffer
	code := run([]string{"--config", cfgPath, "doctor"}, &stdout, &stderr)
	if code != command.ExitFailure {
		t.Fatalf("exit = %d, want %d (doctor exits 1 when it finds anything)\nstdout: %s\nstderr: %s", code, command.ExitFailure, &stdout, &stderr)
	}
	out := stdout.String()
	if !strings.Contains(out, "worktree_root") || !strings.Contains(out, "must be absolute") {
		t.Errorf("stdout = %q, want the worktree_root diagnostic", out)
	}
	if !strings.Contains(out, "tools") {
		t.Errorf("doctor stopped before the tools section:\n%s", out)
	}
	if !strings.Contains(out, "agents") {
		t.Errorf("doctor stopped before the agents section:\n%s", out)
	}
}

// bosun doctor reports a missing config and what to do, rather than exiting 3 like
// every other command.
func TestRunDoctorDiagnosesAMissingConfig(t *testing.T) {
	hermeticHome(t)
	missing := filepath.Join(t.TempDir(), "config.toml")

	var stdout, stderr bytes.Buffer
	code := run([]string{"--config", missing, "doctor"}, &stdout, &stderr)
	if code != command.ExitFailure {
		t.Fatalf("exit = %d, want %d (doctor exits 1 when it finds anything)\nstdout: %s\nstderr: %s",
			code, command.ExitFailure, &stdout, &stderr)
	}
	out := stdout.String()
	for _, want := range []string{missing, "create it", "tools", "agents", "finding(s)"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout missing %q:\n%s", want, out)
		}
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"--config", missing, "ls"}, &stdout, &stderr); code != command.ExitConfig {
		t.Fatalf("ls exit = %d, want %d\nstderr: %s", code, command.ExitConfig, &stderr)
	}
}

// A tilde path is not rejected.
func TestRunTildeWorktreeRootIsValid(t *testing.T) {
	hermeticHome(t)
	cfgPath := writeConfig(t, "worktree_root = \"~/my-worktrees\"\n")

	var stdout, stderr bytes.Buffer
	if code := run([]string{"--config", cfgPath, "ls", "--json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, &stderr)
	}
	if stdout.String() != "[]\n" {
		t.Errorf("stdout = %q, want %q", stdout.String(), "[]\n")
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

// An unset worktree_root is not an error.
func TestRunEmptyWorktreeRootIsValid(t *testing.T) {
	hermeticHome(t)
	cfgPath := emptyConfig(t)

	var stdout, stderr bytes.Buffer
	if code := run([]string{"--config", cfgPath, "ls", "--json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit = %d, want 0\nstderr: %s", code, &stderr)
	}
	if stdout.String() != "[]\n" {
		t.Errorf("stdout = %q, want %q", stdout.String(), "[]\n")
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

// wantEventLogMaxBytes is spelled out rather than read from the constant under test.
const wantEventLogMaxBytes = 8 << 20

// buildEnv wires event log rotation: a real append rotates a log past 8MB and leaves
// one just under it alone.
func TestBuildEnvWiresEventLogRotation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		size        int64
		wantRotated bool
	}{
		{"past the threshold", wantEventLogMaxBytes + 1, true},
		{"just under it", wantEventLogMaxBytes - 8192, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hermeticHome(t)
			cfgPath := emptyConfig(t)
			p, err := paths.Resolve(os.Getenv, "", "")
			if err != nil {
				t.Fatal(err)
			}
			fillEventLog(t, p.Events, tc.size)

			env, code, ok := buildEnv(globalFlags{configOverride: cfgPath}, io.Discard, io.Discard)
			if !ok {
				t.Fatalf("buildEnv failed: exit %d", code)
			}
			env.Events.Log(events.Event{Event: events.TaskCreated, Slug: "probe"})

			_, err = os.Stat(p.Events + ".1")
			switch rotated := err == nil; {
			case rotated && !tc.wantRotated:
				t.Errorf("a %d byte log rotated, want nothing below the %d byte threshold to", tc.size, wantEventLogMaxBytes)
			case !rotated && tc.wantRotated:
				t.Errorf("a %d byte log did not rotate, want anything past the %d byte threshold to", tc.size, wantEventLogMaxBytes)
			}
		})
	}
}

// fillEventLog makes the log exactly size bytes; rotation only checks os.Stat.
func fillEventLog(t *testing.T, path string, size int64) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
}

// hangupProbeExit is hangupProbe's exit code when it survives its own SIGHUP.
const hangupProbeExit = 42

// Dispatch, not each handler, ignores SIGHUP for every lifecycle command. Each case
// swaps in hangupProbe as handler.
func TestLifecycleCommandsIgnoreHangup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signals are not portable to windows")
	}
	cfgPath := emptyConfig(t)
	for _, name := range []string{"new", "setup", "stop", "restart", "rm"} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			helper := exec.Command(os.Args[0], "-test.run=^TestHangupProbeHelperProcess$")
			helper.Env = append(os.Environ(),
				"BOSUN_HANGUP_PROBE="+name,
				"BOSUN_HANGUP_PROBE_CONFIG="+cfgPath,
				"HOME="+home,
				"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
				"BOSUN_HOME="+filepath.Join(home, ".bosun"),
				// No tmux on PATH, so ensureTmuxConf fails fast without a server.
				"PATH=",
			)
			var out bytes.Buffer
			helper.Stdout, helper.Stderr = &out, &out

			err := helper.Run()
			var exit *exec.ExitError
			switch {
			case err == nil:
				t.Fatalf("%s exited 0: the probe handler never ran\n%s", name, &out)
			case !errors.As(err, &exit):
				t.Fatal(err)
			case exit.ExitCode() != hangupProbeExit:
				t.Fatalf("%s exited %d, want %d: SIGHUP was not ignored for its duration\n%s",
					name, exit.ExitCode(), hangupProbeExit, &out)
			}
		})
	}
}

// This is the subprocess entry point for the hangup probe, not a real test.
func TestHangupProbeHelperProcess(t *testing.T) {
	name := os.Getenv("BOSUN_HANGUP_PROBE")
	if name == "" {
		t.Skip("only runs as a subprocess of TestLifecycleCommandsIgnoreHangup")
	}
	spec := commandLookup[name]
	spec.handler = hangupProbe
	commandLookup[name] = spec
	args := []string{"--config", os.Getenv("BOSUN_HANGUP_PROBE_CONFIG"), "--socket", "bosun-hangup-probe", name, "probe"}
	os.Exit(run(args, io.Discard, io.Discard))
}

// hangupProbe sends itself SIGHUP, then reports it survived.
func hangupProbe(context.Context, command.Env, []string) int {
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		return 1
	}
	time.Sleep(250 * time.Millisecond)
	return hangupProbeExit
}

// A relative --config is forwarded resolved, never as text relative to the task's
// repo.
func TestNewForwardsAnAbsoluteConfigOverrideToTheSession(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	trueBin, err := exec.LookPath("true")
	if err != nil {
		t.Skip("true not installed")
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("BOSUN_HOME", filepath.Join(home, ".bosun"))

	repoDir := filepath.Join(t.TempDir(), "repo")
	gitRepoWithOneCommit(t, repoDir)

	launchDir := t.TempDir()
	cfg := fmt.Sprintf(`default_agent = "test"
default_base = "main"

[[repo]]
name = "repo"
path = %q

[agent.test]
cmd = "true"
prompt_mode = "argv"
prompt_args = ["{prompt}"]
`, repoDir)
	if err := os.WriteFile(filepath.Join(launchDir, "cfg.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	captureFile := filepath.Join(t.TempDir(), "capture.txt")
	bin := t.TempDir()
	if err := os.Symlink(trueBin, filepath.Join(bin, "true")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(gitBin, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	captureTmux := fmt.Sprintf(`#!/bin/sh
for a in "$@"; do
	case "$a" in
	new-session|new-window)
		printf '%%s\n' "$@" > %q
		echo '%%0'
		exit 0
		;;
	has-session|list-panes|list-sessions)
		echo 'no server running on /tmp/bosun-fake-tmux' >&2
		exit 1
		;;
	esac
done
exit 0
`, captureFile)
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(captureTmux), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Chdir(launchDir)

	var stdout, stderr bytes.Buffer
	if code := run([]string{"--config", "cfg.toml", "new", "repo", "t1", "--no-setup"}, &stdout, &stderr); code != 0 {
		t.Fatalf("new: exit %d\nstdout: %s\nstderr: %s", code, &stdout, &stderr)
	}

	captured, err := os.ReadFile(captureFile)
	if err != nil {
		t.Fatalf("tmux new-session was never captured: %v", err)
	}
	fields := strings.Fields(string(captured))
	idx := -1
	for i, field := range fields {
		if field == "--config" && i+1 < len(fields) {
			idx = i + 1
			break
		}
	}
	if idx == -1 {
		t.Fatalf("no --config in the argv forwarded to the session: %s", captured)
	}
	if !filepath.IsAbs(fields[idx]) {
		t.Errorf("--config forwarded to the session as %q, want an absolute path: a relative one resolves in the task's own worktree, which the task's repo controls", fields[idx])
	}
}

// The task dir, branch and session all share the one generated slug.
func TestNewGeneratesASlugEndToEndWhenNoneIsGiven(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	trueBin, err := exec.LookPath("true")
	if err != nil {
		t.Skip("true not installed")
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("BOSUN_HOME", filepath.Join(home, ".bosun"))

	repoDir := filepath.Join(t.TempDir(), "repo")
	gitRepoWithOneCommit(t, repoDir)

	launchDir := t.TempDir()
	cfg := fmt.Sprintf(`branch_prefix = "you/"
default_agent = "test"
default_base = "main"

[[repo]]
name = "repo"
path = %q

[agent.test]
cmd = "true"
prompt_mode = "argv"
prompt_args = ["{prompt}"]
`, repoDir)
	if err := os.WriteFile(filepath.Join(launchDir, "cfg.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	captureFile := filepath.Join(t.TempDir(), "capture.txt")
	bin := t.TempDir()
	if err := os.Symlink(trueBin, filepath.Join(bin, "true")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(gitBin, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	captureTmux := fmt.Sprintf(`#!/bin/sh
for a in "$@"; do
	case "$a" in
	new-session|new-window)
		printf '%%s\n' "$@" > %q
		echo '%%0'
		exit 0
		;;
	has-session|list-panes|list-sessions)
		echo 'no server running on /tmp/bosun-fake-tmux' >&2
		exit 1
		;;
	esac
done
exit 0
`, captureFile)
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(captureTmux), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Chdir(launchDir)

	var stdout, stderr bytes.Buffer
	if code := run([]string{"--config", "cfg.toml", "new", "repo", "--no-setup"}, &stdout, &stderr); code != 0 {
		t.Fatalf("new: exit %d\nstdout: %s\nstderr: %s", code, &stdout, &stderr)
	}

	const wantPrefix = "created "
	out := strings.TrimSpace(stdout.String())
	if !strings.HasPrefix(out, wantPrefix) {
		t.Fatalf("stdout = %q, want it to start with %q", out, wantPrefix)
	}
	slug := strings.TrimPrefix(out, wantPrefix)
	if !task.SlugPattern.MatchString(slug) || len(slug) > task.MaxSlugLen {
		t.Fatalf("generated slug %q does not satisfy SlugPattern/MaxSlugLen", slug)
	}
	if !strings.HasPrefix(slug, "repo-") {
		t.Fatalf("generated slug %q does not start with the workspace prefix repo-", slug)
	}

	dir := filepath.Join(home, ".bosun", "worktrees", slug)
	f, err := task.Read(dir)
	if err != nil {
		t.Fatalf("task.json for %s unreadable: %v", slug, err)
	}
	if f.Slug != slug {
		t.Errorf("task.json Slug = %q, want %q", f.Slug, slug)
	}
	wantBranch := "you/" + slug
	if f.Branch != wantBranch {
		t.Errorf("Branch = %q, want %q", f.Branch, wantBranch)
	}
	worktree := task.WorktreePath(dir, "repo")
	if _, err := os.Stat(worktree); err != nil {
		t.Errorf("worktree directory missing: %v", err)
	}
	if len(f.Repos) != 1 || f.Repos[0].Worktree != worktree {
		t.Errorf("Repos = %+v, want one worktree at %s", f.Repos, worktree)
	}

	captured, err := os.ReadFile(captureFile)
	if err != nil {
		t.Fatalf("tmux new-session was never captured: %v", err)
	}
	wantSession := "bosun/" + slug
	if !strings.Contains(string(captured), wantSession) {
		t.Fatalf("session argv %q does not name %q", captured, wantSession)
	}
}

// Setup outlives a shortened git-and-tmux bound when setup_timeout is uncapped.
func TestSetupTimeoutIsNotClampedByAnUnrelatedRunner(t *testing.T) {
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("sleep not installed")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("BOSUN_HOME", filepath.Join(home, ".bosun"))
	cfgPath := emptyConfig(t)

	original := gitTmuxTimeout
	t.Cleanup(func() { gitTmuxTimeout = original })
	gitTmuxTimeout = 100 * time.Millisecond

	env, code, ok := buildEnv(globalFlags{configOverride: cfgPath}, io.Discard, io.Discard)
	if !ok {
		t.Fatalf("buildEnv failed: exit %d", code)
	}

	var out bytes.Buffer
	_, exit, err := env.RunSetup(context.Background(), t.TempDir(), []string{"sleep 0.3"}, &out, nil)
	if err != nil || exit != 0 {
		t.Fatalf("a setup command past the %v git and tmux bound failed: exit=%d err=%v\noutput: %s",
			gitTmuxTimeout, exit, err, &out)
	}
}

// Creation ignores SIGHUP and the setup child inherits that disposition.
func TestNewSurvivesSIGHUP(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signals are not portable to windows")
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	trueBin, err := exec.LookPath("true")
	if err != nil {
		t.Skip("true not installed")
	}
	home := t.TempDir()
	repoDir := filepath.Join(t.TempDir(), "repo")
	gitRepoWithOneCommit(t, repoDir)
	marker := filepath.Join(t.TempDir(), "started")

	// A private fake tmux, so this never touches a real server.
	bin := t.TempDir()
	if err := os.Symlink(gitBin, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(trueBin, filepath.Join(bin, "true")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(fakeTmux), 0o700); err != nil {
		t.Fatal(err)
	}

	socket := fmt.Sprintf("bosun-sighup-test-%d", os.Getpid())
	cfg := fmt.Sprintf(`default_agent = "test"
default_base = "main"
tmux_socket = %q

[[repo]]
name = "repo"
path = %q
setup = [%q, "sleep 2"]

[agent.test]
cmd = "true"
prompt_mode = "argv"
prompt_args = ["{prompt}"]
`, socket, repoDir, "touch "+shellQuote(marker))
	cfgFile := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfgFile, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	helper := exec.Command(os.Args[0], "-test.run=^TestNewSurvivesSIGHUPHelperProcess$")
	helper.Env = append(os.Environ(),
		"BOSUN_NEW_SIGHUP_HELPER=1",
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"BOSUN_HOME="+filepath.Join(home, ".bosun"),
		"BOSUN_NEW_SIGHUP_CONFIG="+cfgFile,
		"PATH="+bin+":"+os.Getenv("PATH"),
	)
	var out, errOut bytes.Buffer
	helper.Stdout, helper.Stderr = &out, &errOut
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}

	testutil.WaitUntil(t, 5*time.Second, "setup never started: the marker file never appeared", func() bool {
		_, err := os.Stat(marker)
		return err == nil
	})
	if err := helper.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}

	if err := helper.Wait(); err != nil {
		t.Fatalf("bosun new did not survive SIGHUP: %v\nstdout: %s\nstderr: %s", err, &out, &errOut)
	}

	f, err := task.Read(filepath.Join(home, ".bosun", "worktrees", "t1"))
	if err != nil {
		t.Fatalf("reading task.json: %v", err)
	}
	if f.Setup.State != task.SetupDone {
		t.Errorf("Setup.State = %q, want done: setup must have run to completion despite the SIGHUP", f.Setup.State)
	}
}

// This is the subprocess entry point for the SIGHUP creation test, not a real test.
func TestNewSurvivesSIGHUPHelperProcess(t *testing.T) {
	if os.Getenv("BOSUN_NEW_SIGHUP_HELPER") != "1" {
		t.Skip("only runs as a subprocess of TestNewSurvivesSIGHUP")
	}
	cfgFile := os.Getenv("BOSUN_NEW_SIGHUP_CONFIG")
	var stdout, stderr bytes.Buffer
	code := run([]string{"--config", cfgFile, "new", "repo", "t1"}, &stdout, &stderr)
	os.Stdout.Write(stdout.Bytes())
	os.Stderr.Write(stderr.Bytes())
	os.Exit(code)
}

// shellQuote single-quotes s for a generated shell command line.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// SIGINT mid-worktree runs task.Create's rollback.
func TestNewSIGINTRollsBackDuringWorktreePhase(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("signals are not portable to windows")
	}
	home := t.TempDir()
	marker := filepath.Join(t.TempDir(), "worktree-add-started")
	// Only needs a .git for validateRepos; every git call goes through the fake.
	repoDir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(filepath.Join(repoDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	slowGit := fmt.Sprintf(`#!/bin/sh
case "$1" in
show-ref) exit 1 ;;
esac
if [ "$1" = "worktree" ] && [ "$2" = "add" ]; then
	: > %q
	sleep 5
	exit 0
fi
exit 0
`, marker)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(slowGit), 0o700); err != nil {
		t.Fatal(err)
	}
	// Only needs to exist for LookPath; rollback fires before launch.
	agentStub := filepath.Join(bin, "git-agent-stub")
	if err := os.WriteFile(agentStub, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	// A fake tmux so checkSessionFree sees no server instead of a missing binary.
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(fakeTmux), 0o700); err != nil {
		t.Fatal(err)
	}

	cfg := fmt.Sprintf(`default_agent = "test"
default_base = "main"

[[repo]]
name = "repo"
path = %q

[agent.test]
cmd = %q
`, repoDir, agentStub)
	cfgFile := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfgFile, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	helper := exec.Command(os.Args[0], "-test.run=^TestNewSIGINTHelperProcess$")
	helper.Env = append(os.Environ(),
		"BOSUN_NEW_SIGINT_HELPER=1",
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"BOSUN_HOME="+filepath.Join(home, ".bosun"),
		"BOSUN_NEW_SIGINT_CONFIG="+cfgFile,
		"PATH="+bin+":"+os.Getenv("PATH"),
	)
	var out, errOut bytes.Buffer
	helper.Stdout, helper.Stderr = &out, &errOut
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}

	testutil.WaitUntil(t, 5*time.Second, "git worktree add never started: the marker file never appeared", func() bool {
		_, err := os.Stat(marker)
		return err == nil
	})
	if err := helper.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	_ = helper.Wait() // a non-zero, or signal-derived, exit is expected here

	taskDir := filepath.Join(home, ".bosun", "worktrees", "t1")
	if _, err := os.Stat(taskDir); !os.IsNotExist(err) {
		t.Errorf("task directory %s survived SIGINT during the worktree phase, want a full rollback", taskDir)
	}
}

// This is the subprocess entry point for the SIGINT rollback test, not a real test.
func TestNewSIGINTHelperProcess(t *testing.T) {
	if os.Getenv("BOSUN_NEW_SIGINT_HELPER") != "1" {
		t.Skip("only runs as a subprocess of TestNewSIGINTRollsBackDuringWorktreePhase")
	}
	cfgFile := os.Getenv("BOSUN_NEW_SIGINT_CONFIG")
	var stdout, stderr bytes.Buffer
	code := run([]string{"--config", cfgFile, "new", "repo", "t1"}, &stdout, &stderr)
	os.Stdout.Write(stdout.Bytes())
	os.Stderr.Write(stderr.Bytes())
	os.Exit(code)
}

// notify = false leaves bell settings out of the conf, and the default hooks this
// binary.
func TestNotifyConfigDecidesTheBellHook(t *testing.T) {
	confFor := func(t *testing.T, body string) string {
		t.Helper()
		hermeticHome(t)
		cfgPath := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		env, code, ok := buildEnv(globalFlags{configOverride: cfgPath}, io.Discard, io.Discard)
		if !ok {
			t.Fatalf("buildEnv failed: exit %d", code)
		}
		// No tmux on PATH, so this writes the file and reaches no server.
		ensureTmuxConf(context.Background(), env, false, io.Discard)
		conf, err := os.ReadFile(env.Paths.GeneratedTmuxConf)
		if err != nil {
			t.Fatalf("reading the generated conf: %v", err)
		}
		return string(conf)
	}

	on := confFor(t, "")
	for _, want := range []string{"monitor-bell on", "bell-action any", "alert-bell", notify.Command} {
		if !strings.Contains(on, want) {
			t.Errorf("generated conf missing %q by default\ngot:\n%s", want, on)
		}
	}

	off := confFor(t, "notify = false\n")
	for _, unwanted := range []string{"monitor-bell", "bell-action", "alert-bell"} {
		if strings.Contains(off, unwanted) {
			t.Errorf("generated conf contains %q with notify = false\ngot:\n%s", unwanted, off)
		}
	}
}

// The generated conf wires the fourth status line and the act, help, flag and
// PR refresh keys.
func TestEnsureTmuxConfWiresTheActionsRow(t *testing.T) {
	hermeticHome(t)
	env := mustEnv(t, emptyConfig(t))
	env.Self = "/usr/local/bin/bosun"

	ensureTmuxConf(context.Background(), env, false, io.Discard)
	conf, err := os.ReadFile(env.Paths.GeneratedTmuxConf)
	if err != nil {
		t.Fatalf("reading the generated conf: %v", err)
	}
	for _, want := range []string{
		"set -g status 4",
		command.StatusLineCommand + `' '--actions' #{client_width} #{q:session_name}`,
		"'" + env.Cfg.ActKey[0] + "'", `"` + command.ActionsCommand + `" "` + tmux.PopupOpenFlag + `" #{q:session_name}`,
		"'" + env.Cfg.HelpKey[0] + "'", "'" + command.SessionHelpCommand + "' }",
		"'" + env.Cfg.FlagKey[0] + "'", `"` + command.FlagCommand + `" #{q:session_name}`,
		"'" + env.Cfg.PRRefreshKey[0] + "'", `"` + command.PRRefreshCommand + `" #{q:session_name}`,
	} {
		if !strings.Contains(string(conf), want) {
			t.Errorf("generated conf missing %q\ngot:\n%s", want, conf)
		}
	}
}

// The generated conf wires the files key, its argv and the popup size.
func TestEnsureTmuxConfWiresTheFilesPopup(t *testing.T) {
	hermeticHome(t)
	cfgPath := emptyConfig(t)
	env, code, ok := buildEnv(globalFlags{configOverride: cfgPath}, io.Discard, io.Discard)
	if !ok {
		t.Fatalf("buildEnv failed: exit %d", code)
	}
	env.Self = "/usr/local/bin/bosun"

	ensureTmuxConf(context.Background(), env, false, io.Discard)
	conf, err := os.ReadFile(env.Paths.GeneratedTmuxConf)
	if err != nil {
		t.Fatalf("reading the generated conf: %v", err)
	}
	for _, want := range []string{
		env.Cfg.FilesKey.String(), "'--config' '" + cfgPath + "' '" + command.FilesCommand + "'", "90%",
		env.Cfg.LazygitKey.String(), "'--config' '" + cfgPath + "' '" + command.LazygitCommand + "'",
	} {
		if !strings.Contains(string(conf), want) {
			t.Errorf("generated conf missing %q for the files popup\ngot:\n%s", want, conf)
		}
	}
}

// The notifier and upload server find their tmux server only through the given
// socket, so --socket and --config must ride in their argv.
func TestHookArgvForwardsTheInvocationsOverrides(t *testing.T) {
	hermeticHome(t)
	cfgPath := emptyConfig(t)
	env, code, ok := buildEnv(globalFlags{configOverride: cfgPath, socket: "other"}, io.Discard, io.Discard)
	if !ok {
		t.Fatalf("buildEnv failed: exit %d", code)
	}
	for _, sub := range []string{notify.Command, command.ServeCommand, command.UploadLinkCommand, command.ActionsCommand, command.SessionHelpCommand} {
		want := []string{env.Self, "--config", cfgPath, "--socket", "other", sub}
		if got := hookArgv(env, env.Self, sub); !slices.Equal(got, want) {
			t.Errorf("hookArgv = %q, want %q", got, want)
		}
	}

	plain, _, ok := buildEnv(globalFlags{configOverride: cfgPath}, io.Discard, io.Discard)
	if !ok {
		t.Fatal("buildEnv failed for the no-socket case")
	}
	if got := hookArgv(plain, plain.Self, notify.Command); slices.Contains(got, "--socket") {
		t.Errorf("hookArgv = %q, want no --socket when none was typed", got)
	}
}

// Every conf-run command carries --socket.
func TestEnsureTmuxConfForwardsOverrides(t *testing.T) {
	hermeticHome(t)
	cfgPath := emptyConfig(t)
	env, code, ok := buildEnv(globalFlags{configOverride: cfgPath, socket: "other"}, io.Discard, io.Discard)
	if !ok {
		t.Fatalf("buildEnv failed: exit %d", code)
	}
	env.Self = "/usr/local/bin/bosun"

	ensureTmuxConf(context.Background(), env, false, io.Discard)
	conf, err := os.ReadFile(env.Paths.GeneratedTmuxConf)
	if err != nil {
		t.Fatalf("reading the generated conf: %v", err)
	}
	for _, want := range []string{
		`"--socket" "other" "` + command.ServeCommand + `"`,
		`"--socket" "other" "` + command.UploadLinkCommand + `" "` + tmux.PopupOpenFlag + `"`,
		`"--socket" "other" "` + command.ActionsCommand + `" "` + tmux.PopupOpenFlag + `"`,
		"'--socket' 'other' '" + command.SessionHelpCommand + "'",
		`"--socket" "other" "` + command.PRLinkCommand + `" "` + tmux.PopupOpenFlag + `"`,
		"'--socket' 'other' '" + command.RenameCommand + "'",
		"'--socket' 'other' '" + command.FilesCommand + "'",
		"'--socket' 'other' '" + command.LazygitCommand + "'",
		"'--socket' 'other' '" + command.StatusLineCommand + "' #{q:session_name}",
		"'--socket' 'other' '" + command.StatusLineCommand + "' '--actions'",
	} {
		if !strings.Contains(string(conf), want) {
			t.Errorf("generated conf missing %q\ngot:\n%s", want, conf)
		}
	}
}

// A temp-dir binary must not leave its soon-deleted path in the shared conf.
func TestConfBinaryDefersTempBuildsToTheInstalledBosun(t *testing.T) {
	installed := filepath.Join(t.TempDir(), "bosun")
	found := func(string) (string, error) { return installed, nil }
	missing := func(string) (string, error) { return "", exec.ErrNotFound }
	tempBuild := filepath.Join(os.TempDir(), "bosun-smoke")
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	stable := filepath.Join(home, "bin", "bosun")

	for _, tc := range []struct {
		name, self string
		lookPath   func(string) (string, error)
		want       string
	}{
		{"temp build with bosun on PATH", tempBuild, found, installed},
		{"temp build without bosun on PATH", tempBuild, missing, tempBuild},
		{"installed binary keeps its path", stable, found, stable},
		{"unknown path stays unknown", "", found, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := confBinary(tc.self, tc.lookPath); got != tc.want {
				t.Errorf("confBinary(%q) = %q, want %q", tc.self, got, tc.want)
			}
		})
	}
}

// A bell writes no conf, since notify carries no tmux flag and the conf already
// exists when its hook fires.
func TestNotifyPreparesNoTmuxConf(t *testing.T) {
	hermeticHome(t)
	cfgPath := emptyConfig(t)
	var stdout, stderr bytes.Buffer

	if code := run([]string{"--config", cfgPath, notify.Command, "bosun/nope"}, &stdout, &stderr); code != command.ExitOK {
		t.Fatalf("exit = %d, want %d; stderr %q", code, command.ExitOK, stderr.String())
	}
	generated := filepath.Join(os.Getenv("BOSUN_HOME"), "tmux.conf")
	if _, err := os.Stat(generated); !os.IsNotExist(err) {
		t.Errorf("os.Stat(%s) = %v, want the conf left untouched by a bell", generated, err)
	}
}

// mustEnv builds the Env a command would run with.
func mustEnv(t *testing.T, cfgPath string) command.Env {
	t.Helper()
	env, code, ok := buildEnv(globalFlags{configOverride: cfgPath}, io.Discard, io.Discard)
	if !ok {
		t.Fatalf("buildEnv failed: exit %d", code)
	}
	return env
}

// The notify hook cannot reach the dashboard, so its own Bell must write to the
// terminal bosun is drawn on.
func TestDashboardBellRingsItsOwnTerminal(t *testing.T) {
	hermeticHome(t)
	var out bytes.Buffer
	env := mustEnv(t, emptyConfig(t))
	env.Stdout = &out

	deps := dashboardDeps(env)
	if deps.Bell == nil {
		t.Fatal("dashboardDeps().Bell is nil")
	}
	names := []string{"socket reconnect"}
	deps.Bell(names)
	if want := notify.Alert(names); out.String() != want {
		t.Errorf("Bell wrote %q, want %q", out.String(), want)
	}
}

// The upload, act and help popups wait for enter once on a config error.
func TestRunUploadLinkHoldsAConfigError(t *testing.T) {
	for _, sub := range []string{command.UploadLinkCommand, command.ActionsCommand, command.SessionHelpCommand} {
		t.Run(sub, func(t *testing.T) { runHoldsAConfigError(t, sub) })
	}
}

// runHoldsAConfigError runs sub against a bad config inside tmux and checks the
// failure waited for enter once.
func runHoldsAConfigError(t *testing.T, sub string) {
	hermeticHome(t)
	cfgPath := writeConfig(t, "worktree_root = \"wt\"\n")
	t.Setenv("TMUX", "/tmp/sock,1,0")
	stdin, typed, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	old := os.Stdin
	os.Stdin = stdin
	t.Cleanup(func() { os.Stdin = old })
	if _, err := typed.WriteString("\n"); err != nil {
		t.Fatal(err)
	}
	typed.Close()

	var stdout, stderr bytes.Buffer
	code := run([]string{"--config", cfgPath, sub}, &stdout, &stderr)
	if code != command.ExitConfig {
		t.Errorf("exit = %d, want %d\nstderr: %s", code, command.ExitConfig, &stderr)
	}
	if !strings.Contains(stderr.String(), "worktree_root") || strings.Count(stderr.String(), "press enter to close") != 1 {
		t.Errorf("stderr = %q, want the diagnostic and one prompt", stderr.String())
	}
	if n, _ := stdin.Read(make([]byte, 1)); n != 0 {
		t.Error("stdin was not read, so the popup closed at once")
	}
}

func TestHoldFailureWaitsOnlyForAFailureInsideTmux(t *testing.T) {
	for _, tc := range []struct {
		code    int
		tmuxVar string
		waits   bool
	}{
		{command.ExitNotFound, "/tmp/sock,1,0", true},
		{command.ExitNotFound, "", false},
		{command.ExitOK, "/tmp/sock,1,0", false},
	} {
		stdin := strings.NewReader("\n")
		var stderr strings.Builder
		if got := holdFailure(tc.code, tc.tmuxVar, stdin, &stderr); got != tc.code {
			t.Errorf("holdFailure(%d, %q) = %d, want the code unchanged", tc.code, tc.tmuxVar, got)
		}
		if waited := stdin.Len() == 0; waited != tc.waits || strings.Contains(stderr.String(), "press enter") != tc.waits {
			t.Errorf("holdFailure(%d, %q) waited = %v, prompt %q, want waiting %v", tc.code, tc.tmuxVar, waited, stderr.String(), tc.waits)
		}
	}
}

// withStdin replaces os.Stdin with a file holding input, returning the file so a
// test can see whether it was read.
func withStdin(t *testing.T, input string) *os.File {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(input); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	orig := os.Stdin
	os.Stdin = f
	t.Cleanup(func() { os.Stdin = orig; f.Close() })
	return f
}

// The pr-record hook must never print or fail, even with a broken config.
func TestRunPRRecordHookIsSilentWithABrokenConfig(t *testing.T) {
	hermeticHome(t)
	badConfig := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(badConfig, []byte("this is = = not toml\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	payload := `{"tool_name":"Bash","tool_input":{"command":"gh pr create"},"tool_response":{"stdout":"https://github.com/o/r/pull/1"}}`

	t.Run("acting", func(t *testing.T) {
		t.Setenv(command.TaskEnvVar, "no-such-task")
		withStdin(t, payload)
		var stdout, stderr bytes.Buffer
		code := run([]string{"--config", badConfig, command.PRRecordCommand}, &stdout, &stderr)
		if code != 0 || stdout.Len() != 0 || stderr.Len() != 0 {
			t.Errorf("exit %d, stdout %q, stderr %q, want a silent 0", code, &stdout, &stderr)
		}
	})
	t.Run("no task reads nothing", func(t *testing.T) {
		t.Setenv(command.TaskEnvVar, "")
		stdin := withStdin(t, payload)
		var stdout, stderr bytes.Buffer
		code := run([]string{"--config", badConfig, command.PRRecordCommand}, &stdout, &stderr)
		if code != 0 || stdout.Len() != 0 || stderr.Len() != 0 {
			t.Errorf("exit %d, stdout %q, stderr %q, want a silent 0", code, &stdout, &stderr)
		}
		if off, _ := stdin.Seek(0, io.SeekCurrent); off != 0 {
			t.Errorf("stdin read to offset %d, want untouched", off)
		}
	})
	t.Run("manual mode keeps its errors", func(t *testing.T) {
		t.Setenv(command.TaskEnvVar, "")
		var stdout, stderr bytes.Buffer
		if code := run([]string{"--config", badConfig, command.PRRecordCommand, "nope"}, &stdout, &stderr); code == 0 || stderr.Len() == 0 {
			t.Errorf("exit %d, stderr %q, want a visible failure", code, &stderr)
		}
	})
}
