// Package gh shells out to the GitHub CLI: finding, opening, merging and
// reading the status of pull requests, and pushing the branch behind one.
package gh

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/xexec"
)

// Timeout bounds each gh or git push run, so a hung one never hangs bosun pr.
// The Runner applies it, as xexec.NewTimed, so time queued for a slot is free.
const Timeout = 30 * time.Second

// CreateOptions describes a pull request to open.
type CreateOptions struct {
	Title  string
	Body   string
	Base   string
	Head   string
	Draft  bool
	Labels []string
}

// Client runs gh through Runner, which must bound each run, as
// xexec.NewTimed(n, Timeout) does.
type Client struct {
	Runner xexec.Runner
}

// run runs gh through c.Runner.
func (c Client) run(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return c.Runner(ctx, dir, "gh", args...)
}

// prListEntry is one entry of gh pr list's --json number,url output.
type prListEntry struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
}

// ExistingPR finds an open pull request for branch in the repo at dir. number
// is 0 with a nil error when none exists; an error is never "no PR exists".
func (c Client) ExistingPR(ctx context.Context, dir, branch string) (number int, url string, err error) {
	if err := git.ValidateRef(branch); err != nil {
		return 0, "", err
	}
	out, err := c.run(ctx, dir, "pr", "list", "--head", branch, "--json", "number,url")
	if err != nil {
		return 0, "", fmt.Errorf("gh pr list: %w", err)
	}
	var prs []prListEntry
	if err := json.Unmarshal(out, &prs); err != nil {
		return 0, "", fmt.Errorf("parsing gh pr list output: %w", err)
	}
	if len(prs) == 0 {
		return 0, "", nil
	}
	return prs[0].Number, prs[0].URL, nil
}

// Push pushes branch to origin and sets the upstream, through internal/git so
// its ref checks and environment scrub apply.
func (c Client) Push(ctx context.Context, dir, branch string) error {
	return git.Push(ctx, c.Runner, dir, git.DefaultRemote, branch)
}

// Create opens a pull request and returns its number and URL. gh pr create has
// no --json form, so the number is parsed from the printed URL.
func (c Client) Create(ctx context.Context, dir string, o CreateOptions) (number int, url string, err error) {
	// gh takes refs as flag values, where no "--" can protect them, so a ref
	// beginning with a dash is refused as it is for git.
	if err := git.ValidateRef(o.Base); err != nil {
		return 0, "", err
	}
	if err := git.ValidateRef(o.Head); err != nil {
		return 0, "", err
	}
	args := []string{"pr", "create", "--title", o.Title, "--body", o.Body, "--base", o.Base, "--head", o.Head}
	if o.Draft {
		args = append(args, "--draft")
	}
	for _, l := range o.Labels {
		args = append(args, "--label", l)
	}
	out, err := c.run(ctx, dir, args...)
	if err != nil {
		return 0, "", fmt.Errorf("gh pr create: %w", err)
	}
	url = strings.TrimSpace(string(out))
	number, err = numberFromURL(url)
	if err != nil {
		return 0, "", fmt.Errorf("parsing gh pr create output %q: %w", url, err)
	}
	return number, url, nil
}

// The methods Merge takes, each a `gh pr merge` flag name.
const (
	MergeSquash = "squash"
	MergeMerge  = "merge"
	MergeRebase = "rebase"
)

// MergeMethods lists every method Merge takes, the one set config validates against.
var MergeMethods = []string{MergeSquash, MergeMerge, MergeRebase}

// Merge merges PR number by method (squash, merge or rebase). A non-empty head
// makes GitHub refuse unless the PR's head is still that commit. It never
// deletes the branch, which the task's worktree still has checked out.
func (c Client) Merge(ctx context.Context, dir string, number int, method, head string) error {
	if !slices.Contains(MergeMethods, method) {
		return fmt.Errorf("unknown merge method %q", method)
	}
	args := []string{"pr", "merge", strconv.Itoa(number), "--" + method}
	if head != "" {
		args = append(args, "--match-head-commit", head)
	}
	if _, err := c.run(ctx, dir, args...); err != nil {
		return fmt.Errorf("gh pr merge: %w", err)
	}
	return nil
}

// Ready marks draft pull request number in the repo at dir ready for review.
func (c Client) Ready(ctx context.Context, dir string, number int) error {
	if _, err := c.run(ctx, dir, "pr", "ready", strconv.Itoa(number)); err != nil {
		return fmt.Errorf("gh pr ready: %w", err)
	}
	return nil
}

// numberFromURL reads 42 from "https://github.com/o/r/pull/42".
func numberFromURL(url string) (int, error) {
	i := strings.LastIndex(url, "/")
	if i < 0 || i == len(url)-1 {
		return 0, fmt.Errorf("no pull request number in %q", url)
	}
	return strconv.Atoi(url[i+1:])
}

// prURLPattern matches a github.com pull request URL, capturing owner/repo and
// the number. Every repetition is a flat character class, so matching is linear.
var prURLPattern = regexp.MustCompile(`https://github\.com/([\w.-]+/[\w.-]+)/pull/([0-9]+)\b`)

// ParsePRURL splits https://github.com/<owner>/<repo>/pull/<n>, with an
// optional trailing path, query or fragment, into owner/repo and number.
func ParsePRURL(s string) (nameWithOwner string, number int, ok bool) {
	m := prURLPattern.FindStringSubmatchIndex(s)
	if m == nil || m[0] != 0 {
		return "", 0, false
	}
	if rest := s[m[1]:]; rest != "" && !strings.ContainsRune("/?#", rune(rest[0])) {
		return "", 0, false
	}
	number, err := strconv.Atoi(s[m[4]:m[5]])
	if err != nil {
		return "", 0, false
	}
	return s[m[2]:m[3]], number, true
}

// FindPRURLs returns the distinct pull request URLs in text, in order, each cut
// at the number.
func FindPRURLs(text string) []string {
	var urls []string
	seen := make(map[string]bool)
	for _, u := range prURLPattern.FindAllString(text, -1) {
		if !seen[u] {
			seen[u] = true
			urls = append(urls, u)
		}
	}
	return urls
}

// NameWithOwner is the GitHub owner/repo of the repo at dir.
func (c Client) NameWithOwner(ctx context.Context, dir string) (string, error) {
	out, err := c.run(ctx, dir, "repo", "view", "--json", "nameWithOwner", "-q", ".nameWithOwner")
	if err != nil {
		return "", fmt.Errorf("gh repo view: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// prViewEntry is gh pr view's --json number,url,state,title,headRefName output.
type prViewEntry struct {
	Number      int     `json:"number"`
	URL         string  `json:"url"`
	State       PRState `json:"state"`
	Title       string  `json:"title"`
	HeadRefName string  `json:"headRefName"`
}

// PRByURL reads the pull request at url, which must be a GitHub PR URL, and
// the name of its head branch.
func (c Client) PRByURL(ctx context.Context, dir, url string) (pr PR, head string, err error) {
	if _, _, ok := ParsePRURL(url); !ok {
		return PR{}, "", fmt.Errorf("not a GitHub pull request URL: %q", url)
	}
	out, err := c.run(ctx, dir, "pr", "view", url, "--json", "number,url,state,title,headRefName")
	if err != nil {
		return PR{}, "", fmt.Errorf("gh pr view: %w", err)
	}
	var e prViewEntry
	if err := json.Unmarshal(out, &e); err != nil {
		return PR{}, "", fmt.Errorf("parsing gh pr view output: %w", err)
	}
	return PR{Number: e.Number, URL: e.URL, Title: e.Title, State: e.State}, e.HeadRefName, nil
}
