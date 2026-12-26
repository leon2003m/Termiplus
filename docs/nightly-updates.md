# Nightly upstream updates

This page describes how new Open WebUI and Open Terminal releases reach the live stack without manual work.

The repository holds the tools. The host timer and the host config live outside the repository. The repository does not ship a timer. Create one on the host. Every host detail comes from a config file. No path, user name or token is stored in the repository.

## First run

1. Copy [`scripts/nightly.conf.example`](../scripts/nightly.conf.example). Set the required keys. Keep the file private (mode 600).
2. Run `NIGHTLY_CONF=<file> scripts/nightly.sh --dry-run --force-window`. The plan shows what the script would do.
3. Run `NIGHTLY_CONF=<file> scripts/nightly.sh --force-window` once by hand.
4. Create the host timer. It must start `scripts/nightly.sh` with `NIGHTLY_CONF` set.

The E2E step needs a disposable VM. See [`test/integration/owui-browser/README.md`](../test/integration/owui-browser/README.md). The user of `FORGE_API` needs the right to open pull requests. The user of the `origin` git credentials needs the right to push to `dev`. Deploy needs a config file for [`deploy/live-update.sh`](../deploy/live-update.sh). See [deploy-alpha.md](deploy-alpha.md) for the stack.

`FORGE_API` is a command. The script calls it as `$FORGE_API METHOD PATH [curl options]`. It must add the authentication itself. It prints the response body.

## Pipeline

1. A host timer starts `scripts/nightly.sh` with `NIGHTLY_CONF` set.
2. The guards run. A failed guard ends the run quietly and writes the reason to the log.
3. `scripts/upstream-check.sh` reads the pins. It asks the GitHub API for the latest release of each upstream. The script ignores prereleases and drafts. The script never lowers a pin. If the detection fails, the run is red. The script sends one notification for each outage.
4. If nothing is new and `dev` has not moved since the last green run, the run ends. A pending deploy (see "Deploy retry") is the exception.
   If an open pull request from the branch `chore/upstream-owui-<v>-ot-<v>` exists for the same target versions, the run ends quietly. The script notifies once ("PR #N for these versions is still open"). The branch name must match exactly. If the branch exists on `origin` without an open pull request, the run also ends quietly and notifies once. The script never creates a second branch for the same versions.
5. The script creates a worktree of `origin/dev` and applies the new pins. Then it reads the pins again. If they differ from the detected versions, the run is red. A release can land between the detection and the apply step.
6. After an Open Terminal bump, the script runs `LOCK_CMD` (default `make lock-python-shipped`, needs docker). This regenerates the shipped locks. The lock then matches `OPEN_TERMINAL_VERSION` and `make lint` passes. If the lock regeneration fails, the run is red and no pull request is opened.
7. The script runs `CHECK_CMD` (default `make check`). Any finding fails the run. Do not add an allowlist or a bypass.
8. The script starts the VM, waits for ssh and runs `test/integration/owui-browser/remote.sh` with `BUILD=1`. The script always stops the VM at the end, also after a failure or a timeout.
9. The script reads `results.json` of the E2E run. The file must exist and must be a non-empty list. Each check must have the status `PASS`. Otherwise the run is red.
10. If all is green, the script commits the bump on `chore/upstream-owui-<v>-ot-<v>` and pushes only that branch. A leftover local branch of the same name is reset. The commit holds the pins and, after an Open Terminal bump, both shipped lock files (`image/requirements-open-terminal.lock`, `image/desktop/requirements-workspace.lock`). The script never pushes `main`, never force-pushes and never creates tags.
11. The script opens a pull request to `dev` through the Forgejo API. It polls the commit status:
    - The combined state must be `success`.
    - Each context in `REQUIRED_CONTEXTS` must be present with state `success`. The default contexts are `CI / lint (pull_request)` and `CI / test (pull_request)`.
    - The wait ends at the hard stop at the latest.
    - If CI fails or the wait ends, the pull request stays open, the run is red and nothing is merged.
