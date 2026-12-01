package task

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/petersng/bosun/internal/agent"
	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/repo"
	"github.com/petersng/bosun/internal/xexec"
)

// SetupRunner runs a repo's setup commands in worktree sequentially,
// streaming output to log and calling onStart (may be nil) before each.
type SetupRunner func(ctx context.Context, worktree string, commands []string, log io.Writer, onStart func(cmd string)) (failedCmd string, exit int, err error)

// Deps are Create's external dependencies, injected so tests stay hermetic.
type Deps struct {
	Runner   xexec.Runner
	Cfg      *config.Config
	Paths    paths.Paths
	Events   *events.Writer
	Now      func() time.Time
	LookPath func(string) (string, error)
	RunSetup SetupRunner // injected so tests do not run pnpm

	// Refresh bypasses the discovery cache, from the global --refresh flag.
	Refresh bool

	// Launch starts the task's agent once worktrees and setup settle. Nil
	// skips the launch.
	Launch func(ctx context.Context, f *File, dir string) error

	// HasSession reports whether a session of this exact name exists, so a
	// taken slug is refused before claiming it. Nil skips the check.
	HasSession func(ctx context.Context, name string) (bool, error)
}

// Phase names one step of a task's creation, carried on ProgressEvent.
type Phase string

const (
	PhaseWorktree     Phase = "worktree"
	PhaseCopy         Phase = "copy"
	PhaseSetup        Phase = "setup"         // output for the command already announced
	PhaseSetupCommand Phase = "setup_command" // Command names the one about to run
)

// ProgressEvent reports one step of Create to a caller-supplied sink.
type ProgressEvent struct {
	Repo        string
	Phase       Phase
	Command     string
	Line        string
	Done, Total int
	Err         error
}

// CreateRequest is the input to Create.
type CreateRequest struct {
	Workspace, Slug, Base, Agent, Prompt string

	// Branch overrides the derived branch_prefix+slug when non-empty, for
	// attaching to an existing branch that does not follow that convention.
	Branch string

	// NewBranch refuses a branch that already exists in any repo rather than
	// attaching to it, so a generated slug never lands on a kept branch.
	NewBranch bool

	SkipSetup bool
	Fetch     bool // --fetch, ORed with cfg.FetchBeforeCreate
	Attach    bool // --attach, honored by the caller after Create returns

	// LaunchEarly, once closed, starts the agent before setup finishes. Nil
	// waits for setup.
	LaunchEarly <-chan struct{}

	// Launched, when set, receives every launch result, early or not.
	Launched func(error)

	// Progress may be nil. Calls are serialized, so a callback needs no
	// locking of its own.
	Progress func(ProgressEvent)
}

// maxWorktreeConcurrency bounds how many repos add their worktree at once.
const maxWorktreeConcurrency = 8

// maxIndexLockRetries and indexLockBackoff bound retries of a worktree add
// that hit a held index.lock. The backoff is a var so tests can shorten it.
const maxIndexLockRetries = 3

var indexLockBackoff = 100 * time.Millisecond

