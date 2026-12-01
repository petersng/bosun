package xexec

import (
	"context"
	"time"
)

// PollUntil runs check every interval until it reports true, it fails, timeout
// elapses, or ctx ends. check runs once first, so a zero timeout still gets one look.
func PollUntil(ctx context.Context, timeout, interval time.Duration, check func() (bool, error)) (bool, error) {
	deadline := time.Now().Add(timeout)
	for {
		switch ok, err := check(); {
		case err != nil:
			return false, err
		case ok:
			return true, nil
		case time.Now().After(deadline):
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(interval):
		}
	}
}
