# Working with tasks

## Starting a task

```
bosun new myapp fix-timeout --prompt "fix the connection timeout in client.go"
```

This creates a branch and a worktree per repo in the workspace, runs each repo's setup commands while streaming their output, and starts the agent. Each worktree lives at `~/.bosun/worktrees/<slug>/<repo>/<slug>`, so its folder is named after the task.

The slug is optional. `bosun new myapp` on its own generates one, an adjective, a noun and the month and day, like `myapp-sunny-otter-0912`, so you can start a task before you have settled on a name for it. If a generated name's task directory, tmux session or branch already exists, Bosun picks another name instead of reusing it. Give one yourself whenever you already know what to call it.

Add `--attach` to land in the agent's terminal immediately, or run `bosun ls` to see every task and `bosun attach fix-timeout` when you are ready to look in on it. `ctrl-]` (configurable as `detach_key`) returns you to your own shell, or to the Bosun dashboard if you attached from there, without touching the agent's session.

Until you name a task, the task list and the status bar label it for you. When the agent sets a terminal title, as Claude Code does with a short summary of your first request, that title becomes the label. Before there is a title, the label is the first line of the prompt the task was created with, and the slug when it had none. The label updates whenever the dashboard or `bosun ls` checks the task, but only a title the agent changes replaces it. Claude Code sets its title once and rarely touches it again, so on its own the label would describe how the session started, not what it is doing now.

Topic checks cover that gap. When a task's agent finishes a turn, going from `running` to `waiting` or `idle`, the dashboard asks the agent's small model whether the session has moved on from its label, at most once every `topic_interval` (30 minutes by default). For Claude Code the check reads your latest requests from its transcript; for other agents it reads the bottom of the agent's screen. Follow-up work, such as tests, review fixes or a pull request for the same change, counts as the same topic. A label only moves after two checks in a row agree that the work is new, so one stray question never renames a task. When a task is relabeled, the message line says so and the expanded row (`tab`) shows the label it replaced. Checks run only while the dashboard is open, and a check that finds nothing new since the last one asks nothing.

`auto_name` picks how far this goes:

| `auto_name` | What happens |
| --- | --- |
| `"follow"` (default, or `true`) | labels from the agent's title or the prompt, and relabels the task when its topic clearly changes |
| `"suggest"` | labels the same way, but only suggests a new name when the topic changes |
| `"title"` | labels from the agent's title or the prompt, and never checks the topic |
| `false` | shows the slug |

