package command

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/petersng/bosun/internal/preview"
	"github.com/petersng/bosun/internal/render"
	"github.com/petersng/bosun/internal/task"
	"github.com/petersng/bosun/internal/tmux"
	"github.com/petersng/bosun/internal/upload"
)

// UploadLinkCommand is the hidden subcommand the upload key's popup runs.
const UploadLinkCommand = tmux.UploadLinkSubcommand

const uploadLinkUsage = "usage: bosun upload-link [<task>]"

const openUploadLinkUsage = "usage: bosun upload-link " + tmux.PopupOpenFlag + " <session> <client> [<client width> <client height>]"

// UploadLink shows and copies the task's upload link, ensures this build's
// server answers, then waits for any key. Failures return at once for
// dispatch. With PopupOpenFlag first it opens a popup fitted to the link instead.
func UploadLink(ctx context.Context, env Env, args []string) int {
	if len(args) > 0 && args[0] == tmux.PopupOpenFlag {
		return openUploadLink(ctx, env, args[1:])
	}
	body, code := uploadLinkBody(ctx, env, args)
	fmt.Fprint(env.Stdout, body)
	if code != ExitOK {
		return code
	}
	note, code := serverNote(ctx, env)
	fmt.Fprint(env.Stdout, note)
	if code != ExitOK {
		return code
	}
	holdForKey(env)
	return ExitOK
}

// openUploadLink is the upload key's run-shell step: it sizes the popup to
// the link text and becomes tmux opening it on the client, running
// upload-link for the task. It reads the link without copying it.
func openUploadLink(ctx context.Context, env Env, args []string) int {
	if len(args) != 2 && len(args) != 4 {
		fmt.Fprintln(env.Stderr, openUploadLinkUsage)
		return ExitUsage
	}
	f, dir, code := popupTask(ctx, env, UploadLinkCommand, openUploadLinkUsage, args[:1])
	if code != ExitOK {
		return code
	}
	token, err := task.EnsureUploadToken(dir)
	if err != nil {
		fmt.Fprintf(env.Stderr, "bosun %s: could not read the upload link: %v\n", UploadLinkCommand, err)
		return ExitFailure
	}
	text := uploadLinkText(f, upload.Link(env.Cfg.UploadURLBase, f.Slug, token)) + copiedNote
	if !uploadUsed(env.Paths.UploadUsed) {
		text += fmt.Sprintf(forwardSteps, forwardPort(env.Cfg.UploadURLBase), env.Paths.UploadSocket)
	}
	width, height := textSize(text + "\n" + anyKeyPrompt)
	return openFittedPopup(env, UploadLinkCommand, args[1:],
		width+uploadPopupChrome, height+uploadPopupChrome+uploadSpareRows, false, f.Slug)
}

// uploadPopupChrome is the cells the popup's border takes on each axis.
const uploadPopupChrome = 2

// uploadSpareRows hold a server failure, which the popup learns only once open.
const uploadSpareRows = 3

// textSize is text's widest line in cells and its line count.
func textSize(text string) (width, height int) {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for _, line := range lines {
		width = max(width, preview.CellWidth(line))
	}
	return width, len(lines)
}

// uploadLinkText is the popup's title and linked upload link.
func uploadLinkText(f *task.File, link string) string {
	return fmt.Sprintf("upload link for %s (%s)\n\n%s\n", task.DisplayName(f, f.Slug), f.Slug, render.Hyperlink(link, link))
}

// copiedNote follows the link once it is copied.
const copiedNote = "copied to your clipboard if your terminal allows OSC 52\n"

// uploadLinkBody is the link text and exit code. A failed copy is reported in
// the text only.
func uploadLinkBody(ctx context.Context, env Env, args []string) (string, int) {
	f, dir, code := popupTask(ctx, env, UploadLinkCommand, uploadLinkUsage, args)
	if f == nil {
		return "", code
	}
	token, err := task.EnsureUploadToken(dir)
	if err != nil {
		return fmt.Sprintf("could not read the upload link: %v\n", err), ExitFailure
	}
	link := upload.Link(env.Cfg.UploadURLBase, f.Slug, token)

	var b strings.Builder
	b.WriteString(uploadLinkText(f, link))
	if err := env.Tmux.CopyToClipboard(ctx, link); err != nil {
		fmt.Fprintf(&b, "could not copy it: %v\n", err)
	} else {
		b.WriteString(copiedNote)
	}
	return b.String(), ExitOK
}

// serverNote ensures the server and explains a failure, plus the ssh forward
// steps until a drop page has loaded.
func serverNote(ctx context.Context, env Env) (string, int) {
	var b strings.Builder
	code := ExitOK
	if err := ensureServer(ctx, env); err != nil {
		fmt.Fprintf(&b, "\nthe upload server is not running: %v\nsee %s\n", err, env.Paths.UploadLog)
		code = ExitFailure
	}
	if !uploadUsed(env.Paths.UploadUsed) {
		fmt.Fprintf(&b, forwardSteps, forwardPort(env.Cfg.UploadURLBase), env.Paths.UploadSocket)
	}
	return b.String(), code
}

// forwardSteps is the one-time laptop ssh setup.
const forwardSteps = `
first time? set up the ssh forward on your laptop:
  1. in ~/.ssh/config, under the Host you use for this server, add:
       LocalForward %s %s
  2. reconnect ssh, then open the link above
`

// uploadUsed reports whether any drop page has loaded, proving the forward works.
func uploadUsed(marker string) bool {
	_, err := os.Stat(marker)
	return err == nil
}

// forwardPort is the laptop port the link points at; base is already validated.
func forwardPort(base string) string {
	u, _ := url.Parse(base)
	switch {
	case u.Port() != "":
		return u.Port()
	case u.Scheme == "https":
		return "443"
	}
	return "80"
}
