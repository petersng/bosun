# Recovering from a broken Bosun

Bosun's tmux server is separate from your own: every session lives on its own socket (`tmux_socket` in config, `bosun` by default) so it never appears in your normal `tmux ls`. That separation is also the recovery path. If the `bosun` binary itself is broken, crashing or no longer installed, every agent it started is still running, and you can reach it directly:

```
tmux -L bosun attach -t '=bosun/fix-timeout'
```

The agent's session name is always `bosun/<slug>`. The leading `=` makes that an exact match rather than tmux's prefix match, which would otherwise let `bosun/api` reach `bosun/api-v2`, and the quotes keep the shell from expanding the `=` itself. `bosun attach` runs this same command, plus a short key reminder, and `bosun doctor` prints it for every live task. It works even when Bosun itself cannot start.

A task's shell runs in a session of its own, `bosun/<slug>/shell`, and is reachable the same way. `bosun doctor` prints this command too, for every live task whose shell is running:

```
tmux -L bosun attach -t '=bosun/fix-timeout/shell'
```

## Never `rm -rf` a task directory

**Deleting a task directory by hand is not the same as `bosun rm`.** Deleting `~/.bosun/worktrees/<slug>` by hand removes the working files, but each repo's `.git/worktrees/<slug>` admin entry survives, and with it the branch stays locked: a later attempt to reuse that branch fails with something like `fatal: '<branch>' is already used by worktree at ...`. Clear those entries with `bosun doctor --fix` rather than by hand.

`bosun rm` avoids the problem. After removing a worktree, it clears that one worktree's admin entry. It does not run the repo-wide `git worktree prune`, which would discard another task's half-created worktree.

## `bosun doctor --fix`

If a worktree was already deleted by hand, `bosun doctor` detects it, since `git worktree list --porcelain` marks such an entry prunable. `bosun doctor --fix` cleans it up. It clears only the prunable entries it just listed, one worktree at a time for the same reason `bosun rm` does, and it kills any tmux session left with no task directory behind it.

It looks in every repo Bosun has a reason to touch, meaning every repo declared in config, every repo discovery finds under `scan_roots` and every repo any remaining task still references. Deleting a task directory by hand also deletes its `task.json`. If your config declares no repos, `scan_roots` is then the only way Bosun can find the repo that still holds the leftover entry.

Each action asks for confirmation first and names what it is about to do. An orphaned session's confirmation says it is still running, since it may still hold a live agent. Only an explicit `y` or `yes`, in any case, lets it proceed. `--quiet` allows unattended runs: nothing is confirmed, every action goes ahead, and each one is printed to stderr as it happens. Without `--quiet`, an action that cannot be confirmed because stdin is not a terminal is refused instead of hanging, and Bosun names what it refused.

## Leftover task shells

A task shell normally ends with its task. One left behind, such as by a task directory deleted by hand, shows up as an orphaned session under its own name in the dashboard, `bosun ls` and `bosun doctor`. `bosun rm bosun/fix-timeout/shell` kills just that session and never looks for a task directory, and `bosun doctor --fix` kills it along with any other orphaned session.

Removing a task, or killing its shell session, hangs up the shell and ends the ordinary background jobs started in it. A process started with `nohup` or `setsid`, or one the shell has disowned, keeps running after that; stop it yourself first if you do not want it left behind.

## An attached key does nothing

Run `bosun doctor`. Its `keys while attached` section names every key the running tmux server no longer binds to Bosun and what it runs instead, and the usual cause is a `bind` or `unbind` in your own `~/.config/bosun/tmux.conf`, which loads after Bosun's bindings. See [When tmux takes a key back](keys.md#when-tmux-takes-a-key-back).
