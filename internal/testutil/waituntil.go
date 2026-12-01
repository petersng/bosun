package testutil

import (
	"context"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/xexec"
)

const waitPollInterval = 20 * time.Millisecond

// WaitUntil polls cond until true, failing the test with msg after timeout.
// It ignores t.Context, which is cancelled before Cleanup funcs run.
func WaitUntil(t *testing.T, timeout time.Duration, msg string, cond func() bool) {
	t.Helper()
	ok, _ := xexec.PollUntil(context.Background(), timeout, waitPollInterval, func() (bool, error) { return cond(), nil })
	if !ok {
		t.Fatal(msg)
	}
}
