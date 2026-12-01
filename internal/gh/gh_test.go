package gh

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/testutil"
	"github.com/petersng/bosun/internal/xexec"
)

// recordedCall is one call a recordingRunner captured.
type recordedCall struct {
	dir  string
	name string
	args []string
}

// recordingRunner appends every call to calls before delegating to underlying.
func recordingRunner(underlying xexec.Runner, calls *[]recordedCall) xexec.Runner {
	return func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		*calls = append(*calls, recordedCall{dir: dir, name: name, args: append([]string{}, args...)})
		return underlying(ctx, dir, name, args...)
	}
}

func TestExistingPRReturnsNumberAndURLFromNonEmptyList(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/repo", Line: "gh pr list --head you/email --json number,url"}: {Stdout: `[{"number":42,"url":"https://github.com/o/r/pull/42"}]`},
	})
	c := Client{Runner: r}

	number, url, err := c.ExistingPR(context.Background(), "/repo", "you/email")
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if number != 42 || url != "https://github.com/o/r/pull/42" {
		t.Errorf("number = %d, url = %q", number, url)
	}
}

func TestExistingPREmptyListIsNotAnExistingPR(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/repo", Line: "gh pr list --head you/email --json number,url"}: {Stdout: `[]`},
	})
	c := Client{Runner: r}

	number, url, err := c.ExistingPR(context.Background(), "/repo", "you/email")
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if number != 0 || url != "" {
		t.Errorf("number = %d, url = %q, want zero values", number, url)
	}
}

// A failed PR lookup is distinct from an empty list, so a duplicate PR is never opened.
func TestExistingPRFailureIsDistinctFromEmptyList(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/repo", Line: "gh pr list --head you/email --json number,url"}: {Err: &xexec.ExitError{Code: 1, Stderr: "not a git repository"}},
	})
	c := Client{Runner: r}

	number, url, err := c.ExistingPR(context.Background(), "/repo", "you/email")
	if err == nil {
		t.Fatal("err = nil, want the gh failure surfaced")
	}
	if number != 0 || url != "" {
		t.Errorf("number = %d, url = %q, want zero values alongside the error", number, url)
	}
}

// Push runs git push -u -- origin <branch> with no force flag.
func TestPushNeverForces(t *testing.T) {
	var calls []recordedCall
	r := recordingRunner(testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/repo", Line: "git push -u -- origin you/email"}: {},
	}), &calls)
	c := Client{Runner: r}

	if err := c.Push(context.Background(), "/repo", "you/email"); err != nil {
		t.Fatalf("err = %v", err)
	}
	if len(calls) != 1 {
		t.Fatalf("calls = %v, want exactly one", calls)
	}
	got := calls[0]
	if got.name != "git" || strings.Join(got.args, " ") != "push -u -- origin you/email" {
		t.Fatalf("argv = %q %v, want git push -u -- origin you/email", got.name, got.args)
	}
	for _, a := range got.args {
		if a == "-f" || a == "--force" || a == "--force-with-lease" {
			t.Fatalf("argv %v contains a force flag %q", got.args, a)
		}
	}
}

func TestPushPropagatesARejectedPush(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/repo", Line: "git push -u -- origin you/email"}: {Err: &xexec.ExitError{Code: 1, Stderr: "! [rejected] non-fast-forward"}},
	})
	c := Client{Runner: r}

	if err := c.Push(context.Background(), "/repo", "you/email"); err == nil {
		t.Fatal("err = nil, want the rejection surfaced")
	}
}

// Create sends title, body, base, head and labels in order, and parses the number from the
// URL.
func TestCreateSendsTitleBodyBaseHeadAndLabelsInOrder(t *testing.T) {
	var calls []recordedCall
	r := recordingRunner(testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/repo", Line: "gh pr create --title Email Notifications --body a body --base main --head you/email --label ready-for-review --label needs-review"}: {
			Stdout: "https://github.com/o/r/pull/7\n",
		},
	}), &calls)
	c := Client{Runner: r}

	number, url, err := c.Create(context.Background(), "/repo", CreateOptions{
		Title: "Email Notifications", Body: "a body", Base: "main", Head: "you/email",
		Labels: []string{"ready-for-review", "needs-review"},
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if number != 7 || url != "https://github.com/o/r/pull/7" {
		t.Errorf("number = %d, url = %q", number, url)
	}
	if len(calls) != 1 {
		t.Fatalf("calls = %v, want exactly one", calls)
	}
	for _, a := range calls[0].args {
		if a == "--draft" {
			t.Error("argv contains --draft, want it absent when Draft is false")
		}
	}
}

func TestCreateAddsDraftFlagWhenRequested(t *testing.T) {
	var calls []recordedCall
	r := recordingRunner(testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/repo", Line: "gh pr create --title T --body B --base main --head you/email --draft"}: {
			Stdout: "https://github.com/o/r/pull/9\n",
		},
	}), &calls)
	c := Client{Runner: r}

	if _, _, err := c.Create(context.Background(), "/repo", CreateOptions{
		Title: "T", Body: "B", Base: "main", Head: "you/email", Draft: true,
	}); err != nil {
		t.Fatalf("err = %v", err)
	}
	found := false
	for _, a := range calls[0].args {
		if a == "--draft" {
			found = true
		}
	}
	if !found {
		t.Errorf("argv = %v, want --draft present", calls[0].args)
	}
}

