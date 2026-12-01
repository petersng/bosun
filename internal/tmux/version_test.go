package tmux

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
		"release":           {"tmux 3.4\n", 3, 4},
		"patch letter":      {"tmux 3.3a\n", 3, 3},
		"release candidate": {"tmux 3.5-rc\n", 3, 5},
		"main branch build": {"tmux next-3.6\n", 3, 6},
		"two digit minor":   {"tmux 3.10\n", 3, 10},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
				{Line: "tmux -V"}: {Stdout: c.out},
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

func TestVersionRejectsUnparsableOutput(t *testing.T) {
	for _, out := range []string{"tmux master\n", "not tmux at all\n", ""} {
		r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
			{Line: "tmux -V"}: {Stdout: out},
		})
		if _, _, err := Version(ctx(t), r); err == nil {
			t.Errorf("Version(%q): want an error, got nil", out)
		}
	}
}

func TestVersionPropagatesRunnerError(t *testing.T) {
	wantErr := errors.New("boom")
	r := testutil.FakeRunner(map[testutil.Key]testutil.Result{
		{Line: "tmux -V"}: {Err: wantErr},
	})
	if _, _, err := Version(ctx(t), r); !errors.Is(err, wantErr) {
		t.Errorf("Version err = %v, want %v", err, wantErr)
	}
}

func TestVersionAgainstRealTmux(t *testing.T) {
	testutil.RequireTmux(t)
	major, minor, err := Version(ctx(t), testutil.GitRunner())
	if err != nil {
		t.Fatalf("Version: %v", err)
	}
	if major < 1 {
		t.Errorf("Version = %d.%d, want a plausible major version", major, minor)
	}
}