// Create builds a task: claim the slug, add worktrees, copy files, run setup.
// A worktree failure rolls everything back; a setup failure is recorded.
func Create(ctx context.Context, d Deps, req CreateRequest) (*File, error) {
	if err := ValidateSlug(req.Slug); err != nil {
		return nil, err
	}
	repos, primary, err := ResolveWorkspace(d, req.Workspace)
	if err != nil {
		return nil, err
	}
	agentName := req.Agent
	if agentName == "" {
		agentName = d.Cfg.DefaultAgent
	}
	def, err := AgentAvailable(d.LookPath, d.Cfg, agentName)
	if err != nil {
		return nil, err
	}
	// Validate prompt delivery before claiming anything.
	if _, _, err := agent.Argv(def, req.Prompt); err != nil {
		return nil, err
	}
	// Same collision check agent-exec runs, so the two cannot disagree.
	if _, err := agent.RepoEnvNames(config.RepoNames(repos)); err != nil {
		return nil, err
	}

	base := req.Base
	if base == "" {
		base = d.Cfg.DefaultBase
	}
	branch := req.Branch
	if branch == "" {
		branch = d.Cfg.BranchPrefix + req.Slug
	}
	// A ref beginning with a dash would be read by git as a flag.
	if err := git.ValidateRef(base); err != nil {
		return nil, fmt.Errorf("base: %w", err)
	}
	if err := git.ValidateBranch(branch); err != nil {
		return nil, err
	}
	if req.NewBranch {
		if err := checkBranchFree(ctx, d, repos, branch); err != nil {
			return nil, err
		}
	}

	if err := checkSessionFree(ctx, d, req.Slug); err != nil {
		return nil, err
	}
	token, err := newUploadToken()
	if err != nil {
		return nil, err
	}

	// The mkdir is the atomic slug claim.
	dir := filepath.Join(d.Paths.Worktrees, req.Slug)
	if err := os.MkdirAll(d.Paths.Worktrees, 0o700); err != nil {
		return nil, err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("%w: %q already exists at %s", ErrSlugInUse, req.Slug, dir)
		}
		return nil, err
	}

	// OwnerPID is stamped now so a creation killed before setup starts reads
	// interrupted rather than stuck in setup.
	f := &File{
		Slug: req.Slug, Workspace: req.Workspace,
		Branch: branch, Base: base,
		Primary: primary, Agent: agentName, Prompt: req.Prompt,
		CreatedAt: d.Now().UTC(), UploadToken: token,
		Setup: Setup{State: SetupPending, OwnerPID: os.Getpid(), Repos: map[string]RepoSetup{}},
	}
	for _, r := range repos {
		f.Repos = append(f.Repos, RepoRef{
			Name: r.Name, Source: r.Path, Worktree: WorktreePath(dir, r.Name),
		})
	}
	if err := f.Write(dir); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	_, _ = UpdateHistory(dir, f, func(h *History) bool { return h.Touch(f.Branch, f.CreatedAt) })

	progress := progressReporter(req.Progress)

	if err := addWorktrees(ctx, d, f, repos, base, dir, req, progress); err != nil {
		rollback(ctx, d, f, dir)
		return nil, err
	}
	if err := copyFiles(f, repos, progress); err != nil {
		rollback(ctx, d, f, dir)
		return nil, err
	}

	d.Events.Log(events.Event{
		Event: events.TaskCreated, Slug: f.Slug, Workspace: f.Workspace,
		Branch: f.Branch, Base: f.Base, Agent: f.Agent,
		Repos: config.RepoNames(repos), Prompt: f.Prompt,
	})

	if req.SkipSetup {
		f.Setup.State = SetupDone
		return settle(ctx, d, req, f, dir)
	}
	setupDone := make(chan struct{})
	go func() {
		defer close(setupDone)
		runSetup(ctx, d, f, repos, dir, progress)
	}()
	select {
	case <-setupDone:
		return settle(ctx, d, req, f, dir)
	case <-req.LaunchEarly:
	}
	launchErr := launchEarly(ctx, d, req, dir)
	<-setupDone
	merged, err := persistSetup(dir, f)
	if err != nil {
		return merged, err
	}
	return merged, launchErr
}

// settle records a finished setup, refreshes each worktree's index, and
// then starts the agent.
func settle(ctx context.Context, d Deps, req CreateRequest, f *File, dir string) (*File, error) {
	refreshIndexes(ctx, d, f)
	merged, err := persistSetup(dir, f)
	if err != nil {
		return merged, err
	}
	err = launch(ctx, d, merged, dir)
	reportLaunch(req, err)
	return merged, err
}

