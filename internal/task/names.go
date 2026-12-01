package task

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/tmux"
)

// SlugPattern is what a task name may contain. Dots are excluded because
// tmux reads them as pane separators in session targets.
var SlugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// MaxSlugLen bounds a slug so paths and session names stay manageable.
const MaxSlugLen = 64

// SlugRule states SlugPattern in prose for refusal messages.
var SlugRule = fmt.Sprintf(
	"a slug may contain a-z, 0-9, hyphen and underscore, must start with a letter or digit, and is at most %d characters",
	MaxSlugLen)

// ValidateSlug refuses a slug that is not a plain task name when minting one.
// TaskDir is looser, since Reconcile lists names this refuses.
func ValidateSlug(slug string) error {
	if !SlugPattern.MatchString(slug) || len(slug) > MaxSlugLen {
		return fmt.Errorf("%w: %q: %s", ErrInvalidSlug, slug, SlugRule)
	}
	return nil
}

// MaxNameLen bounds a display name to what a list column can show.
const MaxNameLen = 40

// NameRule states the display name's rule in prose for refusal messages.
var NameRule = fmt.Sprintf(
	"a name may hold any printable characters, including spaces, and is at most %d characters",
	MaxNameLen)

// CleanName trims a typed display name and refuses control characters or a
// length past MaxNameLen. Callers store the trimmed result; safeName repairs
// a name already on disk.
func CleanName(name string) (string, error) {
	clean := strings.TrimSpace(name)
	if utf8.RuneCountInString(clean) > MaxNameLen {
		return "", fmt.Errorf("%w: %s", ErrInvalidName, NameRule)
	}
	for _, r := range clean {
		if !unicode.IsPrint(r) {
			return "", fmt.Errorf("%w: %q is not printable: %s", ErrInvalidName, r, NameRule)
		}
	}
	return clean, nil
}

// safeName drops whatever CleanName would refuse from a name read off disk,
// repairing rather than refusing so the task stays listable and no control
// character reaches a row or the statusline.
func safeName(name string) string {
	clean := strings.TrimSpace(paths.DropUnprintable(name))
	if runes := []rune(clean); len(runes) > MaxNameLen {
		return string(runes[:MaxNameLen])
	}
	return clean
}

// SlugFromSession strips bosun's session prefix, so an orphan can be removed
// by its session name as well as its slug.
func SlugFromSession(name string) string {
	return strings.TrimPrefix(name, SessionName(""))
}

// AgentSlug returns the slug of a task's agent session name, and false for
// any other name, a task shell's included.
func AgentSlug(session string) (slug string, ok bool) {
	slug, ok = strings.CutPrefix(session, tmux.SessionPrefix)
	if !ok || slug == "" || strings.Contains(slug, "/") {
		return "", false
	}
	return slug, true
}

// ShellSlug returns the slug inside a task shell's session name, and false
// for any other name, including one with a slash inside the slug part.
func ShellSlug(session string) (slug string, ok bool) {
	rest, ok := strings.CutPrefix(session, tmux.SessionPrefix)
	if !ok {
		return "", false
	}
	slug, ok = strings.CutSuffix(rest, tmux.ShellSuffix)
	if !ok || slug == "" || strings.Contains(slug, "/") {
		return "", false
	}
	return slug, true
}

// SessionName returns the tmux session name for a task's slug.
func SessionName(slug string) string { return tmux.SessionPrefix + slug }

// ShellSessionName returns the tmux session name of a task's shell, derived
// from the agent's so the popup binding needs no call into bosun.
func ShellSessionName(slug string) string { return SessionName(slug) + tmux.ShellSuffix }
