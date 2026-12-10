# Bosun

[![CI](https://github.com/petersng/bosun/actions/workflows/ci.yml/badge.svg)](https://github.com/petersng/bosun/actions/workflows/ci.yml)

Bosun runs coding agents in parallel from the terminal. Each task gets its own git worktree in every repo it touches and its own pane on a private tmux server. A terminal dashboard lists every task's status live and previews whichever one is selected. Attaching to a task drops you straight into the agent's terminal; detaching drops you back into the dashboard. 

This has been my daily driver for my professional development work for the last several months, so I have used it and iterated on it quite a bit. I'm always looking for feedback and contributions.


```
bosun new myapp fix-timeout --prompt "fix the connection timeout in client.go"
bosun            # dashboard: every task, live, with a preview
```

![Bosun demo: the dashboard and its sort popup, creating a task, attaching to an agent, the branch and PR picker, the shell, files and lazygit popups, the PR actions menu, and flagging a task for later](docs/images/bosun-demo.gif)

## Why it exists

Bosun was built to drive agents over SSH. Start a task on a remote box, close the laptop, reconnect from anywhere, and the agent is exactly where you left it, because it never ran in your terminal in the first place. It runs on a tmux server Bosun owns.

- **Sessions persist by default.** Agents survive dropped connections, reboots of your laptop and a broken `bosun` binary. If Bosun itself stops working, `tmux -L bosun attach -t '=bosun/<slug>'` still reaches every agent.
- **CLI first.** Every action in the dashboard is also a plain subcommand, so scripting and the TUI use the same code paths. `bosun ls --json` is a stable contract.
- **One worktree per repo per task.** Tasks never fight over a checkout, and a multi-repo change is one task.
- **Agent agnostic.** `claude`, `codex`, `gemini`, `aider` and `opencode` have built-in presets; any other command-line agent can be configured by hand.

## What you get

- **A live dashboard.** Every task's status (`running`, `waiting` on you, `idle`, `exited`), its pull request, and a preview of the selected agent's screen, sorted by repo, status, attention or pull request. A red `!` marks a task that wants you or one you flagged for later, and one key jumps to the next one.
- **Tasks that name themselves.** An unnamed task is labeled from its agent's title or its prompt, and relabeled when the work moves on to a new topic (`claude` and `codex` out of the box). A name you give it always wins. See [Working with tasks](docs/tasks.md).
- **Restarts that pick up where they left off.** Restarting a task's agent continues its last conversation instead of starting over from the prompt, for agents that can resume one, such as `claude`.
- **Tools beside every agent.** While attached, one popup holds the task's shell, a list of its changed files with diffs and your editor, and [lazygit](https://github.com/jesseduffield/lazygit). One key opens each, switches between them, and closes them again.
- **Branch and pull request history.** Every branch a task has worked on and its pull requests, one key away, with a switch back to any of them.
- **Pull request status everywhere.** Checks, reviews, comments and merge state for each task's pull requests, in the dashboard and in a status bar under the agent. A second row names what each pull request needs next, such as fixing CI or answering reviews, and `alt-a` runs it.
- **Files from your laptop.** Drop or paste files on a task's upload page, even over SSH, and their paths land in the agent's prompt. See [Uploading files from your laptop](docs/configuration.md#uploading-files-from-your-laptop).
- **Bell notifications.** An agent that needs you rings your terminal and sends a desktop notification, even over SSH and even while you are attached to a different task.
- **Your keys.** Every key in the dashboard, its popups and the attached session can be rebound.

Tested on Linux with tmux 3.6 locally and tmux 3.4, the oldest version it supports, in CI. It is not currently tested on macOS.

## Install

You need `tmux` 3.4+ and `git` 2.31+ at runtime and Go (see `go.mod`) to build. `gh` is optional, for pull requests and their status, and so is `lazygit`, for its popup.

```
git clone https://github.com/petersng/bosun.git
cd bosun
make install
```

That puts a development build at `$HOME/bin/bosun`, so `$HOME/bin` needs to be on your `PATH`. `go install github.com/petersng/bosun/cmd/bosun@latest` works too. Run `bosun doctor` to check the whole setup. See [Installation](docs/installation.md) for versioned release builds and details.

## Configure

Bosun does not write a config for you, and until one exists every command except `bosun doctor` refuses to run. Create `~/.config/bosun/config.toml`:

```toml
branch_prefix = "you/"

[[repo]]
name = "app"
path = "~/code/myapp"

[[workspace]]
name = "myapp"
repos = ["app"]
```

That is the whole minimum. A `[[repo]]` declares a repo, a `[[workspace]]` groups the repos one task should touch, and a task's branch is `branch_prefix` plus its slug. Everything else has a default, including the agent, which is `claude`.

To skip declarations entirely, point Bosun at a directory and let it find repos, each usable as a single-repo task by its directory name:

```toml
scan_roots = ["~/code"]
```

Run `bosun doctor` to see what your config resolved to and whether `git`, `tmux` and your agents are all on `PATH`. Full reference: [Configuration](docs/configuration.md). For a starting point, copy [`docs/config.example.toml`](docs/config.example.toml), which lists every setting with its default.

## First task

```
bosun new myapp fix-timeout --prompt "fix the connection timeout in client.go"
bosun ls                      # every task and its status
bosun attach fix-timeout      # talk to the agent; ctrl-] comes back
bosun diff fix-timeout        # what changed, repo by repo
bosun pr fix-timeout          # push and open a pull request per repo
bosun rm fix-timeout          # stop the agent and remove the worktrees
```

The slug is optional: `bosun new myapp` generates one like `myapp-sunny-otter-0912`, so you can start before you have named the work. Run `bosun` with no arguments for the dashboard, which does all of the above except open a pull request. Every command and flag is in [Commands](docs/commands.md).

## Keys while attached

Everything you type goes to the agent except these:

| Key | Action |
| --- | --- |
| `ctrl-]` | detach, back to the dashboard or your shell |
| `ctrl-\` | the task's shell, in a popup |
| `alt-e` | the task's changed files, in a popup: `enter` diffs a file, `e` edits it |
| `alt-l` | lazygit in the task's worktree, in a popup |
| `alt-.`, `alt-,` | next and previous task |
| `alt-g` | the task's branches and pull requests, to switch branch |
| `alt-n` | name the task |
| `alt-u` | the task's upload link, for dropping files from your laptop |
| `alt-a` | act on what the task's pull request needs, such as fixing CI or merging |
| `alt-?` | every key bound while attached, and the pull request's actions |
| `alt-x` | flag the task for later and go back to the dashboard |

Inside the popup, `ctrl-\`, `alt-e` and `alt-l` switch between the three tools, and the key of the tool already showing closes it. The shell keeps running between popups. The [keymap](docs/keymap.md) has the dashboard's keys, and [Configuring keys](docs/keys.md) shows how to change any of them.

## Documentation

The [documentation index](docs/README.md) lists every guide, from installation to recovering a broken setup.

## Contributing

Issues and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md) for how to report bugs, propose changes and set up a development build.

AI agents assisted in building this project.

## License

Bosun is released under the [MIT License](LICENSE).

