---
type: process
status: stub
consumes: []
produces: []
---

# nightly-update

A host timer runs `scripts/nightly.sh`: a new Open WebUI or Open Terminal release is pinned, tested in a disposable VM, merged to `dev` and, if enabled, deployed with rollback.

## Input → Movement → Output

`scripts/upstream-check.sh` compares the pins (`ARG OPEN_TERMINAL_VERSION` in `image/Dockerfile`, the `OWUI_IMAGE` default in `test/integration/owui-browser/run.sh`) with the latest GitHub releases. `scripts/nightly.sh` applies the bump in a temporary worktree of `origin/dev`, runs `make check` and the browser E2E in the VM, pushes one `chore/upstream-*` branch, opens a PR, waits for Forgejo CI and merges it. With `AUTO_DEPLOY=1`, `deploy/live-update.sh` builds, restarts, health-checks and rolls back on failure.

## Why this shape

Nothing reaches `dev` or the live stack unless every check is green. Guards keep the run away from the owner's work. All host details come from a config file, so the repo holds no host paths. Security checks are never bypassed.

## Steps

1. Pin detection and rewrite: `scripts/upstream-check.sh`.
2. Guards, VM run, PR, CI wait, merge, deploy order: `scripts/nightly.sh`.
3. Deploy and rollback: `deploy/live-update.sh`.

## If you change this

- **Hits:** the two pin lines above must keep their exact form; `upstream-check.sh` matches them by regex.
- **Does not hit:** runtime code, `deploy/firewall.sh` (only called with `--if-needed`).

## Surfaces

| Surface | Role |
|---|---|
| host timer (outside this repo) | starts `nightly.sh` with `NIGHTLY_CONF` |
| Forgejo API | PR, CI status, merge |
| disposable VM | E2E |

## See

- Source: `scripts/`, `deploy/live-update.sh`, [docs/nightly-updates.md](../../docs/nightly-updates.md)