12. The script merges locally. It does not use the Forgejo merge API. That API writes the bot identity. The GitHub mirror gate rejects that identity. The merge has these parts:
    - Checks. The script checks two things. The pull request head is the tested commit. `dev` is the same as at the start of the run. If a check fails, the pull request stays open and the run is red. The script also checks that time remains. After the deadline it does not merge.
    - Merge. The script runs `git merge --no-ff` in the worktree. Author and committer are `GIT_NAME` and `GIT_EMAIL`. The script checks both on the new commit before it pushes.
    - Push. The script pushes the result to `dev`.
    - Confirmation. Forgejo marks the pull request merged when it sees the push. If it does not do so within 30 seconds, the script closes the pull request. The merge is then on `dev`, but the run is red and nothing is deployed.
    - Merge commit. If the pull request has a `merge_commit_sha` and it differs from the pushed commit, the run is red and nothing is deployed. If it has none, the script uses the pushed commit.
13. If `AUTO_DEPLOY=1`, the script runs `deploy/live-update.sh`. See "Deploy retry" and "Time limits" for the conditions. If the deploy succeeds and the Open WebUI version changed, the script calls `$OWUI_HOOK <version>`. If `live-update.sh` fails, the hook is not called.
14. The script sends one short message through `NOTIFY`. The message holds no secret.

If a run is red, nothing is deployed. A red run can leave the bump branch and an open pull request. If Forgejo does not confirm the merge, the merge is already on `dev`. The message names the reason. Most messages also name the artifact directory. Every failure path sends a message, also a failed fetch, a failed detection and a failed commit.

## Deploy retry

The script writes `STATE_DIR/deploy-pending` before it starts a deploy. It removes the file after a healthy deploy. If the deploy fails or the script skips it, the file stays. `STATE_DIR/last-green` already holds the merged commit. The next night the script finds the file and deploys the same commit again. It runs no new checks, because CI and the E2E run tested this tree. The retry runs only if `dev` is still the pending commit. If `dev` has moved, the script ignores the file and sends one notification. Deploy that case by hand.

If `live-update.sh` exits with 2, the stack is unhealthy after the rollback. The script sends a message and removes the file. It does not retry. Fix the stack by hand.

A night with new commits on `dev` but no upstream release runs the checks only. It does not deploy.

## Python locks

The shipped Python locks hold hashes and must match the pins. `make lint` fails if `image/requirements-open-terminal.lock` does not match `OPEN_TERMINAL_VERSION`. The nightly run regenerates both shipped locks in the bump commit. If you run `scripts/upstream-check.sh --apply` by hand after an Open Terminal bump, run `make lock-python-shipped` too.

The nightly run does not refresh the workspace lock (`image/desktop/requirements-workspace.lock`) alone. A refresh without a version bump would open a pull request for each dependency change. To refresh it, run `make lock-python-shipped` and open a pull request by hand.

## Pins

| Upstream | Pin |
|---|---|
| Open Terminal | `ARG OPEN_TERMINAL_VERSION=` in `image/Dockerfile` |
| Open WebUI | the `OWUI_IMAGE` default in `test/integration/owui-browser/run.sh` |

Do not change the form of these two lines. `upstream-check.sh` finds them by pattern.

## Commands

- `scripts/upstream-check.sh` prints `KEY=VALUE` lines. Exit 0 means up to date. Exit 10 means a newer release exists. Exit 2, 3 or 4 means an error (network, rate limit, bad data).
- `scripts/upstream-check.sh --apply` rewrites the pins. `--only owui` or `--only ot` limits it to one upstream.
- `scripts/nightly.sh --dry-run` runs the guards and the detection and prints the plan. It does not fetch or push. It asks the GitHub API for the latest releases, so it needs a network. It creates only `STATE_DIR` and the lock file.
- `scripts/nightly.sh --force-window` ignores the start window and `HARD_STOP` for a manual run. The deadline is then `MAX_MINUTES` only. All other guards stay on.
- `deploy/live-update.sh [--dry-run] --config FILE <commit>` deploys one commit. `--dry-run` prints every command. In a dry run, `SIMULATE_FAIL=1` makes the health check fail so you can read the rollback path.

## Guards

Each guard ends the run quietly.

