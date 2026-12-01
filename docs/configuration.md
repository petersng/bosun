# Configuration

Bosun reads `$XDG_CONFIG_HOME/bosun/config.toml`, or `~/.config/bosun/config.toml` when `XDG_CONFIG_HOME` is unset. `--config` overrides the path for one invocation. [`config.example.toml`](config.example.toml) is a commented copy of every setting at its default, ready to copy into place.

You write that file yourself and nothing creates it for you, so until it exists every command except `bosun doctor`, `bosun version` and `bosun help` refuses to run. On a fresh machine `bosun doctor` reports the missing file as a finding, naming the path it looked at.

Run `bosun doctor` at any point to see what a config actually resolved to and whether `git`, `tmux` and the agents it configures are all on `PATH`. A built-in preset agent you never configured or set as `default_agent` does not count against you for being absent.

## Repos and workspaces

A repo can be declared by hand, and a workspace groups the repos a task should touch together. A workspace's name may not collide with a declared repo's own name, since each is how a task is created and sharing one would be ambiguous. The smallest usable config declares one repo and one workspace naming it:

```toml
[[repo]]
name = "app"
path = "~/code/myapp"

[[workspace]]
name = "myapp"
repos = ["app"]
```

| `[[repo]]` field | What it does |
| --- | --- |
| `name` | how tasks and workspaces refer to the repo; a single path component |
| `path` | the repo's directory, absolute or starting with `~` |
| `setup` | commands run in each new worktree, in order; see [Per-repo setup](#per-repo-setup) for the default |
| `copy` | files copied from the repo into each new worktree, such as `.env` |

| `[[workspace]]` field | What it does |
| --- | --- |
| `name` | how a task is created across the group |
| `repos` | the declared repos the group holds |
| `primary` | the repo whose worktree the agent starts in, required with more than one repo |

`bosun doctor` points out anything in these tables it cannot use. [Agents and prompts](agents.md) covers `[agent.<name>]`.

### Discovering repos instead of declaring them

A repo does not have to be declared at all. Setting `scan_roots` to one or more directories makes Bosun walk them for `.git` entries (`scan_depth` levels deep, 2 by default) and treat each one it finds as a repo, usable by its directory name as a single-repo task with no `[[workspace]]` needed.

```toml
scan_roots = ["~/code"]
```

A discovered repo does not get three things a declared one does: its own `.bosun.toml` is ignored, Bosun does not guess an install command from its lockfile, and it cannot be a member of a `[[workspace]]`. The `[[repo]]` entry is the trust decision, since both that file and an install like `npm ci` run the repo's own code when a worktree is created. So a task on a discovered repo runs no setup at all. To get setup for one, declare it with a `[[repo]]` entry. `bosun doctor` names every discovered repo whose `.bosun.toml` it skipped, so a setup step that never ran is visible rather than silent.

Scans are cached for ten minutes. Changing `scan_roots`, `scan_depth`, `scan_ignore`, the declared repos or the workspace names rescans the next time Bosun starts, the global `--refresh` flag bypasses the cache and rescans before the command runs, and `R` on the dashboard rescans too.

### Per-repo setup

A repo can carry its own `setup` and `copy` lists in a `<repo>/.bosun.toml`, checked in next to the code. Bosun reads that file from the newly created worktree rather than from the source repo, so a branch that adds a setup step gets it when its own worktree is built. A `setup` or `copy` list in `config.toml` wins over the file, and the file is honored only for repos with a `[[repo]]` entry.

When neither sets `setup`, a declared repo gets one install command guessed from its lockfile: `pnpm install --frozen-lockfile`, `yarn install --immutable`, `npm ci`, `bun install`, `uv sync`, `cargo fetch` or `go mod download`, the first match in that order. These can run the repo's own scripts, such as an npm `postinstall`. Set `setup = []` to turn the guess off. A discovered repo never gets the guess.

## Settings

Every top-level setting has a default except `branch_prefix`, which is empty until you set it. A branch is `branch_prefix` plus the slug, so `fix-timeout` is the whole branch name until you set a prefix like `you/`.

| Setting | Default | What it does |
| --- | --- | --- |
| `branch_prefix` | empty | prefix for every task's branch |
| `default_agent` | `claude` | agent a task starts with unless `--agent` says otherwise |
| `default_base` | `main` | branch a task starts from unless `--base` says otherwise |
| `fetch_before_create` | `false` | fetch the base from the remote before branching, as `bosun new --fetch` does |
| `worktree_root` | `$BOSUN_HOME/worktrees` (`~/.bosun/worktrees` unless `BOSUN_HOME` is set) | where task directories and their worktrees go |
| `setup_timeout` | none | how long one setup command may run, such as `"5m"` |
| `auto_name` | `"follow"` | [label an unnamed task](tasks.md) with its agent's terminal title, or its prompt until there is one: `"follow"` also relabels it when its topic changes, `"suggest"` only suggests a new name, `"title"` never checks the topic, and `"off"` or `false` shows the slug; `true` means `"follow"` |
| `topic_interval` | `30m` | the least time between two [topic checks](tasks.md) on one task |
| `poll_interval` | `2s` | how often the dashboard rereads every task's status |
| `git_interval` | `10s` | how often the dashboard and the files popup reread git state |
| `idle_after` | `30s` | how long an unchanged screen reads as `running` before it turns `idle` |
| `tmux_socket` | `bosun` | name of Bosun's own tmux server socket |
| `upload_url_base` | `http://localhost:7780` | the start of every [upload link](#uploading-files-from-your-laptop), the laptop side of your SSH forward |
| `scan_roots`, `scan_depth`, `scan_ignore` | none, `2`, none | [repo discovery](#discovering-repos-instead-of-declaring-them); `scan_ignore` names directories to skip |
| `preview_ratio` | `0.6` | share of the dashboard's height the preview takes |
| `preview_min_rows`, `list_min_rows` | `6`, `5` | the fewest rows the preview and the task list get before the preview gives way |
| `preview_max_fps` | `30` | cap on how often the preview redraws |
| `selected_row_color` | `54` | [selected row fill](#dashboard-colors) |
| `editor` | `$VISUAL`, `$EDITOR`, `vi` | [files popup editor](#files-popup-editor) |
| `pr_status`, `pr_interval` | `true`, `10s` | [pull request status](status-and-notifications.md) |
| `merge_method` | `"squash"` | how the `act_key` popup merges a pull request: `"squash"`, `"merge"` or `"rebase"` |
| `notify`, `notify_cooldown`, `notify_command` | `true`, `5s`, none | [bell notifications](status-and-notifications.md#bell-notifications) |

Durations are strings such as `"10s"` or `"2m"`, and every `*_interval` and `idle_after` must be positive, while `notify_cooldown` may be `0` to notify on every bell. `preview_ratio` must be strictly between 0 and 1, and `preview_min_rows`, `list_min_rows`, `preview_max_fps` and `scan_depth` at least 1. `default_base` may not be empty, start with a dash or hold a control character, and `tmux_socket` takes only letters, digits, `.`, `-` and `_`. The [attached keys](#keys-bound-while-attached), the [popup sizes](#shell-popup-size), `[keys.<screen>]`, `[pr]` (see [`bosun pr`](commands.md#bosun-pr)) and `[agent.<name>]` (see [Agents and prompts](agents.md)) have sections of their own. Topic checks run on each agent's `label_model` through its `label_cmd`, which [Topic checks](agents.md#topic-checks) describes.

## Keys bound while attached

Thirteen actions belong to Bosun while you are attached to a task. Each setting takes one key or a list of keys, and every key in a list is bound:

| Setting | Default | Action |
| --- | --- | --- |
| `detach_key` | `C-]` | back to wherever you attached from |
| `terminal_key` | `C-\` | open the task's shell over the agent |
| `next_key` | `M-.` | next task |
| `prev_key` | `M-,` | previous task |
| `pr_key` | `M-g` | popup listing the task's branches and pull requests, each number a link your terminal can follow, to switch branch |
| `rename_key` | `M-n` | popup naming the task you are in |
| `files_key` | `M-e` | popup listing the task's committed, staged and unstaged files |
| `lazygit_key` | `M-l` | [lazygit](https://github.com/jesseduffield/lazygit) in the task's primary worktree, in a popup |
| `upload_key` | `M-u` | popup showing the task's [upload link](#uploading-files-from-your-laptop) and copying it |
| `act_key` | `M-a` | popup of the actions the task's pull request calls for, such as fixing CI or merging |
| `help_key` | `M-?` | popup listing every key bound while attached |
| `flag_key` | `M-x` | flag the task with a `!` on the dashboard and go back, to return to it later |
| `pr_refresh_key` | `M-r` | fetch the task's pull requests from GitHub now, instead of waiting for the next check |

The cycle skips the task shells and wraps at both ends, and the keys do nothing outside a Bosun session. All thirteen are bound in tmux's root table, so none of them reaches the agent or anything else running on Bosun's tmux server. Your own `~/.config/bosun/tmux.conf` loads after them and can rebind or unbind any of them; `bosun doctor` and the dashboard both [report when it does](keys.md#when-tmux-takes-a-key-back).

Every key, alone or in a list, comes from the same set, the ones a terminal sends distinctly and a pane does not need for itself:

- `M-` followed by a letter, a digit, or one of `, . / ? [ ] -`
- `C-` followed by any letter except `c`, `d`, `h`, `i`, `j`, `m`, `q`, `s` and `z`, which are interrupt, end of file, backspace, tab, newline, enter, the two flow control keys and suspend
- `C-\` and `C-]`, but not `C-[`, which a terminal sends as a plain Escape
- `F1` through `F12`

Avoid the `M-` keys agents already use. Claude Code takes alt-o, alt-p, alt-t and alt-w, which is why `pr_key` defaults to `M-g` (alt-g) rather than `M-p` (alt-p).

A backslash needs escaping inside a TOML double-quoted string, so write the default either way shown here:

```toml
terminal_key = "C-\\"
# or
terminal_key = 'C-\'
```

A key outside that set in `terminal_key`, `next_key`, `prev_key`, `pr_key`, `rename_key`, `files_key`, `lazygit_key`, `upload_key`, `act_key`, `help_key`, `flag_key` or `pr_refresh_key` is an error. `detach_key` also accepts, with a warning, any other `C-` or `M-` key followed by a letter, a digit or one of `[ ] , . / -`, but such a key may not fire in every terminal, or may be one an agent needs.

Every key across the thirteen settings must differ, and a list naming the same key twice is an error. Setting one of them to a key already taken is an error, while a default colliding with a key you set yourself only warns and leaves that one binding out: a `detach_key` of `C-\` unbinds the popup, which `bosun shell` still opens, and a `detach_key` of `M-,` unbinds the previous-task key.

An empty list, such as `pr_key = []`, leaves that action unbound. `detach_key` is the exception: it must keep at least one key, since nothing else leaves a session, so `detach_key = []` is an error.

A list is also the way to add keys that are easier to reach from a phone, whose keyboard hides `]`, `\`, `.` and `,` behind a second layer. Put an `M-` letter after each default so the desktop keys keep working; [Configuring keys](keys.md#keys-bound-while-attached) has a suggested set.

These thirteen stay top-level settings written in tmux notation, `C-u` and `M-e`. The keys inside the dashboard and its popups are set separately, in Bubble Tea notation such as `ctrl+u` and `alt+e`; see [Keys in the dashboard and popups](#keys-in-the-dashboard-and-popups), and [Configuring keys](keys.md) for both kinds in one place.

## Keys in the dashboard and popups

Every key the dashboard and its popups react to can be rebound in a `[keys.<screen>]` table, which maps an action to the list of keys that trigger it, written in Bubble Tea notation such as `ctrl+u`:

```toml
[keys.dashboard]
remove = ["X"]
```

[Configuring keys](keys.md) lists every screen and action with its defaults, the key names allowed, and the rules for overrides and collisions.

## Shell popup size

The popup covers 90 percent of the terminal in each direction, centered over the agent, so a thin frame of the agent stays visible around it. On a terminal under 100 columns wide it opens full screen instead, since a centered box that size has too little room left for a command line. `terminal_width` and `terminal_height` change the percentages, each between 10 and 100, and `terminal_full_below` changes the width it switches at, with 0 to always use the percentages:

```toml
terminal_width      = 50
terminal_height     = 40
terminal_full_below = 80
```

Every Bosun command that talks to tmux rewrites the generated tmux config when a key or a popup size changes and loads it into the running server, so the new setting works from the next command on. An open dashboard keeps the keys it started with until you restart it.

## Files and lazygit popup size

The files popup covers 90 percent of the terminal in each direction by default, the same as the shell popup. `files_width`, `files_height` and `files_full_below` work exactly like their `terminal_*` counterparts:

```toml
files_width      = 80
files_height     = 80
files_full_below = 90
```

`lazygit_width`, `lazygit_height` and `lazygit_full_below` size the lazygit popup the same way, also 90 percent by default. Switching tools inside a popup keeps the size it opened at.

## Files popup editor

`editor` sets the command line the files popup's `e` key opens a file with, else `$VISUAL`, else `$EDITOR`, else `vi`. It runs through `sh -c` with the file's path passed as `"$1"`, so a value that takes its own arguments, such as `code --wait`, runs as the command line it is:

```toml
editor = "code --wait"
```

## Dashboard colors

The dashboard fills the row under the cursor with a background color, a dark purple by default so the row's own text stays readable over it. `selected_row_color` changes it to any ANSI code from 0 to 255, a `#rgb` or `#rrggbb` hex, or `none` to leave the row plain and let the `>` marker carry the selection on its own, as `--no-color` does. A filled row shows no per status color, only the red `!` of a row that wants attention and the colors of its PR cell:

```toml
selected_row_color = "#5f87d7"
```

## Uploading files from your laptop

When Bosun runs on a server you reach over SSH, you can still hand an agent a screenshot or a log file from your laptop. Each task has its own upload page, and your browser reaches it through an SSH forward.

1. On your laptop, add a line like this under the server's `Host` entry in `~/.ssh/config`, then reconnect:

   ```
   LocalForward 7780 /home/<you>/.bosun/upload.sock
   ```

   The path is `upload.sock` in your Bosun home on the server (`~/.bosun` unless you set `BOSUN_HOME`), written out in full, since ssh does not expand `~` there. The first time you press `alt-u`, the popup prints this line with the exact path for your server.

   mosh does not carry forwards. If you connect with mosh, keep a plain `ssh -N <host>` running beside it to hold the forward.

2. Attach to a task and press `alt-u` (`upload_key`). A small popup shows the task's link, and Bosun copies it to your clipboard. The link is clickable too. Any key, `esc` included, closes the popup.
3. Open the link and keep the tab open. Drop files on the page, or paste them.

Each file is saved in the `.uploads` folder of the task's directory (`~/.bosun/worktrees/<slug>` unless you set `worktree_root`), and its path is typed into the agent's prompt, ready for you to add a few words and press enter. The folder is deleted along with the task.

The link contains a secret token, so anyone who has it can add files to that task while your forward is up. To get a new one, delete `upload_token` from `task.json` in that same task directory and press `alt-u` again.

If you forward a different local port, set `upload_url_base` to match, such as `"http://localhost:9000"`, so the links point at it.

## Global flags

`--config`, `--json`, `--no-color`, `--refresh`, `--socket NAME`, `--quiet` and `--verbose` are global flags, and each works on either side of the command, so `bosun --quiet doctor --fix` and `bosun doctor --fix --quiet` do the same thing.

- `--socket` runs against a different `tmux_socket` than the one configured.
- `--quiet` suppresses config warnings on stderr.
- `--verbose` reports internal write failures, such as a failed event log write, that Bosun otherwise swallows.

A global flag wins wherever it appears, so to hand one to another flag as its value, join them with an equals sign: `--prompt=--verbose`.

## See also

- [Pull request status and notifications](status-and-notifications.md) for `pr_status`, `pr_interval`, `notify`, `notify_cooldown` and `notify_command`.
- [Agents and prompts](agents.md) for `default_agent`, `prompt_mode` and the patterns a custom agent needs.
- [Commands](commands.md) for every subcommand and its flags.
