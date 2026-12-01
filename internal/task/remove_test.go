package task

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/notify"
	"github.com/petersng/bosun/internal/xexec"
)

func createFixtureTask(t *testing.T, d Deps, slug string) *File {
	t.Helper()
	f, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: slug})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func noKill(context.Context, string) error { return nil }

// Both sessions die, agent first, and no admin data blocks recreating the slug.
func TestRemoveDeletesEverything(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")

	var killed []string
	got, err := Remove(context.Background(), d, "email", RemoveOptions{
		KillSession: func(_ context.Context, session string) error { killed = append(killed, session); return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.WorktreesRemoved != 2 || !got.BranchKept {
		t.Errorf("removal = %+v, want 2 worktrees removed and the branch kept", got)
	}
	if want := []string{"bosun/email", "bosun/email/shell"}; !slices.Equal(killed, want) {
		t.Errorf("killed sessions = %q, want %q: the agent's, then its shell's", killed, want)
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "email")); !os.IsNotExist(err) {
		t.Error("task directory still present")
	}
	if _, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email"}); err != nil {
		t.Errorf("recreating the slug failed, so prune did not run: %v", err)
	}
}

// countRemovals counts the task_removed events logged for slug.
func countRemovals(t *testing.T, d Deps, slug string) int {
	t.Helper()
	var n int
	for _, e := range readEvents(t, eventsPath(d)) {
		if e.Event == events.TaskRemoved && e.Slug == slug {
			n++
		}
	}
	return n
}

// A surviving shell only warns.
func TestRemoveOnlyWarnsWhenTheShellWillNotDie(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")
	shell := ShellSessionName("email")

	got, err := Remove(context.Background(), d, "email", RemoveOptions{
		KillSession: func(_ context.Context, session string) error {
			if session == shell {
				return errors.New("simulated shell kill failure")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("a shell that will not die must not fail the removal: %v", err)
	}
	if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], shell) || !strings.Contains(got.Warnings[0], "simulated shell kill failure") {
		t.Errorf("warnings = %q, want one naming %s and why it survived", got.Warnings, shell)
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "email")); !os.IsNotExist(err) {
		t.Error("task directory still present")
	}
}

// Every live session dies, agent first, and only an agent session counts as a task removed.
func TestRemoveOrphanEndsWhicheverSessionsAreLive(t *testing.T) {
	agent, shell := SessionName("ghost"), ShellSessionName("ghost")
	cases := []struct {
		name     string
		live     []string
		removals int
	}{
		{"agent and shell", []string{agent, shell}, 1},
		{"agent alone", []string{agent}, 1},
		{"shell alone", []string{shell}, 0},
		{"neither", nil, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := fixture(t)
			d.HasSession = func(_ context.Context, name string) (bool, error) {
				return slices.Contains(tc.live, name), nil
			}

			var killed []string
			_, err := Remove(context.Background(), d, "ghost", RemoveOptions{
				KillSession: func(_ context.Context, session string) error {
					killed = append(killed, session)
					return nil
				},
			})
			if len(tc.live) == 0 {
				if !errors.Is(err, ErrTaskNotFound) {
					t.Errorf("err = %v, want ErrTaskNotFound with no session live", err)
				}
			} else if err != nil {
				t.Fatalf("Remove: %v", err)
			}
			if !slices.Equal(killed, tc.live) {
				t.Errorf("killed = %q, want exactly the live sessions %q", killed, tc.live)
			}
			if n := countRemovals(t, d, "ghost"); n != tc.removals {
				t.Errorf("task_removed logged %d times, want %d", n, tc.removals)
			}
		})
	}
}