| Guard | Rule |
|---|---|
| Start window | No start before `WINDOW_START` (01:00) and none after `LATEST_START` (01:50). |
| Lock | `flock` on `LOCK_FILE`. A second run stops. Child processes do not inherit the lock. |
| Owner active | See "Idle guard". Turn it off with `IDLE_GUARD=0`. |
| Busy marker | See "Busy marker". |
| Memory | `MemAvailable` is below `MIN_MEM_GB` (9). If the script cannot read it, the run is skipped. |
| Games | A process matches `GAME_PATTERN`. The default matches Steam games, gamescope, wine and proton. |

The window must lie inside one day. The script stops with exit code 64 and a message if `LATEST_START` is earlier than `WINDOW_START`. It also stops if `HARD_STOP` is not later than `LATEST_START`. A window across midnight is not supported.

## Busy marker

`BUSY_FILE` is empty by default. The guard is then off. If the file does not exist, the guard passes. If the file exists, its first line must be an expiry epoch in seconds. The script ignores the marker, with a warning, in these cases:

- The first line is not an expiry epoch.
- The marker expired.
- The file is older than 12 hours.

## Idle guard

The guard looks only at `loginctl` sessions with `Class=user` that belong to `IDLE_USER` (default: the user that runs the script). It ignores the login-screen greeter, manager sessions and other users.

The guard fails closed. Follow these rules:

- If `loginctl` is missing, or `list-sessions` or `show-session` returns an error, the run is skipped. The skip is counted. On a host without logind, set `IDLE_GUARD=0`.
- If no graphical (x11 or wayland) user session exists, the guard passes.
- If such a session exists, the run continues only if one signal reports idle and no signal reports active.
- Signal 1: `IdleHint` of the session. `yes` is idle. `no` is active. A missing or unreadable value gives no answer.
- Signal 2: `org.freedesktop.ScreenSaver.GetSessionIdleTime` on the user D-Bus (KDE), read with `busctl --user` or `gdbus`. A value of at least `IDLE_MIN_MINUTES` (default 30) is idle. A smaller value is active. If the call fails or the tool is missing, it gives no answer.
- If no signal reports idle, the run is skipped.

The skip line in the log names the session id, the type and the `IdleHint` value.

## Skip counter

`STATE_DIR/skip-count` counts consecutive guard skips. A run that passes the guards resets it. The start window does not count. The script sends a notification on every 3rd consecutive skip. The notification names the reason.

## Time limits

`HARD_STOP` (03:20) is the end of the run. It covers the local checks, the lock step, the VM step and the CI wait. The script computes a deadline from now until `HARD_STOP`. It also applies `MAX_MINUTES`. The earlier time wins.

At the deadline the script stops the commands with `timeout`. The signal reaches the whole process group, so `make`, `docker` and `go` stop too. The script stops the VM and reports "timeout". It does not merge. It does not deploy. The wait for CI also ends at the deadline. The script does not merge after the deadline. It leaves the pull request open and reports red.

A deploy needs time. It starts only if at least `DEPLOY_MIN_SECONDS` (default 900) remain before the deadline. Otherwise the script skips the deploy, reports red and retries the next night. A skipped retry counts as a try, so `DEPLOY_MAX_RETRIES` always ends the loop.

With `AUTO_DEPLOY=1`, the script checks at startup that `LIVE_UPDATE_CONF` names a readable file and that `DEPLOY_MIN_SECONDS` is less than `MAX_MINUTES` times 60. If not, it stops with exit 64.

The retry count is the fourth field of `STATE_DIR/deploy-pending`. After `DEPLOY_MAX_RETRIES` failed retries (default 3) the script drops the pending file, sends one notice and lets the normal run go on. Deploy by hand in that case. A file without the fourth field counts as 0 retries.

Every abnormal exit sends a notice, also when a command fails without a message, or when a signal stops the run. After SIGTERM, SIGINT or SIGHUP the script stops the running command (`CHECK_CMD`, `LOCK_CMD` or the E2E run) and its process group at once, and exits with 143.

If you run the script as a systemd unit, set `TimeoutStopSec` large enough for a rollback of `live-update.sh`, for example 15 minutes. If the stop timeout is shorter, systemd kills the rollback.

A run with `--force-window` ignores `HARD_STOP` and uses only `MAX_MINUTES`.

## Config keys

The file is a shell `KEY=value` file. Keep it private. `scripts/nightly.conf.example` shows every key with a neutral value. The header of `scripts/nightly.sh` documents each key.

