# Configuring keys

Bosun reads its keys from the same `config.toml` as everything else (see [Configuration](configuration.md) for where that file lives). This page covers how to change them, what each screen's actions are called, and what Bosun tells you when a binding does not work. For the defaults at a glance, see the [Keymap](keymap.md).

## Where keys live

There are two kinds of keys, set in two places and written in two notations.

### Keys bound while attached

Thirteen actions belong to Bosun while you are attached to a task. They are top-level settings written in tmux notation, such as `C-]` and `M-e`, and each takes one key or a list of keys:

| Setting | Default | Action |
| --- | --- | --- |
| `detach_key` | `C-]` | back to wherever you attached from |
| `terminal_key` | `C-\` | open the task's shell over the agent |
| `next_key` | `M-.` | next task |
| `prev_key` | `M-,` | previous task |
| `pr_key` | `M-g` | popup listing the task's branches and pull requests, to switch branch |
| `rename_key` | `M-n` | popup naming the task you are in |
| `files_key` | `M-e` | popup listing the task's changed files |
| `lazygit_key` | `M-l` | lazygit in the task's primary worktree, in a popup |
| `upload_key` | `M-u` | popup showing the task's upload link and copying it |
| `act_key` | `M-a` | popup of the actions the task's pull request calls for, such as fixing CI or merging; a lone request to the agent runs at once with no popup |
| `help_key` | `M-?` | popup listing every key bound while attached |
| `flag_key` | `M-x` | flag the task with a `!` on the dashboard and go back, to return to it later |
| `pr_refresh_key` | `M-r` | fetch the task's pull requests from GitHub now, instead of waiting for the next check |

```toml
detach_key = "C-g"
pr_key     = "F5"
```

A list binds every key in it, so you can add a key without giving up the default. That helps on a phone keyboard such as iOS, where `]`, `\`, `.` and `,` sit behind a second layer and are awkward to reach with a modifier held. Adding an `M-` letter as a second entry keeps the desktop defaults working:

```toml
detach_key   = ["C-]", "M-q"]
terminal_key = ["C-\\", "M-s"]
next_key     = ["M-.", "M-j"]
prev_key     = ["M-,", "M-k"]
```

They are bound in tmux's root table, so none of them ever reaches the agent.

Claude Code already claims `alt-o`, `alt-p`, `alt-t` and `alt-w`, so a Bosun binding on one of those takes it away from every agent pane. A backslash needs escaping in a TOML double-quoted string, so write `"C-\\"` or `'C-\'`.