// When only the shell will not die, the removal still succeeds and logs task_removed.
func TestRemoveOrphanWarnsWhenOnlyTheShellWillNotDie(t *testing.T) {
	agent, shell := SessionName("ghost"), ShellSessionName("ghost")
	d, _ := fixture(t)
	d.HasSession = func(_ context.Context, name string) (bool, error) {
		return name == agent || name == shell, nil
	}

	got, err := Remove(context.Background(), d, "ghost", RemoveOptions{
		KillSession: func(_ context.Context, session string) error {
			if session == shell {
				return errors.New("simulated shell kill failure")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("a shell that will not die must not fail an orphan's removal: %v", err)
	}
	if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], shell) || !strings.Contains(got.Warnings[0], "simulated shell kill failure") {
		t.Errorf("warnings = %q, want one naming %s and why it survived", got.Warnings, shell)
	}
	if n := countRemovals(t, d, "ghost"); n != 1 {
		t.Errorf("task_removed logged %d times, want exactly 1: the agent session did end", n)
	}
}

// An orphan whose agent session will not die fails to remove and logs no task_removed.
func TestRemoveOrphanFailsWhenTheAgentWillNotDie(t *testing.T) {
	agent, shell := SessionName("ghost"), ShellSessionName("ghost")
	d, _ := fixture(t)
	d.HasSession = func(_ context.Context, name string) (bool, error) {
		return name == agent || name == shell, nil
	}

	_, err := Remove(context.Background(), d, "ghost", RemoveOptions{
		KillSession: func(_ context.Context, session string) error {
			if session == agent {
				return errors.New("simulated agent kill failure")
			}
			return nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), agent) {
		t.Fatalf("err = %v, want an error naming %s", err, agent)
	}
	if n := countRemovals(t, d, "ghost"); n != 0 {
		t.Errorf("task_removed logged %d times, want none: the agent session never actually ended", n)
	}
}

// On real tmux, each kill hits only the session it names.
func TestRemoveEndsBothSessionsOnARealServer(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")
	c := newTestTmuxClient(t)
	d.HasSession = c.HasSession
	ended := []string{SessionName("email"), ShellSessionName("email"), SessionName("ghost"), ShellSessionName("ghost")}
	for _, name := range append(ended, SessionName("other")) {
		startCatSession(t, c, name)
	}

	opts := RemoveOptions{KillSession: c.KillSession}
	if _, err := Remove(context.Background(), d, "email", opts); err != nil {
		t.Fatalf("removing the task: %v", err)
	}
	if _, err := Remove(context.Background(), d, "ghost", opts); err != nil {
		t.Fatalf("removing the orphan: %v", err)
	}
	for _, name := range ended {
		if has, err := c.HasSession(context.Background(), name); err != nil || has {
			t.Errorf("HasSession(%s) = %v, %v, want it ended", name, has, err)
		}
	}
	if has, err := c.HasSession(context.Background(), SessionName("other")); err != nil || !has {
		t.Errorf("HasSession(%s) = %v, %v, want another task's session left running", SessionName("other"), has, err)
	}
}

// The task keeps its directory and agent, and no removal is logged.
func TestRemoveShellEndsOnlyTheShell(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")
	d.HasSession = func(context.Context, string) (bool, error) { return true, nil }

	var killed []string
	err := RemoveShell(context.Background(), d, "email", RemoveOptions{
		KillSession: func(_ context.Context, session string) error {
			killed = append(killed, session)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{ShellSessionName("email")}; !slices.Equal(killed, want) {
		t.Errorf("killed = %q, want only %q", killed, want)
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "email")); err != nil {
		t.Errorf("the task directory did not survive its shell's removal: %v", err)
	}
	if n := countRemovals(t, d, "email"); n != 0 {
		t.Errorf("task_removed logged %d times, want none for a shell", n)
	}
}

// An absent shell is not found, whether no session is live or no tmux is wired at all.
func TestRemoveShellReportsAnAbsentShellAsNotFound(t *testing.T) {
	d, _ := fixture(t)
	d.HasSession = func(context.Context, string) (bool, error) { return false, nil }
	shell := ShellSessionName("email")

	err := RemoveShell(context.Background(), d, "email", RemoveOptions{
		KillSession: func(_ context.Context, session string) error {
			t.Errorf("KillSession(%s) called for a shell that is not running", session)
			return nil
		},
	})
	if !errors.Is(err, ErrTaskNotFound) || !strings.Contains(err.Error(), shell) {
		t.Errorf("err = %v, want ErrTaskNotFound naming %s", err, shell)
	}
	if err := RemoveShell(context.Background(), Deps{}, "email", RemoveOptions{}); !errors.Is(err, ErrTaskNotFound) {
		t.Errorf("err = %v, want ErrTaskNotFound with no session lookup or kill wired", err)
	}
}

func TestRemoveBlocksOnDirtyWorktree(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	writeInto(t, f.Repos[1].Worktree, "dirty.txt", "x")

	_, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill})
	var blocked *Blocked
	if !errors.As(err, &blocked) {
		t.Fatalf("err = %v, want *Blocked", err)
	}
	if blocked.Repo != "shared" || blocked.Dirty != 1 {
		t.Errorf("blocked = %+v", blocked)
	}
	if _, err := os.Stat(f.Repos[1].Worktree); err != nil {
		t.Error("worktree was removed despite being blocked")
	}
}

func TestRemoveBlocksOnConflictedWorktree(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	repoPath := f.Repos[1].Worktree

	// A real merge conflict, leaving a genuine unmerged index entry.
	writeInto(t, repoPath, "conflict.txt", "base\n")
	runGit(t, repoPath, "add", "conflict.txt")
	runGit(t, repoPath, "commit", "-m", "add conflict.txt")
	runGit(t, repoPath, "checkout", "-b", "other")
	writeInto(t, repoPath, "conflict.txt", "theirs\n")
	runGit(t, repoPath, "commit", "-am", "theirs")
	runGit(t, repoPath, "checkout", "you/email")
	writeInto(t, repoPath, "conflict.txt", "ours\n")
	runGit(t, repoPath, "commit", "-am", "ours")
	mergeCmd := exec.Command("git", "merge", "other")
	mergeCmd.Dir = repoPath
	if err := mergeCmd.Run(); err == nil {
		t.Fatal("merge succeeded, want a conflict to set up this test")
	}

	_, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill})
	var blocked *Blocked
	if !errors.As(err, &blocked) {
		t.Fatalf("err = %v, want *Blocked", err)
	}
	if blocked.Repo != "shared" || blocked.Conflicted != 1 {
		t.Errorf("blocked = %+v, want a conflicted count of 1 on shared", blocked)
	}
	if !strings.Contains(blocked.Error(), "conflicted") {
		t.Errorf("Blocked.Error() = %q, want it to name the conflict rather than call it uncommitted files", blocked.Error())
	}
	if _, err := os.Stat(f.Repos[1].Worktree); err != nil {
		t.Error("worktree was removed despite being blocked")
	}
}

