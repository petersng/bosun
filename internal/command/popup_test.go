package command

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

// The close prompt returns on enter, a closed terminal and no stdin.
func TestPromptCloseAsksAndReturns(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stdin io.Reader
	}{
		{"enter", strings.NewReader("\nleft over")},
		{"eof", strings.NewReader("")},
		{"nil stdin", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			PromptClose(&out, tc.stdin)
			if out.String() != "press enter to close\n" {
				t.Errorf("output = %q, want the close prompt", out.String())
			}
		})
	}
}
