# Installation

## Requirements

At runtime Bosun needs:

- `tmux` 3.4 or newer. CI tests on 3.4 and day to day use is on 3.6.
- `git` 2.31 or newer. `bosun diff` and the dashboard's diff screen need `git diff --merge-base`, added in 2.30. `bosun doctor` needs 2.31, the first version that marks a worktree deleted by hand as `prunable`.
- `gh`, only for pull requests: `bosun pr`, the pull request status bar and actions row, the task list's PR column, and the pull requests in the `alt-g` branch popup.
- [`lazygit`](https://github.com/jesseduffield/lazygit), only for the lazygit popup (`alt-l`). It has to be on the `PATH` of Bosun's tmux server.

Building also needs Go (see `go.mod` for the version) and `git`.

Bosun is verified on Linux. It is not currently tested on macOS.

`bosun doctor` reports a missing `git` or `tmux`, or either one older than those versions, as a finding rather than failing partway through some other command. `gh` is optional, so its absence is reported without counting against you.

## Prebuilt binaries

Each tagged release publishes `tar.gz` archives for Linux and macOS on amd64 and arm64, with a `checksums.txt`, on the [Releases page](https://github.com/petersng/bosun/releases). Unpack one and put `bosun` somewhere on your `PATH`.

## Building

```
git clone https://github.com/petersng/bosun.git
cd bosun
make install
```

`make install` puts a plain development build at `$HOME/bin/bosun`, so `$HOME/bin` needs to be on your `PATH`.

To build a binary the same way a tagged release does, install [GoReleaser](https://goreleaser.com/install/), then run `make release` and copy the result yourself. `bosun version` reports the nearest tag's version marked as a snapshot, such as `0.3.0-SNAPSHOT-1a2b3c4`, or `0.0.0-SNAPSHOT-1a2b3c4` in a clone with no tags:

```
make release
cp bosun ~/bin/bosun
```

`go build ./cmd/bosun` and `go install ./cmd/bosun` also work directly if you would rather not use the Makefile.

To install without cloning, use `go install`. It puts `bosun` in `$(go env GOPATH)/bin` and reports the module version it was built from:

```
go install github.com/petersng/bosun/cmd/bosun@latest
```

## Where Bosun keeps its state

State Bosun generates for itself lives under `~/.bosun`, overridable with `BOSUN_HOME`: the worktrees (unless `worktree_root` moves them), the event log and its rotated copy, the discovery cache, the generated tmux config, bell markers, and the upload server's socket, locks and log.

The worktrees are registered in each repo's `.git/worktrees`, so remove your tasks with `bosun rm` before deleting the directory, or run `bosun doctor --fix` afterwards to clean up the entries left behind. Your own tmux settings and your config file are never touched.

Next: [Configuration](configuration.md).