func TestCreatePropagatesGhFailure(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/repo", Line: "gh pr create --title T --body B --base main --head you/email"}: {
			Err: &xexec.ExitError{Code: 1, Stderr: "pull request create failed"},
		},
	})
	c := Client{Runner: r}

	if _, _, err := c.Create(context.Background(), "/repo", CreateOptions{
		Title: "T", Body: "B", Base: "main", Head: "you/email",
	}); err == nil {
		t.Fatal("err = nil, want the gh failure surfaced")
	}
}

// Refs beginning with a dash never reach gh, including refs passed as gh flag values.
func TestRefsBeginningWithADashNeverReachGh(t *testing.T) {
	const evil = "--upload-pack=touch /tmp/bosun-pwn;false"
	var calls []recordedCall
	c := Client{Runner: recordingRunner(testutil.FakeRunner(nil), &calls)}

	if _, _, err := c.ExistingPR(context.Background(), "/repo", evil); !errors.Is(err, git.ErrInvalidRef) {
		t.Errorf("ExistingPR err = %v, want git.ErrInvalidRef", err)
	}
	for _, o := range []CreateOptions{{Base: evil, Head: "you/email"}, {Base: "main", Head: evil}} {
		if _, _, err := c.Create(context.Background(), "/repo", o); !errors.Is(err, git.ErrInvalidRef) {
			t.Errorf("Create(%+v) err = %v, want git.ErrInvalidRef", o, err)
		}
	}
	if _, err := c.PRStatus(context.Background(), "/repo", evil); !errors.Is(err, git.ErrInvalidRef) {
		t.Errorf("PRStatus err = %v, want git.ErrInvalidRef", err)
	}
	if len(calls) != 0 {
		t.Errorf("gh ran anyway: %v", calls)
	}
}

func TestMergePassesNumberAndMethodWithoutDeletingTheBranch(t *testing.T) {
	for _, method := range []string{"squash", "merge", "rebase"} {
		t.Run(method, func(t *testing.T) {
			var calls []recordedCall
			r := recordingRunner(testutil.FakeRunner(map[testutil.Key]testutil.Result{
				{Dir: "/repo", Line: "gh pr merge 49 --" + method + " --match-head-commit abc123"}: {},
			}), &calls)
			if err := (Client{Runner: r}).Merge(context.Background(), "/repo", 49, method, "abc123"); err != nil {
				t.Fatalf("err = %v", err)
			}
			if len(calls) != 1 {
				t.Fatalf("calls = %+v, want one gh pr merge", calls)
			}
		})
	}
}

func TestMergeRefusesAnUnknownMethod(t *testing.T) {
	var calls []recordedCall
	r := recordingRunner(testutil.FakeRunner(nil), &calls)
	if err := (Client{Runner: r}).Merge(context.Background(), "/repo", 49, "delete-branch", ""); err == nil {
		t.Fatal("err = nil, want the method refused")
	}
	if len(calls) != 0 {
		t.Errorf("calls = %+v, want gh never run", calls)
	}
}

func TestMergePropagatesGhFailure(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/repo", Line: "gh pr merge 49 --squash"}: {Err: &xexec.ExitError{Code: 1, Stderr: "not mergeable"}},
	})
	err := Client{Runner: r}.Merge(context.Background(), "/repo", 49, "squash", "")
	if err == nil || !strings.Contains(err.Error(), "gh pr merge") {
		t.Errorf("err = %v, want the gh pr merge failure", err)
	}
}

func TestReadyMarksThePRReady(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/repo", Line: "gh pr ready 49"}: {},
	})
	if err := (Client{Runner: r}).Ready(context.Background(), "/repo", 49); err != nil {
		t.Fatalf("err = %v", err)
	}
}

