package autoname

import (
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/task"
)

func fixedClock(t time.Time) func() time.Time {
	return func() time.Time { return t }
}

// Every word pair across the whole word lists, not a sample, matches the slug pattern and max
// length.
func TestBuildEveryWordPairMatchesSlugPatternAndMaxLen(t *testing.T) {
	now := fixedClock(time.Date(2026, 9, 12, 11, 12, 0, 0, time.UTC))
	workspaces := []string{
		"", "a", "acme", "acme-api", "My.Repo Name!!",
		strings.Repeat("workspace-name-", 6) + "tail",
	}
	for _, adjective := range adjectives {
		for _, noun := range nouns {
			for _, ws := range workspaces {
				got := build(now, adjective, noun, ws)
				if !task.SlugPattern.MatchString(got) {
					t.Fatalf("build(%q, %q, %q) = %q, does not match SlugPattern", adjective, noun, ws, got)
				}
				if len(got) > task.MaxSlugLen {
					t.Fatalf("build(%q, %q, %q) = %q, len %d exceeds MaxSlugLen %d", adjective, noun, ws, got, len(got), task.MaxSlugLen)
				}
				if strings.HasPrefix(got, "-") || strings.HasSuffix(got, "-") {
					t.Fatalf("build(%q, %q, %q) = %q, must not begin or end with a hyphen", adjective, noun, ws, got)
				}
			}
		}
	}
}

func TestGenerateExactStringForASeededSource(t *testing.T) {
	now := fixedClock(time.Date(2026, 9, 12, 11, 12, 0, 0, time.UTC))
	got := Generate(now, rand.New(rand.NewPCG(1, 1)), "acme")
	const want = "acme-amber-falcon-0912"
	if got != want {
		t.Fatalf("Generate = %q, want %q", got, want)
	}
}

// A generator prefixes the workspace and dates by its clock.
func TestNewGeneratorBuildsWorkspaceSlugs(t *testing.T) {
	generate := NewGenerator(fixedClock(time.Date(2026, 9, 12, 11, 12, 0, 0, time.UTC)))
	got := generate("acme")
	if !strings.HasPrefix(got, "acme-") || !strings.HasSuffix(got, "-0912") {
		t.Errorf("generate(%q) = %q, want acme-<adjective>-<noun>-0912", "acme", got)
	}
}

// 20:00 at UTC-7 is already the next day in UTC, so a stray .UTC() fails the date check.
func TestGenerateDateIsMonthDayFromLocalClock(t *testing.T) {
	loc := time.FixedZone("TEST", -7*3600)
	clock := time.Date(2026, 9, 12, 20, 0, 0, 0, loc)
	now := fixedClock(clock)

	got := Generate(now, rand.New(rand.NewPCG(3, 4)), "")

	parts := strings.Split(got, "-")
	date := parts[len(parts)-1]
	const want = "0912"
	if date != want {
		t.Fatalf("date segment = %q, want the clock's own local month and day %q", date, want)
	}
	if !regexp.MustCompile(`^\d{4}$`).MatchString(date) {
		t.Fatalf("date segment = %q, want exactly four digits", date)
	}
}

func TestGenerateDiffersWithDifferentRandomness(t *testing.T) {
	now := fixedClock(time.Date(2026, 9, 12, 11, 12, 0, 0, time.UTC))
	a := Generate(now, rand.New(rand.NewPCG(1, 1)), "")
	b := Generate(now, rand.New(rand.NewPCG(9, 42)), "")
	if a == b {
		t.Fatalf("two generations with different randomness both produced %q", a)
	}
}

func TestNormalizeWorkspace(t *testing.T) {
	cases := map[string]string{
		"My.Repo Name!!":     "my-repo-name",
		"acme-api":           "acme-api",
		"acme_api":           "acme-api",
		"  acme  ":           "acme",
		"--acme--":           "acme",
		"ACME":               "acme",
		"café ünïcode":       "caf-n-code",
		"...":                "",
		"___":                "",
		"":                   "",
		"🚀🚀":                 "",
		"-leading-and-both-": "leading-and-both",
	}
	for in, want := range cases {
		if got := normalizeWorkspace(in); got != want {
			t.Errorf("normalizeWorkspace(%q) = %q, want %q", in, got, want)
		}
	}
}

// normalizeWorkspace matches its regexp definition on any input.
func FuzzNormalizeWorkspaceMatchesTheRegexp(f *testing.F) {
	unsupportedRun := regexp.MustCompile(`[^a-z0-9]+`)
	for _, seed := range []string{"Acme.API", "café ünïcode", "-a--b-", "🚀x🚀", "\xff\xfeA", "İstanbul", "K"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, in string) {
		want := strings.Trim(unsupportedRun.ReplaceAllString(strings.ToLower(in), "-"), "-")
		if got := normalizeWorkspace(in); got != want {
			t.Errorf("normalizeWorkspace(%q) = %q, want %q", in, got, want)
		}
	})
}

func TestGenerateWorkspaceThatNormalizesToEmptyStaysValid(t *testing.T) {
	now := fixedClock(time.Date(2026, 9, 12, 11, 12, 0, 0, time.UTC))
	got := Generate(now, rand.New(rand.NewPCG(1, 1)), "!!!___...")
	if !task.SlugPattern.MatchString(got) {
		t.Fatalf("Generate = %q, does not match SlugPattern", got)
	}
	if strings.Contains(got, "!") || strings.HasPrefix(got, "-") {
		t.Fatalf("Generate = %q, want the unusable workspace dropped cleanly", got)
	}
}

