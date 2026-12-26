---
type: process
status: stub
consumes: []
produces: []
---

# nightly-update

A host timer runs `scripts/nightly.sh`: a new Open WebUI or Open Terminal release is pinned, tested in a disposable VM, merged to `dev` and, if enabled, deployed with rollback.

## Input → Movement → Output

`scripts/upstream-check.sh` compares the pins (`ARG OPEN_TERMINAL_VERSION` in `image/Dockerfile`, the `OWUI_IMAGE` default in `test/integration/owui-browser/run.sh`) with the latest GitHub releases. `scripts/nightly.sh` applies the bump in a temporary worktree of `origin/dev` and re-reads the pins (a mismatch with the detected versions is red). After an Open Terminal bump it regenerates the shipped Python locks (`LOCK_CMD`, default `make lock-python-shipped`; failure means no PR). It runs `make check` and the browser E2E in the VM; an E2E run without a usable, non-empty `results.json` is red. All long commands run under plain `timeout` (no `--foreground`), so the deadline kills the whole process group, and they do not inherit the lock fd. It pushes one `chore/upstream-*` branch (never a second one while a PR with exactly that branch is open; a leftover local branch is reset with `checkout -B`), opens a PR, waits for the Forgejo CI contexts in `REQUIRED_CONTEXTS` (never past the hard stop) and merges it locally with `git merge --no-ff` under the maintainer identity (`GIT_NAME`, `GIT_EMAIL`, both required; `GIT_AUTHOR_*`/`GIT_COMMITTER_*` from the environment are overridden, both commits are checked before the push). Then it pushes `dev`; if Forgejo does not mark the PR merged, the run is red and nothing is deployed. The Forgejo merge API is not used, because it writes the bot identity that the mirror gate rejects. The merged SHA is `merge_commit_sha` of the PR, or the pushed commit if the PR has none. With `AUTO_DEPLOY=1`, `STATE_DIR/deploy-pending` is written, then `deploy/live-update.sh` runs if at least `DEPLOY_MIN_SECONDS` remain before the deadline; it builds, restarts, health-checks and rolls back on failure (images and `BACKUP_FILES`; also on SIGTERM/INT/HUP, then exit 3 if the rollback is healthy and exit 2 if not). A failed or skipped deploy keeps the pending file (a skipped retry counts as a try), and the next night deploys the same commit again while `dev` has not moved (exit 2 of `live-update.sh` is not retried). The pending file holds a retry counter (4th field); after `DEPLOY_MAX_RETRIES` (default 3) failed retries it is dropped with one notice and the normal path runs. The idle guard fails closed, also when its probe fails (no `loginctl`, `list-sessions` or `show-session` error), and only looks at the run user's `Class=user` sessions; repeated guard skips send a notice. The window config is validated (`LATEST_START` not before `WINDOW_START`, `HARD_STOP` after `LATEST_START`; exit 64). Every failure path sends a notice (`finish_red`); an EXIT trap and the TERM/INT/HUP trap notify too when no result was sent (exit 143 for a signal). An existing `WORK_DIR` is removed only if it is an empty directory or a worktree that the script created (marker `nightly-owned` in its git directory); a developer worktree is refused. After the bump commit the worktree must be clean, else the run is red. With `AUTO_DEPLOY=1`, a readable `LIVE_UPDATE_CONF` and `DEPLOY_MIN_SECONDS` below `MAX_MINUTES*60` are checked at startup (exit 64). A signal stops the running command and its process group. All `git` calls run with the lock fd closed. Local checks that end with 124 or 137 are a timeout.

## Why this shape

Nothing reaches `dev` or the live stack unless every check is green. Guards keep the run away from the owner's work. All host details come from a config file, so the repo holds no host paths. Security checks are never bypassed.

## Steps

1. Pin detection and rewrite: `scripts/upstream-check.sh`.
2. Guards, VM run, PR, CI wait, merge, deploy order: `scripts/nightly.sh`.
3. Deploy and rollback: `deploy/live-update.sh`. It holds `flock` on `LIVE_DIR` (a second run exits 64). Before any step, `check_cpus` exits 64 when a policy asks for more `cpus` than `docker info` reports; `nightly.sh:do_deploy` reports that as refused. With `OWUI_CONTAINER` set, it then updates the tool in the Open WebUI database (`integrations/openwebui/update_tool.py`). It saves the old source in the backup directory first. A failure or a later rollback does not undo or fail the deploy. The health step also asks `mcp-auth` (401 without a token) and `desk-auth` (302/401/403 without a cookie) at their container addresses (`probe_auth`; `AUTH_PROBE=0` turns it off). With `FIREWALL_INSTALL`, root runs a root-owned installed copy of the deployed commit's `firewall.sh` (`install_firewall`), passed the `Environment=` of `termiplus-firewall.service` (`firewall_env`); the rollback installs the previous commit's script. `read_deployed` records the image IDs that the services run; `step_tag_pre` tags those as `:pre-<time>-<pid>`, and `check_services` compares every termiplus service with the built image (after a rollback: with the recorded one) and wants a container for every service. A failed `backup` or `tag_pre` step exits 64 without a rollback. The desktop is built by `image/build-desktop.sh` (local package lock).

## If you change this

- **Hits:** the two pin lines above must keep their exact form; `upstream-check.sh` matches them by regex.
- **Hits:** `image/requirements-open-terminal.lock` and `image/desktop/requirements-workspace.lock` (regenerated with every Open Terminal bump; `make lint` checks the first against `OPEN_TERMINAL_VERSION`).
- **Hits:** `STATE_DIR/deploy-pending` (the retry state) and the config key `DEPLOY_MIN_SECONDS` and `DEPLOY_MAX_RETRIES` in `scripts/nightly.conf.example`.
- **Hits:** `test/nightly/test_nightly.sh` (stub tests for the guards, CI status, local merge identity and guards, lock regeneration, process-group timeout, E2E result check, WORK_DIR check, deploy retry, `live-update.sh` signal rollback, and full runs against a fake origin, Forgejo and release API on loopback).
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
