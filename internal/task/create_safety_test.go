package task

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/xexec"
)

// Rollback runs even on a cancelled ctx, and covers every repo, not only successful adds.
func TestCreateRollsBackOnACancelledContext(t *testing.T) {
	d, _ := fixture(t)
	source := d.Cfg.Repos[0].Path
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	real := d.Runner
	d.Runner = func(c context.Context, dir, name string, args ...string) ([]byte, error) {
		out, err := real(c, dir, name, args...)
		if err == nil && name == "git" && len(args) >= 2 && args[0] == "worktree" && args[1] == "add" {
			// The user interrupts after the add, as ctrl-c during creation does.
			cancel()
			return out, errors.New("interrupted after the worktree was registered")
		}
		return out, err
	}

	if _, err := Create(ctx, d, CreateRequest{Workspace: "backend", Slug: "email", SkipSetup: true}); err == nil {
		t.Fatal("err = nil, want the interrupted creation to fail")
	}

	d.Runner = real
	if list := gitList(t, d, source); len(list) != 1 {
		t.Errorf("worktrees = %d, want only the main one; a registration was left behind: %+v", len(list), list)
	}
	if branchExists(t, d, source, "you/email") {
		t.Error("the branch bosun created during the failed attempt was left behind")
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "email")); !os.IsNotExist(err) {
		t.Error("the task directory survived the rollback")
	}
	if _, err := Create(context.Background(), d, CreateRequest{Workspace: "backend", Slug: "email", SkipSetup: true}); err != nil {
		t.Errorf("the same slug must be usable again after a rollback: %v", err)
	}
}

// Rollback deletes only branches bosun made, never one it attached to.
func TestRollbackKeepsABranchBosunDidNotCreate(t *testing.T) {
	d, _ := fixture(t)
	source := d.Cfg.Repos[0].Path
	runGit(t, source, "branch", "existing-feature")

	real := d.Runner
	d.Runner = func(c context.Context, dir, name string, args ...string) ([]byte, error) {
		out, err := real(c, dir, name, args...)
		if err == nil && name == "git" && len(args) >= 2 && args[0] == "worktree" && args[1] == "add" {
			return out, errors.New("simulated failure after the worktree was registered")
		}
		return out, err
	}

	if _, err := Create(context.Background(), d, CreateRequest{
		Workspace: "backend", Slug: "email", Branch: "existing-feature", SkipSetup: true,
	}); err == nil {
		t.Fatal("err = nil, want the creation to fail")
	}

	d.Runner = real
	if !branchExists(t, d, source, "existing-feature") {
		t.Error("rollback deleted a branch the user already had")
	}
	if list := gitList(t, d, source); len(list) != 1 {
		t.Errorf("worktrees = %d, want only the main one: %+v", len(list), list)
	}
}

// With --fetch the branch starts from the fetched ref, not the stale local one.
func TestCreateFetchStartsFromTheFetchedRef(t *testing.T) {
	d, _ := fixture(t)
	upstream := seedOrigin(t, d.Cfg.Repos[0].Path)

	for _, base := range []string{"main", "origin/main"} {
		slug := "fresh-" + strings.ReplaceAll(base, "/", "-")
		f, err := Create(context.Background(), d, CreateRequest{
			Workspace: "backend", Slug: slug, Base: base, Fetch: true, SkipSetup: true,
		})
		if err != nil {
			t.Fatalf("base %q: %v", base, err)
		}
		out, err := d.Runner(context.Background(), f.Repos[0].Worktree, "git", "log", "--format=%s", "HEAD", "--")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(out), upstream) {
			t.Errorf("base %q branched without the fetched commit %q:\n%s", base, upstream, out)
		}
	}
}

