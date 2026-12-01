package xexec

import (
	"regexp"
	"strings"
)

// shellSafeWord matches a word every POSIX shell and zsh read back unchanged.
// It excludes "=" and "~", which zsh and sh expand at the start of a word.
var shellSafeWord = regexp.MustCompile(`^[A-Za-z0-9_@%+,./:-]+$`)

// ShellQuote single-quotes s so a POSIX shell reads it back as one word.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ShellJoin renders argv as one pasteable shell line, quoting only words that need it.
func ShellJoin(argv []string) string {
	words := make([]string, len(argv))
	for i, a := range argv {
		if shellSafeWord.MatchString(a) {
			words[i] = a
		} else {
			words[i] = ShellQuote(a)
		}
	}
	return strings.Join(words, " ")
}

// QuoteWords renders argv as one shell command line with every word single-quoted,
// so the text never depends on which words are safe.
func QuoteWords(argv ...string) string {
	words := make([]string, len(argv))
	for i, w := range argv {
		words[i] = ShellQuote(w)
	}
	return strings.Join(words, " ")
}