func TestRemoveForceOverridesBlock(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	writeInto(t, f.Repos[1].Worktree, "dirty.txt", "x")

	if _, err := Remove(context.Background(), d, "email", RemoveOptions{Force: true, KillSession: noKill}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "email")); !os.IsNotExist(err) {
		t.Error("task directory survived a forced removal")
	}
}

func TestRemoveKillsSessionLast(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	var worktreesPresentAtKill bool
	if _, err := Remove(context.Background(), d, "email", RemoveOptions{
		KillSession: func(context.Context, string) error {
			_, statErr := os.Stat(f.Repos[0].Worktree)
			worktreesPresentAtKill = statErr == nil
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if worktreesPresentAtKill {
		t.Error("session killed before worktrees were removed; worktrees must go first so a mid-failure leaves a coherent task")
	}
}

func TestRemoveDeleteBranch(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")
	got, err := Remove(context.Background(), d, "email", RemoveOptions{DeleteBranch: true, KillSession: noKill})
	if err != nil {
		t.Fatal(err)
	}
	if got.BranchKept {
		t.Error("BranchKept = true with DeleteBranch set")
	}
	if branchExists(t, d, d.Cfg.Repos[0].Path, "you/email") {
		t.Error("branch still exists after --delete-branch")
	}
}

// With --delete-branch only the branch bosun created is deleted, and the kept one is named.
func TestRemoveKeepsOnlyBranchesBosunCreatedAcrossRepos(t *testing.T) {
	d, _ := fixture(t)
	backendPath := d.Cfg.Repos[0].Path
	runGit(t, backendPath, "checkout", "-b", "existing-feature")
	writeInto(t, backendPath, "marker.txt", "pre-existing branch content\n")
	runGit(t, backendPath, "add", "marker.txt")
	runGit(t, backendPath, "commit", "-m", "marker only on existing-feature")
	runGit(t, backendPath, "checkout", "main")

	f, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", Branch: "existing-feature"})
	if err != nil {
		t.Fatal(err)
	}
	if f.Repos[0].BranchCreated {
		t.Fatalf("backend: BranchCreated = true, want false (bosun attached to a pre-existing branch)")
	}
	if !f.Repos[1].BranchCreated {
		t.Fatalf("shared: BranchCreated = false, want true (bosun created this repo's branch)")
	}

	got, err := Remove(context.Background(), d, "email", RemoveOptions{Force: true, DeleteBranch: true, KillSession: noKill})
	if err != nil {
		t.Fatalf("removal must still succeed even though a branch has to be kept: %v", err)
	}
	if !got.BranchKept {
		t.Error("BranchKept = false, want true: backend's branch was preserved")
	}
	if len(got.KeptBranchRepos) != 1 || got.KeptBranchRepos[0] != "backend" {
		t.Errorf("KeptBranchRepos = %v, want exactly [backend]", got.KeptBranchRepos)
	}

	if !branchExists(t, d, backendPath, "existing-feature") {
		t.Error("backend's pre-existing branch was deleted, want it kept")
	}
	if branchExists(t, d, d.Cfg.Repos[1].Path, "existing-feature") {
		t.Error("shared's bosun-created branch still exists, want it deleted")
	}

	// The kept branch's pre-existing commit must survive too.
	out, err := exec.Command("git", "-C", backendPath, "log", "existing-feature", "--format=%s").CombinedOutput()
	if err != nil {
		t.Fatalf("git log on the kept branch: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "marker only on existing-feature") {
		t.Errorf("kept branch's own commit is missing:\n%s", out)
	}
}

// BranchKept and the event report a failed delete as kept.
func TestRemoveReportsABranchThatWouldNotDelete(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")

	real := d.Runner
	d.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if name == "git" && len(args) >= 2 && args[0] == "branch" && args[1] == "-D" {
			return nil, errors.New("simulated branch delete failure")
		}
		return real(ctx, dir, name, args...)
	}

	got, err := Remove(context.Background(), d, "email", RemoveOptions{DeleteBranch: true, KillSession: noKill})
	if err != nil {
		t.Fatalf("a failed branch delete is not fatal: %v", err)
	}
	if !got.BranchKept {
		t.Error("BranchKept = false, but every delete failed and both branches are still there")
	}
	if !branchExists(t, d, d.Cfg.Repos[0].Path, "you/email") {
		t.Fatal("setup assumption: the injected failure must leave the branch standing")
	}

	var logged []bool
	for _, e := range readEvents(t, filepath.Join(filepath.Dir(d.Paths.Worktrees), "events.jsonl")) {
		if e.Event == events.TaskRemoved && e.Slug == "email" {
			logged = append(logged, e.BranchKept)
		}
	}
	if len(logged) != 1 || !logged[0] {
		t.Errorf("task_removed branch_kept = %v, want exactly one true", logged)
	}
}

func TestRemoveUnknownSlug(t *testing.T) {
	d, _ := fixture(t)
	if _, err := Remove(context.Background(), d, "nope", RemoveOptions{}); !errors.Is(err, ErrTaskNotFound) {
		t.Fatalf("err = %v, want ErrTaskNotFound", err)
	}
}

func TestGatherOrdersLikeRepos(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	states, err := Gather(context.Background(), d, f)
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 2 || states[0].Name != "backend" || states[1].Name != "shared" {
		t.Errorf("states = %+v, want backend then shared to match f.Repos order", states)
	}
}

// A never-pushed commit blocks with the "not pushed anywhere" wording when there is no upstream.
func TestRemoveBlocksOnNeverPushedCommit(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	repoPath := f.Repos[0].Worktree
	writeInto(t, repoPath, "feature.txt", "real work\n")
	runGit(t, repoPath, "add", "feature.txt")
	runGit(t, repoPath, "commit", "-m", "add feature")

	_, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill})
	var blocked *Blocked
	if !errors.As(err, &blocked) {
		t.Fatalf("err = %v, want *Blocked", err)
	}
	if blocked.Repo != "backend" || blocked.Unpushed != 1 {
		t.Errorf("blocked = %+v, want backend blocked on 1 commit that exists nowhere else", blocked)
	}
	if !strings.Contains(blocked.Error(), "not pushed anywhere") {
		t.Errorf("Blocked.Error() = %q, want it to say the commit is not pushed anywhere since there is no origin", blocked.Error())
	}

	if _, err := Remove(context.Background(), d, "email", RemoveOptions{Force: true, KillSession: noKill}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "email")); !os.IsNotExist(err) {
		t.Error("task directory survived a forced removal")
	}
}

