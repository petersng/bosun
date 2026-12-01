package command

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/testutil"
)

// gateTimeout bounds a wait at a concurrentGate; only a serial fan-out waits.
const gateTimeout = 2 * time.Second

// concurrentGate returns an entry hook for a fake runner and a reader for peak
// concurrency. Callers block until want arrive, so a serial fan-out peaks at
// one; tests assert the peak, not timing, so they never flake.
func concurrentGate(want int) (enter func(), peak func() int) {
	var mu sync.Mutex
	inFlight, high := 0, 0
	full := make(chan struct{})
	enter = func() {
		mu.Lock()
		inFlight++
		high = max(high, inFlight)
		reached := inFlight == want
		mu.Unlock()
		if reached {
			close(full)
		}
		select {
		case <-full:
		case <-time.After(gateTimeout):
		}
		mu.Lock()
		inFlight--
		mu.Unlock()
	}
	return enter, func() int {
		mu.Lock()
		defer mu.Unlock()
		return high
	}
}

// doctorKeys records a doctor run's calls over one repo: version gates and the
// worktree listing, without which git.List fails and the prunable section
// reads "none". tmux answers with the oldest accepted release.
func doctorKeys(gitVersion, repoDir, stale string) map[testutil.Key]testutil.Result {
	listing := fmt.Sprintf("worktree %s\nHEAD %s\nbranch refs/heads/main\n\n", repoDir, strings.Repeat("1", 40))
	if stale != "" {
		listing += fmt.Sprintf("worktree %s\nHEAD %s\nprunable gitdir file points to non-existent location\n\n",
			stale, strings.Repeat("2", 40))
	}
	return map[testutil.Key]testutil.Result{
		{Line: "git --version"}: {Stdout: "git version " + gitVersion + "\n"},
		{Line: "tmux -V"}:       {Stdout: "tmux 3.4\n"},
		{Dir: repoDir, Line: "git worktree list --porcelain"}: {Stdout: listing},
	}
}

