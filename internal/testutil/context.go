package testutil

import (
	"context"
	"testing"
	"time"
)

// contextTimeout bounds a test's context so a hang fails that test, not the suite.
const contextTimeout = 30 * time.Second

// Context returns a context bounded by contextTimeout, canceled when t ends.
func Context(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(context.Background(), contextTimeout)
	t.Cleanup(cancel)
	return c
}
