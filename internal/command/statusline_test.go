package command

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/xexec"
)

// statusLineEnv is an Env with one task whose worktree is dirty, and PR
// fetching off.
func statusLineEnv(t *testing.T) (Env, *bytes.Buffer, *task.File) {
	t.Helper()
	root, worktree := t.TempDir(), t.TempDir()
	f := &task.File{
		Slug: "acme-happy-panda-0915", Workspace: "acme", Branch: "you/email",
		Repos: []task.RepoRef{{Name: "backend", Worktree: worktree}},
	}
	dir := filepath.Join(root, f.Slug)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	return Env{
		Paths:    paths.Paths{Worktrees: root, Cache: t.TempDir()},
		Cfg:      &config.Config{},
		Stdout:   &stdout,
		Stderr:   io.Discard,
		Now:      time.Now,
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
		Runner: testutil.FakeRunner(map[testutil.Key]testutil.Result{
			{Dir: worktree, Line: "git rev-parse HEAD"}:                                                 {Stdout: "abc\n"},
			{Dir: worktree, Line: "git rev-parse @{upstream}"}:                                          {Err: &xexec.ExitError{Code: 128}},
			{Dir: worktree, Line: "git --no-optional-locks status --porcelain=v1 --untracked-files=no"}: {Stdout: " M main.go\n"},
		}),
	}, &stdout, f
}

// statusLineBar is the bar statusLineEnv's task draws.
const statusLineBar = "#[fg=blue]acme#[fg=default]  #[fg=magenta]⑂ happy-panda-0915#[fg=default]  #[fg=cyan]you/email*#[fg=default]"

// The status line prints the task bar as one tmux-styled line.
func TestStatusLinePrintsTheTaskBarInTmuxStyle(t *testing.T) {
	env, stdout, f := statusLineEnv(t)

	if code := StatusLine(context.Background(), env, []string{task.SessionName(f.Slug)}); code != ExitOK {
		t.Fatalf("exit = %d, want %d", code, ExitOK)
	}
	want := statusLineBar + "\n"
	if stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
}

// The status line leads with the task's name in bold.
func TestStatusLineLeadsWithTheTasksName(t *testing.T) {
	env, stdout, f := statusLineEnv(t)
	nameTask(t, env, f.Slug, "Email Work")

	if code := StatusLine(context.Background(), env, []string{task.SessionName(f.Slug)}); code != ExitOK {
		t.Fatalf("exit = %d, want %d", code, ExitOK)
	}
	want := "#[bold]Email Work#[nobold]  " + statusLineBar + "\n"
	if stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
}

// A setup still running shows after the branch.
func TestStatusLineShowsSetupStillRunning(t *testing.T) {
	env, stdout, f := statusLineEnv(t)
	dir := filepath.Join(env.Paths.Worktrees, f.Slug)
	if _, err := task.Update(dir, func(cur *task.File) {
		cur.Setup = task.Setup{State: task.SetupRunning, OwnerPID: os.Getpid()}
	}); err != nil {
		t.Fatal(err)
	}

	if code := StatusLine(context.Background(), env, []string{task.SessionName(f.Slug)}); code != ExitOK {
		t.Fatalf("exit = %d, want %d", code, ExitOK)
	}
	want := statusLineBar + "  #[fg=yellow]setup running#[fg=default]\n"
	if stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
}

// A suggested name shows a yellow hint naming rename_key.
func TestStatusLineHintsAtASuggestedName(t *testing.T) {
	env, stdout, f := statusLineEnv(t)
	env.Cfg.RenameKey = config.TmuxKeys{"M-n", "C-n"}
	suggestName(t, env, f.Slug, "socket reconnect")

	if code := StatusLine(context.Background(), env, []string{task.SessionName(f.Slug)}); code != ExitOK {
		t.Fatalf("exit = %d, want %d", code, ExitOK)
	}
	want := statusLineBar + "  #[fg=yellow]topic moved? M-n#[fg=default]\n"
	if stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
}

// Anything the status line cannot show prints an empty line, never error text.
func TestStatusLinePrintsAnEmptyLineForAnythingItCannotShow(t *testing.T) {
	for _, args := range [][]string{nil, {"bosun/nope"}, {"bosun/../escape"}, {"a", "b"}} {
		env, stdout, _ := statusLineEnv(t)
		if code := StatusLine(context.Background(), env, args); code != ExitOK || stdout.String() != "\n" {
			t.Errorf("args %q: exit %d, stdout %q, want 0 and an empty line", args, code, stdout.String())
		}
	}
}

// PRStatusDeps fetches only with gh on PATH and pr_status on, otherwise Fetch is
// nil.
func TestPRStatusDepsFetchesOnlyWithGhAndPRStatusOn(t *testing.T) {
	found := func(string) (string, error) { return "/usr/bin/gh", nil }
	missing := func(string) (string, error) { return "", os.ErrNotExist }
	for _, c := range []struct {
		name string
		on   bool
		look func(string) (string, error)
		want bool
	}{
		{"on with gh", true, found, true},
		{"pr_status off", false, found, false},
		{"gh missing", true, missing, false},
	} {
		env := Env{Cfg: &config.Config{PRStatus: c.on}, LookPath: c.look}
		if got := env.PRStatusDeps().Fetch != nil; got != c.want {
			t.Errorf("%s: fetch set = %v, want %v", c.name, got, c.want)
		}
	}
}

