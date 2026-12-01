package xexec

import (
	"context"
	"regexp"
	"testing"
)

var testVersionPattern = regexp.MustCompile(`^tool (\d+)\.(\d+)`)

// echoRunner answers every call with out.
func echoRunner(out string) Runner {
	return func(context.Context, string, string, ...string) ([]byte, error) {
		return []byte(out), nil
	}
}

func TestVersionReadsMajorMinor(t *testing.T) {
	major, minor, err := Version(context.Background(), echoRunner("tool 3.14b\n"), testVersionPattern, "tool", "-V")
	if err != nil || major != 3 || minor != 14 {
		t.Errorf("Version = %d.%d, %v, want 3.14, nil", major, minor, err)
	}
}

func TestVersionNamesTheCommandInItsError(t *testing.T) {
	_, _, err := Version(context.Background(), echoRunner("garbage\n"), testVersionPattern, "tool", "-V")
	if want := `unexpected tool -V output: "garbage\n"`; err == nil || err.Error() != want {
		t.Errorf("Version err = %v, want %s", err, want)
	}
}
