---
type: process
status: stub
consumes: []
produces: []
---

# nightly-update

A host timer runs `scripts/nightly.sh`: a new Open WebUI or Open Terminal release is pinned, tested in a disposable VM, merged to `dev` and, if enabled, deployed with rollback.

## Input → Movement → Output

`scripts/upstream-check.sh` compares the pins (`ARG OPEN_TERMINAL_VERSION` in `image/Dockerfile`, the `OWUI_IMAGE` default in `test/integration/owui-browser/run.sh`) with the latest GitHub releases. `scripts/nightly.sh` applies the bump in a temporary worktree of `origin/dev`, regenerates the shipped Python locks after an Open Terminal bump (`LOCK_CMD`, default `make lock-python-shipped`; failure means no PR), runs `make check` and the browser E2E in the VM, pushes one `chore/upstream-*` branch (never a second one while a PR for the same versions is open), opens a PR, waits for the Forgejo CI contexts in `REQUIRED_CONTEXTS` (never past the hard stop) and merges it locally with `git merge --no-ff` under the maintainer identity (`GIT_NAME`, `GIT_EMAIL`, both required; an empty or bot identity stops the run before any work), then pushes `dev`; if Forgejo does not mark the PR merged, the run is red and nothing is deployed. The Forgejo merge API is not used, because it writes the bot identity that the mirror gate rejects. The merged SHA is `merge_commit_sha` of the PR. With `AUTO_DEPLOY=1`, `deploy/live-update.sh` builds, restarts, health-checks and rolls back on failure (images and `BACKUP_FILES`). The idle guard fails closed and only looks at the run user's `Class=user` sessions; repeated guard skips send a notice.

## Why this shape

Nothing reaches `dev` or the live stack unless every check is green. Guards keep the run away from the owner's work. All host details come from a config file, so the repo holds no host paths. Security checks are never bypassed.

## Steps

1. Pin detection and rewrite: `scripts/upstream-check.sh`.
2. Guards, VM run, PR, CI wait, merge, deploy order: `scripts/nightly.sh`.
3. Deploy and rollback: `deploy/live-update.sh`.

## If you change this

- **Hits:** the two pin lines above must keep their exact form; `upstream-check.sh` matches them by regex.
- **Hits:** `image/requirements-open-terminal.lock` and `image/desktop/requirements-workspace.lock` (regenerated with every Open Terminal bump; `make lint` checks the first against `OPEN_TERMINAL_VERSION`).
- **Hits:** `test/nightly/test_nightly.sh` (stub tests for the guards, CI status, local merge identity and guards, lock regeneration).
- **Does not hit:** runtime code, `deploy/firewall.sh` (only called with `--if-needed`).

## Surfaces

| Surface | Role |
|---|---|
| host timer (outside this repo) | starts `nightly.sh` with `NIGHTLY_CONF` |
| Forgejo API | PR, CI status, merged state |
| `origin` git push | merge commit to `dev` |
| disposable VM | E2E |

## See

- Source: `scripts/`, `deploy/live-update.sh`, [docs/nightly-updates.md](../../docs/nightly-updates.md)
