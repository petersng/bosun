package task

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/petersng/bosun/internal/testutil"
)

func sample() *File {
	created := time.Date(2026, 9, 10, 14, 2, 11, 0, time.UTC)
	return &File{
		Version: CurrentVersion, Slug: "email", Workspace: "acme",
		Branch: "you/email", Base: "main", Primary: "backend", Agent: "claude",
		Prompt: "read ACME-1421", CreatedAt: created,
		Repos: []RepoRef{{
			Name: "backend", Source: "/src/backend",
			Worktree: "/wt/email/backend", Created: true,
		}},
		Setup: Setup{State: SetupDone, OwnerPID: 42, Repos: map[string]RepoSetup{
			"backend": {State: SetupDone, Source: "config", Commands: []string{"make deps"}, Done: 1},
		}},
	}
}

func TestWriteReadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	want := sample()
	if err := want.Write(dir); err != nil {
		t.Fatal(err)
	}
	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestWriteLeavesNoTempFile(t *testing.T) {
	dir := t.TempDir()
	if err := sample().Write(dir); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != FileName {
		t.Errorf("directory contains %v, want only task.json", entries)
	}
}

func TestWriteDoesNotStampTheCallersCopy(t *testing.T) {
	dir := t.TempDir()
	f := sample()
	f.Version = 0
	if err := f.Write(dir); err != nil {
		t.Fatal(err)
	}
	if f.Version != 0 {
		t.Errorf("Write set the receiver's Version to %d, want it untouched", f.Version)
	}
	got, err := Read(dir)
	if err != nil || got.Version != CurrentVersion {
		t.Errorf("on-disk version = %d (err %v), want %d", got.Version, err, CurrentVersion)
	}
}

// Every concurrent writer's field survives.
func TestUpdateSerializesConcurrentWriters(t *testing.T) {
	dir := t.TempDir()
	if err := sample().Write(dir); err != nil {
		t.Fatal(err)
	}

	const writers = 20
	var wg sync.WaitGroup
	for i := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := Update(dir, func(f *File) {
				// Widens the race window so the test does not rely on luck.
				time.Sleep(time.Millisecond)
				f.Setup.Repos[fmt.Sprintf("repo%02d", i)] = RepoSetup{State: SetupDone}
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()

	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := range writers {
		name := fmt.Sprintf("repo%02d", i)
		if _, ok := got.Setup.Repos[name]; !ok {
			t.Errorf("%s is missing from %v: a concurrent writer's change was lost", name, got.Setup.Repos)
		}
	}
}

func TestReadRejectsFutureVersion(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(`{"version":99,"slug":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dir); !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("err = %v, want ErrUnsupportedVersion", err)
	}
}

func TestReadIgnoresUnknownFields(t *testing.T) {
	dir := t.TempDir()
	body := `{"version":1,"slug":"x","future_field":{"a":1}}`
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := Read(dir)
	if err != nil {
		t.Fatalf("a newer writer's extra fields must not break an older reader: %v", err)
	}
	if f.Slug != "x" {
		t.Errorf("Slug = %q", f.Slug)
	}
}

func TestReadMissingFile(t *testing.T) {
	if _, err := Read(t.TempDir()); err == nil {
		t.Fatal("want an error for a directory with no task.json")
	}
}

func TestSetupFailedRepo(t *testing.T) {
	f := sample()
	if got := f.SetupFailedRepo(); got != "" {
		t.Errorf("SetupFailedRepo = %q, want empty", got)
	}
	f.Setup.Repos["shared"] = RepoSetup{State: SetupFailed, FailedCmd: "pnpm install", Exit: 1}
	if got := f.SetupFailedRepo(); got != "shared" {
		t.Errorf("SetupFailedRepo = %q, want shared", got)
	}
}

func TestStoppedAtSerializesAsNull(t *testing.T) {
	b, err := json.Marshal(sample())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"stopped_at":null`) {
		t.Errorf("stopped_at is not null in %s", b)
	}
}

// The shell opens in the primary worktree, not the first listed.
func TestShellDirReturnsThePrimaryWorktree(t *testing.T) {
	f := sample()
	primary := t.TempDir()
	f.Repos = []RepoRef{{Name: "shared", Worktree: t.TempDir()}, {Name: "backend", Worktree: primary}}

	got, err := f.ShellDir()
	if err != nil || got != primary {
		t.Errorf("ShellDir = %q, %v, want the primary worktree %q", got, err, primary)
	}
}

// A missing worktree is a precondition refusal naming the path.
func TestShellDirRefusesAMissingWorktree(t *testing.T) {
	f := sample()
	missing := filepath.Join(t.TempDir(), "gone")
	f.Repos[0].Worktree = missing

	_, err := f.ShellDir()
	if !errors.Is(err, ErrWorktreeUnusable) || !IsAny(err, PreconditionErrs) {
		t.Fatalf("err = %v, want ErrWorktreeUnusable, a precondition", err)
	}
	if want := missing + " does not exist"; !strings.Contains(err.Error(), want) {
		t.Errorf("err = %q, want it to say %q", err, want)
	}
}

func TestShellDirRefusesAFileWorktree(t *testing.T) {
	f := sample()
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.Repos[0].Worktree = file

	_, err := f.ShellDir()
	if !errors.Is(err, ErrWorktreeUnusable) {
		t.Fatalf("err = %v, want ErrWorktreeUnusable", err)
	}
	if want := file + " is not a directory"; !strings.Contains(err.Error(), want) {
		t.Errorf("err = %q, want it to say %q", err, want)
	}
}

// A "#" in the path is refused, since new-session -c expands it as a format.
func TestShellDirRefusesAPathTmuxWouldExpand(t *testing.T) {
	f := sample()
	dir := filepath.Join(t.TempDir(), "issue#12")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f.Repos[0].Worktree = dir

	_, err := f.ShellDir()
	if !errors.Is(err, ErrWorktreeUnusable) {
		t.Fatalf("err = %v, want ErrWorktreeUnusable", err)
	}
	if want := dir + " contains #"; !strings.Contains(err.Error(), want) {
		t.Errorf("err = %q, want it to say %q", err, want)
	}
}

// A setup owner pid reused by another user's process (EPERM) reads as dead,
// so an interrupted setup never stays "running" forever.
func TestSetupOwnerAliveTreatsAForeignPidAsDead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may signal pid 1")
	}
	cases := map[string]struct {
		pid  int
		want bool
	}{
		"self":        {os.Getpid(), true},
		"foreign pid": {1, false},
		"none":        {0, false},
	}
	for name, c := range cases {
		f := &File{Setup: Setup{OwnerPID: c.pid}}
		if got := f.setupOwnerAlive(); got != c.want {
			t.Errorf("%s: setupOwnerAlive = %v, want %v", name, got, c.want)
		}
	}
}

// Provisioning needs setup in progress and its owner still alive.
func TestProvisioningNeedsSetupInProgressAndALiveOwner(t *testing.T) {
	live, dead := os.Getpid(), testutil.DeadPID(t)
	cases := map[string]struct {
		state SetupState
		pid   int
		want  bool
	}{
		"running, live owner": {SetupRunning, live, true},
		"pending, live owner": {SetupPending, live, true},
		"running, dead owner": {SetupRunning, dead, false},
		"pending, no owner":   {SetupPending, 0, false},
		"done, live owner":    {SetupDone, live, false},
	}
	for name, c := range cases {
		f := &File{Setup: Setup{State: c.state, OwnerPID: c.pid}}
		if got := f.Provisioning(); got != c.want {
			t.Errorf("%s: Provisioning = %v, want %v", name, got, c.want)
		}
	}
}