// seedOrigin gives repoPath an origin whose main has a commit repoPath lacks,
// returning that commit's subject.
func seedOrigin(t *testing.T, repoPath string) string {
	t.Helper()
	origin := filepath.Join(t.TempDir(), "origin.git")
	runGit(t, filepath.Dir(origin), "clone", "--bare", repoPath, origin)
	runGit(t, repoPath, "remote", "add", "origin", origin)

	pusher := filepath.Join(t.TempDir(), "pusher")
	runGit(t, filepath.Dir(pusher), "clone", origin, pusher)
	runGit(t, pusher, "config", "user.email", "test@example.com")
	runGit(t, pusher, "config", "user.name", "Test")
	const subject = "upstream commit"
	commitIn(t, pusher, "upstream.txt", subject)
	runGit(t, pusher, "push", "origin", "main")
	return subject
}

// Every base reaches git here; "--upload-pack=..." once made git fetch run a command.
func TestCreateRejectsABaseThatLooksLikeAnOption(t *testing.T) {
	d, _ := fixture(t)
	var calls []string
	real := d.Runner
	d.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(append([]string{name}, args...), " "))
		return real(ctx, dir, name, args...)
	}

	const evil = "--upload-pack=touch /tmp/bosun-pwn;false"
	_, err := Create(context.Background(), d, CreateRequest{
		Workspace: "backend", Slug: "injected", Base: evil, Fetch: true, SkipSetup: true,
	})
	if !errors.Is(err, git.ErrInvalidRef) {
		t.Fatalf("err = %v, want git.ErrInvalidRef", err)
	}
	for _, argv := range calls {
		if strings.Contains(argv, "upload-pack") {
			t.Errorf("the base reached git: %q", argv)
		}
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "injected")); !os.IsNotExist(err) {
		t.Error("a task directory was claimed for a base that was never valid")
	}
}

// releaseAtTheClaim blocks every Create on d in HasSession, just before the
// slug claim, until n have arrived, so they race at the claim.
func releaseAtTheClaim(d *Deps, n int) func() {
	arrived := make(chan struct{}, n)
	release := make(chan struct{})
	d.HasSession = func(context.Context, string) (bool, error) {
		arrived <- struct{}{}
		<-release
		return false, nil
	}
	return func() {
		for range n {
			<-arrived
		}
		close(release)
	}
}

// The mkdir claim lets only one of two simultaneous creations win; a
// stat-then-mkdir would let the loser's rollback delete the winner's worktrees.
func TestConcurrentCreationsOfOneSlugLeaveExactlyOneWinner(t *testing.T) {
	d, _ := fixture(t)
	waitForBoth := releaseAtTheClaim(&d, 2)

	errs := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := Create(context.Background(), d, CreateRequest{
				Workspace: "backend", Slug: "email", SkipSetup: true,
			})
			errs <- err
		}()
	}
	waitForBoth()

	var won, lost int
	for range 2 {
		switch err := <-errs; {
		case err == nil:
			won++
		case errors.Is(err, ErrSlugInUse):
			lost++
		default:
			t.Errorf("err = %v, want nil or ErrSlugInUse", err)
		}
	}
	if won != 1 || lost != 1 {
		t.Fatalf("%d creations succeeded and %d lost the slug, want exactly one of each", won, lost)
	}

	// The loser's rollback must not touch the winner's directory or worktree.
	dir := filepath.Join(d.Paths.Worktrees, "email")
	if _, err := Read(dir); err != nil {
		t.Errorf("the winner's task.json is gone: %v", err)
	}
	if _, err := os.Stat(WorktreePath(dir, "backend")); err != nil {
		t.Errorf("the winner's worktree is gone: %v", err)
	}
	if list := gitList(t, d, d.Cfg.Repos[0].Path); len(list) != 2 {
		t.Errorf("worktrees = %d, want the main one and the winner's: %+v", len(list), list)
	}
}

