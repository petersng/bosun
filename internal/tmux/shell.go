package tmux

import (
	"fmt"
	"slices"
	"strings"
)

// hintMillis keeps a hint up long enough to read, unlike tmux's 750ms default.
const hintMillis = "2000"

// WithHint chains a display-message after args, so the hint shows on the client args attaches.
func WithHint(args []string, hint string) []string {
	return slices.Concat(args, []string{";", "display-message", "-d", hintMillis, hint})
}

// taskGlob matches every bosun session, task shells included, so the popup binding
// tests shellGlob first.
const (
	taskGlob  = SessionPrefix + "*"
	shellGlob = SessionPrefix + "*" + ShellSuffix
)

// PopupSize is the shell popup's share of the terminal, as a percentage per dimension.
type PopupSize struct {
	WidthPercent  int
	HeightPercent int

	// FullBelowCols opens the popup full screen on a client narrower than this, where a
	// centered box is too small. Zero keeps the percentages at every width.
	FullBelowCols int
}

// DefaultPopupSize is every popup's default size, leaving a thin frame of the agent
// visible. config's terminal_* defaults come from it.
var DefaultPopupSize = PopupSize{WidthPercent: 90, HeightPercent: 90, FullBelowCols: 100}

// MinPopupPercent and MaxPopupPercent bound each dimension; tmux caps at the
// terminal anyway.
const (
	MinPopupPercent = 10
	MaxPopupPercent = 100
)

// resolve replaces any dimension outside the bounds with the default, so an unset size
// still binds; config rejects bad values earlier. A zero FullBelowCols is kept.
func (s PopupSize) resolve() PopupSize {
	if s.WidthPercent < MinPopupPercent || s.WidthPercent > MaxPopupPercent {
		s.WidthPercent = DefaultPopupSize.WidthPercent
	}
	if s.HeightPercent < MinPopupPercent || s.HeightPercent > MaxPopupPercent {
		s.HeightPercent = DefaultPopupSize.HeightPercent
	}
	return s
}

// closeMode is when tmux closes a popup: closeOnSuccess keeps a failed command's
// output, closeAlways suits a command that already waited for a key.
type closeMode string

const (
	closeOnSuccess closeMode = "-EE"
	closeAlways    closeMode = "-E"
)

// flags size the popup and say when it closes. tmux skips a whole conf over one
// unknown flag, so every flag must exist in tmux 3.2.
func (s PopupSize) flags(close closeMode) string {
	size := s.resolve()
	return fmt.Sprintf("%s -w %d%% -h %d%%", close, size.WidthPercent, size.HeightPercent)
}

// popupCommand opens command full screen or sized by client width when FullBelowCols
// asks. tmux expands no format in -w and -h, so it picks between two whole commands.
func popupCommand(popup PopupSize, close closeMode, command string) string {
	sized := popup.resolve()
	if sized.FullBelowCols <= 0 {
		return openPopup(sized, close, command)
	}
	full := PopupSize{WidthPercent: MaxPopupPercent, HeightPercent: MaxPopupPercent}
	return fmt.Sprintf("if -F '#{e|<:#{client_width},%d}' { %s } { %s }",
		sized.FullBelowCols, openPopup(full, close, command), openPopup(sized, close, command))
}

// openPopup is one display-popup running command. Separate arguments run without
// default-shell, so a fish or nushell user still gets POSIX sh.
func openPopup(size PopupSize, close closeMode, command string) string {
	return "display-popup " + size.flags(close) + " " + command
}

// sessionMatch is a format that is true in a session whose name matches glob.
func sessionMatch(glob string) string {
	return "#{m:" + glob + ",#{session_name}}"
}

// quoteKey single-quotes a key for the conf, where a bare C-\ escapes the next
// character. config never lets a key hold a quote.
func quoteKey(key string) string {
	return "'" + key + "'"
}

// doubleQuoteEscaper escapes what sh acts on inside double quotes, except the $
// the snippet's own variables need.
var doubleQuoteEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`")

// shellWords joins args into one sh command line, escaping each ";" so sh passes it
// to tmux, and double-quoting every other word so sh expands $ but splits nothing.
func shellWords(args []string) string {
	words := slices.Clone(args)
	for i, word := range words {
		if word == ";" {
			words[i] = `\;`
		} else {
			words[i] = `"` + doubleQuoteEscaper.Replace(word) + `"`
		}
	}
	return strings.Join(words, " ")
}