// A retry treats an already-removed repo as done.
func TestRemoveRetryAfterPartialFailureFixesForward(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")

	realRunner := d.Runner
	var failed atomic.Bool // repos are removed concurrently
	d.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if dir == f.Repos[1].Source && name == "git" &&
			len(args) >= 2 && args[0] == "worktree" && args[1] == "remove" && failed.CompareAndSwap(false, true) {
			return nil, errors.New("simulated failure removing shared's worktree")
		}
		return realRunner(ctx, dir, name, args...)
	}

	if _, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill}); err == nil {
		t.Fatal("want the injected failure on the second repo to surface")
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "email")); err != nil {
		t.Fatal("task directory must survive a partial failure so it stays removable")
	}
	if _, err := os.Stat(f.Repos[1].Worktree); err != nil {
		t.Error("the repo that failed to remove must keep its worktree directory intact")
	}

	got, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill})
	if err != nil {
		t.Fatalf("retry after the injected failure clears must succeed: %v", err)
	}
	if got.WorktreesRemoved != 2 {
		t.Errorf("WorktreesRemoved = %d, want 2", got.WorktreesRemoved)
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "email")); !os.IsNotExist(err) {
		t.Error("task directory still present after a successful retry")
	}
	if list := gitList(t, d, d.Cfg.Repos[0].Path); len(list) != 1 {
		t.Errorf("backend has %d worktrees after retry, want only the main one (no stale admin data)", len(list))
	}
	if list := gitList(t, d, d.Cfg.Repos[1].Path); len(list) != 1 {
		t.Errorf("shared has %d worktrees after retry, want only the main one (no stale admin data)", len(list))
	}
	if _, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email"}); err != nil {
		t.Errorf("recreating the slug failed after a successful retry: %v", err)
	}
}

