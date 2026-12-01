# Keymap

## In the dashboard

The menu under the title lists the keys the selected task allows, most used first, and folds whatever the terminal is too narrow for into `? more`. Every key below except `esc` and `ctrl-c` can be [rebound](keys.md), and the menu and help show your bindings, every key an action has rather than just the first. The defaults:

| Key | Action |
| --- | --- |
| `↑`/`k`, `↓`/`j` | move the selection |
| `g`, `G` | jump to the top, the bottom |
| `w` | jump to the next task waiting on you |
| `a` | jump to the next task marked with a red `!` |
| `enter` | attach to the selected task; a `setup` row reopens its creation progress instead, and an exited or stopped row points you at `r` |
| `f` | maximize the preview pane |
| `p` | toggle the preview pane |
| `d` | view the diff |
| `S` | view the setup log |
| `u` | rerun every repo's setup for the selected task; the row spins `setup` until it finishes and the message line reports the result. Refused while setup is already running |
| `r` | restart the agent in place, the same as `bosun restart`, so it picks up its last conversation, then attach to it. On a waiting, exited or stopped task the first press only warns, since a restart discards the preserved final screen; press again to confirm. On an interrupted task it reruns setup instead |
| `o` | show the selected task's pull request URLs, ready to copy; the `#N` in the bar above is already clickable |
| `alt-s` | open a popup to [sort the task list](tasks.md#sorting-the-list) by repo, status, attention or pull request; `esc`, `q` or `alt-s` again closes it |
| `x` | dismiss the error banner while one is showing, otherwise open the remove confirmation in a popup over the dashboard |
| `R` | force a refresh and rescan `scan_roots`, so a repo cloned since the last scan shows up under `n`. The message line names any new repos, and an `n` pressed during the rescan opens once it finishes |
| `alt-r` | fetch from GitHub now the pull requests of every task whose pull request is not merged or closed, tasks with no pull request yet included, instead of waiting for the PR column's next check. The message line says how many tasks it refreshed and how many could not reach GitHub |
| `e` | show or hide the error banner's detail while one is showing |
| `tab` | expand the selected row |
| `/` | filter the task list |
| `n` | open the new-task form |
| `N` | name the selected task, or clear the name by emptying the field |
| `?` | open help in a popup over the current screen |
| `q`, `ctrl-c` | quit, from the dashboard only; while the filter box is active every printable key types, `q` included |
| `esc` | cancel the current filter, form or confirmation |

In the remove confirmation, whose keys are [configurable](keys.md) too: `y` removes, `shift-B` removes and deletes the branch, `esc` cancels. When a repo is dirty, unpushed or unreadable by git the modal names it and offers two more keys instead: `d` to review the diff, and `shift-F` to force the removal past it. Force is `shift-F` rather than `f` so a mistyped preview toggle cannot destroy work.

Once you press a key the popup says what it is doing: a spinner reads `checking repo state` while it rechecks every repo, then `removing <slug>` while the removal runs (`killing <session>` for an orphaned shell, which skips the recheck), and the popup closes once the task is gone. While the spinner shows, further presses are ignored. If the recheck finds a repo changed since the popup opened, it shows the new state and waits for you to press again. `esc` during the recheck cancels, and during the removal hides the popup while the removal keeps going; the row reads `removing` until it finishes and the message line reports the result. Quitting while a removal runs would stop it partway, so `q` warns first and quits on a second press. It warns the same way while a new task's setup is still running, since quitting the dashboard stops that setup too. A removal that fails stays in the popup with the error and the keys back, so you can retry; when it was refused over something `--force` gets past, such as files bosun did not create, `shift-F` is offered too.

In the maximized preview and under `bosun follow` ([configurable](keys.md)): `ctrl-u`/`ctrl-d` scroll the scrollback, `G` returns to the live tail, `enter` escalates to a real attach, `?` opens help, `esc` exits back to the dashboard or your shell.

On the creation progress, shown after the new-task form: `esc` starts the agent right away and attaches to it while setup keeps running in the background. `b` goes back to the dashboard instead, and the agent starts once setup finishes. `ctrl-c` cancels the creation, `j`/`k` switch which repo's output shows and `ctrl-u`/`ctrl-d` page. Once the new task shows up in the list its row is selected, so `enter` attaches to it. `b` is [configurable](keys.md). [Status and notifications](status-and-notifications.md#the-pull-request-bar) covers what the dashboard shows while setup runs.

On the diff screen (`d`): `enter` opens the full diff in your pager, `tab` cycles to the next repo, `s` toggles the stat-only view, `ctrl-u`/`ctrl-d` page and `esc` returns. On the setup log (`S`): `r` re-runs setup for the selected repo, `R` for every repo, `enter` attaches, `ctrl-u`/`ctrl-d` page and `esc` returns. Both are [configurable](keys.md).

## While attached to a task

Everything you type goes to the agent except these defaults from your config, which are [configurable](keys.md#keys-bound-while-attached), each action taking one key or a list. `?` help on the dashboard lists them by setting name and marks any your own tmux config [took back](keys.md#when-tmux-takes-a-key-back):

| Key | Action |
| --- | --- |
| `ctrl-]` | detach, back to the dashboard or to the shell you attached from |
| `ctrl-\` | the task's shell, in a popup |
| `alt-.` | next task |
| `alt-,` | previous task |
| `alt-g` | popup listing the task's branches and pull requests, to switch branch |
| `alt-n` | popup naming the task you are in |
| `alt-e` | the task's committed, staged and unstaged files, in a popup |
| `alt-l` | lazygit in the task's primary worktree, in a popup |
| `alt-u` | popup with the task's [upload link](configuration.md#uploading-files-from-your-laptop), copied to your clipboard |
| `alt-a` | popup of the actions the task's pull request calls for, such as fixing CI or merging. When the only action is a request to the agent it runs at once with no popup, and any other lone action that needs no confirming, such as opening the pull request, runs without the list |
| `alt-?` | popup showing the pull request bar, the pull request's actions and every key bound while attached |
| `alt-x` | flag the task with a `!` and detach, to come back to it later |

The cycle keys skip the task shells, so you can flip between agents without going back to the dashboard. `alt-g` works the same over SSH as it does locally: each pull request number is a link followed by the terminal in front of you, so the page opens in your own browser rather than on the host. `alt-n` sets the same name the dashboard's `N` does, so a task named from either place reads the same everywhere.

The shell, files and lazygit keys share one popup and behave the same way everywhere. From the agent, each opens the popup on its tool. Inside the popup, each switches to its tool in place, and pressing the key of the tool already showing closes the popup, as `ctrl-]` does from any tool. Quitting a tool itself (`exit` in the shell, `q` in the file list or lazygit) closes the popup too. Only the shell keeps running once you leave it, so its history and background jobs are there next time; the file list and lazygit start fresh each time they open. A shell opened full screen with `bosun shell` takes the same keys, and closing it returns you to where you opened it. An attach and a full-screen shell each open with a two-second reminder of the keys that leave; the popup shows none.

Inside the files popup, whose keys are [configurable](keys.md) apart from `esc`, `ctrl-c` and the root keys, the arrow keys or `j`/`k` move the cursor, `g`/`G` jump to the top and bottom, `ctrl-u`/`ctrl-d` page, and `tab`/`shift-tab` move between the committed, staged and unstaged buckets. Committed is the commits since the merge base with the task's base branch, not the working tree; unstaged marks an untracked file `?` and a conflict `U`. `r` rereads the list, which also happens on open and on the configured `git_interval`. `esc`, `q` and `ctrl-c` close it.

The `alt-g` popup lists every branch the task has been on, the current one first and marked `●`, then the rest newest first, each with its pull requests and their state, or `no PR`, and under it the link to each pull request. The popup is sized to its rows within the terminal, and scrolls when they do not fit. Every open asks GitHub once per repo about all of them, merged and closed pull requests too, saying so in the footer, and refetches the current branch's pull request in full, so the bar and the dashboard's PR column show the fresh state as well; a failure shows as one line without hiding the list. `enter` switches every repo of the task to the selected branch, closes the popup, and the bar follows at once. The switch is refused when a repo has uncommitted changes to tracked files or the check for them fails, the branch is checked out in another worktree, or a repo has no local branch of that name; nothing changes in any repo then, and the popup stays open with the reason so you can pick another branch. A repo already on the branch is left alone, so after a switch that failed part way you can switch the rest, or switch back; the popup then marks no branch current. A switch that worked but could not update the task's record stays open on the warning, with the new branch marked. The running agent keeps working in the same worktree and sees the new branch's files. The arrow keys or `j`/`k` move, and `esc`, `q` and `ctrl-c` close it; pressed during a switch, they close it once the switch is done. Its keys are [configurable](keys.md#branches) apart from `esc` and `ctrl-c`.

lazygit has to be on the `PATH` of Bosun's tmux server. Without it, the lazygit key shows how to install it instead, and `enter` closes the popup.

`enter` shows the selected file's diff for its bucket, in color, in your pager (`$PAGER`, else `less -R`). Bosun sets `LESS=R` and `LV=-c` for the pager when you have not set them, so a plain `less` shows the color too. With neither pager available, the diff shows inline in the popup instead, colored the same and scrollable with the same movement keys, and `esc` or `q` returns to the list. An empty diff says `no changes`. `e` opens the selected file in your editor in the same popup: the `editor` config key, else `$VISUAL`, else `$EDITOR`, else `vi`. A file no longer in the worktree has nothing to open and says so instead. Quitting the pager or the editor returns to the list, which rereads.