// refreshIndexes rewrites each new worktree's index, best effort, since a
// racily clean index makes every --no-optional-locks status rehash. Git's
// whole-second timestamps mean it only helps after the checkout's second, so
// it runs after setup and before the launch, when no agent races its lock.
func refreshIndexes(ctx context.Context, d Deps, f *File) {
	// A cancelled refresh would leave index.lock behind, so it gets its own bound.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshTimeout)
	defer cancel()
	var wg sync.WaitGroup
	for _, r := range f.Repos {
		wg.Go(func() { _ = git.RefreshIndex(ctx, d.Runner, r.Worktree) })
	}
	wg.Wait()
}

// refreshTimeout bounds refreshIndexes, which no caller can cancel.
const refreshTimeout = 30 * time.Second

// launchEarly starts the agent while setup runs, from task.json since
// runSetup is still writing the caller's File.
func launchEarly(ctx context.Context, d Deps, req CreateRequest, dir string) error {
	f, err := Read(dir)
	if err == nil {
		err = launch(ctx, d, f, dir)
	}
	reportLaunch(req, err)
	return err
}

// reportLaunch hands a launch's result to req.Launched, when one is set.
func reportLaunch(req CreateRequest, err error) {
	if req.Launched != nil {
		req.Launched(err)
	}
}

// launch starts the agent once worktrees and setup settle. A failure never
// rolls back the task, since bosun restart recovers it.
func launch(ctx context.Context, d Deps, f *File, dir string) error {
	if d.Launch == nil {
		return nil
	}
	if err := d.Launch(ctx, f, dir); err != nil {
		return fmt.Errorf("task %s created but the agent failed to start: %w", f.Slug, err)
	}
	return nil
}

// checkSessionFree refuses a slug whose agent or shell session exists: a
// leftover agent session fails the launch late, and a leftover shell would
// be adopted by the new task.
func checkSessionFree(ctx context.Context, d Deps, slug string) error {
	if d.HasSession == nil {
		return nil
	}
	for _, session := range sessionsOf(slug) {
		exists, err := sessionExists(ctx, d, session)
		if err != nil {
			return err
		}
		if exists {
			return fmt.Errorf("%w: %s is already running; end it or choose another slug", ErrSessionExists, session)
		}
	}
	return nil
}

// checkBranchFree refuses a branch that already exists in any of repos.
func checkBranchFree(ctx context.Context, d Deps, repos []config.Repo, branch string) error {
	for _, r := range repos {
		exists, err := git.BranchExists(ctx, d.Runner, r.Path, branch)
		if err != nil {
			return fmt.Errorf("repo %q: %w", r.Name, err)
		}
		if exists {
			return fmt.Errorf("%w: %q in repo %q", ErrBranchExists, branch, r.Name)
		}
	}
	return nil
}

// ResolveWorkspace resolves a name to its repos and primary: a workspace,
// else a declared repo, else a discovered (untrusted) one.
func ResolveWorkspace(d Deps, name string) (repos []config.Repo, primary string, err error) {
	cfg := d.Cfg
	if ws, ok := cfg.Workspace(name); ok {
		repos = make([]config.Repo, 0, len(ws.Repos))
		for _, repoName := range ws.Repos {
			r, ok := cfg.Repo(repoName)
			if !ok {
				return nil, "", fmt.Errorf("workspace %q references unknown repo %q", name, repoName)
			}
			repos = append(repos, r)
		}
		primary := ws.Primary
		if primary == "" && len(repos) == 1 {
			// A single-repo workspace need not declare its primary.
			primary = repos[0].Name
		}
		return repos, primary, nil
	}
	if r, ok := cfg.Repo(name); ok {
		return []config.Repo{r}, r.Name, nil
	}
	discovered, discoveryErrs := Discovered(d)
	// Swallowing a collision would silently resolve to whichever repo survived.
	if err := errors.Join(discoveryErrs...); err != nil {
		return nil, "", err
	}
	for _, r := range discovered {
		if r.Name == name {
			return []config.Repo{r}, r.Name, nil
		}
	}
	return nil, "", fmt.Errorf("%w: %q", ErrUnknownWorkspace, name)
}