[Configuration](configuration.md#keys-bound-while-attached) lists which keys are allowed and has the finer points: the cycle skipping task shells, an empty list, and how a nonstandard `detach_key` or a collision between these keys is reported.

#### When tmux takes a key back

Your own `~/.config/bosun/tmux.conf` loads after Bosun's bindings, so a `bind` or `unbind` there can take an attached key away without Bosun's config ever seeing it. `bosun doctor` checks the running tmux server and, under `keys while attached`, lists each setting with its keys (`none` when unbound), then a finding for every key tmux no longer gives to Bosun:

```
keys while attached
  detach_key   C-] or M-q
  ...
  conflict detach_key "M-q" is rebound in tmux to display-message hi
  conflict pr_key "M-g" is unbound in tmux
  check ~/.config/bosun/tmux.conf, which loads after bosun's own bindings
```

The dashboard repeats each conflict as a warning on its message line when it starts, and `?` help marks it beside the setting, as in `detach_key: C-] or M-q (! M-q rebound in tmux to ...)`.

### Keys in the dashboard and popups

Every other key Bosun reacts to lives in a `[keys.<screen>]` table, one per screen, mapping an action to the list of keys that trigger it. These use Bubble Tea notation, such as `ctrl+u` and `alt+e`:

```toml
[keys.dashboard]
diff = ["z"]

[keys.files]
edit = ["o"]
```

## Quick start

Rebind an action. Its default stops working, so here `d` no longer opens the diff:

```toml
[keys.dashboard]
diff = ["z"]
```

Add a key while keeping the default. A list replaces the defaults, so name the default too:

```toml
[keys.dashboard]
remove = ["x", "delete"]
```

Unbind an action with an empty list:

```toml
[keys.dashboard]
rename = []
```

Swap two keys by setting both actions. Setting only one would take the other's key away from it with a warning:

```toml
[keys.dashboard]
diff   = ["N"]
rename = ["d"]
```

Scroll like a pager, with `space` and the page keys alongside the defaults:

```toml
[keys.preview]
scroll_up   = ["ctrl+u", "pgup"]
scroll_down = ["ctrl+d", "pgdown", "space"]

[keys.files]
page_up   = ["ctrl+u", "pgup"]
page_down = ["ctrl+d", "pgdown", "space"]
```

## Screens and actions

### `dashboard`

The task list. The order of this table is also the key menu's order, so the actions near the top are the last to fold into `? more` on a narrow terminal.

| Setting | Default | Action |
| --- | --- | --- |
| `up` | `k`, `up` | move the selection up |
| `down` | `j`, `down` | move the selection down |
| `top` | `g` | jump to the top |
| `bottom` | `G` | jump to the bottom |
| `attach` | `enter` | attach to the selected task |
| `diff` | `d` | view the diff |
| `remove` | `x` | open the remove confirmation |
| `new` | `n` | open the new-task form |
| `filter` | `/` | filter the task list |
| `next_waiting` | `w` | jump to the next task waiting on you |
| `next_attention` | `a` | jump to the next task marked `!` |
| `expand` | `tab` | expand the selected row |
| `rename` | `N` | name the selected task |
| `setup_log` | `S` | view the setup log |
| `rerun_setup` | `u` | rerun every repo's setup for the selected task |
| `restart` | `r` | restart the agent and attach to it |
| `open_pr` | `o` | show the selected task's pull request URLs |
| `sort` | `alt+s` | choose the task list's order |
| `maximize_preview` | `f` | maximize the preview pane |
| `toggle_preview` | `p` | toggle the preview pane |
| `refresh` | `R` | force a refresh and rescan `scan_roots` for new repos |
| `refresh_prs` | `alt+r` | fetch every task's open pull requests from GitHub now |
| `error_detail` | `e` | show or hide the error banner's detail |
| `quit` | `q` | quit |
| `help` | `?` | open help |

### `preview`

The maximized preview and `bosun follow`.

| Setting | Default | Action |
| --- | --- | --- |
| `scroll_up` | `ctrl+u` | scroll up |
| `scroll_down` | `ctrl+d` | scroll down |
| `live` | `G` | return to the live tail |
| `attach` | `enter` | attach to the task |

### `files`

The files popup.

| Setting | Default | Action |
| --- | --- | --- |
| `up` | `k`, `up` | move the cursor up |
| `down` | `j`, `down` | move the cursor down |
| `top` | `g` | jump to the top |
| `bottom` | `G` | jump to the bottom |
| `page_up` | `ctrl+u` | page up |
| `page_down` | `ctrl+d` | page down |
| `next_bucket` | `tab` | next bucket |
| `prev_bucket` | `shift+tab` | previous bucket |
| `diff` | `enter` | show the selected file's diff |
| `edit` | `e` | open the selected file in your editor |
| `refresh` | `r` | reread the list |
| `close` | `q` | close the popup |

### `branches`

The branches popup that `pr_key` opens.

| Setting | Default | Action |
| --- | --- | --- |
| `up` | `k`, `up` | move the cursor up |
| `down` | `j`, `down` | move the cursor down |
| `switch` | `enter` | switch the task to the selected branch |
| `close` | `q` | close the popup |

### `confirm`

The remove confirmation. Its key line shows the capital defaults as `shift-B` and `shift-F`.

| Setting | Default | Action |
| --- | --- | --- |
| `remove` | `y` | remove |
| `remove_branch` | `B` | remove and delete the branch |
| `force` | `F` | force the removal past a dirty or unpushed repo |
| `diff` | `d` | review the diff |

### `diff`

The diff screen.

| Setting | Default | Action |
| --- | --- | --- |
| `open` | `enter` | open the diff in `$PAGER` |
| `next_repo` | `tab` | cycle to the next repo |
| `stat_only` | `s` | toggle the stat-only view |

### `setup_log`

The setup log.

| Setting | Default | Action |
| --- | --- | --- |
| `rerun` | `r` | re-run setup for the selected repo |
| `rerun_all` | `R` | re-run setup for every repo |

### `progress`

The creation progress. `esc` starts the agent without waiting for setup and attaches to it, with setup still running beside it.

| Setting | Default | Action |
| --- | --- | --- |
| `background` | `b` | back to the dashboard, leaving the agent to start once setup finishes |

### Keys other screens borrow

Some surfaces have no table of their own, or answer keys from another screen's table as well as their own. Rebinding the original moves the key everywhere it is borrowed:

- The preview's `scroll_up` and `scroll_down` also page help, the diff screen, the setup log, the creation progress and the remove confirmation.
- The setup log also answers the dashboard's `attach`.
- The maximized preview also answers the dashboard's `help`, and help closes on it.
- The creation progress moves with the dashboard's `up` and `down`.
- The sort popup moves with the dashboard's `up` and `down`, and closes on the dashboard's `sort` as well as `esc` and `q`.
- The new-task form's workspace picker uses the dashboard's `up`, `down` and `filter`, after its own `enter`, `pgup` and `pgdown`, so binding one of those three to `up`, `down` or `filter` is an error.
- The dashboard's `remove` keys dismiss the error banner while one shows, instead of opening the confirmation. Leaving `remove` with no key draws a warning, since the banner then has no way to be dismissed. Leaving `scroll_up` or `scroll_down` with no key warns too, since help and the popups can then no longer page that way.

## Key names

Keys use Bubble Tea's names, which differ from the tmux notation of the attached keys:

| Kind | Examples |
| --- | --- |
| any single character | `z`, `G`, `/`, `?` |
| named keys | `enter`, `tab`, `shift+tab`, `space`, `backspace`, `delete`, `insert` |
| movement keys, with `shift+` and `ctrl+` variants | `up`, `pgdown`, `home`, `end`, `ctrl+left`, `shift+down` |
| function keys | `f1` through `f20` |
| `ctrl+` a letter, or one of `@ \ ] ^ _` | `ctrl+u`, `ctrl+g`, `ctrl+]` |
| `alt+` any of the above | `alt+e`, `alt+enter`, `alt+space` |

`ctrl+i`, `ctrl+m` and `ctrl+[` are not names of their own, since a terminal sends them as `tab`, `enter` and `esc`; bind `tab` or `enter` instead. A single character must take one cell on screen, so combining marks and wide characters such as CJK are refused.

A few keys are fixed and cannot be bound anywhere:

- `esc` backs out of every screen.
- `ctrl+c` always quits.
- The keys you type into the filter box, the new-task form and the rename field are text, so every printable key types there, `q` included.
- In the files popup, `close` also always answers `esc` and `ctrl+c`, whatever you set it to, and tmux answers `terminal_key`, `files_key`, `lazygit_key` and `detach_key` before the list sees them. Binding a `[keys.files]` action to one of those four config keys is an error, since the popup would switch tools or close before the action ran. A files default on one of them, such as `page_up` when `terminal_key` is `C-u`, loses that key with a warning.
- The sort popup always answers `q` to close, `enter` to sort and each option's letter.
- The actions popup has no configurable keys: the arrow keys move (not `j`/`k`), `enter` or an action's letter runs it, `q` closes, and `y` or `n` answers an action that asks first.
- `alt+` of a fixed key, such as `alt+esc`, is fixed too.

## Rules and diagnostics

- Setting an action replaces its whole default list. `diff = ["z"]` leaves `d` free.
- An action you leave out keeps its defaults.
- An empty list, `[]`, unbinds the action.
- Some actions must keep at least one key: `quit` and `help` on the dashboard, `close` in the files and branches popups and `remove` in the confirmation. Setting it to `[]` is an error saying it needs at least one key; binding its last default elsewhere is an error that names where the key went.
- A key you set that an action you left alone holds by default goes to your action, and that default action loses it with a warning. `diff = ["x"]` takes `x` from `remove`.
- Two actions you set sharing a key on the same screen is an error. The same key on different screens is fine.
- A key you set that collides with a key a borrowing surface also answers is an error, since that surface could only answer one of them. For example, `scroll_down = ["d"]` in `[keys.preview]` clashes with the confirmation's `diff`, which is `d`, and `rerun = ["enter"]` in `[keys.setup_log]` clashes with the dashboard's `attach` on the setup log.
- An unknown table, an unknown action or a key name outside the list above is an error.
- Each screen is a table and each action a list of strings. `diff = "z"`, `diff = [1]` or `[keys] dashboard = "diff"` is an error saying which shape was expected.

Bosun reports each problem on stderr as `config <setting>:<line>: <message>`, naming the setting and the line of `config.toml` it came from. `bosun doctor` lists the same findings. For example:

```
config keys.dashboard.remove:2: lost its default "x" to diff, so the error banner cannot be dismissed
config keys.dashboard.quit:4: needs at least one key
config keys.files.edit:6: "F2" is not a key name; use one character, a named key such as enter, tab, shift+tab, space, up, pgdown or f1, ctrl+ a letter, or alt+ any of those
config keys.preview.scroll_down:8: "d" is also confirm.diff, and the remove confirmation answers both
```

An error stops Bosun from loading the config at all, so every command except `bosun doctor` refuses to run until you fix it. A warning is printed to stderr and the config still loads. Since the dashboard covers stderr as it starts, its message line repeats the first warning once the task list loads, with a count of any more and a pointer to `bosun doctor`, which lists them all. `--quiet` suppresses warnings on stderr.

## Applying changes

Config is loaded once per process, so an open dashboard keeps the keys it started with. Quit and restart it to pick up a change to any `[keys.<screen>]` table.

The attached keys are written into Bosun's generated tmux config, and the next Bosun command that talks to tmux rewrites it and loads it into the running server, so a changed `detach_key` works from then on without restarting any agent.

Once loaded, the dashboard's key menu and `?` help show your bindings in place of the defaults, naming every key an action has, such as `x/delete remove`, so they are the quickest way to check a change took. Help lists the attached keys by setting name. `bosun doctor` confirms tmux itself still binds them.