Each check is one call to a small, cheap model, such as `haiku` for Claude Code or `gpt-6-luna` for Codex, run with the same command-line agent the task uses. [Agents and prompts](agents.md#topic-checks) covers which agents have a model set up and how to pick another one.

A name you write yourself always wins over the automatic label: `N` on the dashboard, or `alt-n` while you are attached, opens a popup to set it. A topic check never replaces a name you gave. When the topic moves on from it, or whenever `auto_name = "suggest"`, the task gets a suggestion instead: its row shows the `!` marker, the message line names the suggested label, and `N` or `alt-n` opens the popup with it filled in. Setting a name answers the suggestion, and a suggestion you turn down is not offered again. In the `alt-n` popup, enter takes the suggestion, `-` keeps the current label and turns the suggestion down, and `.` clears the name.

The name is a label only. The slug still names the task directory, the branch, the tmux session and every worktree, so `bosun attach`, `bosun rm` and the rest still take the slug, which the expanded row (`tab`) shows for any task you have named. An empty name clears it and puts the automatic label back.

`bosun new` also takes `--agent`, `--base`, `--fetch`, `--no-setup` and `--strict-setup`; [Commands](commands.md#bosun-new) has them all. It has no `--branch` flag: from the command line a task's branch always derives from its slug. The dashboard's new-task form can target an existing branch instead.

## The task shell

Each task also has a shell of its own, a login shell started in the task's primary worktree. While you are attached, `ctrl-\` (configurable as `terminal_key`) opens that shell in a popup over the agent, and pressing it again closes the popup. The shell keeps running while the popup is closed, so its history, its background jobs and a dev server you started in it are all still there next time. Typing `exit` ends the shell, and the next `ctrl-\` starts a fresh one. If the shell cannot start, for example because the task's worktree was deleted, the popup stays open to say why; press `esc` to close it.

The same popup holds two more tools: the task's changed files (`alt-e`, `files_key`), where `enter` shows a file's diff and `e` opens it in your editor, and [lazygit](https://github.com/jesseduffield/lazygit) (`alt-l`, `lazygit_key`) in the primary worktree. Each key opens the popup on its tool, or switches to it when the popup is already open, and pressing it again closes the popup, as `ctrl-]` does from any of them. Quitting a tool closes the popup too. The file list and lazygit end when you leave them; only the shell keeps running. If a tool fails to start, its popup shows why until you press enter. The [keymap](keymap.md#while-attached-to-a-task) has the details.

`bosun shell fix-timeout` opens the same shell full screen from your own terminal. From a full-screen shell, `ctrl-\` or `ctrl-]` takes you back to where you came from. Bosun will not attach to a task or open its shell from inside its own tmux server, since that would nest one tmux client inside another; leave with `ctrl-\` or `ctrl-]` first.

The shell does not inherit the environment of the terminal you open it from. It starts from the environment of Bosun's tmux server, a copy taken from whichever terminal ran the Bosun command that started the server, usually the first one after a reboot. tmux refreshes a few variables, such as `SSH_AUTH_SOCK` and `DISPLAY`, from the terminal the shell is created from, and your shell's rc files run on top. A variable you exported by hand in some terminal can therefore be missing or out of date in the task shell. Keep anything you rely on in your rc files, and `exit` the shell and reopen it when you want a fresh start. An agent is different: it gets the full environment of the command that created or restarted it.

Agents run on the same tmux server as the task shells, so an agent can read a shell's scrollback or type into it. Agents already run as you, with access to your files and processes, so Bosun does not try to prevent this, but do not paste secrets into a task shell.

## Everyday commands

- `bosun diff fix-timeout` shows what changed, repo by repo, then the full diff through your pager, which keeps its color since Bosun sets `LESS=R` and `LV=-c` when you have not set them. A repo whose ahead count could not be resolved, or whose base ref no longer exists, shows a bare `?` there, in `bosun ls`'s GIT column and in the dashboard's expanded row, never a false "clean".
- `bosun follow fix-timeout` opens that task's live preview at full terminal size, with working scrollback (`ctrl-u`/`ctrl-d` to scroll, `G` for the live tail, `enter` to escalate into a real attach, `esc` to exit).
- `bosun stop fix-timeout` signals the agent but keeps its worktrees and its final screen; `bosun restart fix-timeout` starts it again in place, continuing its last conversation (`--fresh` starts over). A waiting, exited or stopped task needs `--yes` too, since restarting discards its preserved final screen. The dashboard's `r` restarts too, asking for a second press in the same cases. Neither one touches the task's shell.
- `bosun pr fix-timeout` pushes every repo with commits and opens a pull request for each, reusing one that already exists for that branch. The title is the slug in title case, so pass `--title "Fix the connection timeout"` whenever the slug was generated rather than chosen. `--dry-run` prints the title, the labels, the draft flag, whether it would reuse an existing pull request, and which repos actually have commits ahead of base, all before anything is pushed.
- `bosun setup fix-timeout` re-runs every repo's setup commands, or one repo's with `--repo` (`u` on the dashboard does the same for every repo), and `bosun path fix-timeout` prints the task's directory (`--repo api` for one worktree).
- `bosun rm fix-timeout` stops the agent, ends the task's shell, removes the worktrees and deletes the task directory. It refuses when a repo has uncommitted or unpushed work, a base ref could not be resolved, a repo's status could not be read, a repo's source repository is unreachable, or the task directory holds files Bosun did not create. `--delete-branch` also deletes the local branch, but only where Bosun created it itself, and refuses while that branch's tip has unpushed commits. `--force` gets past all of these.

Bosun follows a branch that gets renamed or switched inside a task's worktrees, updating the recorded branch to match and warning when the repos disagree. Switching a task onto a branch Bosun did not create means `bosun rm --delete-branch` keeps that branch from then on.

## The dashboard

Running `bosun` with no arguments opens the dashboard, which does most of the above from a live, auto-refreshing task list with a preview pane instead of one command at a time. `bosun pr`, `bosun stop` and `bosun path` have no dashboard key. A task you create there is selected once its row appears. See the [keymap](keymap.md).

The list keeps each row to what you scan for. `tab` expands the selected row to show each repo's git state (`+` staged, `~` unstaged, `?` untracked, `!` conflicted, `^` commits ahead of base) and the lines it adds and deletes against its base, the same counts `d` shows, which refresh on every git poll while the row stays open. A repo git could not read carries that reason instead, with no counts beside it. `bosun ls` still has a GIT column.

A row that opens with a red `!` wants you: its agent rang the bell, you flagged it with `alt-x`, it has a pending name suggestion, its setup failed in a repo, its recorded workspace or agent is gone from config, or git could not read one of its repos. Select the row and the message line names a failed setup, `tab` shows how long ago a bell rang, and a missing workspace or agent is named on the message line too. `bosun ls` marks a failed setup the same way.

The dashboard's new-task form can target an existing branch, pressing space in the branch field to unlock it for editing. The form's Slug field starts pre-filled with a generated name. The first character you type replaces it, so naming a task yourself takes no clearing first, while backspace and `ctrl-u` edit the generated name instead. Enter creates the task under the name on screen, picking another only if that one turns out to be taken. Clear the field entirely and Bosun generates a fresh name when you submit.

### Sorting the list

The list starts in repo order. `alt-s` opens a popup of the other orders; press an option's letter, or move to it and press `enter`, and the popup closes with the list re-sorted. `esc`, `q` or `alt-s` again closes it unchanged.

| Letter | Order |
| --- | --- |
| `r` | repo, the default |
| `s` | status: running first, then setup, waiting, interrupted, idle, stopped, exited, broken and orphan |
| `a` | attention: rows marked with a red `!` first |
| `p` | pull request: ready to merge first, then conflicts, other open PRs, merged or closed ones, and no PR last. A task spanning several repos takes its best PR's place. Needs PR status, so with `pr_status = false` or no `gh` the message line says why it is refused |

Every order falls back to repo order within a group. The cursor stays on its task as rows move, and the header names any order other than repo's, as in `sorted by status`. The order lasts until you quit the dashboard.

## Scripting

Most dashboard actions are also plain subcommands, so scripting and the TUI use the same code paths. Sorting has none, and renaming has only the hidden `bosun rename <task> <name>`. [Commands](commands.md) lists every one with its flags.

`bosun log` prints the event log (`--tail N` for the most recent N events, `--json` for machine-readable lines), and `bosun ls --history` reconstructs past tasks from it after they have been removed.

`bosun ls --json` prints the same task list as a stable contract for scripting: one object per task, with its status, its git counts per repo and `status_since`. `name` is only a name you gave the task, `label` is what the task list shows (that name, else the automatic label), and `suggested_name` is a pending topic suggestion. Errors stay plain text on stderr even under `--json`, where the exit code is the machine-readable part.

`status_since` is RFC3339 in UTC, and only where a transition time is actually recorded, since status is derived on every poll rather than stored. `setup` and `interrupted` carry the time provisioning started, or the task's creation time when setup has not started yet; `stopped` carries the time it was stopped, and `idle` the time the screen last changed. `running`, `waiting`, `exited`, `broken` and `orphan` are `null`.