// Concurrent creates and removes on one source repo leave its worktree admin data intact.
func TestConcurrentCreateAndRemoveDoNotCorruptSharedRepo(t *testing.T) {
	d, _ := fixture(t)
	// Wider than the fixture's default of 4, to exercise the repoMutex race.
	d.Runner = xexec.NewTimed(64, 10*time.Second)
	const rounds = 20

	// Seed one finished task per round, so removals never race their own creation.
	toRemove := make([]string, rounds)
	for i := range toRemove {
		slug := fmt.Sprintf("seed%d", i)
		if _, err := Create(context.Background(), d, CreateRequest{
			Workspace: "shared", Slug: slug, SkipSetup: true,
		}); err != nil {
			t.Fatal(err)
		}
		toRemove[i] = slug
	}

	// All creates and removes fire at once, racing prunes against unrelated adds.
	toCreate := make([]string, rounds)
	for i := range toCreate {
		toCreate[i] = fmt.Sprintf("race%d", i)
	}

	var wg sync.WaitGroup
	errs := make(chan error, rounds*2)
	for _, slug := range toCreate {
		wg.Add(1)
		go func(slug string) {
			defer wg.Done()
			if _, err := Create(context.Background(), d, CreateRequest{
				Workspace: "shared", Slug: slug, SkipSetup: true,
			}); err != nil {
				errs <- fmt.Errorf("create %s: %w", slug, err)
			}
		}(slug)
	}
	for _, slug := range toRemove {
		wg.Add(1)
		go func(slug string) {
			defer wg.Done()
			if _, err := Remove(context.Background(), d, slug, RemoveOptions{KillSession: noKill}); err != nil {
				errs <- fmt.Errorf("remove %s: %w", slug, err)
			}
		}(slug)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	// Every worktree the race created must still be readable by git.
	for _, slug := range toCreate {
		if _, err := git.Stat(context.Background(), d.Runner, WorktreePath(filepath.Join(d.Paths.Worktrees, slug), "shared"), "main"); err != nil {
			t.Errorf("worktree %s unreadable after the race (admin data corrupted): %v", slug, err)
		}
	}
}

func TestRemoveDeleteBranchFollowsARename(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	renameTaskBranch(t, f.Repos, "you/email-renamed")

	if _, err := Remove(context.Background(), d, "email", RemoveOptions{DeleteBranch: true, KillSession: noKill}); err != nil {
		t.Fatal(err)
	}
	for _, r := range f.Repos {
		if branchExists(t, d, r.Source, "you/email-renamed") {
			t.Errorf("%s: you/email-renamed still exists, want --delete-branch to follow the rename", r.Name)
		}
	}
}

func TestRemoveWarnsWhenWorktreesDisagreeOnTheBranch(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	renameTaskBranch(t, f.Repos[:1], "you/email-renamed")

	got, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill})
	if err != nil {
		t.Fatal(err)
	}
	want := "backend on you/email-renamed, shared on you/email; task.json records you/email"
	if !slices.Contains(got.Warnings, want) {
		t.Errorf("warnings = %q, want them to include %q", got.Warnings, want)
	}
}

