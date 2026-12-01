package command

import (
	"context"
	"strings"
	"time"

	"github.com/petersng/bosun/internal/notify"
	"github.com/petersng/bosun/internal/task"
)

// notifyTimeout bounds the user's notifier, so one that never exits does not
// leave a process per bell.
const notifyTimeout = 5 * time.Second

const bellReason = "bell"

// Placeholders replaced textually within each notify_command word.
const (
	slugPlaceholder   = "{slug}"
	reasonPlaceholder = "{reason}"
)

// Notify is the hidden subcommand tmux's alert-bell hook runs: it records the
// task's bell marker, alerts attached terminals and runs notify_command. It
// always exits 0 silently, since tmux shows hook output.
func Notify(ctx context.Context, env Env, args []string) int {
	if len(args) != 1 || !env.Cfg.Notify {
		return ExitOK
	}
	session := args[0]
	// A task shell's bells are typing, so only the agent session notifies.
	slug, ok := task.AgentSlug(session)
	if !ok {
		return ExitOK
	}
	// A bell inside the cooldown is the same burst, already notified.
	recorded, err := notify.Record(env.Paths.Bells, slug, env.Now(), time.Duration(env.Cfg.NotifyCooldown))
	if err != nil || !recorded {
		return ExitOK
	}
	ringClients(ctx, env, session, task.NameOf(env.Paths.Worktrees, slug))
	runNotifier(ctx, env, slug)
	return ExitOK
}

// ringClients alerts every attached client. tmux already bells the client
// showing the session, so that one only gets the notification. Writes are best
// effort, since a vanished terminal is no failure inside a hook.
func ringClients(ctx context.Context, env Env, session, name string) {
	clients, err := env.Tmux.Clients(ctx)
	if err != nil {
		return
	}
	names := []string{name}
	for _, c := range clients {
		alert := notify.Alert(names)
		if c.Session == session {
			alert = notify.Notification(names)
		}
		_ = notify.RingTTY(c.TTY, alert)
	}
}

// runNotifier runs notify_command. It inherits the tmux server's environment,
// which may lack a session bus, hence the documented wrapper script.
func runNotifier(ctx context.Context, env Env, slug string) {
	argv := notifierArgv(env.Cfg.NotifyCommand, slug)
	if len(argv) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, notifyTimeout)
	defer cancel()
	_, _ = env.Runner(ctx, "", argv[0], argv[1:]...)
}

// notifierArgv substitutes placeholders within each word, so "--title={slug}" works.
func notifierArgv(command []string, slug string) []string {
	if len(command) == 0 {
		return nil
	}
	argv := make([]string, len(command))
	for i, w := range command {
		w = strings.ReplaceAll(w, slugPlaceholder, slug)
		argv[i] = strings.ReplaceAll(w, reasonPlaceholder, bellReason)
	}
	return argv
}