// Discovered is repo.DiscoveredCached bound to deps. Its errors name repos
// discovery had to drop.
func Discovered(d Deps) ([]config.Repo, []error) {
	return repo.DiscoveredCached(d.Cfg, d.Paths, d.Refresh, d.Now)
}

// WorkspaceEntry is one name ResolveWorkspace accepts and what it resolves to.
type WorkspaceEntry struct {
	Name    string
	Repos   []config.Repo
	Primary string
}

// Workspaces lists every name ResolveWorkspace accepts, resolved, in its
// order: workspaces, declared repos, discovered repos, without duplicates.
// It discovers once; resolving each name separately would be quadratic.
func Workspaces(d Deps) ([]WorkspaceEntry, []error) {
	seen := map[string]bool{}
	var out []WorkspaceEntry
	add := func(w WorkspaceEntry) {
		if w.Name != "" && !seen[w.Name] {
			seen[w.Name] = true
			out = append(out, w)
		}
	}
	for _, w := range d.Cfg.Workspaces {
		repos, primary, err := ResolveWorkspace(d, w.Name)
		if err != nil {
			continue // a workspace naming an unknown repo is config's to report
		}
		add(WorkspaceEntry{Name: w.Name, Repos: repos, Primary: primary})
	}
	for _, r := range d.Cfg.Repos {
		add(WorkspaceEntry{Name: r.Name, Repos: []config.Repo{r}, Primary: r.Name})
	}
	found, errs := Discovered(d)
	for _, r := range found {
		add(WorkspaceEntry{Name: r.Name, Repos: []config.Repo{r}, Primary: r.Name})
	}
	return out, errs
}

// WorkspaceNames is Workspaces reduced to the names alone.
func WorkspaceNames(d Deps) ([]string, []error) {
	entries, errs := Workspaces(d)
	out := make([]string, 0, len(entries))
	for _, w := range entries {
		out = append(out, w.Name)
	}
	return out, errs
}

// persistSetup writes back only Setup, re-reading task.json so anything
// recorded during a long setup survives. A failed write returns f.
func persistSetup(dir string, f *File) (*File, error) {
	merged, err := Update(dir, func(cur *File) { cur.Setup = f.Setup })
	if err != nil {
		return f, err
	}
	return merged, nil
}

// addWorktrees creates one worktree per repo, serialized per repo since
// concurrent `git worktree add` calls can corrupt admin files.
func addWorktrees(ctx context.Context, d Deps, f *File, repos []config.Repo, base, dir string, req CreateRequest, progress func(ProgressEvent)) error {
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(maxWorktreeConcurrency)

	for i, r := range repos {
		g.Go(func() error {
			mu := repoMutex(r.Path)
			mu.Lock()
			defer mu.Unlock()

			startPoint := base
			if req.Fetch || d.Cfg.FetchBeforeCreate {
				var err error
				if startPoint, err = fetchBase(gctx, d, r.Path, base); err != nil {
					return fmt.Errorf("repo %q: fetching %s: %w", r.Name, base, err)
				}
			}

			exists, err := git.BranchExists(gctx, d.Runner, r.Path, f.Branch)
			if err != nil {
				return fmt.Errorf("repo %q: %w", r.Name, err)
			}
			// Recorded before the add, since a failed add can still create
			// the branch and rm may only delete branches bosun made.
			f.Repos[i].BranchCreated = !exists
			persistRepoRef(dir, f.Repos[i])

			for attempt := 0; ; attempt++ {
				err = git.Add(gctx, d.Runner, r.Path, f.Repos[i].Worktree, f.Branch, startPoint, !exists)
				if err == nil || !isIndexLockError(err) || attempt >= maxIndexLockRetries {
					break
				}
				time.Sleep(indexLockBackoff)
			}
			if err != nil {
				if isBranchInUseError(err) {
					return fmt.Errorf("repo %q: %w: %q", r.Name, ErrBranchInUse, f.Branch)
				}
				return fmt.Errorf("repo %q: %w", r.Name, err)
			}

			f.Repos[i].Created = true
			persistRepoRef(dir, f.Repos[i])
			progress(ProgressEvent{Repo: r.Name, Phase: PhaseWorktree, Done: 1, Total: 1})
			return nil
		})
	}
	return g.Wait()
}

