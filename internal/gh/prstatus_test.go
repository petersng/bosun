package gh

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/petersng/bosun/internal/xexec"
)

// answer is a Runner returning out and err for any call, recording the argv.
func answer(out string, err error, argv *[]string) xexec.Runner {
	return func(_ context.Context, dir, name string, args ...string) ([]byte, error) {
		*argv = append([]string{dir, name}, args...)
		return []byte(out), err
	}
}

const openPRResponse = `{"data":{"repository":{"pullRequests":{"nodes":[{
  "number":695,"url":"https://github.com/o/r/pull/695","state":"OPEN",
  "headRefOid":"abc123","reviewDecision":"CHANGES_REQUESTED","mergeStateStatus":"BLOCKED",
  "reviewThreads":{"nodes":[{"isResolved":false},{"isResolved":true},{"isResolved":false}]},
  "commits":{"nodes":[{"commit":{"statusCheckRollup":{"contexts":{"nodes":[
    {"__typename":"CheckRun","status":"IN_PROGRESS","conclusion":null},
    {"__typename":"CheckRun","status":"COMPLETED","conclusion":"FAILURE"},
    {"__typename":"CheckRun","status":"COMPLETED","conclusion":"SUCCESS"},
    {"__typename":"StatusContext","state":"PENDING"},
    {"__typename":"StatusContext","state":"SUCCESS"}
  ]}}}}]}
}]}}}}`

// PRStatus counts unresolved threads and pending, failed and total checks.
func TestPRStatusCountsThreadsAndChecks(t *testing.T) {
	var argv []string
	c := Client{Runner: answer(openPRResponse, nil, &argv)}

	pr, err := c.PRStatus(context.Background(), "/repo", "you/email")
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	want := PR{
		Number: 695, URL: "https://github.com/o/r/pull/695", State: "OPEN", HeadOID: "abc123",
		ReviewDecision: "CHANGES_REQUESTED", MergeState: "BLOCKED",
		Unresolved: 2, Pending: 2, Failed: 1, Total: 5,
	}
	if diff := cmp.Diff(want, pr); diff != "" {
		t.Errorf("PR (-want +got):\n%s", diff)
	}
	wantArgv := []string{"/repo", "gh", "api", "graphql", "-F", "owner={owner}", "-F", "repo={repo}", "-f", "branch=you/email", "-f"}
	if len(argv) != len(wantArgv)+1 || !cmp.Equal(argv[:len(wantArgv)], wantArgv) || !strings.HasPrefix(argv[len(wantArgv)], "query=") {
		t.Errorf("argv = %q, want %q followed by query=...", argv, wantArgv)
	}
}

// Every failed conclusion counts, from a CheckRun or a StatusContext alike.
func TestPRStatusCountsEveryFailedConclusion(t *testing.T) {
	for _, state := range []string{"FAILURE", "ERROR", "TIMED_OUT", "STARTUP_FAILURE", "ACTION_REQUIRED", "CANCELLED"} {
		for _, node := range []string{
			`{"__typename":"CheckRun","status":"COMPLETED","conclusion":"` + state + `"}`,
			`{"__typename":"StatusContext","state":"` + state + `"}`,
		} {
			out := `{"data":{"repository":{"pullRequests":{"nodes":[{"number":1,"state":"OPEN",
			  "commits":{"nodes":[{"commit":{"statusCheckRollup":{"contexts":{"nodes":[` + node + `]}}}}]}}]}}}}`
			var argv []string
			pr, err := Client{Runner: answer(out, nil, &argv)}.PRStatus(context.Background(), "/repo", "you/email")
			if err != nil || pr.Failed != 1 || pr.Pending != 0 || pr.Total != 1 {
				t.Errorf("%s: PR = %+v, err = %v, want exactly one failed check", node, pr, err)
			}
		}
	}
}

