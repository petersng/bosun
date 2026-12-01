package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/upload"
)

// uploadLinkEnv is serveEnv with a tmux client recording every call, standing
// in for set-buffer.
func uploadLinkEnv(t *testing.T) (Env, *task.File, *[]string) {
	t.Helper()
	env, _, f := serveEnv(t)
	calls := &[]string{}
	env.Tmux = tmux.Client{Socket: "s", Runner: func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		*calls = append(*calls, strings.Join(args, " "))
		return nil, nil
	}}
	return env, f, calls
}

func savedToken(t *testing.T, env Env, slug string) string {
	t.Helper()
	f, _, err := loadTask(env, slug)
	if err != nil {
		t.Fatal(err)
	}
	return f.UploadToken
}

// An older task gets a token once, the link is built and copied via set-buffer -w,
// and a second press keeps it.
func TestUploadLinkBodyShowsAndCopiesTheSavedLink(t *testing.T) {
	env, f, calls := uploadLinkEnv(t)

	body, code := uploadLinkBody(context.Background(), env, []string{task.SessionName(f.Slug)})
	if code != ExitOK {
		t.Fatalf("exit = %d, want %d:\n%s", code, ExitOK, body)
	}
	token := savedToken(t, env, f.Slug)
	if token == "" {
		t.Fatal("no token was saved for a task that had none")
	}
	link := upload.Link(env.Cfg.UploadURLBase, f.Slug, token)
	if link != "http://localhost:7780/u/"+f.Slug+"/"+token {
		t.Errorf("link = %q, want it built from upload_url_base, slug and token", link)
	}
	for _, want := range []string{link, "copied to your clipboard if your terminal allows OSC 52"} {
		if !strings.Contains(body, want) {
			t.Errorf("body does not show %q:\n%s", want, body)
		}
	}
	if len(*calls) != 1 || !strings.HasSuffix((*calls)[0], "set-buffer -w -- "+link) {
		t.Errorf("tmux calls = %q, want one set-buffer -w of the link", *calls)
	}

	uploadLinkBody(context.Background(), env, []string{task.SessionName(f.Slug)})
	if again := savedToken(t, env, f.Slug); again != token {
		t.Errorf("token changed from %q to %q on a second press", token, again)
	}
}