// persistRepoRef merges one repo's provenance into task.json, best effort,
// so a creation killed mid-flight still tells rm what bosun made.
func persistRepoRef(dir string, ref RepoRef) {
	_, _ = Update(dir, func(cur *File) {
		for i := range cur.Repos {
			if cur.Repos[i].Name == ref.Name {
				cur.Repos[i].Created = ref.Created
				cur.Repos[i].BranchCreated = ref.BranchCreated
			}
		}
	})
}

// fetchBase fetches base and returns the fetched ref for a new branch to
// start from, not the stale local one.
func fetchBase(ctx context.Context, d Deps, repoPath, base string) (string, error) {
	remotes, err := git.Remotes(ctx, d.Runner, repoPath)
	if err != nil {
		return "", err
	}
	remote, ref := git.SplitRemoteRef(remotes, base)
	return git.Fetch(ctx, d.Runner, repoPath, remote, ref)
}

// repoLocks serializes git worktree operations per repo path across the
// process. It never shrinks; the repo set is small.
var (
	repoLocksMu sync.Mutex
	repoLocks   = map[string]*sync.Mutex{}
)

// repoMutex returns the lock for repoPath, creating it on first use.
func repoMutex(repoPath string) *sync.Mutex {
	repoLocksMu.Lock()
	defer repoLocksMu.Unlock()
	mu, ok := repoLocks[repoPath]
	if !ok {
		mu = &sync.Mutex{}
		repoLocks[repoPath] = mu
	}
	return mu
}

// isIndexLockError reports whether err is git failing on a held index.lock.
func isIndexLockError(err error) bool {
	return xexec.StderrContains(err, "index.lock")
}

// isBranchInUseError reports whether err is git refusing a branch another
// worktree already holds.
func isBranchInUseError(err error) bool {
	return xexec.StderrContains(err, "is already used by worktree")
}

// copyFiles copies each repo's files concurrently, trusting .bosun.toml only
// for declared repos. Missing sources and ignored configs are warnings; the
// first failure in repo order is returned.
func copyFiles(f *File, repos []config.Repo, progress func(ProgressEvent)) error {
	errs := make([]error, len(repos))
	var g errgroup.Group
	g.SetLimit(maxWorktreeConcurrency)
	for i, r := range repos {
		g.Go(func() error {
			errs[i] = copyRepoFiles(r, f.Repos[i].Worktree, progress)
			return nil
		})
	}
	_ = g.Wait() // failures are carried in errs, so each repo's copy runs to its end
	return firstErr(errs)
}

// copyRepoFiles copies one repo's resolved copy list into its worktree.
func copyRepoFiles(r config.Repo, worktree string, progress func(ProgressEvent)) error {
	settings, err := repo.Resolve(worktree, r)
	if err != nil {
		return fmt.Errorf("repo %q: %w", r.Name, err)
	}
	if settings.SkippedLocal {
		progress(ProgressEvent{
			Repo: r.Name, Phase: PhaseCopy, Command: repo.LocalConfigName,
			Err: fmt.Errorf("ignoring %s: the repo is not declared as a [[repo]], so its setup and copy are untrusted",
				repo.LocalConfigName),
		})
	}
	for _, entry := range settings.Copy {
		src, dst, err := copyPaths(r.Path, worktree, entry)
		if err != nil {
			return fmt.Errorf("repo %q: %w", r.Name, err)
		}
		if err := copyPath(src, dst); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				progress(ProgressEvent{
					Repo: r.Name, Phase: PhaseCopy, Command: entry,
					Err: fmt.Errorf("skipping %s: %w", entry, err),
				})
				continue
			}
			return fmt.Errorf("repo %q: copying %s: %w", r.Name, entry, err)
		}
	}
	return nil
}

