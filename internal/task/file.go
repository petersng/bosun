package task

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/petersng/bosun/internal/paths"
)

// CurrentVersion is the schema version this binary writes and reads.
const CurrentVersion = 1

// FileName is the metadata file's name within a task directory.
const FileName = "task.json"

// SetupLogPath returns where a repo's setup output is written within a task
// directory.
func SetupLogPath(taskDir, repo string) string {
	return filepath.Join(taskDir, "setup-"+repo+".log")
}

// TaskDir resolves an existing task's slug to its directory under root. It
// accepts any single entry directly inside root, since Reconcile lists those
// as tasks; ValidateSlug is the stricter rule for minting a name.
func TaskDir(root, slug string) (string, error) {
	if err := paths.ValidateComponent(slug); err != nil {
		return "", fmt.Errorf("%w: %q does not name a task directory in %s", ErrInvalidSlug, slug, root)
	}
	return filepath.Join(root, slug), nil
}

// WorktreePath returns where a repo's worktree lives within a task directory.
// The leaf repeats the slug, since git names a worktree after its directory.
func WorktreePath(taskDir, repo string) string {
	return filepath.Join(taskDir, repo, filepath.Base(taskDir))
}

// SetupState is where a task, or one repo within it, stands in setup.
type SetupState string

const (
	SetupPending SetupState = "pending"
	SetupRunning SetupState = "running"
	SetupDone    SetupState = "done"
	SetupFailed  SetupState = "failed"
)

// File is the on-disk metadata for a task, the only record of its repos.
// Name is a user's display label; Title is the automatic one shown while Name
// is empty, kept from the agent's title or prompt and moved by topic checks.
// UploadToken gates the task's upload link and is secret, so nothing lists it.
type File struct {
	Version       int         `json:"version"`
	Slug          string      `json:"slug"`
	Name          string      `json:"name,omitempty"`
	Title         string      `json:"title,omitempty"`
	PaneTitle     string      `json:"pane_title,omitempty"`
	PreviousTitle string      `json:"previous_title,omitempty"`
	SuggestedName string      `json:"suggested_name,omitempty"`
	DismissedName string      `json:"dismissed_name,omitempty"`
	Topic         *TopicCheck `json:"topic,omitempty"`
	Workspace     string      `json:"workspace"`
	Branch        string      `json:"branch"`
	Base          string      `json:"base"`
	Primary       string      `json:"primary"`
	Agent         string      `json:"agent"`
	Prompt        string      `json:"prompt,omitempty"`
	CreatedAt     time.Time   `json:"created_at"`
	StoppedAt     *time.Time  `json:"stopped_at"`
	ExitLogged    bool        `json:"exit_logged"`
	Repos         []RepoRef   `json:"repos"`
	Setup         Setup       `json:"setup"`
	UploadToken   string      `json:"upload_token,omitempty"`
}

// RepoRef records where a task's copy of a repo lives.
type RepoRef struct {
	Name     string `json:"name"`
	Source   string `json:"source"`
	Worktree string `json:"worktree"`

	// Created is true once `git worktree add` succeeded.
	Created bool `json:"created"`

	// BranchCreated is true when bosun created this repo's branch fresh; false
	// (including older task.json) keeps the branch on removal.
	BranchCreated bool `json:"branch_created"`
}

// Setup tracks the progress of provisioning a task across its repos.
type Setup struct {
	State      SetupState           `json:"state"`
	OwnerPID   int                  `json:"owner_pid"`
	StartedAt  *time.Time           `json:"started_at"`
	FinishedAt *time.Time           `json:"finished_at"`
	Repos      map[string]RepoSetup `json:"repos"`
}

// RepoSetup tracks the progress of one repo's setup commands.
type RepoSetup struct {
	State     SetupState `json:"state"`
	Source    string     `json:"source"`
	Commands  []string   `json:"commands"`
	Done      int        `json:"done"`
	FailedCmd string     `json:"failed_cmd,omitempty"`
	Exit      int        `json:"exit,omitempty"`
}

// Read loads the task metadata from a task directory. Unknown fields are
// ignored, but a newer schema version is refused.
func Read(dir string) (*File, error) {
	path := filepath.Join(dir, FileName)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	var f File
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	// Labels may come from a hand edit or an agent's pane title.
	f.Name = safeName(f.Name)
	f.Title = safeName(f.Title)
	f.PreviousTitle = safeName(f.PreviousTitle)
	f.SuggestedName = safeName(f.SuggestedName)
	if f.Version > CurrentVersion {
		return nil, fmt.Errorf("%s: %w (found %d, support %d)",
			path, ErrUnsupportedVersion, f.Version, CurrentVersion)
	}
	return &f, nil
}

