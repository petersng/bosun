package gh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/petersng/bosun/internal/git"
	"github.com/petersng/bosun/internal/xexec"
)

// ErrNotGitHub is PRStatus's answer for a repo with no GitHub remote: nothing
// to show, rather than a failure worth a warning.
var ErrNotGitHub = errors.New("no GitHub remote")

// PRState is a pull request's GitHub state.
type PRState string

// The PRState values the PR bar reads.
const (
	StateOpen   PRState = "OPEN"
	StateMerged PRState = "MERGED"
	StateClosed PRState = "CLOSED"
)

// ReviewDecision is a pull request's GitHub review decision.
type ReviewDecision string

// The ReviewDecision values the PR bar reads.
const (
	ReviewApproved         ReviewDecision = "APPROVED"
	ReviewChangesRequested ReviewDecision = "CHANGES_REQUESTED"
)

// MergeState is a pull request's GitHub mergeStateStatus.
type MergeState string

// The MergeState values the PR bar reads.
const (
	MergeClean   MergeState = "CLEAN"
	MergeDirty   MergeState = "DIRTY"
	MergeBehind  MergeState = "BEHIND"
	MergeDraft   MergeState = "DRAFT"
	MergeUnknown MergeState = "UNKNOWN"
)

// PR is one pull request's state as the PR bar shows it. A zero Number means
// the branch has no pull request.
type PR struct {
	Number         int            `json:"number"`
	URL            string         `json:"url"`
	Title          string         `json:"title"`
	State          PRState        `json:"state"`
	HeadOID        string         `json:"head_oid"`
	ReviewDecision ReviewDecision `json:"review_decision"`
	MergeState     MergeState     `json:"merge_state"`
	Unresolved     int            `json:"unresolved"`
	Pending        int            `json:"pending"`
	Failed         int            `json:"failed"`
	Total          int            `json:"total"`
}

// Settled reports whether the PR is merged or closed, so nothing about it is
// left to change.
func (p PR) Settled() bool {
	return p.State == StateMerged || p.State == StateClosed
}

// OwnedBy reports whether the PR belongs to a branch now at head. A merged or
// closed PR whose head is elsewhere is an old PR on a reused branch name.
func (p PR) OwnedBy(head string) bool {
	return !p.Settled() || p.HeadOID == head
}

// prStatusQuery reads the newest PR from branch, its review threads, and the
// last commit's check contexts.
const prStatusQuery = `query($owner:String!,$repo:String!,$branch:String!){
  repository(owner:$owner,name:$repo){
    pullRequests(headRefName:$branch,first:1,orderBy:{field:CREATED_AT,direction:DESC}){
      nodes{ number url title state headRefOid reviewDecision mergeStateStatus
        reviewThreads(first:100){ nodes{ isResolved } }
        commits(last:1){ nodes{ commit{ statusCheckRollup{
          contexts(first:100){ nodes{
            __typename
            ... on CheckRun{ status conclusion }
            ... on StatusContext{ state } } } } } } } } } } }`

// prStatusResponse is the root of gh api graphql's response.
type prStatusResponse struct {
	Data struct {
		Repository struct {
			PullRequests struct {
				Nodes []prNode `json:"nodes"`
			} `json:"pullRequests"`
		} `json:"repository"`
	} `json:"data"`
}