func TestReadyPropagatesGhFailure(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Dir: "/repo", Line: "gh pr ready 49"}: {Err: &xexec.ExitError{Code: 1, Stderr: "not a draft"}},
	})
	if err := (Client{Runner: r}).Ready(context.Background(), "/repo", 49); err == nil || !strings.Contains(err.Error(), "gh pr ready") {
		t.Errorf("err = %v, want the gh pr ready failure", err)
	}
}

func TestParsePRURL(t *testing.T) {
	tests := []struct {
		url    string
		repo   string
		number int
		ok     bool
	}{
		{"https://github.com/o/r/pull/42", "o/r", 42, true},
		{"https://github.com/o/r/pull/42#issuecomment-1", "o/r", 42, true},
		{"https://github.com/o/r/pull/42/files", "o/r", 42, true},
		{"https://ghe.example.com/o/r/pull/42", "", 0, false},
		{"https://github.com/o/r/issues/1", "", 0, false},
		{"https://github.com/o/r/pull/abc", "", 0, false},
		{"https://github.com/o/r/pull/42.5", "", 0, false},
		{"see https://github.com/o/r/pull/42", "", 0, false},
	}
	for _, tt := range tests {
		repo, number, ok := ParsePRURL(tt.url)
		if repo != tt.repo || number != tt.number || ok != tt.ok {
			t.Errorf("ParsePRURL(%q) = %q, %d, %t; want %q, %d, %t", tt.url, repo, number, ok, tt.repo, tt.number, tt.ok)
		}
	}
}

func TestFindPRURLsDedupesInOrder(t *testing.T) {
	text := "a https://github.com/o/r/pull/2 b https://github.com/o/r/pull/1/files c https://github.com/o/r/pull/2#x"
	want := []string{"https://github.com/o/r/pull/2", "https://github.com/o/r/pull/1"}
	if diff := cmp.Diff(want, FindPRURLs(text)); diff != "" {
		t.Errorf("FindPRURLs mismatch (-want +got):\n%s", diff)
	}
}

// FindPRURLs must stay linear: 10x the input may take about 10x the time, where
// a quadratic dedupe takes 100x. Relative, since absolute bounds flake under -race.
func TestFindPRURLsLinearOn1MB(t *testing.T) {
	dense := func(size int) string {
		var b strings.Builder
		for i := 0; b.Len() < size; i++ {
			fmt.Fprintf(&b, "https://github.com/a/b/pull/%d ", i)
		}
		return b.String()
	}
	noise := func(size int) string {
		return strings.Repeat("https://github.com/a/", size/len("https://github.com/a/"))
	}
	timed := func(text string) time.Duration {
		best := time.Duration(1<<63 - 1)
		for range 3 {
			start := time.Now()
			FindPRURLs(text)
			best = min(best, time.Since(start))
		}
		return best
	}
	for name, tt := range map[string]struct {
		gen func(int) string
		min int
	}{"noise": {noise, 0}, "distinct URLs": {dense, 20000}} {
		got := FindPRURLs(tt.gen(1 << 20))
		if len(got) < tt.min || (tt.min == 0 && len(got) != 0) {
			t.Errorf("%s: found %d URLs", name, len(got))
		}
		small, large := timed(tt.gen(100<<10)), timed(tt.gen(1<<20))
		if large > 20*small {
			t.Errorf("%s: 1 MB took %v against %v for 100 KB, want linear growth", name, large, small)
		}
	}
}

func TestPRByURLReadsHeadAndTitle(t *testing.T) {
	var argv []string
	out := `{"number":7,"url":"https://github.com/o/r/pull/7","state":"MERGED","title":"Add x","headRefName":"you/x"}`
	pr, head, err := Client{Runner: answer(out, nil, &argv)}.PRByURL(context.Background(), "/repo", "https://github.com/o/r/pull/7")
	if err != nil {
		t.Fatal(err)
	}
	if pr.Number != 7 || pr.Title != "Add x" || pr.State != StateMerged || head != "you/x" {
		t.Errorf("PRByURL = %+v, %q", pr, head)
	}
	if _, _, err := (Client{Runner: answer("", nil, &argv)}).PRByURL(context.Background(), "/repo", "--web"); err == nil {
		t.Error("PRByURL accepted a non-PR URL")
	}
}

func TestNameWithOwnerTrimsOutput(t *testing.T) {
	var argv []string
	got, err := Client{Runner: answer("o/r\n", nil, &argv)}.NameWithOwner(context.Background(), "/repo")
	if err != nil || got != "o/r" {
		t.Errorf("NameWithOwner = %q, %v", got, err)
	}
}
