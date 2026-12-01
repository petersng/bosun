package render

import (
	"strings"

	"github.com/petersng/bosun/internal/prstatus"
)

// linked reports whether r has a recorded URL for a PR OwnsPR accepts.
func linked(r prstatus.Repo) bool {
	return r.OwnsPR() && r.PR.URL != ""
}

func linkedRepos(b prstatus.Bar) []prstatus.Repo {
	var out []prstatus.Repo
	for _, r := range b.Repos {
		if linked(r) {
			out = append(out, r)
		}
	}
	return out
}

// noPRText is what the message line says when there is nothing to link to.
func noPRText(branch string) string {
	return strings.TrimSpace("no pull request yet for " + branch)
}

// PRLinkLine is each repo's PR URL on one line for the dashboard's message
// line, with no hyperlink since Truncate would strip the escape and show the
// URL twice.
func PRLinkLine(b prstatus.Bar) string {
	var parts []string
	for _, r := range linkedRepos(b) {
		if b.Labeled {
			parts = append(parts, r.Name+" "+r.PR.URL)
			continue
		}
		parts = append(parts, r.PR.URL)
	}
	if len(parts) == 0 {
		return noPRText(b.Branch)
	}
	return strings.Join(parts, "   ")
}