// No PR reads as a zero PR, and a null rollup as no checks.
func TestPRStatusNoPRAndNoChecks(t *testing.T) {
	var argv []string
	pr, err := Client{Runner: answer(`{"data":{"repository":{"pullRequests":{"nodes":[]}}}}`, nil, &argv)}.
		PRStatus(context.Background(), "/repo", "you/email")
	if err != nil || pr != (PR{}) {
		t.Errorf("no PR: got %+v, %v, want a zero PR and nil", pr, err)
	}

	out := `{"data":{"repository":{"pullRequests":{"nodes":[{"number":3,"state":"MERGED",
	  "commits":{"nodes":[{"commit":{"statusCheckRollup":null}}]}}]}}}}`
	pr, err = Client{Runner: answer(out, nil, &argv)}.PRStatus(context.Background(), "/repo", "you/email")
	if err != nil || pr.Number != 3 || pr.Total != 0 {
		t.Errorf("null rollup: got %+v, %v, want PR 3 with no checks", pr, err)
	}
}

// Only gh's two no-remote failures map to ErrNotGitHub.
func TestPRStatusNamesAMissingGitHubRemote(t *testing.T) {
	for _, stderr := range []string{
		`error parsing "owner" value: no git remotes found`,
		`error parsing "owner" value: none of the git remotes configured for this repository point to a known GitHub host. To tell gh about a new GitHub host, please use ` + "`gh auth login`",
	} {
		var argv []string
		_, err := Client{Runner: answer("", &xexec.ExitError{Code: 1, Stderr: stderr}, &argv)}.
			PRStatus(context.Background(), "/repo", "you/email")
		if !errors.Is(err, ErrNotGitHub) {
			t.Errorf("stderr %q: err = %v, want ErrNotGitHub", stderr, err)
		}
	}

	var argv []string
	_, err := Client{Runner: answer("", &xexec.ExitError{Code: 1, Stderr: "HTTP 401: Bad credentials"}, &argv)}.
		PRStatus(context.Background(), "/repo", "you/email")
	if err == nil || errors.Is(err, ErrNotGitHub) {
		t.Errorf("auth failure: err = %v, want a real error, not ErrNotGitHub", err)
	}
}

func TestPRStatusReadsTitle(t *testing.T) {
	var argv []string
	out := strings.Replace(openPRResponse, `"number":695,`, `"number":695,"title":"Add email",`, 1)
	pr, err := Client{Runner: answer(out, nil, &argv)}.PRStatus(context.Background(), "/repo", "you/email")
	if err != nil {
		t.Fatal(err)
	}
	if pr.Title != "Add email" {
		t.Errorf("Title = %q, want Add email", pr.Title)
	}
	if !strings.Contains(strings.Join(argv, " "), " title ") {
		t.Errorf("query does not ask for title: %v", argv)
	}
}

func TestBranchPRsAliasesEachBranch(t *testing.T) {
	var argv []string
	out := `{"data":{"repository":{
	  "b0":{"nodes":[]},
	  "b1":{"nodes":[{"number":3,"url":"https://github.com/o/r/pull/3","state":"MERGED","title":"One","headRefOid":"abc"}]}}}}`
	prs, err := Client{Runner: answer(out, nil, &argv)}.BranchPRs(context.Background(), "/repo", []string{"you/a", "you/b"})
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(argv, " ")
	for _, want := range []string{
		"b0:pullRequests(headRefName:$b0,", "title headRefOid}", "b1:pullRequests(headRefName:$b1,",
		"-f b0=you/a ", "-f b1=you/b ",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("argv missing %q: %s", want, line)
		}
	}
	if len(prs) != 1 || prs["you/b"].Number != 3 || prs["you/b"].Title != "One" || prs["you/b"].State != StateMerged || prs["you/b"].HeadOID != "abc" {
		t.Errorf("BranchPRs = %+v, want only you/b mapped", prs)
	}
	if _, err := (Client{Runner: answer("", nil, &argv)}).BranchPRs(context.Background(), "/repo", []string{"-bad"}); err == nil {
		t.Error("BranchPRs accepted an invalid ref")
	}
}