// firstErr returns the first non-nil error in errs.
func firstErr(errs []error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// copyPaths resolves one copy entry, refusing anything outside the repo or
// worktree (e.g. ../../.ssh/id_rsa).
func copyPaths(repoPath, worktree, entry string) (src, dst string, err error) {
	if filepath.IsAbs(entry) {
		return "", "", fmt.Errorf("copy entry %q must be relative to the repo", entry)
	}
	src, dst = filepath.Join(repoPath, entry), filepath.Join(worktree, entry)
	if !paths.Within(repoPath, src, false) || !paths.Within(worktree, dst, false) {
		return "", "", fmt.Errorf("copy entry %q resolves outside the repo", entry)
	}
	return src, dst, nil
}

// copyPath copies src to dst, dereferencing symlinks and recursing.
func copyPath(src, dst string) error {
	return copyTree(src, dst, nil)
}

// copyTree is copyPath tracking directories already entered, pruning links
// back to them (common in pnpm's node_modules) that would recurse to ELOOP.
func copyTree(src, dst string, ancestors []os.FileInfo) error {
	info, err := os.Stat(src) // Stat, not Lstat, dereferences symlinks
	if err != nil {
		return err
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		// A fifo would block the copy forever and a device would stream
		// without end; a socket cannot be opened at all.
		return nil
	}
	if !info.IsDir() {
		// Below the top entry copyDir has already made dst's parent.
		if len(ancestors) == 0 {
			if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
				return err
			}
		}
		return copyFile(src, dst, info.Mode())
	}
	for _, a := range ancestors {
		if os.SameFile(a, info) {
			return nil
		}
	}
	return copyDir(src, dst, info, append(ancestors, info))
}

func copyDir(src, dst string, info os.FileInfo, ancestors []os.FileInfo) error {
	if err := os.MkdirAll(dst, info.Mode()|0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := copyTree(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name()), ancestors); err != nil {
			return err
		}
	}
	return nil
}

