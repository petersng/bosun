package command

import (
	"context"
	"errors"
	"testing"

	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/task"
)

// answerPR makes env's gh answer with one PR in state, counting the calls.
func answerPR(env *Env, state gh.PRState, calls *int) {
	env.GHRunner = func(context.Context, string, string, ...string) ([]byte, error) {
		*calls++
		return []byte(`{"data":{"repository":{"pullRequests":{"nodes":[{"number":49,"state":"` + string(state) + `"}]}}}}`), nil
	}
}

// cachedState is the PR state the bar shows from the cache alone.
func cachedState(t *testing.T, env Env, f *task.File) gh.PRState {
	t.Helper()
	deps := env.PRStatusDeps()
	deps.Fetch = func(context.Context, string, string) (gh.PR, error) {
		t.Fatal("reading the cache fetched")
		return gh.PR{}, nil
	}
	bar := prstatus.Load(context.Background(), deps, taskOf(f, ""), false)
	return bar.Repos[0].PR.State
}

// A fresh cache entry would skip a fetch; the key fetches anyway and caches
// the answer, from the agent session and its shell alike.
func TestPRRefreshFetchesPastAFreshCache(t *testing.T) {
	for _, suffix := range []string{"", "/shell"} {
		t.Run("session"+suffix, func(t *testing.T) {
			env, _, f := statusLineEnv(t)
			fetchPR(&env, false)
			calls := 0
			answerPR(&env, gh.StateOpen, &calls)
			prstatus.Load(context.Background(), env.PRStatusDeps(), taskOf(f, ""), false)

			answerPR(&env, gh.StateMerged, &calls)
			if code := PRRefresh(context.Background(), env, []string{task.SessionName(f.Slug) + suffix}); code != ExitOK {
				t.Fatalf("exit = %d, want %d", code, ExitOK)
			}
			if calls != 2 {
				t.Errorf("gh calls = %d, want 2: the first load's and the refresh's", calls)
			}
			if got := cachedState(t, env, f); got != gh.StateMerged {
				t.Errorf("cached state = %q, want %q", got, gh.StateMerged)
			}
		})
	}
}

// A failed fetch fails the command, so the key says it could not refresh.
func TestPRRefreshFailsWhenAFetchFails(t *testing.T) {
	env, _, f := statusLineEnv(t)
	fetchPR(&env, false)
	env.GHRunner = func(context.Context, string, string, ...string) ([]byte, error) {
		return nil, errors.New("gh: rate limited")
	}
	if code := PRRefresh(context.Background(), env, []string{task.SessionName(f.Slug)}); code != ExitFailure {
		t.Errorf("exit = %d, want %d", code, ExitFailure)
	}
}

// With PR status off there is nothing to fetch, which the key reports too.
func TestPRRefreshFailsWithPRStatusOff(t *testing.T) {
	env, _, f := statusLineEnv(t)
	fetchPR(&env, false)
	env.Cfg.PRStatus = false
	calls := 0
	answerPR(&env, gh.StateOpen, &calls)
	if code := PRRefresh(context.Background(), env, []string{task.SessionName(f.Slug)}); code != ExitFailure {
		t.Errorf("exit = %d, want %d", code, ExitFailure)
	}
	if calls != 0 {
		t.Errorf("gh calls = %d, want none", calls)
	}
}

func TestPRRefreshRefusesASessionWithNoTask(t *testing.T) {
	env, _, _ := statusLineEnv(t)
	if code := PRRefresh(context.Background(), env, []string{"bosun/gone-task-0915"}); code != ExitNotFound {
		t.Errorf("exit = %d, want %d", code, ExitNotFound)
	}
}

func TestPRRefreshNeedsOneSession(t *testing.T) {
	env, _, _ := statusLineEnv(t)
	if code := PRRefresh(context.Background(), env, nil); code != ExitUsage {
		t.Errorf("exit = %d, want %d", code, ExitUsage)
	}
}