// Only index.lock contention is retried; any other failure surfaces at once.
func TestWorktreeAddRetriesOnlyIndexLock(t *testing.T) {
	const indexLock = "fatal: Unable to create '/repo/.git/index.lock': File exists."
	// Each case takes its own slug, so the repos can be shared.
	base, _ := fixture(t)
	defer func(real time.Duration) { indexLockBackoff = real }(indexLockBackoff)
	indexLockBackoff = time.Millisecond

	for _, tc := range []struct {
		name     string
		slug     string
		stderr   string
		failures int // attempts the fake fails before handing over to real git
		attempts int
		wantErr  bool
	}{
		{name: "contention clears", slug: "clears", stderr: indexLock, failures: 2, attempts: 3},
		{name: "contention persists", slug: "persists", stderr: indexLock, failures: 99, attempts: maxIndexLockRetries + 1, wantErr: true},
		{name: "other failures are not retried", slug: "other", stderr: "fatal: invalid reference: main", failures: 99, attempts: 1, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := base
			attempts := 0
			real := d.Runner
			d.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
				if name == "git" && len(args) >= 2 && args[0] == "worktree" && args[1] == "add" {
					attempts++
					if attempts <= tc.failures {
						return nil, &xexec.ExitError{Cmd: "git worktree add", Code: 128, Stderr: tc.stderr}
					}
				}
				return real(ctx, dir, name, args...)
			}

			f, err := Create(context.Background(), d, CreateRequest{
				Workspace: "backend", Slug: tc.slug, SkipSetup: true,
			})
			if (err != nil) != tc.wantErr {
				t.Fatalf("Create err = %v, want an error: %v", err, tc.wantErr)
			}
			if attempts != tc.attempts {
				t.Errorf("`git worktree add` ran %d times, want %d", attempts, tc.attempts)
			}
			if err == nil {
				if _, statErr := os.Stat(f.Repos[0].Worktree); statErr != nil {
					t.Errorf("the retry reported success without a worktree: %v", statErr)
				}
			}
		})
	}
}

// Two adds into one repo are held open so an unserialized overlap is caught.
func TestWorktreeAddsInOneRepoDoNotOverlap(t *testing.T) {
	d, _ := fixture(t)
	source := d.Cfg.Repos[0].Path
	waitForBoth := releaseAtTheClaim(&d, 2)

	var (
		inside  sync.Mutex
		overlap atomic.Bool
	)
	real := d.Runner
	d.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		adding := name == "git" && len(args) >= 2 && args[0] == "worktree" && args[1] == "add"
		if !adding || dir != source {
			return real(ctx, dir, name, args...)
		}
		if !inside.TryLock() {
			overlap.Store(true)
			return real(ctx, dir, name, args...)
		}
		defer inside.Unlock()
		out, err := real(ctx, dir, name, args...)
		time.Sleep(50 * time.Millisecond) // widen the window a second add would slip into
		return out, err
	}

	errs := make(chan error, 2)
	for _, slug := range []string{"one", "two"} {
		go func() {
			_, err := Create(context.Background(), d, CreateRequest{
				Workspace: "backend", Slug: slug, SkipSetup: true,
			})
			errs <- err
		}()
	}
	waitForBoth()
	for range 2 {
		if err := <-errs; err != nil {
			t.Errorf("Create: %v", err)
		}
	}
	if overlap.Load() {
		t.Fatal("two `git worktree add` calls ran in one repo at once, want the per-repo mutex serializing them")
	}
}

// A copy entry like ../../.ssh/id_rsa must not escape the repo.
func TestCopyEntryCannotEscapeTheRepo(t *testing.T) {
	d, _ := fixture(t)
	secret := filepath.Join(filepath.Dir(d.Cfg.Repos[0].Path), "id_rsa")
	writeInto(t, filepath.Dir(secret), filepath.Base(secret), "private key\n")

	for _, entry := range []string{"../id_rsa", secret, "sub/../../id_rsa"} {
		d.Cfg.Repos[0].Copy = []string{entry}
		d.Cfg.Repos[0].CopyDeclared = true

		_, err := Create(context.Background(), d, CreateRequest{
			Workspace: "backend", Slug: "leaky", SkipSetup: true,
		})
		if err == nil {
			t.Fatalf("copy entry %q was accepted", entry)
		}
		if !strings.Contains(err.Error(), "copy entry") {
			t.Errorf("copy entry %q: err = %v, want it to name the entry", entry, err)
		}
		if _, statErr := os.Stat(filepath.Join(d.Paths.Worktrees, "leaky")); !os.IsNotExist(statErr) {
			t.Errorf("copy entry %q left a task directory behind", entry)
		}
	}
}
