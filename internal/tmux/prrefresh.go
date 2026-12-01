package tmux

import "fmt"

// PRRefreshSubcommand is the hidden subcommand the PR refresh key runs.
const PRRefreshSubcommand = "pr-refresh"

// prRefreshMarker is the PR refresh binding's text, paired with taskMarker.
const prRefreshMarker = PRRefreshSubcommand

// prRefreshBinding renders the PR refresh key's conf line: it fetches the
// session's pull requests in the background, then redraws the status line,
// which reruns the bar against the fresh cache. tmux reruns a job at most once a
// second, so a fetch faster than that shows at the bar's next interval instead.
// Unquotable argv renders nothing.
func prRefreshBinding(key string, command []string) string {
	words, ok := hookWords(command)
	if !ok {
		return ""
	}
	return fmt.Sprintf(`bind -n %s if -F '%s' { display-message "bosun: refreshing pull requests" ; if-shell -b '%s #{q:session_name} >/dev/null 2>&1' { refresh-client -S } { display-message "bosun: could not refresh pull requests" } }`,
		quoteKey(key), sessionMatch(taskGlob), words)
}
