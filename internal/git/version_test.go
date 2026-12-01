package git

import (
	"errors"
	"testing"

	"github.com/petersng/bosun/internal/testutil"
)

func TestVersionParsesMajorMinor(t *testing.T) {
	cases := map[string]struct {
		out          string
		major, minor int
	}{
		"linux": {"git version 2.43.0\n", 2, 43},
		"macOS": {"git version 2.39.3 (Apple Git-145)\n", 2, 39},
		"old":   {"git version 1.9.1\n", 1, 9},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
				{Line: "git --version"}: {Stdout: c.out},
			})
			major, minor, err := Version(ctx(t), r)
			if err != nil {
				t.Fatalf("Version: %v", err)
			}
			if major != c.major || minor != c.minor {
				t.Errorf("Version = %d.%d, want %d.%d", major, minor, c.major, c.minor)
			}
		})
	}
}

// Garbled output errors rather than reading as version 0.0.
func TestVersionRejectsUnparsableOutput(t *testing.T) {
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Line: "git --version"}: {Stdout: "not git at all\n"},
	})
	if _, _, err := Version(ctx(t), r); err == nil {
		t.Fatal("Version: want error for unparsable output, got nil")
	}
}

func TestVersionPropagatesRunnerError(t *testing.T) {
	wantErr := errors.New("boom")
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Line: "git --version"}: {Err: wantErr},
	})
	if _, _, err := Version(ctx(t), r); !errors.Is(err, wantErr) {
		t.Errorf("Version err = %v, want %v", err, wantErr)
	}
}

// The parser matches the real binary's output, not just made-up shapes.
func TestVersionAgainstRealGit(t *testing.T) {
	r := realRunner(t)
	major, minor, err := Version(ctx(t), r)
	if err != nil {
		t.Fatalf("Version: %v", err)
	}
	if major < 1 {
		t.Errorf("Version = %d.%d, want a plausible major version", major, minor)
	}
}