// Write saves the metadata atomically, so a poller never sees a partial
// write. The version stamp goes into the bytes, never the caller's value.
func (f *File) Write(dir string) error {
	stamped := *f
	stamped.Version = CurrentVersion
	data, err := json.MarshalIndent(stamped, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return paths.WriteAtomic(filepath.Join(dir, FileName), data, 0o600)
}

// Update re-reads dir's task.json, applies mutate to that fresh copy, and
// writes it back under an exclusive lock on the task directory, so no
// concurrent writer loses another's change.
func Update(dir string, mutate func(*File)) (*File, error) {
	// Lock the directory itself, so locking adds no file inside the task.
	defer paths.LockDir(dir)()

	f, err := Read(dir)
	if err != nil {
		return nil, err
	}
	mutate(f)
	if err := f.Write(dir); err != nil {
		return nil, err
	}
	return f, nil
}

// Repo returns the recorded reference for a repo in this task.
func (f *File) Repo(name string) (RepoRef, bool) {
	for _, r := range f.Repos {
		if r.Name == name {
			return r, true
		}
	}
	return RepoRef{}, false
}

// PrimaryWorktree returns the primary repo's worktree, where the agent runs
// and the shell opens.
func (f *File) PrimaryWorktree() (string, error) {
	primary, ok := f.Repo(f.Primary)
	if !ok {
		return "", fmt.Errorf("task %s has no primary repo %q", f.Slug, f.Primary)
	}
	return primary.Worktree, nil
}

// ShellDir returns the primary worktree for a task's shell, refusing a
// missing one or a path holding "#", which new-session -c expands as a format.
func (f *File) ShellDir() (string, error) {
	dir, err := f.PrimaryWorktree()
	if err != nil {
		return "", err
	}
	if info, err := os.Stat(dir); os.IsNotExist(err) {
		return "", fmt.Errorf("%w: %s does not exist", ErrWorktreeUnusable, dir)
	} else if err != nil {
		return "", fmt.Errorf("%w: %w", ErrWorktreeUnusable, err)
	} else if !info.IsDir() {
		return "", fmt.Errorf("%w: %s is not a directory", ErrWorktreeUnusable, dir)
	}
	if strings.Contains(dir, "#") {
		return "", fmt.Errorf("%w: %s contains #, which tmux would expand", ErrWorktreeUnusable, dir)
	}
	return dir, nil
}

// SetupFailedRepo returns the name of a repo whose setup failed, or "".
func (f *File) SetupFailedRepo() string {
	names := make([]string, 0, len(f.Setup.Repos))
	for name := range f.Setup.Repos {
		names = append(names, name)
	}
	sort.Strings(names) // deterministic when several failed
	for _, name := range names {
		if f.Setup.Repos[name].State == SetupFailed {
			return name
		}
	}
	return ""
}

// setupFailure names the repo whose setup failed and what failed. It points
// at the setup log only when one exists, since an early failure writes none.
func (f *File) setupFailure(dir string) (repo, detail string) {
	repo = f.SetupFailedRepo()
	if repo == "" {
		return "", ""
	}
	rs := f.Setup.Repos[repo]
	log := SetupLogPath(dir, repo)
	if _, err := os.Stat(log); err != nil {
		if rs.FailedCmd != "" {
			return repo, fmt.Sprintf("%q exited %d, and no setup log was written", rs.FailedCmd, rs.Exit)
		}
		return repo, "setup could not start, so no command ran and no setup log was written"
	}
	if rs.FailedCmd == "" {
		return repo, fmt.Sprintf("setup did not finish, see %s", filepath.Base(log))
	}
	return repo, fmt.Sprintf("%q exited %d, see %s", rs.FailedCmd, rs.Exit, filepath.Base(log))
}

// SetupResult describes f's setup outcome, naming the task and, on a failure,
// the repo and step that failed. worktrees is the task directory root.
func SetupResult(worktrees string, f *File) string {
	if f.Setup.State != SetupFailed {
		return "setup done for " + f.Slug
	}
	dir, err := TaskDir(worktrees, f.Slug)
	if err != nil {
		return fmt.Sprintf("setup failed for %s: %v", f.Slug, err)
	}
	repo, detail := f.setupFailure(dir)
	return fmt.Sprintf("setup failed for %s in %s: %s", f.Slug, repo, detail)
}

// Provisioning reports whether a live process is still setting the task up,
// which an agent started ahead of its setup runs beside.
func (f *File) Provisioning() bool {
	return f.Setup.State.InProgress() && f.setupOwnerAlive()
}

// setupOwnerAlive reports whether the process that started setup still
// exists; a dead owner means an interrupted creation. The owner is always this
// user's bosun, so EPERM means its pid was reused and counts as dead.
func (f *File) setupOwnerAlive() bool {
	return f.Setup.OwnerPID > 0 && syscall.Kill(f.Setup.OwnerPID, 0) == nil
}