// A refused removal still returns the branch sync's warning.
func TestRemoveKeepsDriftWarningWhenBlocked(t *testing.T) {
	d, _ := fixture(t)
	f := createFixtureTask(t, d, "email")
	renameTaskBranch(t, f.Repos[:1], "you/email-renamed")
	writeInto(t, f.Repos[1].Worktree, "dirty.txt", "x")

	got, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill})
	var blocked *Blocked
	if !errors.As(err, &blocked) {
		t.Fatalf("err = %v, want *Blocked", err)
	}
	want := "backend on you/email-renamed, shared on you/email; task.json records you/email"
	if !slices.Contains(got.Warnings, want) {
		t.Errorf("warnings = %q, want them to include %q even though removal was refused", got.Warnings, want)
	}
}

// A removed task's bell marker must go with it, since nothing could clear it later.
func TestRemoveClearsTheBellMarker(t *testing.T) {
	d, _ := fixture(t)
	d.Paths.Bells = filepath.Join(t.TempDir(), "bell")
	createFixtureTask(t, d, "email")
	if _, err := notify.Record(d.Paths.Bells, "email", time.Now(), 0); err != nil {
		t.Fatalf("Record: %v", err)
	}

	if _, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill}); err != nil {
		t.Fatal(err)
	}
	if pending, _ := notify.Pending(d.Paths.Bells); len(pending) != 0 {
		t.Errorf("markers = %v after removal, want none", pending)
	}
}

func isWorktreeRemove(name string, args []string) bool {
	return name == "git" && len(args) >= 2 && args[0] == "worktree" && args[1] == "remove"
}

// Each `git worktree remove` is held until both repos have entered one, which a serial loop never
// reaches.
func TestRemoveRemovesReposConcurrently(t *testing.T) {
	d, _ := fixture(t)
	createFixtureTask(t, d, "email")

	var entered sync.WaitGroup
	entered.Add(2)
	both := make(chan struct{})
	go func() { entered.Wait(); close(both) }()
	var serial atomic.Bool
	real := d.Runner
	d.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if isWorktreeRemove(name, args) {
			entered.Done()
			select {
			case <-both:
			case <-time.After(2 * time.Second):
				serial.Store(true)
			}
		}
		return real(ctx, dir, name, args...)
	}

	got, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill})
	if err != nil {
		t.Fatal(err)
	}
	if serial.Load() {
		t.Error("each worktree removal waited for the other to finish, want them run concurrently")
	}
	if got.WorktreesRemoved != 2 {
		t.Errorf("WorktreesRemoved = %d, want 2", got.WorktreesRemoved)
	}
}

// The first repo fails late and the last early, yet the error still names the first repo.
func TestRemoveReportsTheFirstFailureInRepoOrder(t *testing.T) {
	d, _ := fixture(t)
	extra := filepath.Join(t.TempDir(), "extra")
	mkRepo(t, extra)
	d.Cfg.Repos = append(d.Cfg.Repos, config.Repo{Name: "extra", Path: extra, Declared: true})
	d.Cfg.Workspaces[0].Repos = append(d.Cfg.Workspaces[0].Repos, "extra")
	f := createFixtureTask(t, d, "email")

	real := d.Runner
	d.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if isWorktreeRemove(name, args) {
			switch dir {
			case f.Repos[0].Source:
				time.Sleep(50 * time.Millisecond)
				return nil, errors.New("backend refused")
			case f.Repos[2].Source:
				return nil, errors.New("extra refused")
			}
		}
		return real(ctx, dir, name, args...)
	}

	got, err := Remove(context.Background(), d, "email", RemoveOptions{KillSession: noKill})
	if err == nil || !strings.Contains(err.Error(), "backend refused") {
		t.Fatalf("err = %v, want the first repo's failure", err)
	}
	if got.WorktreesRemoved != 1 {
		t.Errorf("WorktreesRemoved = %d, want 1, the repo that succeeded", got.WorktreesRemoved)
	}
	if _, err := os.Stat(filepath.Join(d.Paths.Worktrees, "email")); err != nil {
		t.Error("task directory removed although two repos failed")
	}
	for _, i := range []int{0, 2} {
		if _, err := os.Stat(f.Repos[i].Worktree); err != nil {
			t.Errorf("%s worktree gone although its removal failed", f.Repos[i].Name)
		}
	}
	if _, err := os.Stat(f.Repos[1].Worktree); !os.IsNotExist(err) {
		t.Error("shared worktree still present, want it removed despite its siblings failing")
	}
}
