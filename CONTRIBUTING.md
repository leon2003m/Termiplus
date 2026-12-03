# Contributing

## Workflow

1. Create a branch from `dev`. Name it `feat/...` or `fix/...`.
2. Make your change. Add tests for it.
3. Run `make check`.
4. Push the branch to `origin`. `origin` is the Git remote of the primary repository. The maintainer owns the repository and runs that Git server.
5. Open a pull request against `dev` on `origin`.
6. Do not push to GitHub. Do not open pull requests on GitHub. GitHub is a push mirror: it only receives copies of the commits of `origin`.

The maintainer merges `dev` into `main`. The maintainer tags each release on `main` as `vMAJOR.MINOR.PATCH`.

AI agents: follow [AGENTS.md](AGENTS.md). It contains the rules for work in this repository.

## Development

Requirements:

- Go 1.24+
- Docker
- For `make check`, also these tools: `staticcheck`, `shellcheck`, `hadolint` and `actionlint`.

CI installs pinned versions of these tools. On your own computer, install them with your package manager.

```bash
make test       # go test -race ./...
make check      # everything CI runs on code and config
make build      # build gateway, sockproxy and terminal images
make scan       # gitleaks + govulncheck + trivy (if installed)
```

`make scan` also uses `gitleaks`, `govulncheck` and Trivy.

Run the Sysbox image smoke test when you change native desktop code. Sysbox is a container runtime. The smoke test starts the desktop image and checks its main functions. Run it with `.github/scripts/desktop-smoke.sh IMAGE [RUNTIME]`. Run the [live contract checks](docs/native-tool-validation.md) when you change model tools.

You can install local hooks with `pre-commit install`. See `.pre-commit-config.yaml`.

## Commit messages

Use [Conventional Commits](https://www.conventionalcommits.org/). Start each message with one of these prefixes: `feat:`, `fix:`, `sec:`, `ci:`, `docs:`, `test:`, `refactor:` or `chore:`.

For a breaking change, use `feat!:` and add a `BREAKING CHANGE:` footer. The footer is the last paragraph of the commit message, after a blank line.

## Changelog

Add each user-visible change to `CHANGELOG.md` under `## [Unreleased]`. A user-visible change is a change that a user or an operator can see, for example a new feature, a fix or a changed behavior. Write the entry in the style of the existing entries. Put it under a sub-heading such as `### Security`, `### Added`, `### Changed` or `### Fixed`.

## Security-relevant changes

Some changes touch the socket proxy (`internal/sockproxy/`), the firewall (`deploy/firewall.sh`), authentication (`internal/gateway/`) or container hardening (`Dockerfile`, `image/Dockerfile` and `deploy/*.yml`). Add a "Security impact" section to the pull request for each of these changes. See [AGENTS.md](AGENTS.md#security-boundaries-do-not-weaken).

## License

You agree to this when you contribute: the GPL-3.0 licenses your contribution, like the rest of the project.
