package render

import (
	"strings"
	"testing"

	"github.com/petersng/bosun/internal/gh"
	"github.com/petersng/bosun/internal/prstatus"
)

// PRLinkLine hides a stale PR like the bar does, such as a merged PR on a reused branch name.
func TestPRLinkLineHidesAStalePRLikeTheBarDoes(t *testing.T) {
	stale := prstatus.Repo{Name: "backend", Head: "bbb", PR: gh.PR{
		Number: 695, URL: "https://github.com/petersng/bosun/pull/695",
		State: "MERGED", HeadOID: "aaa",
	}}
	bar := barWith(stale)

	if got := PRBar(bar, ANSIBar(false)); strings.Contains(got, "695") {
		t.Errorf("the bar shows a stale PR: %q", got)
	}
	if got := PRLinkLine(bar); strings.Contains(got, "pull/695") {
		t.Errorf("the message line offers a stale PR's URL: %q", got)
	}
	if got := PRLinkLine(bar); !strings.Contains(got, "no pull request yet") {
		t.Errorf("message line = %q, want it to say there is none", got)
	}
}
