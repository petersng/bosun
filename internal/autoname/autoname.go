// Package autoname generates a slug for a task created with no name of its
// own: an adjective, a noun, and the month and day, optionally led by the
// workspace so tasks group together in a directory listing.
package autoname

import (
	"math/rand/v2"
	"strings"
	"time"

	"github.com/petersng/bosun/internal/task"
)

// dateLayout renders only the month and day, enough to tell tasks apart at a
// glance. Uniqueness comes from creation retrying a taken name, not the date.
const dateLayout = "0102"

// adjectives and nouns are short, plain words so a slug is easy to say aloud.
var adjectives = []string{
	"brave", "calm", "swift", "quiet", "bold", "bright", "sunny", "happy",
	"clever", "gentle", "sturdy", "mellow", "quick", "tidy", "jolly", "plucky",
	"sleepy", "breezy", "chilly", "dusty", "misty", "rosy", "sandy", "amber",
}

var nouns = []string{
	"robot", "otter", "falcon", "tiger", "panda", "eagle", "rabbit", "beaver",
	"dolphin", "koala", "walrus", "badger", "heron", "orca", "lynx", "moose",
	"raven", "sparrow", "turtle", "wombat", "yak", "zebra", "gecko", "puffin",
}

// Generate returns a slug shaped <workspace->adjective-noun-mmdd, with the
// clock and randomness injected so tests stay deterministic.
func Generate(now func() time.Time, rng *rand.Rand, workspace string) string {
	return build(now, adjectives[rng.IntN(len(adjectives))], nouns[rng.IntN(len(nouns))], workspace)
}

// NewGenerator returns a Generate bound to now and a freshly seeded rng, so
// consecutive calls draw different word pairs.
func NewGenerator(now func() time.Time) func(workspace string) string {
	rng := rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))
	return func(workspace string) string { return Generate(now, rng, workspace) }
}

// build assembles the slug from a word pair, truncating or dropping workspace
// to fit; the word pair and date are never shortened.
func build(now func() time.Time, adjective, noun, workspace string) string {
	suffix := adjective + "-" + noun + "-" + now().Format(dateLayout)
	prefix := fitPrefix(normalizeWorkspace(workspace), len(suffix))
	if prefix == "" {
		return suffix
	}
	return prefix + "-" + suffix
}

// TrimWorkspace returns slug without the workspace prefix Generate leads it
// with, or slug unchanged when it has none. Each hyphen, rightmost first, is
// tried as build's join, against the prefix fitPrefix would have kept there.
func TrimWorkspace(slug, workspace string) string {
	normalized := normalizeWorkspace(workspace)
	for i := strings.LastIndexByte(slug, '-'); i > 0; i = strings.LastIndexByte(slug[:i], '-') {
		if slug[:i] == fitPrefix(normalized, len(slug)-i-1) {
			return slug[i+1:]
		}
	}
	return slug
}

// normalizeWorkspace lowercases workspace and joins its [a-z0-9] runs with hyphens.
func normalizeWorkspace(workspace string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(workspace), notAlnum), "-")
}

func notAlnum(r rune) bool {
	return (r < 'a' || r > 'z') && (r < '0' || r > '9')
}

// fitPrefix truncates prefix, on a hyphen where possible, so prefix-suffix
// fits task.MaxSlugLen; "" when there is no room at all.
func fitPrefix(prefix string, suffixLen int) string {
	if prefix == "" {
		return ""
	}
	budget := task.MaxSlugLen - suffixLen - 1
	if budget <= 0 {
		return ""
	}
	if len(prefix) <= budget {
		return prefix
	}
	cut := prefix[:budget]
	// A hyphen right after the cut means it already ends on a whole word.
	if prefix[budget] == '-' {
		return cut
	}
	if i := strings.LastIndexByte(cut, '-'); i >= 0 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, "-")
}