// testEnv builds an Env over a temp config, a fake PATH with git, tmux and
// claude, and an empty task root.
func testEnv(t *testing.T, cfgBody string) (Env, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	home := t.TempDir()
	repoDir := filepath.Join(home, "repo")
	if err := os.MkdirAll(filepath.Join(repoDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	worktrees := filepath.Join(home, "worktrees")
	if err := os.MkdirAll(worktrees, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(home, "config.toml")
	body := strings.ReplaceAll(cfgBody, "$HOME", home)
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, diag, err := config.Load(cfgPath, home)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	return Env{
		Cfg: cfg, Diag: diag, Stdout: &stdout, Stderr: &stderr,
		Paths:  paths.Paths{Config: cfgPath, Worktrees: worktrees},
		Runner: testutil.FakeRunner(doctorKeys("2.43.0", repoDir, "")),
		LookPath: func(name string) (string, error) {
			switch name {
			case "git", "tmux", "claude":
				return "/usr/bin/" + name, nil
			}
			return "", os.ErrNotExist
		},
	}, &stdout, &stderr
}

func TestDoctorCleanExitsZero(t *testing.T) {
	env, stdout, _ := testEnv(t, "[[repo]]\nname = \"repo\"\npath = \"$HOME/repo\"\n")
	// gh is missing but optional and the default agent is on PATH, so exit 0.
	if code := Doctor(context.Background(), env, nil); code != 0 {
		t.Errorf("exit = %d, want 0", code)
	}
	if !strings.Contains(stdout.String(), "config") || !strings.Contains(stdout.String(), "ok") {
		t.Errorf("stdout does not report a clean config:\n%s", stdout)
	}
}

// bosun doctor enforces the git 2.31 floor (prunable worktrees in the listing), with
// a fixture on each side.
func TestDoctorGitVersionBoundary(t *testing.T) {
	for _, tc := range []struct {
		version string
		want    int
	}{
		{"2.31.0", ExitOK},
		{"2.30.2", ExitFailure},
		{"1.31.1", ExitFailure}, // an older major, minor at the boundary
		{"3.0.0", ExitOK},       // a newer major is never too old
	} {
		t.Run(tc.version, func(t *testing.T) {
			env, stdout, _ := testEnv(t, "[[repo]]\nname = \"repo\"\npath = \"$HOME/repo\"\n")
			env.Runner = testutil.FakeRunner(doctorKeys(tc.version, env.Cfg.Repos[0].Path, ""))

			if code := Doctor(context.Background(), env, nil); code != tc.want {
				t.Fatalf("git %s: exit = %d, want %d\n%s", tc.version, code, tc.want, stdout)
			}
			tooOld := strings.Contains(stdout.String(), "older than")
			if tooOld != (tc.want == ExitFailure) {
				t.Fatalf("git %s: reported as too old = %v, want %v\n%s", tc.version, tooOld, !tooOld, stdout)
			}
			if !tooOld {
				return
			}
			if !strings.Contains(stdout.String(), "2.31") {
				t.Errorf("git %s: the finding does not name the required 2.31:\n%s", tc.version, stdout)
			}
			if !strings.Contains(stdout.String(), "prunable") {
				t.Errorf("git %s: the finding does not say why 2.31 is the floor:\n%s", tc.version, stdout)
			}
			// Name the version found, so the reader knows which git was checked.
			if found := tc.version[:strings.LastIndex(tc.version, ".")]; !strings.Contains(stdout.String(), found) {
				t.Errorf("git %s: the finding does not name the version found:\n%s", tc.version, stdout)
			}
		})
	}
}

// bosun doctor enforces the tmux 3.4 floor and reads patch-letter and main-branch -V
// spellings as their release.
func TestDoctorTmuxVersionBoundary(t *testing.T) {
	for _, tc := range []struct {
		out  string
		want int
	}{
		{"tmux 3.4", ExitOK},
		{"tmux 3.3a", ExitFailure},
		{"tmux 2.9", ExitFailure}, // an older major, minor past the boundary
		{"tmux next-3.6", ExitOK},
		{"tmux 4.0", ExitOK}, // a newer major is never too old
	} {
		t.Run(tc.out, func(t *testing.T) {
			env, stdout, _ := testEnv(t, "[[repo]]\nname = \"repo\"\npath = \"$HOME/repo\"\n")
			keys := doctorKeys("2.43.0", env.Cfg.Repos[0].Path, "")
			keys[testutil.Key{Line: "tmux -V"}] = testutil.Result{Stdout: tc.out + "\n"}
			env.Runner = testutil.FakeRunner(keys)

			if code := Doctor(context.Background(), env, nil); code != tc.want {
				t.Fatalf("%s: exit = %d, want %d\n%s", tc.out, code, tc.want, stdout)
			}
			tooOld := strings.Contains(stdout.String(), "older than the required 3.4")
			if tooOld != (tc.want == ExitFailure) {
				t.Errorf("%s: reported as too old = %v, want %v\n%s", tc.out, tooOld, !tooOld, stdout)
			}
		})
	}
}

// A prunable entry is named, not the "none" an unreadable listing also prints.
func TestDoctorReportsAPrunableWorktreeFromTheListing(t *testing.T) {
	env, stdout, _ := testEnv(t, "[[repo]]\nname = \"repo\"\npath = \"$HOME/repo\"\n")
	repoDir := env.Cfg.Repos[0].Path
	stale := filepath.Join(filepath.Dir(repoDir), "worktrees", "email", "repo", "email")
	env.Runner = testutil.FakeRunner(doctorKeys("2.43.0", repoDir, stale))

	if code := Doctor(context.Background(), env, nil); code != ExitFailure {
		t.Fatalf("exit = %d, want %d\n%s", code, ExitFailure, stdout)
	}
	out := stdout.String()
	if !strings.Contains(out, "stale worktree admin data") || !strings.Contains(out, stale) {
		t.Errorf("stdout does not report the prunable entry git listed:\n%s", out)
	}
}

// The stale-worktree scan fans out to every repo at once.
func TestDoctorScansEveryRepoAtOnce(t *testing.T) {
	env, _, _ := testEnv(t, "[[repo]]\nname = \"repo\"\npath = \"$HOME/repo\"\n")
	base := filepath.Dir(env.Cfg.Repos[0].Path)
	for i := range 5 {
		env.Cfg.Repos = append(env.Cfg.Repos, config.Repo{Name: fmt.Sprintf("r%d", i), Path: filepath.Join(base, fmt.Sprintf("r%d", i))})
	}
	recorded := map[testutil.Key]testutil.Result{}
	for _, r := range env.Cfg.Repos {
		maps.Copy(recorded, doctorKeys("2.43.0", r.Path, ""))
	}
	underlying := testutil.FakeRunner(recorded)
	enter, peak := concurrentGate(len(env.Cfg.Repos))
	env.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if name == "git" && len(args) > 0 && args[0] == "worktree" {
			enter()
		}
		return underlying(ctx, dir, name, args...)
	}

	findStaleRepos(context.Background(), env, nil, nil)
	if got, want := peak(), len(env.Cfg.Repos); got != want {
		t.Errorf("at most %d listings ran at once, want all %d: the scan was serialized", got, want)
	}
}

// An unreadable root is a finding, since every list below it would read empty.
func TestDoctorReportsAnUnreadableTaskRoot(t *testing.T) {
	env, stdout, _ := testEnv(t, "[[repo]]\nname = \"repo\"\npath = \"$HOME/repo\"\n")
	if err := os.RemoveAll(env.Paths.Worktrees); err != nil {
		t.Fatal(err)
	}
	// A file where the directory belongs, unlike a legitimately missing root.
	if err := os.WriteFile(env.Paths.Worktrees, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	if code := Doctor(context.Background(), env, nil); code != ExitFailure {
		t.Fatalf("exit = %d, want %d\n%s", code, ExitFailure, stdout)
	}
	if !strings.Contains(stdout.String(), env.Paths.Worktrees) {
		t.Errorf("stdout does not name the task root it could not read:\n%s", stdout)
	}
}

func TestDoctorReportsMissingAgentBinary(t *testing.T) {
	env, stdout, _ := testEnv(t, `
[[repo]]
name = "repo"
path = "$HOME/repo"

[agent.ghostwriter]
cmd = "ghostwriter"
`)
	if code := Doctor(context.Background(), env, nil); code != 1 {
		t.Fatalf("exit = %d, want 1 when a finding exists", code)
	}
	if !strings.Contains(stdout.String(), "ghostwriter") {
		t.Errorf("stdout does not name the missing agent:\n%s", stdout)
	}
}

// Unused presets' binaries are not findings, while the default agent's still counts.
func TestDoctorOnlyCountsConfiguredOrDefaultAgentBinaries(t *testing.T) {
	env, stdout, _ := testEnv(t, "default_agent = \"codex\"\n\n[[repo]]\nname = \"repo\"\npath = \"$HOME/repo\"\n")
	code := Doctor(context.Background(), env, nil)
	if code != 1 {
		t.Fatalf("exit = %d, want 1: the default agent codex is missing from the fake PATH", code)
	}
	out := stdout.String()
	if !strings.Contains(out, "codex") {
		t.Errorf("stdout does not name the missing default agent:\n%s", out)
	}
	if !strings.Contains(out, "1 finding") {
		t.Errorf("stdout = %q, want exactly one finding (codex), not one per unused, unconfigured preset also missing", out)
	}
}

// /dev/null is not a terminal, though it is a character device too, so
// os.ModeCharDevice alone cannot tell it from a tty.
func TestIsTerminalFalseForDevNull(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if IsTerminal(f) {
		t.Error("IsTerminal(/dev/null) = true, want false: it is not a real terminal")
	}

	w, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if IsTerminal(w) {
		t.Error("IsTerminal(/dev/null for writing) = true, want false: escapes must not reach a character device that is not a tty")
	}
}

func TestDoctorReportsConfigErrorsAndStillRuns(t *testing.T) {
	env, stdout, _ := testEnv(t, "brnch_prefix = \"x/\"\n")
	if code := Doctor(context.Background(), env, nil); code != 1 {
		t.Fatalf("exit = %d, want 1", code)
	}
	out := stdout.String()
	if !strings.Contains(out, "brnch_prefix") {
		t.Errorf("stdout does not report the unknown key:\n%s", out)
	}
	if !strings.Contains(out, "tools") {
		t.Errorf("doctor stopped at the config error instead of continuing:\n%s", out)
	}
}

// bosun doctor reports all three upload server states, none as a finding.
func TestDoctorReportsTheUploadServer(t *testing.T) {
	env, stdout, _ := serveEnv(t)
	env.Cfg.UploadKey = config.TmuxKeys{"M-u", "C-u"}

	reportUpload(context.Background(), env)
	if want := "not answering on " + env.Paths.UploadSocket + "; it starts when tmux loads bosun's conf, or when you press M-u or C-u (upload_key)\n"; !strings.Contains(stdout.String(), want) {
		t.Errorf("stdout lacks %q:\n%s", want, stdout)
	}

	startTestServer(t, env)
	stdout.Reset()
	reportUpload(context.Background(), env)
	if want := "answering on " + env.Paths.UploadSocket + ", this build"; !strings.Contains(stdout.String(), want) {
		t.Errorf("stdout lacks %q:\n%s", want, stdout)
	}

	other := env
	other.Self = env.Self + "-other"
	stdout.Reset()
	reportUpload(context.Background(), other)
	if want := "another build (" + buildID(env) + "); it is replaced when tmux next loads bosun's conf, or when you press M-u or C-u (upload_key)\n"; !strings.Contains(stdout.String(), want) {
		t.Errorf("stdout lacks %q:\n%s", want, stdout)
	}
}

// An unbound upload_key is not offered.
func TestDoctorLeavesAnUnboundUploadKeyOut(t *testing.T) {
	env, stdout, _ := serveEnv(t)
	env.Cfg.UploadKey = config.TmuxKeys{}

	reportUpload(context.Background(), env)
	if want := "; it starts when tmux loads bosun's conf\n"; !strings.Contains(stdout.String(), want) {
		t.Errorf("stdout lacks %q:\n%s", want, stdout)
	}
}
