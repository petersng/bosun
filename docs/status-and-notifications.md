# Pull request status and notifications

## The pull request bar

The pull request bar shows the task's name, workspace, worktree and branch, with a `*` after the branch when it has uncommitted changes and `topic moved? <key>` when a new name is suggested. Then comes each repo's pull request, and last `+N branches` when the task has been on other branches. It sits above the dashboard's task list, and at the bottom of the tmux window while you are attached. Each pull request shows:

- unresolved comments (`💬 2`)
- the review decision (`✓` or `✗`)
- checks (`✖ 1` failed, `◷ 3` running, `✔` passed)
- GitHub's merge state (`ready`, `conflict`, `behind`, `draft`)

A merged or closed pull request shows just that.

While a task's setup runs beside its agent (after `esc` on the creation progress), the bar shows `setup running` in yellow after the branch. The task list's STATUS shows the agent's own status with `, setup` after it, such as `running, setup` or `idle 2m, setup`, and `bosun ls` shows the same. When setup finishes, the attached session's status line shows `bosun: setup done for <task>` for five seconds, or names the repo whose setup failed and what failed there. If the dashboard quits before setup finishes, the agent keeps running and the expanded row (`tab`) reads `setup interrupted`; `u` reruns it.

For the task you are looking at, Bosun polls GitHub through `gh` every `pr_interval` (default `10s`), twice as often while checks run or right after a push. `R` on the dashboard and `alt-r` (`pr_refresh_key`) while attached fetch at once. `· 2m ago` marks data that stopped updating and `⚠ gh` a failing `gh` call.

Set `pr_status = false` to stop the GitHub calls; the names still show. Your own `~/.config/bosun/tmux.conf` loads after Bosun's and can override the status line.

Each task remembers its branches and their pull requests. Bosun records a pull request when `bosun pr` opens it, when the bar sees it, or when the `alt-g` branches popup refreshes, but a pull request an agent opens itself on a new branch is only noticed once you check that branch out. To record it at once, add a Claude Code `PostToolUse` hook to `~/.claude/settings.json`:

```json
{ "hooks": { "PostToolUse": [ { "matcher": "Bash",
  "hooks": [ { "type": "command", "command": "bosun pr-record" } ] } ] } }
```

The hook acts only inside a Bosun task, after a `gh pr create` that printed a pull request URL. It always exits 0 and prints nothing, so it never gets in the agent's way.

## The actions row

While you are attached, one more row sits under the bar. On the left it lists what the task's pull request needs next, in this order: `fix conflicts`, `fix CI (2)`, `review comments (3)`, `update branch`, `mark ready`, `merge`, `checks running`, `commit changes` when the branch has edits but no commits yet, `open PR` once it has commits but no pull request, and `remove task` once it is merged. `open PR` and `commit changes` appear only while `pr_status` is on and `gh` is on your `PATH`. With more than one repo, each action starts with the repo's name. On the right it shows the keys labeled `term` (the shell), `files`, `lazygit` (when it is installed), `PR` (the branches popup), `act`, `later` (the flag key) and `help`. When the window is too narrow, the keys drop from the right but help stays, and then the actions are cut short with `…`.

`alt-a` (`act_key`) runs the action straight away, with no popup, when the only one is a request to the agent. Otherwise it opens a popup that lists the actions with one letter each, except that when the only runnable action needs no confirmation, such as `open PR`, the popup runs it at once without the list. Fixing conflicts, CI or comments and updating the branch type a request into the agent's prompt, which you send with enter. `commit changes` sends its request itself. `merge` and `mark ready` ask you to confirm first, and merge uses `merge_method`. `open PR` runs `bosun pr`. `checks running` and `remove task` are only reminders: to remove a task, detach and press `x` on the dashboard. `alt-?` (`help_key`) opens a popup listing the same actions and every key bound while attached.

## The pull request column

The dashboard's task list has a PR column after STATUS that gives every task the bar's words, less the repo names and ages: `#41 💬 2 ◷ 3`, `#12 ✔ ready`, `#38 merged`, `#9 closed`. A task with no pull request shows `-`, a failed fetch shows `⚠ gh`, and the cell stays blank until its first load. Past 22 cells, whole words drop from the end. The pull request number is a link your terminal can follow.

The selected row keeps pace with the bar, and keeps the bar's data after the cursor moves on. Every other row reloads at six times `pr_interval`, once a minute by default, twice as often while checks run or right after a push, and every 10 minutes once its pull request is merged or closed. `alt-r` on the dashboard fetches every row whose pull request is not merged or closed at once. The bar, the column and the tmux status line read one cache under `~/.bosun/cache/pr/`, so a fetch for one serves the others. The column shows only while `pr_status` is on and `gh` is on your `PATH`, and `bosun ls` never shows it.

## Bell notifications

An agent that rings the terminal bell reaches you wherever you are. Only the agent notifies: a bell in a task shell is ignored. Bosun watches for it on its own tmux server, which runs whether or not a dashboard is open, so a task that wants you while you are attached to a different task, or away from Bosun entirely, still gets through.

Every attached terminal rings except the one already showing the task that rang, since tmux rings that one itself, and the dashboard and `bosun follow` ring the terminal they are drawn on. Each of them, the one showing the task included, is also sent a desktop notification (`bosun: <task> wants attention`) as an OSC 9 escape. It travels inside the terminal's own output, so it reaches the machine you are sitting at even over SSH. Ghostty, iTerm2 and WezTerm show it as a system notification, Ghostty only while its window is not the one in front, and a terminal without OSC 9 support ignores it. The task's row opens with a red `!` until you attach to it, open its shell or restart its agent, and `tab` on the row says how long ago it rang. A burst of bells collapses into one notification per `notify_cooldown` (default `5s`) per task.

To come back to a task later, press `alt-x` (`flag_key`) while attached. Bosun gives the row the same red `!`, without a bell or a notification, and takes you back to wherever you attached from. The `!` clears the same way, and `tab` on the row says how long ago you flagged it.

Set `notify = false` to leave tmux's own bell settings alone and turn the whole thing off. A flag still works with it off.

`bosun doctor` reports whether notifications are on, whether Bosun can record bells, and whether a notifier is set. A bell that fails to record has no other way to report the error.

## Your own notifier

`notify_command` runs on the machine where Bosun runs. Over SSH, that means a desktop notifier shows its alert on the remote machine, not yours; the terminal notification above is the one that reaches you. Its words may carry `{slug}` and `{reason}`, and it runs in the tmux server's environment, which is whatever started the server. A desktop notifier usually needs a session bus, so point this at a wrapper script that establishes its own environment rather than at `notify-send` directly.

```toml
notify_command = ["~/bin/bosun-notify", "{slug}", "{reason}"]
```