type prNode struct {
	Number           int            `json:"number"`
	URL              string         `json:"url"`
	Title            string         `json:"title"`
	State            PRState        `json:"state"`
	HeadRefOid       string         `json:"headRefOid"`
	ReviewDecision   ReviewDecision `json:"reviewDecision"`
	MergeStateStatus MergeState     `json:"mergeStateStatus"`
	ReviewThreads    struct {
		Nodes []struct {
			IsResolved bool `json:"isResolved"`
		} `json:"nodes"`
	} `json:"reviewThreads"`
	Commits struct {
		Nodes []struct {
			Commit struct {
				StatusCheckRollup *struct {
					Contexts struct {
						Nodes []checkContext `json:"nodes"`
					} `json:"contexts"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
}

// checkContext is a CheckRun (status, conclusion) or a StatusContext (state).
type checkContext struct {
	Typename   string `json:"__typename"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	State      string `json:"state"`
}

// failedStates are the check conclusions and states counted as failed.
var failedStates = map[string]bool{
	"FAILURE": true, "ERROR": true, "TIMED_OUT": true,
	"STARTUP_FAILURE": true, "ACTION_REQUIRED": true, "CANCELLED": true,
}

// pending reports a CheckRun not completed or a StatusContext still pending.
func (c checkContext) pending() bool {
	if c.Typename == "CheckRun" {
		return c.Status != "COMPLETED"
	}
	return c.State == "PENDING" || c.State == "EXPECTED"
}

// failed reports a check whose conclusion, or else state, is in failedStates.
func (c checkContext) failed() bool {
	if c.Conclusion != "" {
		return failedStates[c.Conclusion]
	}
	return failedStates[c.State]
}

// PRStatus reads the newest pull request from branch, resolving the repo from
// dir's remotes.
func (c Client) PRStatus(ctx context.Context, dir, branch string) (PR, error) {
	if err := git.ValidateRef(branch); err != nil {
		return PR{}, err
	}
	out, err := c.run(ctx, dir, "api", "graphql",
		"-F", "owner={owner}", "-F", "repo={repo}", "-f", "branch="+branch, "-f", "query="+prStatusQuery)
	if err != nil {
		if isNotGitHub(err) {
			return PR{}, ErrNotGitHub
		}
		return PR{}, fmt.Errorf("gh api graphql: %w", err)
	}
	var resp prStatusResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		return PR{}, fmt.Errorf("parsing gh api graphql output: %w", err)
	}
	nodes := resp.Data.Repository.PullRequests.Nodes
	if len(nodes) == 0 {
		return PR{}, nil
	}
	return nodes[0].pr(), nil
}

// pr converts a prNode to a PR, counting unresolved threads and checks.
func (n prNode) pr() PR {
	pr := PR{
		Number: n.Number, URL: n.URL, Title: n.Title, State: n.State, HeadOID: n.HeadRefOid,
		ReviewDecision: n.ReviewDecision, MergeState: n.MergeStateStatus,
	}
	for _, t := range n.ReviewThreads.Nodes {
		if !t.IsResolved {
			pr.Unresolved++
		}
	}
	if len(n.Commits.Nodes) == 0 || n.Commits.Nodes[0].Commit.StatusCheckRollup == nil {
		return pr
	}
	for _, check := range n.Commits.Nodes[0].Commit.StatusCheckRollup.Contexts.Nodes {
		pr.Total++
		if check.pending() {
			pr.Pending++
		}
		if check.failed() {
			pr.Failed++
		}
	}
	return pr
}

// isNotGitHub reports whether err is gh failing to resolve {owner} because
// dir has no remote at all or none on a GitHub host.
func isNotGitHub(err error) bool {
	return xexec.StderrContains(err, "no git remotes found", "point to a known GitHub host")
}

// branchPRsResponse is BranchPRs's reply: one alias per branch.
type branchPRsResponse struct {
	Data struct {
		Repository map[string]struct {
			Nodes []prNode `json:"nodes"`
		} `json:"repository"`
	} `json:"data"`
}

// BranchPRs reads the newest pull request of each branch in one query, keyed
// by branch. Branches with no PR are absent.
func (c Client) BranchPRs(ctx context.Context, dir string, branches []string) (map[string]PR, error) {
	if len(branches) == 0 {
		return map[string]PR{}, nil
	}
	params := "$owner:String!,$repo:String!"
	var fields strings.Builder
	args := []string{"api", "graphql", "-F", "owner={owner}", "-F", "repo={repo}"}
	for i, b := range branches {
		if err := git.ValidateRef(b); err != nil {
			return nil, err
		}
		params += fmt.Sprintf(",$b%d:String!", i)
		fmt.Fprintf(&fields, "b%[1]d:pullRequests(headRefName:$b%[1]d,first:1,orderBy:{field:CREATED_AT,direction:DESC}){nodes{number url state title headRefOid}}\n", i)
		args = append(args, "-f", fmt.Sprintf("b%d=%s", i, b))
	}
	query := fmt.Sprintf("query(%s){repository(owner:$owner,name:$repo){\n%s}}", params, fields.String())
	out, err := c.run(ctx, dir, append(args, "-f", "query="+query)...)
	if err != nil {
		if isNotGitHub(err) {
			return nil, ErrNotGitHub
		}
		return nil, fmt.Errorf("gh api graphql: %w", err)
	}
	var resp branchPRsResponse
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("parsing gh api graphql output: %w", err)
	}
	prs := make(map[string]PR)
	for i, b := range branches {
		if nodes := resp.Data.Repository[fmt.Sprintf("b%d", i)].Nodes; len(nodes) > 0 {
			prs[b] = nodes[0].pr()
		}
	}
	return prs, nil
}
