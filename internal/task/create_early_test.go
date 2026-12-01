package task

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"
)

// A closed LaunchEarly launches during setup, and setup still finishes and is recorded.
func TestCreateLaunchesEarlyWhileSetupRuns(t *testing.T) {
	d, _ := fixture(t)
	launchedAt := make(chan struct{})
	d.Launch = func(context.Context, *File, string) error {
		close(launchedAt)
		return nil
	}
	d.RunSetup = func(context.Context, string, []string, io.Writer, func(string)) (string, int, error) {
		select {
		case <-launchedAt:
		case <-time.After(5 * time.Second):
			t.Error("setup finished without the agent launching first")
		}
		return "", 0, nil
	}
	early := make(chan struct{})
	close(early)

	var launches []error
	f, err := Create(context.Background(), d, CreateRequest{
		Workspace: "app", Slug: "email", LaunchEarly: early,
		Launched: func(err error) { launches = append(launches, err) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(launches) != 1 || launches[0] != nil {
		t.Errorf("Launched calls = %v, want one nil", launches)
	}
	if f.Setup.State != SetupDone {
		t.Errorf("Setup.State = %q, want done", f.Setup.State)
	}
}

// Without LaunchEarly the launch follows setup, and Launched still reports it.
func TestCreateWithoutLaunchEarlyLaunchesAfterSetup(t *testing.T) {
	d, _ := fixture(t)
	var setupDone atomic.Bool
	d.RunSetup = func(context.Context, string, []string, io.Writer, func(string)) (string, int, error) {
		setupDone.Store(true)
		return "", 0, nil
	}
	d.Launch = func(context.Context, *File, string) error {
		if !setupDone.Load() {
			t.Error("agent launched before setup finished")
		}
		return nil
	}

	launched := 0
	_, err := Create(context.Background(), d, CreateRequest{
		Workspace: "app", Slug: "email",
		Launched: func(error) { launched++ },
	})
	if err != nil {
		t.Fatal(err)
	}
	if launched != 1 {
		t.Errorf("Launched calls = %d, want 1", launched)
	}
}

// A failed early launch lets setup finish and is returned as Create's error.
func TestCreateReturnsAnEarlyLaunchFailure(t *testing.T) {
	d, _ := fixture(t)
	d.Launch = func(context.Context, *File, string) error { return errors.New("boom") }
	early := make(chan struct{})
	close(early)

	f, err := Create(context.Background(), d, CreateRequest{Workspace: "app", Slug: "email", LaunchEarly: early})
	if f == nil || err == nil {
		t.Fatalf("Create = %v, %v, want the task and the launch error", f, err)
	}
	if f.Setup.State != SetupDone {
		t.Errorf("Setup.State = %q, want done despite the launch failure", f.Setup.State)
	}
}
