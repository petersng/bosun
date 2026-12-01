package xexec

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPollUntilStopsOnTheFirstTrue(t *testing.T) {
	calls := 0
	ok, err := PollUntil(context.Background(), time.Second, time.Millisecond, func() (bool, error) {
		calls++
		return calls == 3, nil
	})
	if !ok || err != nil || calls != 3 {
		t.Errorf("PollUntil = %v, %v after %d checks, want true, nil after 3", ok, err, calls)
	}
}

// A zero timeout still gets one look.
func TestPollUntilChecksOnceWithAZeroTimeout(t *testing.T) {
	calls := 0
	ok, err := PollUntil(context.Background(), 0, time.Millisecond, func() (bool, error) {
		calls++
		return false, nil
	})
	if ok || err != nil || calls != 1 {
		t.Errorf("PollUntil = %v, %v after %d checks, want false, nil after 1", ok, err, calls)
	}
}

func TestPollUntilReturnsTheCheckError(t *testing.T) {
	boom := errors.New("boom")
	if ok, err := PollUntil(context.Background(), time.Second, time.Millisecond, func() (bool, error) {
		return false, boom
	}); ok || !errors.Is(err, boom) {
		t.Errorf("PollUntil = %v, %v, want false, %v", ok, err, boom)
	}
}

func TestPollUntilStopsWhenTheContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if ok, err := PollUntil(ctx, time.Minute, time.Minute, func() (bool, error) {
		return false, nil
	}); ok || !errors.Is(err, context.Canceled) {
		t.Errorf("PollUntil = %v, %v, want false, context.Canceled", ok, err)
	}
}
