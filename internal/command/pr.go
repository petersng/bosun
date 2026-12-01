package command

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/petersng/bosun/internal/events"
	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/prstatus"
	"github.com/petersng/bosun/internal/task"
)

// PR implements `bosun pr`: syncs the recorded branch, then pushes each repo's
// branch and opens or reuses a pull request. Repos with nothing ahead are
// skipped; one failure never stops the rest. --dry-run writes nothing.
func PR(ctx context.Context, env Env, args []string) int {
	var draft, dryRun bool
	var title string
	var filtered []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--draft":
			draft = true
		case a == "--dry-run":
			dryRun = true
		case a == "--title" || strings.HasPrefix(a, "--title="):
			v, ok := flagValue(env.Stderr, "pr", "--title", a, args, &i)
			if !ok {
				return ExitUsage
			}
			if strings.TrimSpace(v) == "" {
				fmt.Fprintln(env.Stderr, "bosun pr: --title must not be blank")
				return ExitUsage
			}
			title = v
		default:
			filtered = append(filtered, a)
		}
	}
	repoFilter, positional, code := parseSlugAndRepoFlag(env, "pr", filtered)
	if code != ExitOK {
		return code
	}
	if len(positional) != 1 {
		fmt.Fprintln(env.Stderr, "usage: bosun pr <task> [--repo NAME] [--title TEXT] [--draft] [--dry-run]")
		return ExitUsage
	}
	slug := positional[0]

	// The event log is not the source of truth, so never recover a branch from it.
	f, dir, err := loadTask(env, slug)
	if err != nil {
		return reportTaskError(env, "pr", err)
	}
	// Checked before any sync, so an unknown --repo exits with no sync at all.
	repos, code := selectRepos(env, "pr", slug, f, repoFilter)
	if code != ExitOK {
		return code
	}

	// A dry run only previews the branch: no reflog read, no task.json write.
	var warnings []string
	if dryRun {
		f, warnings = task.PreviewBranch(ctx, env.Deps(), f)
	} else {
		f, warnings = task.SyncBranch(ctx, env.Deps(), dir, f)
	}
	for _, w := range warnings {
		fmt.Fprintf(env.Stderr, "bosun pr: %s\n", w)
	}

	body, err := prBody(env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "bosun pr: %v\n", err)
		return ExitFailure
	}
	if title == "" {
		title = prTitle(f.Slug)
	}
	opts := gh.CreateOptions{
		Title: title, Body: body, Base: f.Base, Head: f.Branch,
		Draft: draft, Labels: env.Cfg.PR.Labels,
	}

	// Gather a copy scoped to the repos in play; per-repo errors live in
	// states[i].Err. A dry run needs it too, or every repo reads as having commits.
	target := *f
	target.Repos = repos
	states, _ := task.Gather(ctx, env.Deps(), &target)

	client := gh.Client{Runner: env.GHRunner}
	var probes []dryRunProbe
	if dryRun {
		fmt.Fprintf(env.Stdout, "title %q\nbase %s\nhead %s\ndraft %t\nlabels %s\n",
			opts.Title, opts.Base, opts.Head, opts.Draft, labelList(opts.Labels))
		probes = probeExistingPRs(ctx, client, repos, states, f.Branch)
	}

	// failure keeps the first real error, so the exit code names its cause.
	var failure error
	failed := false
	for i, r := range repos {
		st := states[i]
		switch {
		case st.Err != nil:
			fmt.Fprintf(env.Stderr, "bosun pr: %s: %s\n", r.Name, st.Err)
			failed, failure = true, firstError(failure, st.Err)
		case st.Status.Unknown:
			// An unknown count is never zero, so "nothing to push" would strand the work.
			fmt.Fprintf(env.Stderr, "bosun pr: %s: cannot tell what is ahead of %s, resolve that ref first\n", r.Name, f.Base)
			failed = true
		case !wouldPush(st):
			fmt.Fprintf(env.Stdout, "%s: nothing to push, no commits ahead of %s\n", r.Name, f.Base)
		case dryRun:
			if err := reportDryRun(env, r, f, st.Status.AheadBase, probes[i]); err != nil {
				failed, failure = true, firstError(failure, err)
			}
		default:
			number, url, err := openPR(ctx, client, r.Worktree, f.Branch, opts)
			if err != nil {
				fmt.Fprintf(env.Stderr, "bosun pr: %s: %v\n", r.Name, err)
				failed, failure = true, firstError(failure, err)
				continue
			}
			fmt.Fprintf(env.Stdout, "%s: %s\n", r.Name, url)
			// Created and reused PRs log the same event.
			env.Events.Log(events.Event{
				Event: events.PROpened, Slug: f.Slug, Repo: r.Name, Number: number, URL: url,
			})
			recordOpenedPR(dir, f, r.Name, number, url, opts.Title, env.Now())
			// The bar refetches now and polls fast while checks start.
			prstatus.Invalidate(env.Paths.Cache, r.Worktree, f.Branch, env.Now())
		}
	}

	if failed {
		return exitFor(failure)
	}
	return ExitOK
}