func TestGenerateNormalizesADiscoveredRepoName(t *testing.T) {
	now := fixedClock(time.Date(2026, 9, 12, 11, 12, 0, 0, time.UTC))
	got := Generate(now, rand.New(rand.NewPCG(1, 1)), "My.App")
	if !task.SlugPattern.MatchString(got) {
		t.Fatalf("Generate = %q, does not match SlugPattern", got)
	}
	if !strings.HasPrefix(got, "my-app-") {
		t.Errorf("Generate = %q, want it to start with the normalized workspace my-app-", got)
	}
}

func TestGenerateTruncatesLongWorkspaceOnHyphenBoundary(t *testing.T) {
	workspace := strings.Repeat("workspace-name-", 6) + "tail"
	clock := time.Date(2026, 9, 12, 11, 12, 0, 0, time.UTC)
	now := fixedClock(clock)

	got := Generate(now, rand.New(rand.NewPCG(7, 9)), workspace)

	if len(got) > task.MaxSlugLen {
		t.Fatalf("len(%q) = %d, want <= %d", got, len(got), task.MaxSlugLen)
	}
	if !task.SlugPattern.MatchString(got) {
		t.Fatalf("%q does not match SlugPattern", got)
	}

	parts := strings.Split(got, "-")
	if len(parts) < 3 {
		t.Fatalf("slug %q has too few segments", got)
	}
	date := parts[len(parts)-1]
	noun := parts[len(parts)-2]
	adjective := parts[len(parts)-3]
	if date != clock.Format(dateLayout) {
		t.Errorf("date = %q, want %q", date, clock.Format(dateLayout))
	}
	if !slices.Contains(adjectives, adjective) {
		t.Errorf("adjective %q not in the word list", adjective)
	}
	if !slices.Contains(nouns, noun) {
		t.Errorf("noun %q not in the word list", noun)
	}

	suffix := adjective + "-" + noun + "-" + date
	prefix, cut := strings.CutSuffix(got, "-"+suffix)
	if !cut {
		t.Fatalf("slug %q does not end with its own word pair and date %q", got, suffix)
	}
	normalized := normalizeWorkspace(workspace)
	if prefix == normalized {
		t.Fatalf("workspace %q was not actually truncated", normalized)
	}
	if !strings.HasPrefix(normalized, prefix) {
		t.Fatalf("prefix %q is not a prefix of the normalized workspace %q", prefix, normalized)
	}
	if normalized[len(prefix)] != '-' {
		t.Errorf("prefix %q was not cut on a hyphen boundary in %q", prefix, normalized)
	}
	if strings.HasPrefix(prefix, "-") || strings.HasSuffix(prefix, "-") {
		t.Errorf("prefix %q must not begin or end with a hyphen", prefix)
	}
}

// A budget of zero or less, which real word lists never reach, drops the prefix.
func TestFitPrefixDropsWhenNoRoomLeft(t *testing.T) {
	if got := fitPrefix("workspace", task.MaxSlugLen); got != "" {
		t.Errorf("fitPrefix = %q, want empty when the suffix alone fills the budget", got)
	}
}

// Only a prefix Generate would write is cut, even a truncated one.
func TestTrimWorkspace(t *testing.T) {
	long := strings.Repeat("workspace-name-", 6) + "tail"
	truncated := build(fixedClock(time.Date(2026, 9, 12, 0, 0, 0, 0, time.UTC)), "calm", "otter", long)
	if got := TrimWorkspace(truncated, long); got != "calm-otter-0912" {
		t.Errorf("TrimWorkspace(%q, %q) = %q, want the truncated prefix cut too", truncated, long, got)
	}

	cases := []struct{ slug, workspace, want string }{
		{"acme-happy-panda-0915", "acme", "happy-panda-0915"},
		{"my-app-calm-otter-0912", "My.App", "calm-otter-0912"},
		{"fix-timeout", "acme", "fix-timeout"},
		{"acmex-calm-otter-0912", "acme", "acmex-calm-otter-0912"},
		{"acme", "acme", "acme"},
		{"calm-otter-0912", "", "calm-otter-0912"},
		{"calm-otter-0912", "!!!", "calm-otter-0912"},
	}
	for _, c := range cases {
		if got := TrimWorkspace(c.slug, c.workspace); got != c.want {
			t.Errorf("TrimWorkspace(%q, %q) = %q, want %q", c.slug, c.workspace, got, c.want)
		}
	}
}

// A budget at or just past a hyphen cuts back to the last whole word.
func TestFitPrefixHyphenBoundaries(t *testing.T) {
	// "aaaaa-bbbbb-ccccc": hyphens sit at index 5 and 11.
	const prefix = "aaaaa-bbbbb-ccccc"
	suffixLenFor := func(budget int) int { return task.MaxSlugLen - budget - 1 }

	cases := []struct {
		name   string
		budget int
		want   string
	}{
		{"budget stops exactly at the first hyphen", 5, "aaaaa"},
		{"budget lands one past the first hyphen", 6, "aaaaa"},
		{"budget lands two past the first hyphen, mid-word", 7, "aaaaa"},
		{"budget stops exactly at the second hyphen", 11, "aaaaa-bbbbb"},
		{"budget lands one past the second hyphen", 12, "aaaaa-bbbbb"},
	}
	for _, c := range cases {
		got := fitPrefix(prefix, suffixLenFor(c.budget))
		if got != c.want {
			t.Errorf("%s: fitPrefix(budget=%d) = %q, want %q", c.name, c.budget, got, c.want)
		}
	}
}
