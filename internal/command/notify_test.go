package command

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/petersng/bosun/internal/config"
	"github.com/petersng/bosun/internal/notify"
	"github.com/petersng/bosun/internal/paths"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
)

var bellTime = time.Date(2026, 9, 17, 10, 0, 0, 0, time.UTC)

// notifyEnv answers list-clients with clients ("<tty>|<session>" lines) and
// records the notify_command run.
func notifyEnv(t *testing.T, cfg *config.Config, clients string) (Env, *[]string) {
	t.Helper()
	var ran []string
	runner := func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if slices.Contains(args, "list-clients") {
			return []byte(clients), nil
		}
		ran = append([]string{name}, args...)
		return nil, nil
	}
	return Env{
		Paths:  paths.Paths{Bells: filepath.Join(t.TempDir(), "bell"), Worktrees: t.TempDir()},
		Cfg:    cfg,
		Stdout: io.Discard,
		Stderr: io.Discard,
		Now:    func() time.Time { return bellTime },
		Runner: runner,
		Tmux:   tmux.Client{Socket: "sock", ConfPath: "/dev/null", Runner: runner},
	}, &ran
}

func notifyConfig() *config.Config {
	return &config.Config{Notify: true, NotifyCooldown: config.Duration(5 * time.Second)}
}

func TestNotifyRecordsTheBellingTask(t *testing.T) {
	env, _ := notifyEnv(t, notifyConfig(), "")

	if code := Notify(context.Background(), env, []string{"bosun/happy-panda-0915"}); code != ExitOK {
		t.Fatalf("exit = %d, want %d", code, ExitOK)
	}
	pending, err := notify.Pending(env.Paths.Bells)
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	if at, ok := pending["happy-panda-0915"]; !ok || !at.At.Equal(bellTime) {
		t.Errorf("markers = %v, want happy-panda-0915 at %v", pending, bellTime)
	}
}

// Shell bells are the user's typing and foreign sessions are no task.
func TestNotifyIgnoresShellsAndForeignSessions(t *testing.T) {
	for _, session := range []string{"bosun/happy-panda-0915/shell", "someone-elses-session", "bosun/", ""} {
		env, _ := notifyEnv(t, notifyConfig(), "")
		if code := Notify(context.Background(), env, []string{session}); code != ExitOK {
			t.Fatalf("exit = %d for %q, want %d", code, session, ExitOK)
		}
		if pending, _ := notify.Pending(env.Paths.Bells); len(pending) != 0 {
			t.Errorf("session %q recorded %v, want nothing", session, pending)
		}
	}
}

// A stale conf may still call the hook, so notify itself must stay inert.
func TestNotifyDoesNothingWhenTurnedOff(t *testing.T) {
	cfg := notifyConfig()
	cfg.Notify = false
	env, _ := notifyEnv(t, cfg, "")

	if code := Notify(context.Background(), env, []string{"bosun/happy-panda-0915"}); code != ExitOK {
		t.Fatalf("exit = %d, want %d", code, ExitOK)
	}
	if pending, _ := notify.Pending(env.Paths.Bells); len(pending) != 0 {
		t.Errorf("markers = %v with notify off, want none", pending)
	}
}

func TestNotifyRunsTheUsersNotifierWithPlaceholdersFilled(t *testing.T) {
	cfg := notifyConfig()
	cfg.NotifyCommand = []string{"notify-send", "--app-name=bosun", "{slug} wants you ({reason})"}
	env, ran := notifyEnv(t, cfg, "")

	if code := Notify(context.Background(), env, []string{"bosun/happy-panda-0915"}); code != ExitOK {
		t.Fatalf("exit = %d, want %d", code, ExitOK)
	}
	want := []string{"notify-send", "--app-name=bosun", "happy-panda-0915 wants you (bell)"}
	if got := *ran; !slices.Equal(got, want) {
		t.Errorf("notifier ran %q, want %q", got, want)
	}
}

// A second bell in the cooldown is the same burst.
func TestNotifyDropsASecondBellInsideTheCooldown(t *testing.T) {
	cfg := notifyConfig()
	cfg.NotifyCommand = []string{"notify-send", "{slug}"}
	env, ran := notifyEnv(t, cfg, "")

	Notify(context.Background(), env, []string{"bosun/happy-panda-0915"})
	*ran = nil
	Notify(context.Background(), env, []string{"bosun/happy-panda-0915"})
	if len(*ran) != 0 {
		t.Errorf("notifier ran %q for a bell inside the cooldown, want nothing", *ran)
	}
}

