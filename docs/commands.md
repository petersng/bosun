# Commands

Most dashboard actions are also plain subcommands; sorting the list has none. A task is named by its slug everywhere below, never by a display name set with `N`. The [global flags](configuration.md#global-flags) work before or after any command.

| Command | What it does |
| --- | --- |
| `bosun` | open the [dashboard](tasks.md#the-dashboard) |
| `bosun new <workspace> [slug]` | create a task: a branch and worktree per repo, setup, then the agent |
| `bosun ls` | list every task and its status |
| `bosun attach <task>` | attach your terminal to the task's agent |
| `bosun shell <task>` | open the task's shell full screen |
| `bosun follow <task>` | watch the task's live preview full screen, with scrollback |
| `bosun diff <task>` | show what changed, repo by repo |
| `bosun path <task>` | print the task's directory |
| `bosun pr <task>` | push the task's branches and open a pull request per repo |
| `bosun pr-record <url>` | record a pull request opened outside Bosun; hidden from `--help`, for scripts and hooks |
| `bosun stop <task>` | stop the agent, keeping its worktrees and final screen |
| `bosun restart <task>` | start the agent again in place |
| `bosun setup <task>` | re-run the task's setup commands |
| `bosun rm <task>` | stop the agent and remove the task (alias `kill`) |
| `bosun log` | print the event log |
| `bosun doctor` | check the config, the tools and every task, and repair with `--fix` |
| `bosun agents` | list the built-in and configured agents |
| `bosun version` | print the version |

## `bosun new`

```
bosun new <workspace> [slug] [--agent NAME] [--prompt TEXT] [--base REF] [--no-setup] [--strict-setup] [--fetch] [--attach]
```

`<workspace>` is a `[[workspace]]` name, or the name of a single repo. Leave out the slug and Bosun generates one such as `myapp-sunny-otter-0912`.

- `--agent` picks the agent instead of `default_agent`.
- `--prompt` is the task's first instruction to the agent.
- `--base` branches from that ref instead of `default_base` (`main`).
- `--fetch` fetches the base from the remote first, so the branch starts from upstream rather than a stale local ref. `fetch_before_create = true` makes that the default.
- `--no-setup` skips every repo's setup commands.
- `--strict-setup` exits non-zero when a setup command fails. Without it a failed setup still exits 0, since the worktrees are usable, and the task's row is marked with a red `!`.
- `--attach` drops you into the agent's terminal as soon as it starts.

## `bosun ls`

```
bosun ls [--sort name|status] [--json] [--history]
```

`--sort` orders the list by name, the default, or by status, with waiting tasks first, then setup, interrupted, running, idle, stopped, exited, broken and orphan. That is not the dashboard's status order. `--json` prints one object per task as a [stable contract](tasks.md#scripting), and `--history` adds past tasks reconstructed from the event log after they were removed. `--no-color` is the same as the global flag.

## `bosun diff`

```
bosun diff <task> [--repo NAME] [--stat]
```

Prints each repo's summary against the task's base, then the full diff through your pager. `--repo` limits it to one repo and `--stat` stops at the summary. Bosun sets `LESS=R` and `LV=-c` for the pager when you have not set them, so a plain `less` shows the color too.

## `bosun path`

```
bosun path <task> [--repo NAME]
```

Prints the task's directory, or with `--repo` that repo's worktree, so `cd "$(bosun path fix-timeout --repo api)"` lands you in it.

## `bosun pr`

```
bosun pr <task> [--repo NAME] [--title TEXT] [--draft] [--dry-run]
```

Pushes every repo with commits ahead of its base and opens a pull request for each through `gh`, reusing one that already exists for the branch. The title defaults to the slug in title case. `--draft` opens drafts, `--repo` limits it to one repo, and `--dry-run` prints the title, labels, draft flag, which pull requests it would reuse and which repos have commits, without pushing anything. The body comes from the file `[pr] body_template` names, empty when unset, and `[pr] labels` are applied to every pull request:

```toml
[pr]
body_template = "~/.config/bosun/pr-body.md"
labels        = ["agent"]
```

## `bosun pr-record`

```
bosun pr-record <url> [--task SLUG]
```

Adds an existing pull request to the task's branch history, under the branch the pull request comes from. The task is `--task` or `$BOSUN_TASK`, which Bosun sets for every agent. The task shell does not have it, so pass `--task` there. Prints `recorded #N on <branch>`. It needs `gh`, and it is how a pull request opened outside Bosun gets remembered.

With no arguments it is the Claude Code hook described in [Pull request status](status-and-notifications.md#the-pull-request-bar): it reads the hook's JSON from stdin, records the pull request a `gh pr create` printed, and stays silent whatever happens.

## `bosun restart`

```
bosun restart <task> [--agent NAME] [--prompt TEXT] [--fresh] [--yes]
```

Replaces the agent process in place, optionally with another agent or a new prompt. With neither, the agent picks up its last conversation where it left off, the way claude's `--continue` does, rather than starting over from the task's prompt. It starts over when there is no conversation to pick up, when the agent has no `resume_args` (see [Agents and prompts](agents.md)), or when you pass `--fresh`. A waiting, exited or stopped task needs `--yes`, since restarting discards the final screen Bosun kept for it.

## `bosun setup`

```
bosun setup <task> [--repo NAME]
```

Re-runs setup in every repo, or one with `--repo`. The dashboard's `S` shows the same log, with `r` and `R` to re-run one repo or all of them. It is refused while that task's setup is still running.

## `bosun rm`

```
bosun rm <task> [--force] [--delete-branch]
```

Refuses while a repo has uncommitted or unpushed work, a base ref could not be resolved, a repo's status could not be read, a repo's source repository is unreachable, or the task directory holds files Bosun did not create. `--delete-branch` also deletes the local branch, but only one Bosun created, and refuses while that branch's tip has unpushed commits. `--force` gets past all of these, and deletes an unreachable repo's worktree directory without git. `bosun rm bosun/<slug>/shell` kills just that task's shell session.

## `bosun log`

Prints the whole event log. `--tail N` prints only the most recent N events, and `--json` prints them as machine-readable lines.

## `bosun doctor`

Reports the resolved config, missing or outdated tools, broken worktrees and orphaned sessions, with the raw `tmux` command that reaches every live task. It also lists the [keys bound while attached](keys.md#when-tmux-takes-a-key-back) and flags any the running tmux server no longer gives to Bosun. `--fix` repairs what it found, confirming each step; see [Recovering from a broken Bosun](troubleshooting.md#bosun-doctor---fix).

## `bosun agents`

```
bosun agents [--json]
```

Lists every agent Bosun knows, the built-in presets and any defined in config, with its command and prompt mode. Each line says whether the command is on your `PATH` and which fields your config overrode. `--json` prints the same as one object per agent.
