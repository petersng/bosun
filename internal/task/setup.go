package task

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/xexec"
)

// Shell returns the production SetupRunner, streaming each config-defined
// command through sh -c in the worktree. run's own timeout is setup_timeout.
func Shell(run xexec.StreamRunner) SetupRunner {
	return func(ctx context.Context, worktree string, commands []string, log io.Writer, onStart func(string)) (string, int, error) {
		for _, cmd := range commands {
			if onStart != nil {
				onStart(cmd)
			}
			fmt.Fprintf(log, "$ %s\n", cmd)
			if err := run(ctx, worktree, log, "sh", "-c", cmd); err != nil {
				code, ok := xexec.ExitCode(err)
				if !ok {
					code = -1
				}
				return cmd, code, err
			}
		}
		return "", 0, nil
	}
}

// RerunSetup re-runs setup for every repo, or only repoFilter's. Repos come from
// the current config, not task.json's copy, so a config fix takes effect. It
// refuses while setup still runs, since two runs would share one setup log.
// The setup lock covers the gap before runSetup records its running state.
func RerunSetup(ctx context.Context, d Deps, slug, repoFilter string, progress func(ProgressEvent)) (*File, error) {
	_, dir, err := Load(d.Paths.Worktrees, slug)
	if err != nil {
		return nil, err
	}
	unlock, err := lockSetup(dir, slug)
	if err != nil {
		return nil, err
	}
	defer unlock()
	// Read under the lock, since a run that just released it has rewritten task.json.
	f, _, err := Load(d.Paths.Worktrees, slug)
	if err != nil {
		return nil, err
	}
	if f.Provisioning() {
		return nil, fmt.Errorf("%w: %s", ErrSetupRunning, slug)
	}

	cfgRepos, _, err := ResolveWorkspace(d, f.Workspace)
	if err != nil {
		return nil, err
	}

	repos := cfgRepos
	if repoFilter != "" {
		if _, ok := f.Repo(repoFilter); !ok {
			names := make([]string, len(f.Repos))
			for i, r := range f.Repos {
				names[i] = r.Name
			}
			return nil, fmt.Errorf("%w: %s has no repo %q (has %s)",
				ErrUnknownRepo, slug, repoFilter, strings.Join(names, ", "))
		}
		repos = nil
		for _, r := range cfgRepos {
			if r.Name == repoFilter {
				repos = []config.Repo{r}
				break
			}
		}
		if repos == nil {
			return nil, fmt.Errorf("repo %q is part of task %s but no longer configured in workspace %q", repoFilter, slug, f.Workspace)
		}
	}

	runSetup(ctx, d, f, repos, dir, progressReporter(progress))
	return persistSetup(dir, f)
}

// setupLockName is the task directory file a setup rerun holds locked.
const setupLockName = ".setup.lock"

// lockSetup takes the task's setup lock without waiting, returning its
// release. A lock already held means another rerun owns setup.
func lockSetup(dir, slug string) (func(), error) {
	lock, held, err := paths.TryLock(filepath.Join(dir, setupLockName))
	if err != nil {
		return nil, err
	}
	if !held {
		return nil, fmt.Errorf("%w: %s", ErrSetupRunning, slug)
	}
	return func() { lock.Close() }, nil //nolint:errcheck // closing releases the lock
}
