# Nightly upstream updates

This page describes how new Open WebUI and Open Terminal releases reach the live stack without manual work.

The repository holds the tools. The host timer and the host config live outside the repository. Every host detail comes from a config file. No path, user name or token is stored in the repository.

## Pipeline

1. A host timer starts `scripts/nightly.sh` with `NIGHTLY_CONF` set.
2. The guards run. A failed guard ends the run quietly and writes the reason to the log.
3. `scripts/upstream-check.sh` reads the pins and asks the GitHub API for the latest release of each upstream. Prereleases and drafts are ignored. A pin is never lowered.
4. If nothing is new and `dev` has not moved since the last green run, the run ends.
5. The script creates a worktree of `origin/dev`, applies the new pins and runs `make check`. Any finding of `make check` fails the run. No allowlist or bypass is ever added.
6. The script starts the VM, waits for ssh and runs `test/integration/owui-browser/remote.sh` with `BUILD=1`. The VM is always stopped at the end, also after a failure or a timeout.
7. If all is green, the script commits the bump on `chore/upstream-owui-<v>-ot-<v>` and pushes only that branch. It never pushes `main`, never force-pushes and never creates tags.
8. The script opens a pull request to `dev` through the Forgejo API. It polls the commit status until the required CI is green. It merges only after that. If CI fails or times out, the pull request stays open.
9. If `AUTO_DEPLOY=1`, the script runs `deploy/live-update.sh`. If that succeeds and the Open WebUI version changed, it calls `$OWUI_HOOK <version>`. If `live-update.sh` fails, the hook is not called.
10. The script sends one short message through `NOTIFY`. The message holds no secret.

If a run is red, nothing is pushed, merged or deployed. The message names the failed check and the artifact directory.

## Pins

| Upstream | Pin |
|---|---|
| Open Terminal | `ARG OPEN_TERMINAL_VERSION=` in `image/Dockerfile` |
| Open WebUI | the `OWUI_IMAGE` default in `test/integration/owui-browser/run.sh` |

Do not change the form of these two lines. `upstream-check.sh` finds them by pattern.

## Commands

- `scripts/upstream-check.sh` prints `KEY=VALUE` lines. Exit 0 means up to date. Exit 10 means a newer release exists. Exit 2, 3 or 4 means an error (network, rate limit, bad data).
- `scripts/upstream-check.sh --apply` rewrites the pins. `--only owui` or `--only ot` limits it to one upstream.
- `scripts/nightly.sh --dry-run` runs the guards and the detection and prints the plan. It changes nothing and does not fetch.
- `scripts/nightly.sh --force-window` ignores the start window for a manual run. All other guards stay on.
- `deploy/live-update.sh [--dry-run] --config FILE <commit>` deploys one commit. `--dry-run` prints every command. In a dry run, `SIMULATE_FAIL=1` makes the health check fail so you can read the rollback path.

## Guards

Each guard ends the run quietly.

| Guard | Rule |
|---|---|
| Start window | No start before `WINDOW_START` (01:00) and none after `LATEST_START` (01:50). |
| Lock | `flock` on `LOCK_FILE`. A second run stops. |
| Owner active | A local graphical session (x11 or wayland) that is active and not idle. Turn it off with `IDLE_GUARD=0`. |
| Busy marker | `BUSY_FILE` exists. Its first line is an expiry epoch in seconds. The marker is ignored, with a warning, if it is missing, unreadable, expired, or if the file is older than 12 hours. |
| Memory | `MemAvailable` is below `MIN_MEM_GB` (9). |
| Games | A process matches `GAME_PATTERN`. The default matches Steam games, gamescope, wine and proton. |

## Time limits

`HARD_STOP` (03:20) is the end of the VM step. The script computes a timeout from now until `HARD_STOP`. It also applies `MAX_MINUTES`. When the limit is reached, the script stops the VM, marks the run as "timeout", reports it, and does not merge or deploy. If the wait for CI ends after `HARD_STOP`, the script merges but does not deploy. It reports this, and you deploy by hand.

## Config keys

The file is a shell `KEY=value` file. Keep it private. `scripts/nightly.conf.example` shows every key with a neutral value. The header of `scripts/nightly.sh` documents each key.

- Repository: `REPO_DIR`, `WORK_DIR`, `STATE_DIR`, `ARTIFACT_DIR`, `GIT_NAME`, `GIT_EMAIL`.
- Guards: `WINDOW_START`, `LATEST_START`, `LOCK_FILE`, `IDLE_GUARD`, `BUSY_FILE`, `MIN_MEM_GB`, `GAME_PATTERN`.
- Limits: `HARD_STOP`, `MAX_MINUTES`.
- VM: `VM_START`, `VM_STOP`, `VM_SSH`, `VM_WAIT_SECONDS`, `E2E_ARGS`, `CHECK_CMD`.
- Forgejo: `FORGE_API`, `FORGE_OWNER`, `FORGE_REPO`, `CI_WAIT_MINUTES`, `CI_POLL_SECONDS`.
- Deploy and report: `AUTO_DEPLOY` (default 0), `LIVE_UPDATE_CONF`, `OWUI_HOOK`, `NOTIFY`.

`FORGE_API` and `NOTIFY` must authenticate by themselves. Never put a token in the config file. The script never writes config values to the log or to messages.

The `live-update.sh` config uses these keys: `LIVE_DIR`, `PROJECT`, `PROJECT_DIR`, `COMPOSE_FILES`, `REGISTRY`, `TAG`, `BACKUP_DIR`, `BACKUP_FILES`, `HEALTH_PROBE`, `HEALTH_EXPECT`, `HEALTH_RETRIES`, `HEALTH_INTERVAL`, `FIREWALL_TIMER`, `SUDO`.

## Deploy and rollback

`deploy/live-update.sh` does these steps:

1. Tag the current images as `:pre-<stamp>`. Missing images are skipped.
2. Back up the files in `BACKUP_FILES` to `BACKUP_DIR/<stamp>`.
3. Check out the commit in `LIVE_DIR` (detached).
4. Build gateway, sockproxy, mcp, terminal and desktop. Build dns-forwarder only if `deploy/dns-forwarder` changed.
5. Run `docker compose up -d --no-build --remove-orphans`.
6. Run `firewall.sh --if-needed`. The script does not change `firewall.sh`.
7. Run the health checks with retries. All project containers must run, and be healthy where a healthcheck exists. `HEALTH_PROBE` must print `HEALTH_EXPECT`. The firewall watch timer must be active.

If a step fails, the script rolls back. It retags the `pre` images, checks out the previous commit, runs compose up and the firewall step, and checks the health again. Exit 1 means the failed update was rolled back. Exit 2 means the stack is still unhealthy and needs manual action.

The script does not update the Open WebUI chat service. It prints `OWUI_TARGET_VERSION=<ver>` for the caller.