- Repository: `REPO_DIR`, `WORK_DIR`, `STATE_DIR`, `ARTIFACT_DIR`, `GIT_NAME`, `GIT_EMAIL`.
- Guards: `WINDOW_START`, `LATEST_START`, `LOCK_FILE`, `IDLE_GUARD`, `IDLE_USER`, `IDLE_MIN_MINUTES`, `BUSY_FILE`, `MIN_MEM_GB`, `GAME_PATTERN`.
- Limits: `HARD_STOP`, `MAX_MINUTES`, `DEPLOY_MIN_SECONDS` (default 900), `DEPLOY_MAX_RETRIES` (default 3).
- VM: `VM_START`, `VM_STOP`, `VM_SSH`, `VM_WAIT_SECONDS`, `E2E_ARGS`, `CHECK_CMD`, `LOCK_CMD`.
- Forgejo: `FORGE_API`, `FORGE_OWNER`, `FORGE_REPO`, `CI_WAIT_MINUTES`, `CI_POLL_SECONDS`, `REQUIRED_CONTEXTS`.
- Deploy and report: `AUTO_DEPLOY` (default 0), `LIVE_UPDATE_CONF`, `OWUI_HOOK`, `NOTIFY`.

`GIT_NAME` and `GIT_EMAIL` are required. They are the author and committer of the bump and merge commits. Use the maintainer identity. The script refuses a bot or AI identity. The script ignores `GIT_AUTHOR_*` and `GIT_COMMITTER_*` from the environment. It checks both commits before it pushes.

`WORK_DIR` is deleted at the start and at the end of a run. The script refuses `/`, `$HOME`, `REPO_DIR` and their parents. If `WORK_DIR` exists, the script accepts it only in these two cases:

- It is an empty directory.
- It is a worktree that the script itself created. The script marks such a worktree with the file `nightly-owned` in the git directory of the worktree.

The script refuses every other path, also a worktree of `REPO_DIR` that a developer made. It does not delete it. Use a dedicated path.

With `AUTO_DEPLOY=1`, `LIVE_UPDATE_CONF` must name a readable file. If not, the script stops at startup with exit 64.

After the bump commit, the script checks the worktree. The checks and the E2E run on the whole worktree, but the commit holds only the pins and the locks. If the worktree has other changes or untracked files, the run is red and nothing is pushed.

`FORGE_API` and `NOTIFY` must authenticate by themselves. Never put a token in the config file. The script writes no secret to the log or to messages. It writes no command line from the config file to the log or to messages. The log and the messages can hold paths (for example the artifact directory), thresholds (for example `MIN_MEM_GB`) and the `IDLE_USER` name.

The `live-update.sh` config uses these keys: `LIVE_DIR`, `PROJECT`, `PROJECT_DIR`, `COMPOSE_FILES`, `REGISTRY`, `TAG`, `BACKUP_DIR`, `BACKUP_FILES`, `HEALTH_PROBE`, `HEALTH_EXPECT`, `HEALTH_RETRIES`, `HEALTH_INTERVAL`, `FIREWALL_TIMER`, `SUDO`, `OWUI_CONTAINER`, `AUTH_PROBE`, `FIREWALL_INSTALL`, `EGRESS_RULES_FILE`, `DNS_UPSTREAM`, `FORWARDER_IP`. The header of the script explains each key.

## Deploy and rollback

Before the first step, `deploy/live-update.sh` compares CPU numbers. The script stops with exit code 64 if a policy asks for more `cpus` than the Docker host has. It also stops if it cannot read one of the two numbers, or if a `cpus` value is not a positive number. Then it changes nothing in the stack. The script needs `python3` for this check. It checks the file that the current Compose files mount. If the update changes one of these Compose files, the log says so. If `POLICIES_FILE` is set and no bind mount holds it, the script logs a warning and continues.

Only one update runs at a time for one `LIVE_DIR`. A second one, scheduled or started by hand, stops with exit code 64.

Before the first step, the script looks for local changes in the checkout. If the update changes one of these files too, the script stops with exit code 64 and names the files. Nothing was changed then.

`deploy/live-update.sh` does these steps:

1. Back up the files in `BACKUP_FILES` to `BACKUP_DIR/<stamp>`. The script creates the directory and copies the files. A file gets its final name only when its copy is complete. The stamp is the time and the process id.
2. Tag the images that the services run now as `:pre-<stamp>`. The script reads them from the containers, because a tag can have moved. For the terminal and the desktop image it uses the current tag. If an image does not exist, the script stops. Build or pull that image first.
3. Check out the commit in `LIVE_DIR` (detached).
4. Build gateway, sockproxy, mcp, terminal and desktop. The script builds the desktop with `image/build-desktop.sh`. So your own `deploy/workspace-packages.lock` in `LIVE_DIR` is used, and a missing or old lock stops the update (see [Workspace packages](workspace-packages.md)). Build dns-forwarder only if `deploy/dns-forwarder` changed.
5. Run `docker compose up -d --no-build --remove-orphans`.
6. Run `firewall.sh --if-needed`. Set `FIREWALL_INSTALL=/opt/termiplus/deploy/firewall.sh`, the path that `deploy/install-firewall.sh` uses. Then the script first installs the script of the deployed commit at that path and runs that copy. Without the key, the script prints a warning and root runs the script in `LIVE_DIR`. See [Run the firewall from a root-owned copy](admin-hardening.md#run-the-firewall-from-a-root-owned-copy).
7. Run the health checks. The script tries 30 times, 5 seconds apart (`HEALTH_RETRIES`, `HEALTH_INTERVAL`). A health check passes in these cases:
   - All project containers run, or ended with exit code 0.
   - Every service of the Compose configuration has a container. The services with a termiplus image run the image of this build. After a rollback, they run the image that they ran before the update.
   - A container that has a healthcheck is healthy. The `mcp` container is healthy only when the names of its sign-in proxies resolve and the gateway answers.
   - If the stack has `mcp-auth`, a request without a token through it answers 401. If it has `desk-auth`, a request without a cookie answers 302, 401 or 403. The host asks the containers at their own addresses with `curl`. No port is published for this. `AUTH_PROBE=0` turns the check off, for hosts that cannot reach container addresses (rootless Docker, Docker Desktop). The 401 comes from `mcp-oidc` and shows the path up to the sign-in proxy. The healthcheck of `mcp` covers the rest.
   - If `HEALTH_PROBE` is set, it prints `HEALTH_EXPECT` (default 401). Without `HEALTH_PROBE`, no probe runs. Set it in production.
   - The firewall watch timer is active.
8. If `OWUI_CONTAINER` is set, update the termiplus tool in that Open WebUI container. If this fails, the script only prints a warning. The deploy stays. If `OWUI_HOOK` upgrades Open WebUI later, let the hook run `integrations/openwebui/update_tool.py` after the upgrade, because a new tool can need the new Open WebUI.

If step 1 or 2 fails, the script stops with exit code 64. It changed nothing in the stack, so it does not roll back.

If a later step fails, the script rolls back. It does these steps in order:

1. Retag the `pre` images.
2. Check out the previous commit.
3. Restore the files in `BACKUP_FILES` from the backup of step 1. A directory then has exactly the saved content: later files in it are deleted.
4. Run `docker compose up`.
5. Run the firewall step. With `FIREWALL_INSTALL`, it installs the script of the previous commit again.
6. Run the health checks again.

The copy keeps the mode and the owner where the script user can.

Rollback restores only the termiplus images, the checkout and the files in `BACKUP_FILES`. It does not restore volumes or databases. The backup keeps the full path of each file, so two files in `BACKUP_FILES` can have the same name. The script does not delete old `:pre-<stamp>` tags. Remove them by hand.

After the images are tagged, the signals SIGTERM, SIGINT and SIGHUP start the rollback. Then the script exits with 3 if the rollback made the stack healthy, or with 2 if the stack is not healthy.

Exit 1 means the failed update was rolled back. Exit 2 means the stack is unhealthy after the rollback and needs manual action. Exit 3 means a signal interrupted the update and the rollback made the stack healthy again. Exit 64 means the script refused the update, or the backup or the `:pre` tags failed. It changed nothing in the stack. `nightly.sh` reports exit 2 as "UNHEALTHY" and exit 64 as "REFUSED".

The script does not update the Open WebUI chat service. It prints `OWUI_TARGET_VERSION=<ver>` for the caller.