// The link still shows when the copy fails, and only the copy is lost.
func TestUploadLinkBodyShowsTheLinkWhenTheCopyFails(t *testing.T) {
	env, f, _ := uploadLinkEnv(t)
	env.Tmux.Runner = func(context.Context, string, string, ...string) ([]byte, error) {
		return nil, errors.New("boom")
	}

	body, code := uploadLinkBody(context.Background(), env, []string{f.Slug})
	if code != ExitOK {
		t.Errorf("exit = %d, want %d with only the copy failing", code, ExitOK)
	}
	link := upload.Link(env.Cfg.UploadURLBase, f.Slug, savedToken(t, env, f.Slug))
	for _, want := range []string{link, "could not copy it: boom"} {
		if !strings.Contains(body, want) {
			t.Errorf("body does not show %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "copied to your clipboard if your terminal allows OSC 52") {
		t.Errorf("body claims the failed copy was sent:\n%s", body)
	}
}

// A token the task already has is never replaced.
func TestUploadLinkBodyKeepsATokenTheTaskHas(t *testing.T) {
	env, f, _ := uploadLinkEnv(t)
	if _, err := task.Update(filepath.Join(env.Paths.Worktrees, f.Slug), func(f *task.File) { f.UploadToken = "tok" }); err != nil {
		t.Fatal(err)
	}

	body, _ := uploadLinkBody(context.Background(), env, []string{f.Slug})
	if !strings.Contains(body, upload.Link(env.Cfg.UploadURLBase, f.Slug, "tok")) {
		t.Errorf("body does not show the saved token's link:\n%s", body)
	}
	if got := savedToken(t, env, f.Slug); got != "tok" {
		t.Errorf("token = %q, want the saved one kept", got)
	}
}

// The forward hint shows until a page loads, since a loaded page proves the forward
// works. ~/.ssh/config is never copied.
func TestServerNoteShowsTheForwardHintUntilAPageLoads(t *testing.T) {
	env, _, _ := uploadLinkEnv(t)
	startTestServer(t, env)
	hint := "LocalForward 7780 " + env.Paths.UploadSocket

	note, code := serverNote(context.Background(), env)
	if code != ExitOK || !strings.Contains(note, hint) {
		t.Errorf("exit = %d, note lacks the forward hint before any page loaded:\n%s", code, note)
	}
	for _, want := range []string{"1. in ~/.ssh/config", "2. reconnect ssh"} {
		if !strings.Contains(note, want) {
			t.Errorf("note lacks step %q:\n%s", want, note)
		}
	}
	if strings.Contains(note, "cp ~/.ssh/config") {
		t.Errorf("note still asks to copy the ssh config:\n%s", note)
	}

	if err := os.WriteFile(env.Paths.UploadUsed, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if note, _ := serverNote(context.Background(), env); note != "" {
		t.Errorf("note = %q after a page loaded, want nothing with this build answering", note)
	}
}

// The link prints first, and an unstartable server is reported and logged and fails
// the command.
func TestUploadLinkShowsTheLinkBeforeTheServerNote(t *testing.T) {
	env, f, _ := uploadLinkEnv(t)
	stdout := &strings.Builder{}
	env.Stdout = stdout
	waited := &waitReader{}
	env.Stdin = waited

	if code := UploadLink(context.Background(), env, []string{f.Slug}); code != ExitFailure {
		t.Errorf("exit = %d, want %d with no server running", code, ExitFailure)
	}
	out := stdout.String()
	link := upload.Link(env.Cfg.UploadURLBase, f.Slug, savedToken(t, env, f.Slug))
	for _, want := range []string{link, "upload server is not running", env.Paths.UploadLog} {
		if !strings.Contains(out, want) {
			t.Errorf("popup does not show %q:\n%s", want, out)
		}
	}
	if strings.Index(out, link) > strings.Index(out, "upload server is not running") {
		t.Errorf("popup shows the server note before the link:\n%s", out)
	}
	if waited.read || strings.Contains(out, "press enter") {
		t.Errorf("the failure waited itself, so holdFailure would ask again:\n%s", out)
	}
	if raw, err := os.ReadFile(env.Paths.UploadLog); err != nil || strings.Count(string(raw), "bosun serve: ") != 1 {
		t.Errorf("upload log = %q, %v, want the failure the popup points at, once", raw, err)
	}
}

// The upload link waits only on success, and a missing task returns at once,
// silently, for holdFailure.
func TestUploadLinkWaitsOnlyOnSuccess(t *testing.T) {
	env, f, _ := uploadLinkEnv(t)
	startTestServer(t, env)
	for _, tc := range []struct {
		name  string
		args  []string
		code  int
		waits bool
	}{
		{name: "found", args: []string{f.Slug}, code: ExitOK, waits: true},
		{name: "no such task", args: []string{"no-such-task"}, code: ExitNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout := &strings.Builder{}
			env.Stdout, env.Stderr = stdout, io.Discard
			waited := &waitReader{}
			env.Stdin = waited

			if code := UploadLink(context.Background(), env, tc.args); code != tc.code {
				t.Errorf("exit = %d, want %d", code, tc.code)
			}
			out := stdout.String()
			if waited.read != tc.waits || strings.Contains(out, anyKeyPrompt) != tc.waits {
				t.Errorf("waited = %v, want %v:\n%s", waited.read, tc.waits, out)
			}
			if !tc.waits && out != "" {
				t.Errorf("stdout = %q, want nothing for a task that was not found", out)
			}
		})
	}
}

// The forward port is the link's explicit port, else the scheme's default.
func TestForwardPortIsTheLinksLaptopPort(t *testing.T) {
	for _, c := range []struct{ base, want string }{
		{"http://localhost:7780", "7780"},
		{"http://127.0.0.1:9000", "9000"},
		{"http://[::1]:8080", "8080"},
		{"http://localhost", "80"},
		{"https://drop.example", "443"},
	} {
		if got := forwardPort(c.base); got != c.want {
			t.Errorf("forwardPort(%q) = %q, want %q", c.base, got, c.want)
		}
	}
}

// The open step sizes a bordered popup to the link text, with rows spare for a
// server failure, clamps it to the client, and copies nothing.
func TestOpenUploadLinkFitsThePopupToTheLink(t *testing.T) {
	env, f, calls := uploadLinkEnv(t)
	env.Self = "/bin/bosun"
	var gotArgv []string
	execProcess = func(_ string, argv, _ []string) error {
		gotArgv = argv
		return errors.New("exec stub")
	}
	t.Cleanup(func() { execProcess = syscall.Exec })
	open := func(client ...string) []string {
		gotArgv = nil
		args := append([]string{tmux.PopupOpenFlag, task.SessionName(f.Slug), "/dev/pts/3"}, client...)
		if code := UploadLink(context.Background(), env, args); code != ExitFailure {
			t.Fatalf("exit = %d, want %d once the exec stub fails", code, ExitFailure)
		}
		return gotArgv
	}

	argv := open()
	link := upload.Link(env.Cfg.UploadURLBase, f.Slug, savedToken(t, env, f.Slug))
	text := uploadLinkText(f, link) + copiedNote +
		fmt.Sprintf(forwardSteps, forwardPort(env.Cfg.UploadURLBase), env.Paths.UploadSocket) + "\n" + anyKeyPrompt
	width, height := textSize(text)
	want := []string{"tmux", "-L", "s", "-f", "", "display-popup", "-c", "/dev/pts/3", "-E",
		"-w", strconv.Itoa(width + 2), "-h", strconv.Itoa(height + 2 + uploadSpareRows), "/bin/bosun", UploadLinkCommand, f.Slug}
	if !slices.Equal(argv, want) {
		t.Errorf("exec argv:\n got %q\nwant %q", argv, want)
	}
	if width < len(link) {
		t.Errorf("width %d is narrower than the link (%d)", width, len(link))
	}
	if height > 16 {
		t.Errorf("height = %d, want a small popup", height)
	}

	if argv := open("40", "10"); !slices.Equal(argv[9:13], []string{"-w", "40", "-h", "10"}) {
		t.Errorf("clamped size = %q, want 40x10", argv[9:13])
	}
	if len(*calls) != 0 {
		t.Errorf("the open step called tmux %q, want no copy", *calls)
	}
}
