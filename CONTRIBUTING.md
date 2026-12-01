# Contributing to Bosun

Thanks for your interest in Bosun. Contributions happen through GitHub issues and pull requests. Bug reports, feature ideas, documentation fixes and code are all welcome.

## Reporting bugs

Before opening an issue, search the existing issues to see if it has already been reported.

A good bug report includes:

- What you did, what you expected, and what happened instead.
- The output of `bosun --version` and `bosun doctor`.
- Your tmux version (`tmux -V`), git version and operating system.
- The agent you were running, such as `claude` or `codex`.
- Any relevant lines from `bosun log`, with private paths or prompts removed.

## Suggesting features

Open an issue describing the problem you want solved, not only the solution you have in mind. For larger changes, please open an issue to discuss the idea before writing code, so your time is not spent on something that will not be merged.

## Reporting security issues

Please do not open a public issue for a security problem. Follow [SECURITY.md](SECURITY.md) to report it privately.

## Pull requests

1. Fork the repository and create a branch from `main`.
2. Keep each pull request focused on one change. Small pull requests are reviewed faster.
3. Add or update tests for any change in behavior.
4. Update the docs in `docs/` and `README.md` when you change a command, a key, or a config setting.
5. Run `make lint` and `make test`, and make sure both pass.
6. Write commit messages in the [Conventional Commits](https://www.conventionalcommits.org/) style, for example `fix(tui): keep the cursor on the selected row after a refresh`.
7. Open the pull request with a short description of what changed and why. Link the issue it resolves, if there is one.

A maintainer will review your pull request and may ask for changes. Once it is approved and CI passes, it will be merged.

## Development setup

You need:

- Go, at the version listed in `go.mod`
- tmux 3.4 or newer
- git 2.31 or newer
- [golangci-lint](https://golangci-lint.run/) v2, for `make lint` and `make fmt`

Common tasks:

```
make build    # build ./bosun
make test     # run the full test suite with the race detector
make lint     # golangci-lint (its standard linters and gofmt) and a go.mod tidy check
make fmt      # format the code
make install  # install a development build to $HOME/bin/bosun
make release  # build ./bosun with the release settings (needs GoReleaser)
```

Many tests start a private tmux server and skip themselves when tmux is missing. Set `BOSUN_TEST_REQUIRE_TMUX=1` to make them fail instead. CI sets it.

When trying a development build, keep it away from your real tasks: point `BOSUN_HOME` at a scratch directory and pass `--config <scratch config>` and `--socket <scratch name>`.

## Code style

- Format code with `make fmt`. CI rejects unformatted files and lint findings, using the settings in `.golangci.yml`.
- Prefer simple, readable code over clever code, and reuse an existing helper before adding a new one.
- Keep comments short. Explain why something is done when it is not obvious, and let the code say what it does.
- Every exported identifier gets a doc comment.
- Every action in the dashboard should also be reachable as a CLI command, sharing the same code path.

## Continuous integration and releases

Every pull request and every push to `main` runs the CI workflow (`.github/workflows/ci.yml`): lint and format checks, the full test suite with the race detector against a real tmux, and builds for Linux and macOS.

Maintainers release by pushing a version tag such as `v0.3.0`. The release workflow runs lint and the tests again and checks that the tagged commit is on `main`. GoReleaser then builds the archives and publishes a GitHub release, with build provenance attestations for the archives and `checksums.txt`.

## Code of conduct

Be respectful and constructive. Assume good intent, keep discussion focused on the work, and help make Bosun a welcoming project for everyone.

## License

By contributing, you agree that your contributions will be licensed under the [MIT License](LICENSE).