// fetchPR turns PR fetching on, gh answering with one open PR with conflicts
// and two unresolved comments. lazygit says whether it is on PATH.
func fetchPR(env *Env, lazygit bool) {
	env.Cfg.PRStatus = true
	env.LookPath = func(name string) (string, error) {
		if name == "lazygit" && !lazygit {
			return "", os.ErrNotExist
		}
		return "/usr/bin/" + name, nil
	}
	env.GHRunner = func(context.Context, string, string, ...string) ([]byte, error) {
		return []byte(`{"data":{"repository":{"pullRequests":{"nodes":[{"number":49,"state":"OPEN","mergeStateStatus":"DIRTY",` +
			`"reviewThreads":{"nodes":[{"isResolved":false},{"isResolved":false}]}}]}}}}`), nil
	}
}

func attachedKeys(cfg *config.Config) {
	d := config.Defaults()
	cfg.DetachKey, cfg.TerminalKey, cfg.FilesKey, cfg.LazygitKey = d.DetachKey, d.TerminalKey, d.FilesKey, d.LazygitKey
	cfg.PRKey, cfg.ActKey, cfg.HelpKey, cfg.NextKey, cfg.PrevKey = d.PRKey, d.ActKey, d.HelpKey, d.NextKey, d.PrevKey
	cfg.RenameKey, cfg.UploadKey, cfg.FlagKey = d.RenameKey, d.UploadKey, d.FlagKey
}

// The actions row lists what the PR calls for on the left and key hints on the
// right, padded to the client width.
func TestStatusLineActionsListsWhatThePRCallsFor(t *testing.T) {
	env, stdout, f := statusLineEnv(t)
	attachedKeys(env.Cfg)
	fetchPR(&env, true)

	if code := StatusLine(context.Background(), env, []string{"--actions", "120", task.SessionName(f.Slug)}); code != ExitOK {
		t.Fatalf("exit = %d, want %d", code, ExitOK)
	}
	out := stdout.String()
	for _, want := range []string{"fix conflicts", "review comments (2)", `C-\`, "term", "M-l", "lazygit", "M-g", "M-a", "act", "M-x", "later", "M-?", "help"} {
		if !strings.Contains(out, want) {
			t.Errorf("actions row does not show %q:\n%s", want, out)
		}
	}
	if !strings.HasSuffix(out, "\n") || strings.Count(out, "\n") != 1 {
		t.Errorf("actions row is not exactly one line: %q", out)
	}
}

// The actions row hints only bound keys and drops a missing lazygit; with no PR the
// row is just hints.
func TestStatusLineActionsHintsOnlyBoundKeys(t *testing.T) {
	env, stdout, f := statusLineEnv(t)
	attachedKeys(env.Cfg)
	env.Cfg.FilesKey = nil
	env.LookPath = func(string) (string, error) { return "", os.ErrNotExist }

	if code := StatusLine(context.Background(), env, []string{"--actions", "0", task.SessionName(f.Slug)}); code != ExitOK {
		t.Fatalf("exit = %d, want %d", code, ExitOK)
	}
	want := `#[bold]C-\#[nobold] #[dim]term#[nodim]  #[bold]M-g#[nobold] #[dim]PR#[nodim]  ` +
		`#[bold]M-a#[nobold] #[dim]act#[nodim]  #[bold]M-x#[nobold] #[dim]later#[nodim]  #[bold]M-?#[nobold] #[dim]help#[nodim]` + "\n"
	if got := stdout.String(); got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
}

// The actions row reads a bad width as none, and a bad session or short args draw an
// empty line.
func TestStatusLineActionsPrintsALineForAnythingItCannotShow(t *testing.T) {
	env, stdout, f := statusLineEnv(t)
	env.Cfg.HelpKey = config.TmuxKeys{"M-?"}
	if code := StatusLine(context.Background(), env, []string{"--actions", "wide", task.SessionName(f.Slug)}); code != ExitOK {
		t.Fatalf("exit = %d, want %d", code, ExitOK)
	}
	if got := stdout.String(); !strings.Contains(got, "help") || strings.Count(got, "\n") != 1 {
		t.Errorf("a bad width should still draw the hints on one line, got %q", got)
	}

	for _, args := range [][]string{{"--actions"}, {"--actions", "80"}, {"--actions", "80", "bosun/nope"}} {
		env, stdout, _ := statusLineEnv(t)
		if code := StatusLine(context.Background(), env, args); code != ExitOK || stdout.String() != "\n" {
			t.Errorf("args %q: exit %d, stdout %q, want 0 and an empty line", args, code, stdout.String())
		}
	}
}

// Only repos with no PR read ahead and dirty, which pick commit changes or open PR.
func TestWithLocalWorkReadsCommitsAndChangesOnlyWithoutAPR(t *testing.T) {
	testutil.HermeticGitEnv(t)
	dir := t.TempDir()
	testutil.NewGitRepo(t, dir, map[string]string{"a.txt": "x"})
	testutil.RunGit(t, dir, "switch", "-c", "you/work")
	f := &task.File{Base: "main", Repos: []task.RepoRef{{Name: "api", Worktree: dir}, {Name: "web", Worktree: dir}}}
	load := func() prstatus.Bar {
		bar := prstatus.Bar{Repos: []prstatus.Repo{{Name: "api"}, {Name: "web", PR: gh.PR{Number: 7}}}}
		return withLocalWork(context.Background(), testutil.GitRunner(), f, bar)
	}

	if got := load().Repos[0]; got.Ahead != 0 || got.Dirty {
		t.Errorf("fresh branch = %+v, want nothing done", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := load().Repos[0]; got.Ahead != 0 || !got.Dirty {
		t.Errorf("edited = %+v, want dirty with no commits", got)
	}
	testutil.RunGit(t, dir, "commit", "-am", "work")
	bar := load()
	if got := bar.Repos[0]; got.Ahead != 1 || got.Dirty {
		t.Errorf("committed = %+v, want one commit and clean", got)
	}
	if got := bar.Repos[1]; got.Ahead != 0 || got.Dirty {
		t.Errorf("repo with a PR = %+v, want it left alone", got)
	}
}