// copyFile streams src into dst; mode applies only when dst is created.
func copyFile(src, dst string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close() //nolint:errcheck // read only
	// dst may resolve to src itself; O_TRUNC would empty it before reading.
	if same, err := sameFile(in, dst); err != nil || same {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	return err
}

// sameFile reports whether dst already exists as the file in is reading.
func sameFile(in *os.File, dst string) (bool, error) {
	dstInfo, err := os.Stat(dst)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	inInfo, err := in.Stat()
	if err != nil {
		return false, err
	}
	return os.SameFile(inInfo, dstInfo), nil
}

// runSetup runs setup for every repo in parallel, commands sequential per
// repo, recording the running state first. It never fails Create.
func runSetup(ctx context.Context, d Deps, f *File, repos []config.Repo, dir string, progress func(ProgressEvent)) {
	started := d.Now().UTC()
	f.Setup.State = SetupRunning
	f.Setup.OwnerPID = os.Getpid()
	f.Setup.StartedAt = &started
	if f.Setup.Repos == nil {
		f.Setup.Repos = map[string]RepoSetup{}
	}

	// Looked up by name: a rerun passes a shorter, reordered slice.
	type setupJob struct {
		worktree string
		settings repo.Settings
	}
	jobs := make(map[string]setupJob, len(repos))
	for _, r := range repos {
		ref, ok := f.Repo(r.Name)
		if !ok {
			f.Setup.Repos[r.Name] = RepoSetup{State: SetupFailed, Exit: -1}
			continue
		}
		s, err := repo.Resolve(ref.Worktree, r)
		if err != nil {
			// On a rerun this is the first .bosun.toml read; a malformed one
			// fails the repo rather than running no setup.
			f.Setup.Repos[r.Name] = RepoSetup{State: SetupFailed, Exit: -1}
			progress(ProgressEvent{Repo: r.Name, Phase: PhaseSetup, Err: err})
			continue
		}
		if len(s.Setup) == 0 {
			f.Setup.Repos[r.Name] = RepoSetup{State: SetupDone, Source: s.SetupSource, Commands: s.Setup}
			continue
		}
		jobs[r.Name] = setupJob{worktree: ref.Worktree, settings: s}
		f.Setup.Repos[r.Name] = RepoSetup{State: SetupPending, Source: s.SetupSource, Commands: s.Setup}
	}
	_, _ = persistSetup(dir, f) // best effort: makes the running state visible immediately

	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	for _, r := range repos {
		job, ok := jobs[r.Name]
		if !ok {
			continue // already recorded above as failed or done
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmds := job.settings.Setup
			logFile, err := os.Create(SetupLogPath(dir, r.Name))
			if err != nil {
				mu.Lock()
				f.Setup.Repos[r.Name] = RepoSetup{State: SetupFailed, Source: job.settings.SetupSource, Commands: cmds, Exit: -1}
				mu.Unlock()
				return
			}
			defer logFile.Close() //nolint:errcheck // best-effort log
			tee := io.MultiWriter(logFile, progressWriter{repo: r.Name, progress: progress})

			// Counted, not matched by text, since commands may repeat.
			var started int
			failedCmd, exit, err := d.RunSetup(ctx, job.worktree, cmds, tee, func(cmd string) {
				started++
				progress(ProgressEvent{Repo: r.Name, Phase: PhaseSetupCommand, Command: cmd})
			})

			mu.Lock()
			rs := f.Setup.Repos[r.Name]
			if err != nil {
				rs.State = SetupFailed
				rs.FailedCmd = failedCmd
				rs.Exit = exit
				rs.Done = max(started-1, 0)
				d.Events.Log(events.Event{
					Event: events.SetupFailed, Slug: f.Slug, Repo: r.Name, Cmd: failedCmd, Exit: exit,
				})
			} else {
				rs.State = SetupDone
				rs.Done = len(cmds)
			}
			f.Setup.Repos[r.Name] = rs
			mu.Unlock()
		}()
	}
	wg.Wait()

	finished := d.Now().UTC()
	f.Setup.FinishedAt = &finished
	// Aggregated over all repos so a one-repo rerun cannot hide another's failure.
	f.Setup.State = SetupDone
	for _, rs := range f.Setup.Repos {
		if rs.State == SetupFailed {
			f.Setup.State = SetupFailed
			break
		}
	}
}

// progressWriter adapts setup output into line-based ProgressEvents.
type progressWriter struct {
	repo     string
	progress func(ProgressEvent)
}

func (w progressWriter) Write(p []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		if line != "" {
			w.progress(ProgressEvent{Repo: w.repo, Phase: PhaseSetup, Line: line})
		}
	}
	return len(p), nil
}

// progressReporter serializes calls to cb, since addWorktrees and runSetup
// report concurrently. A nil cb is a no-op.
func progressReporter(cb func(ProgressEvent)) func(ProgressEvent) {
	if cb == nil {
		return func(ProgressEvent) {}
	}
	var mu sync.Mutex
	return func(ev ProgressEvent) {
		mu.Lock()
		defer mu.Unlock()
		cb(ev)
	}
}

// rollbackTimeout bounds cleanup after a failed creation.
const rollbackTimeout = 30 * time.Second

// rollback undoes a partially created task on an uncancelled context, since
// a cancelled one runs no git and would leave the slug blocked.
func rollback(ctx context.Context, d Deps, f *File, dir string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
	defer cancel()
	_, _ = removeRepos(ctx, d, f.Repos, true)
	for _, ref := range f.Repos {
		if ref.BranchCreated {
			_ = git.DeleteBranch(ctx, d.Runner, ref.Source, f.Branch)
		}
	}
	_ = os.RemoveAll(dir)
}