// recordOpenedPR notes the opened PR in the task's history, best effort. A
// reused PR keeps the title already recorded, so it does not flap with the
// title bosun would have given a new one.
func recordOpenedPR(dir string, f *task.File, repo string, number int, url, title string, now time.Time) {
	rec, ok := task.RecordedPRFrom(repo, gh.PR{Number: number, URL: url, Title: title, State: gh.StateOpen})
	if !ok {
		return
	}
	_, _ = task.UpdateHistory(dir, f, func(h *task.History) bool {
		if held, ok := h.PR(f.Branch, rec.NameWithOwner, number); ok && held.Title != "" {
			rec.Title = held.Title
		}
		touched := h.Touch(f.Branch, now)
		return h.RecordPR(f.Branch, rec, now) || touched
	})
}

// firstError keeps the error already held, so a later failure never displaces it.
func firstError(held, next error) error {
	if held != nil {
		return held
	}
	return next
}

// labelList renders labels for the dry run's header, naming their absence.
func labelList(labels []string) string {
	if len(labels) == 0 {
		return "none"
	}
	return strings.Join(labels, ", ")
}

// wouldPush reports whether a real run would push this repo: status read and a
// known, non-zero count above base. Probes and the report loop share it.
func wouldPush(s task.RepoState) bool {
	return s.Err == nil && !s.Status.Unknown && s.Status.AheadBase > 0
}

// dryRunProbe is whether a PR already exists, telling "would create" from "would reuse".
type dryRunProbe struct {
	number int
	url    string
	err    error
}

// probeExistingPRs asks gh concurrently about every repo a real run would push;
// skipped repos keep a zero probe.
func probeExistingPRs(ctx context.Context, client gh.Client, repos []task.RepoRef, states []task.RepoState, branch string) []dryRunProbe {
	probes := make([]dryRunProbe, len(repos))
	g, gctx := errgroup.WithContext(ctx)
	for i, r := range repos {
		if !wouldPush(states[i]) {
			continue
		}
		g.Go(func() error {
			probes[i].number, probes[i].url, probes[i].err = client.ExistingPR(gctx, r.Worktree, branch)
			return nil
		})
	}
	_ = g.Wait() // every probe carries its own error
	return probes
}

// reportDryRun says what one repo's real run would do.
func reportDryRun(env Env, r task.RepoRef, f *task.File, ahead int, p dryRunProbe) error {
	if p.err != nil {
		err := fmt.Errorf(existingPRCheckFailed, p.err)
		fmt.Fprintf(env.Stderr, "bosun pr: %s: %v\n", r.Name, err)
		return err
	}
	if p.number != 0 {
		fmt.Fprintf(env.Stdout, "%s: would push %d commit(s) on %s and update pull request %s\n", r.Name, ahead, f.Branch, p.url)
		return nil
	}
	fmt.Fprintf(env.Stdout, "%s: would push %d commit(s) on %s and open a pull request against %s\n", r.Name, ahead, f.Branch, f.Base)
	return nil
}

// existingPRCheckFailed wraps a failed lookup of a branch's open pull request.
const existingPRCheckFailed = "checking for an existing pull request: %w"

// openPR always pushes first, then reuses an open PR if gh has one. A failed
// check is an error, never "none found".
func openPR(ctx context.Context, client gh.Client, dir, branch string, opts gh.CreateOptions) (number int, url string, err error) {
	if err := client.Push(ctx, dir, branch); err != nil {
		return 0, "", fmt.Errorf("pushing: %w", err)
	}

	number, url, err = client.ExistingPR(ctx, dir, branch)
	if err != nil {
		return 0, "", fmt.Errorf(existingPRCheckFailed, err)
	}
	if number != 0 {
		return number, url, nil
	}

	return client.Create(ctx, dir, opts)
}

// prBody reads pr.body_template's file verbatim, or returns "" when unset;
// bosun adds nothing of its own.
func prBody(env Env) (string, error) {
	if env.Cfg.PR.BodyTemplate == "" {
		return "", nil
	}
	data, err := os.ReadFile(env.Cfg.PR.BodyTemplate)
	if err != nil {
		return "", fmt.Errorf("reading pr.body_template: %w", err)
	}
	return string(data), nil
}

// prTitle title-cases a slug: "email-notifications" becomes "Email Notifications".
func prTitle(slug string) string {
	words := strings.Split(slug, "-")
	for i, w := range words {
		if w == "" {
			continue
		}
		words[i] = strings.ToUpper(w[:1]) + w[1:]
	}
	return strings.Join(words, " ")
}