// tmux rings the client showing the belling session itself, so bosun rings the
// others and only notifies that one, whose terminal shows it once unfocused.
func TestNotifyRingsOtherClientsAndOnlyNotifiesTheOneTmuxRang(t *testing.T) {
	other, otherRead := readableFifo(t)
	belling, bellingRead := readableFifo(t)
	clients := other + "|bosun/happy-panda-0915\n" + belling + "|bosun/other-task-0917\n"
	env, _ := notifyEnv(t, notifyConfig(), clients)

	if code := Notify(context.Background(), env, []string{"bosun/other-task-0917"}); code != ExitOK {
		t.Fatalf("exit = %d, want %d", code, ExitOK)
	}
	names := []string{"other-task-0917"}
	for _, c := range []struct {
		name string
		read <-chan string
		want string
	}{
		{"the client attached to another task", otherRead, notify.Alert(names)},
		{"the belling session's own client", bellingRead, notify.Notification(names)},
	} {
		select {
		case got := <-c.read:
			if got != c.want {
				t.Errorf("%s read %q, want %q", c.name, got, c.want)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%s was never written to", c.name)
		}
	}
}

// The notification names the task by its display name once set, not the slug.
func TestNotifyNamesTheTaskByItsDisplayName(t *testing.T) {
	tty, read := readableFifo(t)
	env, _ := notifyEnv(t, notifyConfig(), tty+"|bosun/happy-panda-0915\n")
	dir := filepath.Join(env.Paths.Worktrees, "other-task-0917")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := (&task.File{Slug: "other-task-0917", Name: "socket reconnect"}).Write(dir); err != nil {
		t.Fatal(err)
	}

	Notify(context.Background(), env, []string{"bosun/other-task-0917"})
	select {
	case got := <-read:
		if want := notify.Alert([]string{"socket reconnect"}); got != want {
			t.Errorf("client read %q, want %q", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Error("the client was never written to")
	}
}

// readableFifo returns a stand-in tty path with a waiting reader, and a channel
// for the first byte written.
func readableFifo(t *testing.T) (string, <-chan string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tty")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}
	read := make(chan string, 1)
	opened := make(chan struct{})
	go func() {
		f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		close(opened)
		if err != nil {
			return
		}
		defer f.Close()
		buf := make([]byte, 256)
		for range 200 {
			if n, _ := f.Read(buf); n > 0 {
				read <- string(buf[:n])
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	<-opened
	return path, read
}

// A bell that must not notify must not ring a terminal either.
func TestNotifyRingsNothingWhenItMustNotNotify(t *testing.T) {
	cases := []struct {
		name string
		cfg  *config.Config
		args []string
	}{
		{"notify off", func() *config.Config { c := notifyConfig(); c.Notify = false; return c }(), []string{"bosun/happy-panda-0915"}},
		{"no session argument", notifyConfig(), nil},
		{"more than one argument", notifyConfig(), []string{"bosun/a", "bosun/b"}},
		{"a task shell", notifyConfig(), []string{"bosun/happy-panda-0915/shell"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tty, read := readableFifo(t)
			env, ran := notifyEnv(t, tc.cfg, tty+"|bosun/somewhere-else-0917\n")
			if tc.cfg != nil {
				tc.cfg.NotifyCommand = []string{"notify-send", "{slug}"}
			}

			if code := Notify(context.Background(), env, tc.args); code != ExitOK {
				t.Fatalf("exit = %d, want %d: a hook must always exit 0", code, ExitOK)
			}
			select {
			case got := <-read:
				t.Errorf("a client was rung with %q", got)
			case <-time.After(300 * time.Millisecond):
			}
			if len(*ran) != 0 {
				t.Errorf("the notifier ran %q, want nothing", *ran)
			}
			if pending, _ := notify.Pending(env.Paths.Bells); len(pending) != 0 {
				t.Errorf("markers = %v, want none", pending)
			}
		})
	}
}

// A notifier that never exits would leave a process per bell in tmux.
func TestNotifyBoundsTheUsersNotifierWithADeadline(t *testing.T) {
	cfg := notifyConfig()
	cfg.NotifyCommand = []string{"sleep", "forever"}
	env, _ := notifyEnv(t, cfg, "")
	var deadline time.Time
	var hasDeadline bool
	inner := env.Runner
	env.Runner = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		if name == "sleep" {
			deadline, hasDeadline = ctx.Deadline()
			return nil, nil
		}
		return inner(ctx, dir, name, args...)
	}

	if code := Notify(context.Background(), env, []string{"bosun/happy-panda-0915"}); code != ExitOK {
		t.Fatalf("exit = %d, want %d", code, ExitOK)
	}
	if !hasDeadline {
		t.Fatal("the notifier ran on a context with no deadline")
	}
	if within := time.Until(deadline); within <= 0 || within > notifyTimeout {
		t.Errorf("deadline is %v away, want it inside %v", within, notifyTimeout)
	}
}

// Env.Launcher is where both restart paths get the marker directory.
func TestLauncherCarriesTheBellDirectory(t *testing.T) {
	env := Env{Paths: paths.Paths{Bells: "/home/user/.bosun/bell"}}
	if got := env.Launcher().BellDir; got != env.Paths.Bells {
		t.Errorf("Launcher().BellDir = %q, want %q", got, env.Paths.Bells)
	}
}

// The notifier cannot report an unwritable marker dir, so doctor must.
func TestDoctorReportsAnUnwritableMarkerDirectory(t *testing.T) {
	locked := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(locked, 0); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	var out bytes.Buffer
	env := Env{
		Paths:  paths.Paths{Bells: filepath.Join(locked, "bell")},
		Cfg:    notifyConfig(),
		Stdout: &out,
	}

	if findings := reportNotify(env); findings != 1 {
		t.Errorf("findings = %d, want 1 for a marker directory bosun cannot write", findings)
	}
	if !strings.Contains(out.String(), env.Paths.Bells) {
		t.Errorf("stdout = %q, want the marker directory named", out.String())
	}
}

// Off, or on with no notifier, is a choice, not a finding.
func TestDoctorReportsNotificationStateWithoutFindings(t *testing.T) {
	cases := []struct {
		name string
		cfg  *config.Config
		want string
	}{
		{"off", &config.Config{}, "off"},
		{"on with no notifier", notifyConfig(), "notify_command unset"},
		{"on with a notifier", func() *config.Config {
			c := notifyConfig()
			c.NotifyCommand = []string{"notify-send", "{slug}"}
			return c
		}(), "notify_command notify-send"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			env := Env{Paths: paths.Paths{Bells: filepath.Join(t.TempDir(), "bell")}, Cfg: tc.cfg, Stdout: &out}
			if findings := reportNotify(env); findings != 0 {
				t.Errorf("findings = %d, want 0", findings)
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Errorf("stdout = %q, want it to mention %q", out.String(), tc.want)
			}
		})
	}
}
