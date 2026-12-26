# Changelog

All notable changes to this project are documented here. The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project uses [Semantic Versioning](https://semver.org/).

## [Unreleased]

### Upgrade notes

- Open WebUI 0.14 gives a browser no token to copy. A browser session uses
  cookies only. A bearer from the sign-in API expires after 15 minutes. Use
  an API key for scripts that run longer.
- Open WebUI 0.14 no longer proxies the ports of a machine
  (`/api/v1/machines/<id>/proxy/...` answers 403). `/ports` still lists them.
  To preview a local app, open it in the Browser tab. This needs the desktop
  image.
- Open Terminal 0.19 replaces the Browser, Desktop and user-terminal tools
  with `manage_browser`, `manage_desktop` and `manage_terminal`. Update
  prompts that name the old tools.
- If Open WebUI reports `Not Found` for a tool after the upgrade, save the
  machine settings again or restart Open WebUI.
- Back up the Open WebUI database before you upgrade Open WebUI.
- Keep the machine setting "Open WebUI Access" off. Termiplus has not tested
  it.
- A workspace that still runs an Open Terminal 0.18.9 image keeps its console
  preview. Recreate it to get the new tools.
- Update the gateway and the MCP server together. The control call `POST
  /control/v1/user/restore` changed.
- Remove `OAUTH_MERGE_ACCOUNTS_BY_EMAIL` from Open WebUI if you used the
  printed settings of an older `setup-alpha.sh`. In an existing Keycloak realm,
  stop users from changing their own e-mail address (`docs/deploy-alpha.md`,
  section 6).
- Bundled Keycloak: run the two documented `kcadm` commands. Then block
  `/admin` and `/realms/master` at your reverse proxy. The admin console is at
  `http://127.0.0.1:8180/admin`.
- Move the checkout out of `/opt/termiplus`, run `sudo
  deploy/install-firewall.sh`, then set `FIREWALL_INSTALL` in the config of
  `deploy/live-update.sh`. The script prints a warning while this key is not
  set.

### Security

- The Open WebUI tool no longer follows redirects, which would have sent the
  token of the user and the plugin key to the target. Update the tool in Open
  WebUI.
- The firewall refuses a host where Docker does not send forwarded traffic to
  `DOCKER-USER` (nftables backend, or `"iptables": false`). Before, it reported
  success there, but the workspaces could reach private networks. It now drops
  all workspace traffic until Docker is set up correctly.
- The firewall also drops traffic from the sandbox bridge with a foreign source
  address.
- `setup-alpha.sh` no longer tells you to merge Open WebUI accounts by e-mail.
  With an address that nobody checked, a user could take over an account.
- In new Keycloak realms, users cannot change their own e-mail address.
- The boot guard of the firewall stays until the bridge ports are locked.
  Before, a failed port lock left the host without the guard.

### Added

- Each release attaches `docker-compose.images*.yml`. These Compose overlays pin
  the termiplus images by digest (README, "Images pinned by digest").
- Before a release can be approved, CI starts the complete stack from the tagged
  commit and checks that every service is healthy and that a request without a
  token is refused.
- `FIREWALL_INSTALL` in the config of `deploy/live-update.sh`: root then runs a
  root-owned copy of `firewall.sh`, not the one in the git checkout. See "Run the
  firewall from a root-owned copy" in `docs/admin-hardening.md`.
- `deploy/live-update.sh` also checks the sign-in: `mcp-auth` and `desk-auth` must
  refuse or redirect a request without a sign-in, or the update is rolled back.
  It needs `curl` on the host; `AUTH_PROBE=0` turns this off.
- `deploy/.env.example` lists every setting for `deploy/.env` with its default.
- `integrations/openwebui/update_tool.py` updates the termiplus tool in a
  running Open WebUI container. It needs no admin credential and keeps the
  valves and access grants. `deploy/live-update.sh` runs it after each deploy
  when `OWUI_CONTAINER` is set.
- Each user can choose the size of a persistent desktop in the console, if its
  policy has `desktop_size_choice: true` (new, default off; the shipped
  `default` policy has it). Set it only for an image that supports
  `desktop_size`. The workspace restarts when it runs. The system prompt names
  the size of the user's desktop. With `BACKUP_DIR` set, the shared tool schema
  of such a policy no longer names a fixed size. `user/archive` also removes the
  user's stored sizes and reports an error, to be retried, when it cannot.
- Policy field `desktop_size` sets the screen size of a desktop, width 1024 to
  2560 and height 720 to 1600, both even numbers.
- The gateway and the MCP server write one `DENY` log line for each refused
  key, peer or identity. The line has the method, path, client address and
  reason. It has no keys, headers or query, and tokens in the path are
  replaced. The limit is 60 lines for each one-minute window. After that, only
  the number of dropped lines is logged.
- `sudo deploy/install-firewall.sh` installs a root-owned copy of the firewall
  script and all systemd units, and starts the boot guard before the first
  start of the stack. You can run it again at any time.
- Admins see homes that were not restored for a returning user in the console.
  They can restore again or mark the record as resolved.
- `setup-alpha.sh` creates the secrets of the base stack and adds a missing
  `DOCKER_GID`. It stops if the `key_secret` of the deployment is in another
  directory.

### Changed

- The shipped desktop policies use a 1920x1080 screen (was 1280x800) and 4 CPUs
  (was 2); without `desktop_size` the size stays 1280x800. A larger screen needs
  more CPU and sends larger screenshots to the model. The upgrade recreates all
  desktop workspaces on their next use: homes stay, temporary desktops lose
  their files.
- Upgrade note: upgrade the desktop image together with the gateway. Rebuild
  your own desktop images (`TERMINAL_IMAGE`, `EXTRA_IMAGES`) before a policy
  sets `desktop_size`; an older image stays at 1280x800 and clicks then land in
  the wrong place. If clicks still land in the wrong place after a size change,
  save the machine settings in Open WebUI again or restart Open WebUI.
- `setup-alpha.sh` and `live-update.sh` stop before they change anything when a
  policy asks for more `cpus` than the Docker host has, or has no positive
  number as `cpus`. On a smaller host, lower `cpus`.
- The console starts your persistent workspace when you open the page, if it
  does not run.
- Admins set workspace entitlements with a form. The JSON text is still there
  under "Edit as JSON".
- The network policy in the console explains what is allowed and what is
  blocked, shows each rule as a sentence, and offers a rule for a DNS entry that
  has none.
- A workspace that ran before a restore runs again after it, also when the
  restore fails. If none ran, the console starts one, if you may start it. The
  `manage_snapshots` tool never starts a workspace that was not running.
- The console shows how many backups exist, for example "3 of 5 backups".
- At the backup limit, "Back up now" in the console asks before it deletes the
  oldest backup. The yes covers only the backups shown: if the list changed
  meanwhile, nothing is deleted.
- After "Wipe home" the console reloads the backup list and its count.
- At the backup limit, "Wipe home" tells you to delete a backup first.
- The confirmation of "Remove" says what is deleted and what stays.
- The session cards in the console show the workspace description.
- Set `IDLE_TIMEOUT` and `MAX_RUNNING` in `deploy/.env`. Before, the Compose
  file fixed them to 30 minutes and 50 workspaces. These stay the defaults.
- The console has no "Start a workspace" section any more.
- Upgrade to Open Terminal 0.19.4 (`image/Dockerfile`). The shipped Python
  lock files are regenerated.
- Upgrade to Open WebUI 0.14.3. The browser E2E pins this image.
- The Open WebUI tool is version 0.7.0 and requires Open WebUI 0.14.0 or
  newer. Update the tool in Open WebUI.
- A backup is refused if termiplus could not restore it, for example because of
  a named pipe or a backslash in a file name. The message names the file. "Wipe
  home" and the archive of a departed user need such a backup, so they stop
  too.
- If the entitlements file names workspaces that do not exist, the error of the
  MCP server names the file and all these workspaces. It still refuses to
  start.
- If a home does not fit `HOME_VOLUME_SIZE`, the user sees the reason. The
  README explains how to move such a home.
- A release needs the full CI, the gVisor integration test and the full stack
  test of the tagged commit before it can be approved. The images get their
  version tags only after all of them are built, scanned and signed. An image
  with a HIGH or CRITICAL vulnerability that has a fix stops the release.

### Fixed

- The shipped desktop policies allow 2048 processes and threads (was 512). The
  built-in browser and a browser on the desktop together reached the old limit,
  and programs then failed to start. The cap of the socket proxy (`MAX_PIDS`)
  is unchanged. If you have your own `policies.json`, raise `pids` there. The
  gateway recreates the workspaces on their next use; the homes stay.
- The desktop no longer shows a panel launcher without a program (a rocket
  icon that did nothing). Older homes could have one.
- "Wipe home" and "Restore" in the console finish also when the browser loses
  the connection. A browser on the Docker host can lose it when the workspace
  stops. Before, the wipe then stopped without a change ("Failed to fetch").
- The desktop skill tells the model to read long web pages in the terminal,
  because a browser action returns the whole page. The context size that the
  workspace tools need is documented in `docs/native-integration.md`.
- The console desktop preview uses `POST /desktop/manage`. Open Terminal
  0.19.4 removed `GET /desktop/screenshot`.
- The gateway adds the pixel-coordinate guidance to `manage_desktop`. Without
  this change, models got no guidance with Open Terminal 0.19.4.
- The desktop context text and the plugin name the tool `manage_desktop`.
- A busy workspace that needs long to stop no longer makes a restart, a reset or
  a size change fail. The gateway tries again, and the console waits longer:
  `desk-auth` gave up after 30 seconds, now after 1 hour.
- "Back up now" in the console no longer deletes the oldest backup without a
  question.
- With `MCP_AUTH=proxy`, Docker reported the `mcp` container of 1.3.1 as
  unhealthy although it worked, and `deploy/live-update.sh` rolled the update
  back. The healthcheck was refused by the new rule that the MCP listener
  answers only `mcp-oidc`. The rule is unchanged. The check now asks a path that
  answers only inside the container. It is healthy only when the names of the
  sign-in proxies resolve and the gateway answers.
- The install steps now include `termiplus-firewall.service`. This unit
  applies the full firewall rules as soon as Docker starts.
- A missing workspace image is now named in the error for the user and in the
  gateway log. Before, every start failed with only `terminal unavailable`.
  The gateway also checks its images every minute and logs a warning when one
  is gone. `docker image prune -a` deletes the workspace image while no
  workspace container exists.
- A backup or download that breaks off is an error. Before, it could be stored
  as a complete backup, and "Wipe home" could then delete the home.
- A restore checks the whole backup before it changes the home or stops a
  workspace.
- No workspace can write to a home between its backup and its removal.
- When a departed user comes back, termiplus restores exactly the homes that it
  removed. It never writes over an existing home, and it tries again after a
  failure. An empty user list from the identity provider changes nothing.
- A long download, upload or streamed answer counts as use. The gateway no
  longer stops or deletes the workspace during the transfer.
- The count of open sessions stays correct when the gateway checks a workspace
  again. Before, a workspace could stay "in use" forever.
- When a new temporary sandbox is refused, the gateway no longer deletes an old
  one first. It never deletes a sandbox that is in use to make room.
- On a stop or update, the gateway waits up to 10 seconds for active requests.
- Two entitlement changes at the same time can no longer leave a different
  policy in memory than on disk.
- A failed rotation of the audit log no longer stops the audit log.
- The firewall reads `FORWARDER_IP` from `deploy/.env` and refuses an address
  outside 172.30.0.3 to 172.30.0.127.
- A failed backup in `deploy/live-update.sh` can no longer overwrite your
  configuration. The update stops with exit code 64 and does not touch the
  stack.
- `deploy/live-update.sh` restores the images that really ran before, and
  checks that every service has a container and that the termiplus services run
  the right image. Only one update runs at a time for one checkout.
- `deploy/live-update.sh` stops before any change when your checkout has local
  changes in a file that the update changes too. Before, the update failed
  halfway each time.
- A rollback of `deploy/live-update.sh` restores a directory in `BACKUP_FILES`
  exactly. Before, the copy landed inside the directory.
- `deploy/live-update.sh` keeps your own workspace packages
  (`deploy/workspace-packages.lock`) and stops when the lock is old or missing.
- The documented download of a home replaces an existing file only after a
  complete and valid download.
- The gVisor integration workflow fails when a test fails.
- The integration test scripts remove only what their own run created.
  `test/integration/owui-browser/remote.sh` no longer copies secrets, `.env`
  files or backups to the test VM.
- If a restore into a new home fails, termiplus removes that home again. If it
  cannot, the record says that the home is incomplete until it is restored or
  an admin resolves it.
- A home of a departed user is no longer recorded as kept when Docker gave no
  clear answer to its removal. Before, it was then not restored when the user
  came back.
- One home that cannot be archived no longer stops the cleanup of a departed
  user.
- The import of a home refuses an archive that was cut off, also when the cut
  is exactly between two files.
- A user counts as deleted only after a direct lookup in Keycloak. The check
  changes nothing if more than half of the known users without a record are
  missing, because a wrong realm looks like that.

## [1.3.1] - 2026-12-22

### Upgrade notes

- Docker Engine 26.0 or newer is required. `deploy/setup-alpha.sh` and
  `deploy/firewall.sh` refuse to run on an older engine while `ot-offline`
  exists. Check with `docker version --format '{{.Server.Version}}'`.
- Install and enable the new unit `deploy/termiplus-firewall-boot.service`
  on the host, as the other firewall units. It blocks sandbox traffic after
  a reboot until the full firewall rules apply.
- The socket proxy now refuses to start when `ALLOWED_RUNTIMES` names a
  runtime other than `runsc`, `sysbox-runc` or `io.containerd.runsc.*`.
- With `MCP_AUTH=proxy`, the MCP listener answers only `mcp-oidc`. If your
  oauth2-proxy service has another name, set `MCP_TRUSTED_PEER`.
- Keycloak moves to 26.8.4. Back up the Keycloak database before the
  upgrade.

### Added

- Nightly upstream updates: `scripts/upstream-check.sh` detects new Open WebUI and Open Terminal releases and rewrites the pins. `scripts/nightly.sh` runs the checks and the browser E2E in a disposable VM, merges a green bump to `dev` and can deploy it. `deploy/live-update.sh` deploys a commit to a running stack and rolls back (images and config files) when the health checks fail. After an Open Terminal bump it regenerates the shipped Python locks in the bump commit. The merge waits for the required CI contexts and never outlasts the hard stop, then merges locally under the maintainer identity (the Forgejo merge API would write the bot identity); the idle guard ignores the login screen and fails closed. See [docs/nightly-updates.md](docs/nightly-updates.md).
- Admin guide for confidential workspaces
  ([docs/admin-hardening.md](docs/admin-hardening.md)): isolation limits,
  egress and home choices, the Open WebUI items termiplus depends on, and the
  folder/machine gap in Open WebUI 0.13.5.

### Security

- With `MCP_AUTH=proxy`, the MCP listener answers only connections from
  `mcp-oidc` (setting `MCP_TRUSTED_PEER`). The gateway shares a network with
  this listener; before, a compromised gateway that also had the plugin key
  could set the identity headers and act as any user. Every other peer now
  gets 401.
- The socket proxy now accepts only known sandbox runtimes in
  `ALLOWED_RUNTIMES`: `runsc`, `sysbox-runc` and `io.containerd.runsc.*`.
  Before, only the exact name `runc` was refused, so `io.containerd.runc.v2`
  or a daemon alias of runc could give terminals plain runc. Any other name
  stops the start unless `ALLOW_RUNC_INSECURE=1` (local tests only).
- The socket proxy refuses a container `stop` or `DELETE` request when a query
  key (`t`, `force`) appears more than once. Before, only the first value was
  checked and sent.
- `deploy/firewall.sh` now checks the Compose service label of the gateway and the offline gateway, as it did for the DNS forwarder. A workspace that holds the gateway address gets no gateway pin or allow rule.
- The fixed deny-list (firewall and policy validation) now also covers `0.0.0.0/8`, `192.0.0.0/24`, `198.18.0.0/15`, `224.0.0.0/4` and `240.0.0.0/4`. They are no longer treated as public, and no admin entry can open them.
- `deploy/live-update.sh` creates its backups with umask 077 and keeps the full path of each file, so two files with the same name cannot overwrite each other on rollback.
- `deploy/setup-alpha.sh` passes URLs and paths to Python through the environment, not through the program text, and runs `python3 -I`.
- The control API no longer returns raw internal errors. A failed
  `user/archive` or `user/restore` answers "internal error, see the gateway
  log"; the per-home note of an archive says the same. The full error goes to
  the gateway log. Messages for bad input, missing backups and limits are
  unchanged.
- `POST /control/v1/sessions` rejects a body with data after the first JSON
  value (400). Trailing white space is still accepted.
- Boot guard for the host firewall. After a reboot, Docker started the
  gateway again, and the gateway could start terminals before
  `termiplus-firewall.service` had applied the rules. In that time terminals
  could reach the LAN, the host and the internet without a filter. The new
  unit `deploy/termiplus-firewall-boot.service` runs before Docker. It runs
  `firewall.sh --boot-guard`, which needs no Docker and drops all forwarded
  and host-bound traffic from the sandbox and offline subnets (chain
  `TERMIPLUS-BOOT`). A full apply removes the guard only after its own rules
  are in place. If the full apply fails, the guard stays. Install and enable
  the unit on existing hosts (see
  [docs/deploy-alpha.md](docs/deploy-alpha.md#install-the-update)).
- The gateway limits WebSocket upgrades that wait for their first (auth)
  message to 256 at the same time. The next upgrade gets `503` before it is
  upgraded. A socket that has not authenticated has a 10 second read and write
  deadline.
- A snapshot download and a snapshot restore stop at the export limit
  (`EXPORT_MAX_BYTES`, or 64 GiB if no limit is set). An oversize snapshot
  gets `413`. A restore reads the unpacked stream with this limit, so a
  gzip bomb cannot fill the home. The management console aborts a download
  that passes the limit.
- The gateway cuts off a terminal that does not send response headers within
  10 minutes. `mcpfront` gives every write to the client a 2 minute idle
  deadline, so a client that stops reading cannot hold a connection forever.
  Streams that make progress are not limited.
- `deploy/firewall.sh` and `deploy/setup-alpha.sh` refuse to run on Docker Engine older than 26.0. Before 26.0 the embedded DNS server of an internal network (`ot-offline`) still forwarded outside names to the resolvers of the host, so an offline workspace could leak data in DNS queries (CVE-2024-29018). `firewall.sh` checks only while the `ot-offline` network exists. Both scripts also refuse an unreadable or unparsable version. There is no override. README and the admin guide name the minimum version.
- Build with Go 1.27.5. Go 1.27.4 left five standard library
  vulnerabilities reachable from the gateway and the MCP server
  (GO-2026-7037, GO-2026-7038, GO-2026-7049, GO-2026-7051, GO-2026-7052).
  Most allow CPU or memory exhaustion without login.
- Update Keycloak to 26.8.4. It fixes 21 CVEs, among them a redirect URI
  allowlist bypass, a missed mandatory PKCE check, skipped required
  actions and tokens issued to disabled users.
- Refresh the Debian trixie base (13.8, with the December glibc and
  OpenSSL updates) and the PostgreSQL 17 image (17.12). Images built from
  this release also get the current sudo, dbus and Chromium packages.

## [1.3.0] - 2026-12-09

### Added

- Server admins can choose the workspace Python packages and versions of the
  desktop image ([docs/workspace-packages.md](docs/workspace-packages.md)).
  Copy `deploy/workspace-packages.in.example` to
  `deploy/workspace-packages.in` (git ignores it), list packages and pins in
  pip syntax, run `make lock-python`, then `make build`. The lock file keeps
  hashes and `--require-hashes` stays mandatory. A stale lock stops the build
  with "run make lock-python". `make build` now also builds the desktop image.
  `docs/examples/workspace-derived.Dockerfile` shows the same for the released
  image. Maintainers use `make lock-python-shipped` for the shipped locks.

### Fixed

- Nightly upstream updates (audit fixes): the hard stop now kills the whole process group of the checks, the lock step and the E2E run; a leftover local branch no longer blocks the next run; every failure path notifies; an E2E run without usable results is red; a deploy needs `DEPLOY_MIN_SECONDS` (default 900) before the deadline; a failed or skipped deploy is retried the next night while `dev` has not moved; the commits are checked for the maintainer identity before the push; `live-update.sh` rolls back on SIGTERM, SIGINT and SIGHUP; the idle guard skips the run when its probe fails; the start window is validated. See [docs/nightly-updates.md](docs/nightly-updates.md).

### Changed

- **`TERMIPLUS_VERSION` is now required.** The compose files no longer default
  the gateway, sockproxy, mcp and dns-forwarder images to `latest`. Set
  `TERMIPLUS_VERSION` (for example in `deploy/.env`) to a release tag. For a
  local build with `--build`, set it to any tag you like, such as `local`.
  `deploy/setup-alpha.sh` now needs it too. It writes the value to
  `deploy/.env` and keeps it on a re-run.
- The desktop image build needs `--build-arg BASE=<terminal image>`. The old
  default `termiplus-terminal:latest` is gone.
- The Go build image in the root `Dockerfile` is pinned by digest. Updatecli
  bumps tag and digest together.
- Both images install Python packages from lock files with hashes
  (`pip install --require-hashes`). This pins the Open Terminal dependencies
  and the previously unpinned workspace packages of the desktop image.
  Maintainers run `make lock-python-shipped` after changing
  `OPEN_TERMINAL_VERSION` or `image/desktop/requirements-workspace.in`;
  `make lint` checks the lock against `OPEN_TERMINAL_VERSION`.
- The lock generator `image/lock-python.sh` installs `pip-tools` from a pinned
  lock with hashes (`image/pip-tools.lock`, refreshed with
  `make lock-python-tools`) instead of an unpinned `pip install`.
- `make cover` counts coverage across packages (`-coverpkg=./...`), so tests
  that exercise other packages count. The reported total rose from 85.6% to
  87.8%.

### Fixed

- A re-run of `deploy/setup-alpha.sh` keeps all lines of `deploy/.env` that
  it does not manage, such as `TERMINAL_IMAGE`. Before, it rewrote the file
  and dropped them. It writes the file atomically, which makes it mode 0600.

## [1.2.0] - 2026-12-03

### Added

- The console has a "Wipe home" button for persistent sessions (only when the
  deployment allows home removal). Open WebUI 0.13.5 drops the confirmation of
  the chat panel, so Restart and Wipe home fail there.
  The panel now shows an "Open console" button next to a failed action. The
  person confirms the action in the console.
- Browser E2E check `14_console_actions` covers the console's Reset and
  Wipe home buttons and the panel's "Open console" fallback.
- Browser E2E check `08b_backup_restore` creates a home backup in the chat
  panel, then restores, deletes and downloads backups in the console.
- Forgejo CI runs three more jobs on the primary repository: govulncheck
  (Go vulnerabilities), gitleaks (secret scan of all branches, tags and the full
  history) and trivy (Go dependencies, Dockerfiles, compose files and secrets).
  A short fuzz job (`make fuzz`) also runs on each push and pull request.
  Updatecli keeps the new pins current.
- Many new tests cover the trust boundaries: the gateway, the socket proxy
  start-up refusals, the MCP clients, the destructive home tools, network
  policy writes, config helpers, the MQTT TLS path, and fuzz targets for the
  parsers. The CI allowlist accepts the fake test keys in `cmd/` test files.

### Changed

- The chat panel button "Reset (wipe home)" is now "Wipe home", the same name
  as in the console.
- Upgrade to Open Terminal 0.18.9 (`image/Dockerfile`) and Open WebUI 0.13.5.
  Open WebUI 0.13.5 renamed terminal servers to Machines (`/api/v1/machines/`,
  `/api/v1/configs/machines`); the test harness and the native tool contract
  script use the new names. Not yet verified live with Docker.
- The image turns Open Terminal coding agents off
  (`OPEN_TERMINAL_ENABLE_AGENTS=false`). Open WebUI asks for them on every model
  list, which would start agent CLIs in the user's container. Set
  `OPEN_TERMINAL_ENABLE_AGENTS` and `OPEN_TERMINAL_AGENTS` to allow some. The
  image also sets `OPEN_TERMINAL_MAX_SESSIONS=16`, the former default, because
  Open Terminal 0.18 has no session limit by default.

- Dependency updates: Go 1.27.4, staticcheck 2026.2.2, Keycloak 26.8.2,
  oauth2-proxy v7.15.6, and new digests for `debian:trixie-slim` and
  `postgres:17-alpine`. The integration test uses the same Keycloak version
  as the deployment.

### Removed

- Removed: screen sharing (view-only share links and the screenshot stream). The
  code is archived on branch `archive/screen-share`. The `share_desktop` tool,
  the share listener, the `desk-stream-auth` container and its cookie secret
  (`dstream_oidc_cookie_secret`) are gone. Operators can delete
  `DESKTOP_STREAM_URL` and the dstream secret from their deployment. Old
  `/share/` links return 404.

### Fixed

- The console no longer shows an empty black preview box. When a desktop is
  younger than 2 minutes and its screen is still black, the gateway answers the
  preview request with 503 and `X-Preview-State: starting`, and does not cache
  the frame. The console shows "Starting…" and shows the image when the desktop
  has painted. A black screen of an older desktop is still shown. The browser
  E2E check fails when a black preview is visible in the console.
- A console preview of a new desktop no longer shows a black taskbar for 30 s.
  A preview frame captured in the first 2 minutes after a start stays valid
  for 3 s only. This also applies to desktops that the gateway adopts after a
  restart, and the console keeps the shorter cache time of the gateway.
  When a desktop restarts outside the gateway, the console sees the new
  start time and shows "Starting…" again.
- MCP responses are no longer cut off now and then. Open WebUI sends a POST
  with a Content-Length body. oauth2-proxy copies that body and then reads the
  inbound body once more. When the MCP answer came first, that read failed,
  oauth2-proxy dropped the upstream connection, and the client got a body that
  stopped at about 4 KB. A new small front, `mcpfront` (service `mcp-auth`),
  reads the request body and forwards it chunked, so the race cannot happen.
  Open WebUI still calls `http://mcp-auth:4180/`.
- A workspace start no longer stops when the client disconnects. After a cold
  host start, a client with a short timeout could cancel the container start,
  and the first chat failed. The start now runs to the end, within its time
  limit, so the next request finds the workspace ready.
- Console and chat panel UI review. A restarted Desktop showed a mostly
  black preview. The console now shows "Starting…" for the first 25 seconds of
  a Desktop and loads a fresh image until it is two minutes old. A stopped
  Desktop has the same box size as a preview.
- The console shows a clear message after every action (restore, delete,
  backup, reset, wipe, remove) and after an error. The message stays at the
  top of the page and is announced by screen readers.
- Confirmation dialogs have a title for the action ("Restore backup?",
  "Delete backup?", "Wipe home?"). The confirm button is red when the action
  overwrites or deletes data. The restore text is shorter.
- Buttons follow one scheme in the console and the panel: one green or blue
  main action, neutral buttons for the rest, red only for data loss. "Wipe
  home" is in its own red box with a short explanation.
- The panel shows "Open console" once, in the header. The hint for actions
  that the chat cannot confirm is one sentence. The backup count reads "0 of
  5 backups". Sessions show their start time, so equal names can be told apart.
  The panel ends with space above the input bar.
- Dates read "2026-12-02 21:47" in local time in the console and the panel.
  The console says "backup" everywhere and no longer uses "snapshot" or "tar
  archive". It shows each session with its preview next to the details, uses
  the page width, and works at phone width.
- The browser E2E takes full-page console screenshots and checks the success
  messages, the danger style of destructive dialogs, the date format and the
  single "Open console" button.
- The Desktop schema annotation found the Action schema by a fixed component
  name. Open Terminal 0.18 defines an Action for the Desktop and one for the
  Browser, so the name changes and models lost the pixel guidance. The gateway
  now follows the request body of `/desktop/action`, and the screenshot and
  action descriptions are edited even if the schema is not found.
- The first WebSocket message is decoded with exact numbers. A large integer
  field such as `cursor` is no longer rounded.
- MCP callers no longer see a non-JSON error body (for example a router or
  proxy page) from the gateway. Only the JSON detail of the gateway goes
  through. Other bodies become the HTTP status text.
- An incomplete network policy rollback no longer starts its error with
  `<nil>`.
- A flaky gateway test (recreate of a removed container) is now deterministic.
- The chat panel shows backup sizes again, and its notes name a workspace by
  its label (for example "Backup created for Desktop.") instead of its internal
  name.
- The chat panel shows "Use the management console" as a grey hint, not as a
  red error. The console shows "Stopped" for a stopped terminal and "Stopped:
  no preview" for a stopped desktop.

### Notes

- Shells in Open Terminal 0.18 survive a client disconnect, but the gateway idle
  stop still ends an idle container and its shells.
- A folder workspace in Open WebUI 0.13.5 sends the session id
  `folder:<id>:<user>`. Under an ephemeral policy it gets its own sandbox,
  separate from the chats in that folder.

### Security

- The new container `mcp-auth` joins the `owui` network. It does no
  authentication, it passes all request headers through unchanged, and it
  buffers at most 1 MiB per request (larger requests get 413). It has no
  secrets and the same hardening as the other services.
- oauth2-proxy (`mcp-oidc`) is still the only authentication point and still
  strips `X-Forwarded-User` and `X-Forwarded-Groups`. `mcp` is still reachable
  only from `mcp-oidc` (network `ot-mcp-auth`) and the gateway. The new
  internal network `ot-mcp-front` connects only the front and `mcp-oidc`.
- `GET /openapi.json` is now always served by the spec container, also when
  the request names a user. Before, the tool schema came from that user's own
  container. The user controls the processes there, and Open WebUI can cache
  the schema for all users. One user could therefore change the tool
  descriptions that other users see.
- The Docker API client now escapes container and volume names in request
  paths. It refuses an unclean path (empty name, `.` or `..`) before it sends
  a request. All callers already pass validated names. This is defence in
  depth.
- The gateway now refuses a request that repeats `X-User-Id` or
  `X-Session-Id` (400), or `Authorization` or `X-Admin-Key` (401), on the
  terminal API, WebSocket upgrades, `/control/v1` and `/admin`. Before, it
  used the first copy; a proxy in front that read a different copy could
  disagree with the gateway about which user or key was meant. The control
  key already had this check.

- The gateway now checks the owner of a cached terminal before routing to it.
  Before, a ready instance in the gateway's cache was returned by container
  name alone; only a fresh Docker inspect compared the owner label. A 64-bit
  name-hash collision or a corrupted cache entry could therefore route one
  user's HTTP or WebSocket traffic to another user's terminal. A mismatch is
  now refused, and the other user's instance is left untouched.
- MCP tool errors and console home downloads no longer show the internal URL
  and address of the gateway or Keycloak when one of them cannot be reached.
  The caller now sees "backend unavailable, try again later"; the details go
  to the MCP log and the audit log.
- The console sign-in (`desk-auth`) now refreshes its session with Keycloak every 5 minutes and ends it after
  8 hours. Before, oauth2-proxy's defaults kept a session for 7 days without
  re-checking, so a user removed from a group or disabled in Keycloak kept
  access until the cookie expired. The realm now caps a sign-in at 8 hours
  (SSO Session Max). Keycloak imports the realm only on first start, so set
  that value by hand on existing deployments (see `docs/deploy-alpha.md` §6).
- The sockproxy home-archive filter now refuses a hard link that points at or
  through a symlink earlier in the same archive. Such a link gave the symlink a
  second name that the "nothing below a symlink" check did not track, so later
  entries could be written through it. The effect stayed inside the throwaway
  archive helper container; nothing reached the host.
- MCP tool calls no longer accept a `_confirmed` argument as human
  confirmation. A model writes tool arguments, so it could add
  `"_confirmed": true` itself on a native MCP connection and skip the
  confirmation dialog for destructive actions such as `destroy_session`,
  `wipe_home` or persistent sessions. The server now ignores every argument
  that starts with `_`. Confirmation comes only from the
  `X-Termiplus-Confirmed: 1` header, which the Open WebUI plugin sends after
  the user clicks yes, or from the MCP App panel's
  `_meta["io.termiplus/confirmed"]` flag. Update the plugin together with the
  MCP server. On a native MCP connection without the plugin or panel, gated
  tools now always answer "human confirmation required"; use the management
  console for those actions. Never configure the confirm header as a static
  connection header.

- The sockproxy now refuses to create a terminal or archive helper whose home
  volume does not exist yet, is not labelled as managed, uses another driver or
  carries a quota larger than `HOME_VOLUME_SIZE`. Before, Docker silently
  created a missing named volume on its own, without the managed label and
  without the quota, so a gateway that skipped the volume step could start a
  terminal on an unbounded home. The volume check and the create run under one
  lock with volume removal, so a home cannot disappear in between.

### Upgrade notes

- In `docker-compose.mcp.yml` the oauth2-proxy service is now called
  `mcp-oidc`. The name `mcp-auth` now belongs to the new front. If you have a
  local compose override that targets `mcp-auth` for the oauth2-proxy (for
  example a CA bundle with `SSL_CERT_FILE`, or `OAUTH2_PROXY_*` settings), move
  it to `mcp-oidc`. The Open WebUI URL does not change.
- If `HOME_VOLUME_SIZE` is set now but was not when some homes were created,
  those homes have no quota and their terminals no longer start ("does not
  carry the configured quota"). Export such a home (the archive helper is
  exempt from the quota check), remove it, let the terminal start once to
  create a bounded home, then import the export; or remove `HOME_VOLUME_SIZE`.
  Raising the size later is fine: existing homes keep their smaller quota and
  still start.
- The MCP console listener (`:8091`) now answers only connections from its
  own sign-in proxy. Before, any container that could reach it, such as the
  gateway, could send forged
  `X-Forwarded-User` / `X-Forwarded-Groups` headers and act as any user,
  including an admin. Deployments that rename the proxy service must set
  `UI_TRUSTED_PEER` (default `desk-auth`), or the listener answers 401.
- The gateway now refuses snapshot list, download, delete and restore requests
  while the home volume exists with another user's owner label (404, logged).
  Before, the snapshot directory was chosen by name alone. A failed volume check
  answers 502. Snapshots of a home that no longer exists stay reachable.
- The gateway no longer passes a terminal's `Location` header through as is.
  A redirect to the terminal's own address becomes a path under the same
  `/p/<policy>` prefix as the request; one to any other
  host, a `//host` or backslash form, or a repeated header is dropped. Before,
  a workspace could answer with a redirect to an internal address (cloud
  metadata, other services) for the Open WebUI backend to follow.
- Terminal HTTP requests no longer carry a client-sent `X-Control-Key` or
  `X-Admin-Key` header to the workspace. Only `Cookie` and `X-Proxy-Token`
  were removed before, so a client that sent a service key by mistake would
  have handed it to a user-controlled container.
- Refused tool calls are still audited, but no longer with their arguments,
  and their error text is capped at 256 bytes. Before, any signed-in user could
  send padded refused calls until real changes were rotated out of the audit log.

## [1.1.2] - 2026-11-16

Bugfix release for Open WebUI 0.13.3. Open WebUI 0.13.3 added a terminal
**System info** panel that reads Open Terminal's `/system/info` endpoint. The
Open Terminal 0.16.0 bundled in the terminal image has no such endpoint, so the
panel showed "System info unavailable / Not Found" and the terminal looked
offline even though it worked. The terminal image now ships Open Terminal
0.17.8, which provides the endpoint. No gateway, MCP, firewall or security
changes. Users of Open WebUI 0.13.3 or later should update the terminal image.

### Upgrade notes

- In `deploy/.env`, set `TERMIPLUS_VERSION=1.1.2` and
  `TERMINAL_IMAGE=ghcr.io/leon2003m/termiplus-desktop:1.1.2`, then pull and
  recreate the stack. Running terminals keep the old image until they are
  recreated; homes are kept.
- Locally built images: rebuild `image/` (it now defaults to
  `OPEN_TERMINAL_VERSION=0.17.8`) and the desktop image on top of it.
- The System info panel shows what the terminal container sees: disk usage
  and uptime are the host's values, not per-terminal limits.

### Fixed

- Open WebUI 0.13.3's terminal **System info** panel showed "System info unavailable / Not Found":
  the bundled Open Terminal 0.16.0 has no `/system/info` endpoint. The terminal image now
  ships Open Terminal 0.17.8.

## [1.1.1] - 2026-11-10

Security release. Fixes two low-severity issues found in an internal audit:
terminals could enumerate internal DNS names through the DNS forwarder, and a
hostile workspace could tie up the shared gateway's memory with an oversized
`/openapi.json`. No new features. All users of the network-policy overlay
(DNS forwarder) or the shared gateway should update.

### Upgrade notes

- In `deploy/.env`, set `TERMIPLUS_VERSION=1.1.1` and
  `TERMINAL_IMAGE=ghcr.io/leon2003m/termiplus-desktop:1.1.1`, then pull and
  recreate the stack and reapply the firewall (`deploy/firewall.sh`).
- **Behaviour change:** with the network-policy overlay, terminals no longer
  resolve private addresses from the upstream resolver. If terminals must
  reach internal hosts by name, add them as admin `dns_entries` or list their
  domains in `DNS_REBIND_OK_DOMAINS`. To make internal zones unresolvable
  (no enumeration), list them in the new `DNS_LOCAL_ZONES`.

### Security

- **Behaviour change:** the DNS forwarder now runs dnsmasq with `--bogus-priv` and `--stop-dns-rebind`, so terminals can no longer resolve private addresses or private PTRs. Internal names no longer resolve from the upstream resolver unless set as admin `dns_entries` (always served) or opted in with the new `DNS_REBIND_OK_DOMAINS` variable (comma-separated domains, empty by default).
- The DNS forwarder has a new optional `DNS_LOCAL_ZONES` variable (comma-separated zones, empty by default). Names in these zones are never forwarded upstream: only admin `dns_entries` answer and everything else is `NXDOMAIN`, so internal names (including SRV records) in them cannot be enumerated. Names in other internal zones may still be distinguishable, which an earlier entry wrongly described as prevented. Whitespace inside a `DNS_REBIND_OK_DOMAINS` entry is now rejected instead of silently deleted (`b c.example` no longer becomes `bc.example`).
- A workspace can no longer exhaust the shared gateway's memory by serving an oversized or pathological `/openapi.json`: the schema is annotated only up to 512 KiB, one decode at a time, with at most one buffered body per terminal (a slow or hostile terminal can only delay its own schema, never another's), and larger responses pass through unchanged.

## [1.1.0] - 2026-11-09

Adds the MCP App workspace panel, agent tooling in the workspace images, a
factory reset for homes and secrets outside the checkout, plus firewall and
resource-bound fixes.

### Upgrade notes

- Update the host checkout and reapply the firewall (`deploy/firewall.sh`)
  together with the new gateway image; the Security entries below change host
  rules, which container images alone do not install.
- Running workspaces keep their old image. They get the new workspace image
  (office tools, agent manifest, `locale`/`keyboard`/`record` policies) only
  after they are stopped and started again.
- In `deploy/.env`, set `TERMIPLUS_VERSION=1.1.0` (a tag, not a digest) and
  `TERMINAL_IMAGE=ghcr.io/leon2003m/termiplus-desktop:1.1.0` (a full image
  reference; the release's digest reference also works here).
- Optional new settings, all with unchanged defaults: `TERMIPLUS_SECRETS_DIR`,
  `MCP_SHARES`, `MCP_PERSIST_ROLES`, `MCP_ADMIN_ROLES`, `EXPORT_IDLE_TIMEOUT`.
- If you set `TERMIPLUS_SECRETS_DIR` on an existing deployment, copy
  `deploy/secrets/` there first; otherwise `setup-alpha.sh` generates new,
  mismatching secrets. Values with comments, spaces or variables in
  `deploy/.env` are refused by the scripts. See
  [deployment](docs/deploy-alpha.md).

### Security

- Firewall: a symlinked or non-regular `egress.rules` is ignored, and malformed
  lines are logged by number, not content. A missing `ip6tables-restore` no
  longer aborts the IPv4 policy; all IPv6 frames on the bridges are dropped with ebtables instead. The
  policy fingerprint now covers host-local DNS upstream addresses.

### Added

- Deploy: `TERMIPLUS_SECRETS_DIR` moves all secrets out of the source checkout (e.g. `/opt/docker/termiplus/secrets`). Every compose file, `setup-alpha.sh` and `add-mcp-admin-client.sh` use it; `setup-alpha.sh` writes it to `deploy/.env`. Without it, `deploy/secrets/` stays the default. The scripts refuse an ambiguous value.

- MCP: `wipe_home` tool and gateway control API call: a factory reset of the
  caller's persistent home, with confirmation. `MCP_SHARES=off` (or building
  with `-tags noshare`) removes desktop screen sharing entirely: no
  `share_desktop` tool, share store, console routes or stream listener, and the
  panel hides Share. See [docs/mcp.md](docs/mcp.md).

- MCP App workspace panel: the read-only `open_workspaces` tool opens an inline
  panel (sessions, home backups, screen links) in MCP Apps hosts. The
  management tools are app-only in `tools/list`; server-side gates are
  unchanged. See [Workspace panel](docs/mcp.md#workspace-panel-mcp-app).

- MCP: `MCP_PERSIST_ROLES` and `MCP_ADMIN_ROLES` name your own groups or roles (e.g. `ki-nutzer`, `ki-admin`) for the persist and admin roles. When set, forwarded group names are normalised (`/name`, `role:name` and `name` are the same) for roles and workspace entitlements, in MCP tools, the management UI and the share page. Unset, names match exactly as before.

- Images: tools for models working in a workspace (`docs/agents.md`). Each start writes a manifest to `~/AGENTS.md` (mode, root, desktop, rules, tools), which Open WebUI reads into every turn, links bundled skills into `~/.agents/skills` and `tp-status` shows it plus live facts. The terminal image adds pandoc, LibreOffice (nogui), poppler, openpyxl, python-docx, Pillow, tesseract (English, German), recoll and all locales.
- Policies: `locale` sets `LANG`; for desktops, `keyboard` sets the XKB layout and `record` records the desktop into `~/recordings` (2 fps, kept 2 days). The gateway validates them and the image checks them again.

### Changed

- Console: the network policy is edited as a form (DNS entries, internal
  network access with a protocol select, add and remove rows, inline checks)
  instead of raw JSON. The request body and the server-side validation are
  unchanged. The MCP App panel now says in the Home backups section that
  backups are restored in the console and offers an "Open console" button
  (`console_url` in the panel state, absent when no console base URL is set).
- `deploy/setup-alpha.sh` and `docs/deploy-alpha.md` now list
  `OAUTH_CODE_CHALLENGE_METHOD=S256` (the shipped Keycloak client `owui`
  requires PKCE S256; sign-in otherwise fails with `Missing parameter:
  code_challenge_method`) and `AIOHTTP_CLIENT_TIMEOUT_TOOL_SERVER_DATA=60`
  (Open WebUI's default 10 s can expire while a workspace starts cold) among
  the Open WebUI settings.
- MCP: with several `MCP_ADMIN_ROLES` groups, `manage_user` counts enabled
  admins across all top-level admin groups before refusing to empty one;
  at least one other enabled top-level admin must still remain.
- Workspace panel actions return the refreshed state in one round-trip.
- Dependency updates use Updatecli instead of Dependabot (maintainer tooling,
  no runtime effect).
### Fixed

- Factory reset (`wipe_home`) with the shipped default (`ALLOW_HOME_REMOVE` off):
  the gateway now refuses up front, before stopping workspaces and before the
  mandatory snapshot, with "factory reset is disabled on this deployment
  (ALLOW_HOME_REMOVE)" (control API 403, shown as is by the MCP tool). Before,
  each attempt stopped the workspaces, used up a snapshot retention slot and
  ended in `terminal unavailable`. The setting reaches the gateway and the MCP
  server through compose (`ALLOW_HOME_REMOVE`); the panel no longer offers
  "Reset (wipe home)" when it is off (`home_remove` in the panel state). If the
  gateway and the socket proxy disagree, the user gets the same clear error,
  the workspaces are started again and the snapshot already taken is kept. The
  socket proxy's default and rules are unchanged.
- MCP responses (and the console API's) are sent with a `Content-Length`
  instead of chunked. Behind oauth2-proxy roughly 0.3 to 2 percent of large
  (about 16 KB) `resources/read` answers arrived truncated.
- Integration test (`test/integration/run.sh`): the sandbox bridge runs with
  `enable_icc:false`, so `firewall.sh` must re-pin the gateway and lock each new
  terminal's bridge port. The one-shot apply ran before any workspace existed,
  leaving later-created terminals unreachable (every request to them returned
  502 `terminal unavailable`) regardless of runtime. The run now re-applies the
  firewall in the background for the duration of the checks, mirroring the
  production `termiplus-firewall-watch` timer, and stops it on cleanup.

- Home exports now have an idle deadline (`EXPORT_IDLE_TIMEOUT`, default 1m)
  alongside the absolute `EXPORT_TIMEOUT`: a client that stops reading releases
  the archive-helper lock and export slot after the idle bound instead of
  holding them for the full 2h timeout.
- Proxied terminal WebSockets now count against the per-container
  `maxProxiedConns` cap (like the preview/screen paths); the connection past
  the cap is closed with 1013, so one user cannot pin the shared gateway with
  open sockets.

- The workspace panel shows a newly created screen-share link once, with a copy
  button; the server keeps only its hash, so it could not be recovered later.
- A refused factory reset (`wipe_home`) no longer leaves workspaces stopped:
  prerequisites are checked before stopping anything, and workspaces that were
  running are started again if the snapshot or removal fails.

- Console dialogs lock background scrolling; missing previews collapse and workspace/session cards use a consistent layout.

- Make Kate follow the configured desktop palette on fresh homes.

- The console has a green terminal favicon, served from `/ui/`.

## [1.0.0] - 2026-11-05

Republished with the firewall isolation, home-export and screenshot resource
bounds fixes below.
The original 1.0.0 release was withdrawn. Upgrade the gateway image and the
host firewall together; container images alone do not install the source guards.

### Security

- Bound screen-share and console-preview socket writes as well as upstream reads.
  Share revocation and expiry interrupt blocked image writes; normalized writes
  get two to four seconds. Admit four MCP image responses (one per viewer), eight
  gateway responses (four per user), and serialize only decoding/encoding. Slow
  workspace fetches, cache hits and preview locks cannot hold that image slot.
  Bound workspace headers/body fetches to three seconds and MCP shares to two
  in-flight responses per owner. Return explicit 503/504 on image/write-start
  failures. Release cache locks before socket writes. Reserve the PNG output buffer up
  front and reject encoder output beyond 8 MiB.
- Reserve the low half of both sandbox subnets for static services. Require a
  verified DNS-forwarder service identity before granting DNS access or applying
  its dedicated source DROP; a workspace holding `.3` gains no service privileges.
- Use one port-discovery snapshot per bridge for an apply/current-state check,
  including service rendering and the completion marker. Check legacy service-pin
  chain contents and hash the invoked script even when installed under a new name.
- Replace complete IPv4 and IPv6 firewall policies in restore transactions,
  preserving the previous policy on an interrupted or failed rebuild. Verify
  complete chain hashes, policy inputs and hook placement before skipping an apply.
- Install static isolation rules even without a gateway or offline bridge.
  Reject malformed, noncanonical and overlapping never-allowed IPv4 CIDRs.
- Restrict the DNS forwarder to configured upstream DNS, including established
  traffic; admin exceptions and public egress cannot bypass its final deny.
  Disable unknown multicast flooding and wait for the xtables lock.
- Bind every container on `ot-sandbox` and `ot-offline` to its Docker-assigned
  bridge port, Ethernet MAC and IPv4 address, including the ARP sender address.
  This closes cross-user ARP poisoning with an attacker's own MAC, which could
  redirect gateway requests and expose another workspace's API key under Sysbox.
- Drop traffic from unresolved ports and unsupported EtherTypes before bridge
  learning; refresh source guards without flushing attached rules. Keep the
  existing MAC port locks as an additional layer. Correct ebtables jump detection
  (`-C` changes counters; it does not test rule presence).
- Resolve bridge ports entirely from host namespace IDs and Docker metadata;
  workspace root cannot forge discovery by creating links inside its namespace.
  Link events refresh recreated gateway/forwarder pins, and network-policy file
  changes start a repeatable reload service instead of an already-active boot unit.
- Admit only one running or queued home export per user, returning 429 for
  overlapping exports. Enforce configured export limits against raw tar bytes
  and cumulative logical member sizes, rejecting oversized sparse members
  before reading their expanded body.
- This is a **host firewall update**: update the host checkout, reapply the
  firewall and restart the port watcher. Updating container images alone does
  not install this protection. See [deployment](docs/deploy-alpha.md#host-source-identity-update).

The stable release packages the native Open WebUI 0.13.0 + Open Terminal
0.16.0 integration validated in 1.0.0-rc.4. Termiplus supplies per-user
isolation, lifecycle, persistent homes, backups and access management without
an Open WebUI core fork. The project's existing security guidance still applies.

### Included

- Desktop and Temporary desktop both provide the native Desktop, Browser,
  files, Git, terminals and app previews under Sysbox. Chromium is the sole
  browser; Dolphin, LibreOffice, Kate, XFCE Terminal, btop, scientific Python,
  Jupyter and inner Docker with Compose/Buildx are included.
- All 23 native model tools and eight optional Workspaces plugin methods are
  documented in [the supported tool inventory](docs/tool-support.md). Native
  callables, Desktop/Browser actions and error paths have deterministic live
  coverage, with separate independent protocol and frontend acceptance checks.
- Six signed container images include provenance, SPDX SBOMs and vulnerability
  reports. The five base/service images support amd64 and arm64; the complete
  desktop currently supports amd64. The desktop package SBOM is separately
  signed and its attestation verified before publication.

### Upgrade notes

- Deploy the published `1.0.0` images, preferably pinned to the digest files
  attached to the release, using [the deployment guide](docs/deploy-alpha.md).
- Follow [the native migration guide](docs/native-integration.md). Remove the
  retired KasmVNC desktop and custom port-forwarding integration. Keep existing
  home volumes, connection credentials and access grants. Back up ephemeral
  workspace contents before recreating them.
- Reapply the sandbox firewall whenever the gateway is recreated. Install the
  host requirements and firewall watchers described under the 1.0.0-rc.3
  Security entries. Keep Sysbox and the existing container limits.
- See 1.0.0-rc.3 and 1.0.0-rc.4 below for the complete integration changes and
  the release SBOM fix.

## [1.0.0-rc.4] - 2026-11-05

Packages native Desktop, Browser, files, Git, terminals and app previews for
Open WebUI 0.13.0 + Open Terminal 0.16.0, with Termiplus isolation, homes and
access control. Full integration changes are listed under 1.0.0-rc.3. The rc.3
release run stopped before publishing the desktop image or a release page:
BuildKit rejected its embedded file-level SBOM above the 80 MiB limit. The five
rc.3 base images that were already pushed are superseded by rc.4.

### Fixed

- Release the complete desktop with a Trivy-generated SPDX package SBOM,
  attached and signed with cosign after the image build. Verify the SBOM
  attestation against the exact release workflow identity before publishing
  the release page. Preserve image signatures, maximum build provenance,
  vulnerability reports and the downloadable SBOM for every image.

## [1.0.0-rc.3] - 2026-11-05

Native Open WebUI workspaces replace the custom desktop and port-forwarding
integration. This remains a release candidate.

### Upgrade notes

- Use Open WebUI 0.13.0 and Open Terminal 0.16.0 with the native integration
  described in [the migration guide](docs/native-integration.md). Remove the
  retired KasmVNC desktop and custom port-forwarding services and configuration.
- The default and scratch policies now both use the complete Sysbox desktop
  image. Chromium is the only browser; persistent home contents are preserved.
- Reapply the sandbox firewall and install the host requirements described in
  the Security entries below before accepting workspace traffic.
- See [supported tools](docs/tool-support.md) for the exact native/plugin
  inventory and the gateway/schema/image adaptations maintained by Termiplus.

### Added

- Deterministic live verification of all 23 Open WebUI native tools, their
  published parameters and every Desktop/Browser action, with independent GUI
  observations and coverage checks for future upstream inventory changes.

- Complete desktop image includes the standard Open Terminal workspace tools:
  inner Docker with Compose/Buildx, scientific Python and Jupyter, LibreOffice,
  document/PDF/media converters, scripting/build and session/network utilities.
  User Python and notebook kernels share libraries in a venv separate from the API.
  Tini reaps child processes. No host Docker socket or sandbox permissions added.

- Terminal image includes fdfind, rsync, bc and pipx (about 10 MB additional image size); native workspace ownership and egress limits are documented.

- Console dialogs replace browser prompts, with duration presets, an exact-name person picker and copyable share links. Terminal cards show observed activity and idle-deletion estimates; workspace help explains private access.

- Owner-only desktop thumbnails in the console, refreshed every 30 seconds while visible. Stopped desktops show Offline without starting a container.

- Workspaces can have a `label` and `description` in `policies.json`. The console and `list_workspaces` show them instead of the bare policy name; the default policies are now called Desktop and Temporary desktop. Changing them does not recreate containers.
- Docs: a system map for agents and contributors under `map/`. It covers objects, processes and change effects, cites source lines, and is built with the vendored icm-architect skill (`.claude/skills/icm-architect/`). `make map` regenerates its twins, and `make lint` fails on drift.
- Offline workspaces: a policy with `"egress": "offline"` puts its terminals on an internal-only Docker network (`deploy/docker-compose.offline.yml`, `OFFLINE_NETWORK`) with no DNS, no internet, no LAN and no terminal-to-terminal traffic; only the gateway can reach them. `firewall.sh` adds host rules for that bridge. Without the overlay, the gateway refuses offline policies instead of falling back to the internet. The netpolicy deny-list now also covers the offline subnet `172.30.1.0/24`; a stored policy with a DNS or egress entry there stops the gateway at startup until that entry is removed.

### Changed

- Document the exact 23 native tools, seven MCP tools and plugin-only console
  link, plus the maintained gateway/schema/image adaptations and drop-in scope.
- Document the focus since Open WebUI 0.13 prominently in the README: native
  workspace interaction upstream, isolation/lifecycle/storage/access in Termiplus.
  Refresh deployment, security and map docs; label pre-migration analyses as historical.
- Record the external DeepSeek review, its fixes and a separately authored,
  executed native HTTP/PTY verification harness with explicit coverage limits.
- Record frontend acceptance of text/image/PDF rendering, real model-to-viewer
  delivery, PDF download and the native Desktop/Chrome UI.

- Use Chromium as the only desktop browser and btop instead of htop; omit
  Ristretto and ImageMagick. Keep LibreOffice and XFCE Terminal.
- Offer Desktop and Temporary desktop as the two default workspace choices,
  both with native Browser, files and terminal support under Sysbox. Keep the
  persistent home volume and existing resource limits.
- Integrate Open WebUI 0.13 native workspaces with Open Terminal 0.16; route
  native Desktop, Browser, events, files, Git and app-preview protocols per user/chat.
- Replace KasmVNC and the owner desktop player with the native Desktop; remove
  custom port forwarding, its OIDC service and the `open_port` tool.
- Remove administration from model tools, including direct MCP calls by admins.
  Models may list/create snapshots but cannot delete, restore or prune backups.
- Keep expiring/revocable view-only shares as native screen images refreshed
  every five seconds, without keyboard, mouse, clipboard or audio access.

- Record the alpha checkpoint and the decision to use Open WebUI's native
  Desktop and Browser workspace, retaining termiplus isolation and storage.

- Desktop defaults now use Dolphin, matching dark Qt/GTK settings, a green accent and a compact bottom dock with Chromium, Dolphin, terminal and Kate. Existing home-folder customizations remain in place.

- MQTT discovery messages are off by default. Set `MQTT_DISCOVERY_PREFIX` to your hub's discovery prefix to keep sending them; the MQTT docs and examples no longer name a specific hub.

### Fixed

- Suppress inherited logout/lock/mail shortcuts in partial saved XFCE profiles.
  Preserve malformed desktop configuration files before restoring usable defaults,
  so damaged persistent settings do not prevent the desktop from starting.
- Report unknown X11 key names as failed Desktop actions, with partial-batch
  progress, instead of returning a successful screenshot after ignoring input.
- Prevent native Desktop input timeouts when clicking the current pointer position;
  confirm pointer movement with a bounded position check.
- Repair saved default applications and obsolete launchers; seed the configured
  dock before XFCE generates stock panels. Hide unsupported mail/TeX GUI entries
  and session-ending controls, including logout keyboard shortcuts.
- Announce the shared graphical desktop explicitly in native model context,
  including raw pixel coordinates for its 1280×800 screenshots.
- Explain native Desktop action coordinates in OpenAPI field descriptions and
  upstream system context; release abandoned managed Chromium profile locks after recreation.
- Restore Dolphin, Chromium, Kate, the Termiplus theme, app dock and wallpaper
  in the native desktop image. Initialize the wallpaper on TigerVNC displays
  while preserving personal desktop preferences.
- Run native Desktop/Browser CI tests under Sysbox so Chromium keeps its sandbox.

### Security

- The gateway's address on the sandbox bridge can no longer be taken over by a terminal that forges both the gateway's IP and its MAC. `firewall.sh` now also pins 172.30.0.2 (and the DNS forwarder and the offline gateway) to the container's own bridge port with ebtables in nat `PREROUTING` (chain `TERMIPLUS-PORT`), before the bridge learns MACs. The port is looked up in the container's network namespace. **Hosts now need `nsenter` (util-linux)**; without it, or without the gateway's port, `firewall.sh` refuses and keeps the previous pins. The watch timer re-pins a restarted gateway. (#13)
- Terminals can no longer take over each other's MAC address on the sandbox or offline bridge. Before, a terminal with root could forge another terminal's MAC, the bridge moved that MAC to its own port, and the gateway's replies to the other terminal, including its API key, went to the forger. `firewall.sh` now turns MAC learning off and locks every terminal port, with a static FDB entry for the MAC Docker assigned. New terminals are locked within a second by the new `termiplus-portlock.service` (`firewall.sh --watch-ports`), and `firewall.sh --lock-ports` does one pass. **Hosts now need Linux and iproute2 6.2 or newer**; without them `firewall.sh` exits with an error after applying the other rules.
- A running workspace that gains a network its policy does not allow (`docker network connect` on the host) is removed within a minute, and at gateway startup instead of being adopted. The check lists containers from Docker each time, so a removal or inspection that fails is retried on the next pass. Before, only containers checked on their next request were recreated.
- Snapshots: a create that would delete the oldest snapshot now needs the human confirmation at the gateway too (`?prune=1` on the control API, 409 without it). Before, two overlapping unconfirmed `manage_snapshots create` calls could both pass the MCP check and delete it. The console is unchanged. (security audit run 2)
- Health checks no longer follow redirects: a container whose `/health` answers 3xx is not ready, and the gateway never requests the redirect target, which may be on a network the terminal cannot reach. (security audit run 2)
- Home downloads end at `EXPORT_TIMEOUT` even when the client stops reading. Before, a stalled download held the home's archive helper and an export slot until the client went away. (security audit run 2)

## [1.0.0-rc.2] - 2026-10-18

Same code as 1.0.0-rc.1, whose release run stopped before the GitHub release because the desktop image failed to build for arm64. The rc.1 images that were already pushed (gateway, sockproxy, mcp, terminal, dns-forwarder) are superseded by rc.2. Upgrade notes and changes: see 1.0.0-rc.1 below.

### Fixed

- Release: the desktop image is built for linux/amd64 only. KasmVNC is installed from its amd64 package; the other images stay multi-arch.

## [1.0.0-rc.1] - 2026-10-18

First release candidate of termiplus 1.0: per-user sandboxed Open Terminal workspaces for Open WebUI, managed over MCP, with OIDC sign-in, desktops and a management console. Everything is new; the entries below list what it contains.

### Upgrade notes

From an alpha deployment:

- **Entitlements file required.** With `MCP_AUTH=proxy` the MCP server refuses to start without `MCP_ENTITLEMENTS_FILE` (`deploy/mcp-data/entitlements.json`). `setup-alpha.sh` creates one that denies everything; for an existing deployment create it from `deploy/entitlements.example.json` (or `{"default":"allow","workspaces":{}}` to keep the old open behaviour) and owned by uid 65534.
- **Desktops on their own origin.** Set `DESKTOP_STREAM_URL`, route it with TLS to `127.0.0.1:4183` (`desk-stream-auth`), run `setup-alpha.sh` once for the secret `dstream_oidc_cookie_secret`, and add `${DESKTOP_STREAM_URL}/oauth2/callback` as a redirect URI of the `termiplus-desktop` client in existing realms.
- an identity file that maps two subjects to one Open WebUI user id makes the MCP server refuse to start; remove the stale entry first (docs/mcp.md).
- **Snapshot directory.** The gateway in the MCP overlay needs `deploy/backups/` owned by uid 65534 (`setup-alpha.sh` creates it; then `sudo chown 65534:65534 deploy/backups`), or it stays unhealthy with `backup dir: ... permission denied`.
- **Run `deploy/firewall.sh` once by hand** after upgrading (as root): the watch timer only reapplies missing rules, so a host keeps the previous rule set, including the old global `ESTABLISHED,RELATED ACCEPT`, until a full run.
- **Numeric settings are range-checked** at startup (see Security); a deployment with an out-of-range value stops with a message naming the setting.

### Added

- Gateway that routes Open WebUI terminal traffic to per-user Open Terminal containers, including the interactive terminal WebSocket.
- Filtering Docker socket proxy (deny by default, request bodies rebuilt from validated fields).
- Persistent and ephemeral (per-chat) storage profiles, configurable per policy.
- Terminal image based on Debian with Open Terminal and passwordless sudo, intended for gVisor or Sysbox.
- Deploy files: Docker Compose, runtime config, sandbox firewall script.
- Project standards: agent rules, security policy, contribution guide, issue and pull request templates.
- CI: lint, tests, image builds, secret and vulnerability scanning with reports, gVisor integration tests, signed releases with SBOMs.
- `deploy/termiplus-firewall.service`: example unit that reapplies the sandbox firewall at boot and after Docker restarts.
- Internal `netpolicy` package: validates admin-set custom DNS entries and per-destination egress allow rules, and enforces a fixed deny-list (loopback, link-local incl. the metadata address, CGNAT, the sandbox subnet) that no entry can open. Groundwork for #12.
- `netpolicy` store that persists the policy to disk and atomically renders the forwarder records (`dnsmasq` `address=` lines) and the firewall's allowed internal destinations from validated values only.
- Gateway admin API `GET`/`PUT /admin/netpolicy`: set custom DNS entries and per-destination internal egress at runtime. Gated by a dedicated `ADMIN_API_KEY` on the `X-Admin-Key` header (never the per-user connection key); off and returning 404 unless that key is configured. Part of #12.
- Gateway pins terminals to the internal resolver via `HostConfig.Dns` when `ALLOWED_DNS` is set; the socket proxy independently accepts only that one address.
- Internal DNS forwarder image (`deploy/dns-forwarder/`, dnsmasq) that forwards to the operator's resolver (`DNS_UPSTREAM`, never a hardcoded public one) and serves the admin-set records from a watched `hostsdir` (auto-reload, no signal).
- Opt-in Compose overlay `deploy/docker-compose.netpolicy.yml` that adds the forwarder and wires the admin API, the rendered-policy volume and the DNS pin. Without it the base deployment is unchanged (no forwarder, admin API returns 404).
- `deploy/termiplus-firewall.path`: reapplies the sandbox firewall when the rendered egress rules change.
- MCP and Open WebUI plugin tools `manage_user` / `manage_group` for `termiplus-admin` users: show `termiplus-*` groups and their members, add or remove users (with confirmation; the last admin cannot be removed). Uses Keycloak's admin API as the new service-account client `termiplus-mcp-admin` (`setup-alpha.sh` for new realms, `deploy/keycloak/add-mcp-admin-client.sh` for existing ones), opt-in via `deploy/docker-compose.mcp-users.yml`.
- Open WebUI plugin tools `get_network_policy` / `set_network_policy` for `termiplus-admin` users (set always asks for confirmation), and the opt-in overlay `deploy/docker-compose.mcp-netpolicy.yml` that gives the MCP server the gateway's admin key. Completes the admin side of #12.
- Stopped persistent workspaces are recreated on their next start when the image tag now points to a newer image (home volume kept, running workspaces untouched). The socket proxy allows `GET /images/<configured image>/json` for this and returns only the image ID.
- Docker inside Sysbox workspaces: installing `docker.io` starts the daemon (apt hook), the entrypoint restarts it with the container, `start-docker` starts it by hand, and the tool description tells the model so under Sysbox only.
- Disk quota for home volumes: with `HOME_VOLUME_SIZE` (e.g. `20G`) the socket proxy puts that hard limit on every new home volume (Docker's local-driver `size` option, XFS project quotas). The proxy adds the option itself; driver options from the caller stay refused. README explains the host setup, including a loopback XFS file for other filesystems.
- Policies may run their own image (`"image"`); the socket proxy allows exactly `TERMINAL_IMAGE` plus `EXTRA_IMAGES`.
- `CONTAINER_ROOTFS_SIZE`: the socket proxy caps every terminal's writable container layer (forced `StorageOpt` size; needs `overlay2` on XFS with `pquota`). Verified under gVisor, Sysbox and for ephemeral sandboxes.
- Admin API `GET`/`PUT /admin/homes/<home>/archive` (back up and restore a user's home as a tar) and `DELETE /admin/homes/<home>` (with `ALLOW_HOME_REMOVE=1` on the proxy). File access goes through never-started archive helper containers (`ot-a-...`); the proxy allows archive calls only on them, only for `/home/user`, and rewrites uploaded tars entry by entry.
- Gateway metrics: Prometheus endpoint (`METRICS_LISTEN_ADDR`) and an MQTT publisher with Home Assistant discovery (`MQTT_URL`, `deploy/docker-compose.mqtt.yml`). Minimal MQTT 3.1.1 client in the standard library. The socket proxy counts allowed, denied and failed calls (`GET /termiplus/stats`).
- Audit log in the MCP server (`MCP_AUDIT_FILE`, on in `deploy/docker-compose.mcp.yml`): every state-changing tool call from chat or the console, with actor, arguments and outcome, including refused calls. `termiplus-admin` users read it with the new `get_audit_log` tool (MCP and plugin 0.4.0) or in the console.
- Workspace reset and home backups (alpha): `reset_workspace`, `manage_snapshots` (list, create, restore, delete; download links) in MCP, plugin 0.5.0 and the console. Snapshots are gzip'd tars in the gateway's `BACKUP_DIR`, `SNAPSHOT_KEEP` per home.
- View-only shared desktops (alpha): `share_desktop` creates expiring links (`/share/<token>/`, optionally for one user) that sign in to KasmVNC as the new read-only user `viewer`. The desktop image creates it from `OPEN_TERMINAL_DESKTOP_VIEW_PASSWORD`.
- Departed users (alpha): with `MCP_DEPARTED_AFTER`, homes of users disabled or deleted in Keycloak are archived and their workspaces deleted after that time, and restored when a disabled user returns; `manage_departed` for admins.
- **MCP control plane** (`cmd/mcp`, image `termiplus-mcp`): Open WebUI's models and the management console list workspaces and request, list, reset and remove sessions over MCP; admins manage entitlements, users, groups, the network policy and departed users. No file or exec tools: the agent works inside its session.
- **Sign-in with OIDC** (Keycloak first, any OIDC provider): oauth2-proxy verifies the token in front of the MCP server (`mcp-auth`), the console (`desk-auth`), the desktops (`desk-stream-auth`) and port forwards (`fwd-auth`); groups `termiplus-persist` and `termiplus-admin` are roles. `deploy/docker-compose.keycloak.yml`, realm template and `deploy/setup-alpha.sh` set it up; `docs/deploy-alpha.md` walks through it.
- **Open WebUI plugin** (`integrations/openwebui/`): native tools that pass the signed-in user's token, with a confirmation dialog for every destructive or security-sensitive action.
- **Desktops** (image `termiplus-desktop`): the terminal image plus XFCE streamed by KasmVNC, on an origin of their own, under gVisor or Sysbox; view-only share links.
- **Management console** (`/ui/`): users see and control their sessions, homes and snapshots; admins edit entitlements, the network policy and read the audit log.
- **Port forwards** on an origin of their own (`FWD_LISTEN_ADDR`, `fwd-auth`): a user opens a dev server in their own session; other users and Open Terminal's own ports are refused.
- **Workspace entitlements** per group (`MCP_ENTITLEMENTS_FILE`), editable by admins in the console or with `set_entitlements`.
- Release images also for `termiplus-mcp`, `termiplus-desktop` and `termiplus-dns-forwarder`; release candidates (`vX.Y.Z-rc.N`) are published as pre-releases and never tagged `latest`; publishing waits for the maintainer's approval in the protected `release` environment.

### Changed

- `firewall.sh --if-needed` and `termiplus-firewall-watch.{service,timer}` reapply the sandbox firewall within 20 s when it is missing or a pinned MAC is stale (reboot, Docker restart, recreated gateway). The boot-time unit alone could run before the gateway existed and then, by design, install nothing.
- gVisor DNS with the netpolicy overlay works: the gateway passes the forwarder as `OPEN_TERMINAL_RESOLVER` and the terminal image's new entrypoint writes it into `/etc/resolv.conf`, because Docker keeps its embedded resolver there, which gVisor cannot reach (#3).
- `test/integration/validate.sh` automates the live security scenarios V1-V15 of `VALIDATION.md`; `run.sh` also removes a leftover `ot-sandbox` network.
- `test/integration/run.sh` refuses to run on a host that already has termiplus containers, home volumes or the `ot-sandbox` network, because its cleanup removes all of them.
- `test/integration/run.sh` runs every stage and reports all failures at the end.
- Interactive terminals start bash with the PTY as controlling terminal (job control works); the image sets `SHELL`.
- User-less spec requests (connection check, OpenAPI, system prompt) share one container per runtime instead of starting one per policy.
- Quick start creates the secrets readable for the owner and the services' group only, independent of the umask.
- `deploy/firewall.sh` applies the admin-set internal egress allowances from `deploy/netpolicy/egress.rules`: each validated `CIDR PORT PROTO` line becomes a `RETURN` rule placed after the fixed deny-list drops (loopback, link-local/metadata, CGNAT, the sandbox subnet), which it also re-checks, so no entry can open a never-allowed range. Private ranges stay default-deny; public egress stays default-allow.

### Security

- Gateway and socket proxy run as non-root with read-only filesystems, all capabilities dropped and `no-new-privileges`.
- gVisor: `deploy/daemon.json` starts runsc with `--allow-suid` so sudo works inside the sandbox as documented. Elevation stays inside the gVisor sandbox (root of the sandbox kernel, not the host).
- Socket proxy accepts `HostConfig.Dns` only if it is exactly the one configured resolver (`ALLOWED_DNS`, the internal forwarder); any other address, a second entry, `DnsSearch` or `DnsOptions` are refused. Empty keeps `Dns` refused as before. Part of #12.
- netpolicy: egress rules and DNS entries written as IPv4-mapped IPv6 (`::ffff:a.b.c.d`) can no longer bypass the deny-list; egress CIDRs must be plain IPv4 and DNS entry IPs are checked against the deny-list. (security audit)
- Gateway rejects non-canonical request paths (`..`, `//`) before routing, so a `/x/../api/v1/...` path cannot skip the `/api/v1` admin-API denylist and be normalized back by the terminal. (security audit)
- Firewall now blocks IPv6 on INPUT and container-to-container (v6 bridge-netfilter sysctl), not only FORWARD, so the "no IPv6" isolation actually holds for terminal->host and terminal<->terminal link-local v6. (security audit)
- Sandbox isolation no longer fails open without the host firewall: the `ot-sandbox` bridge runs with `enable_icc: false`, so Docker drops terminal<->terminal and terminal->gateway traffic even if `firewall.sh` is not applied. (#14)
- The gateway->terminal allow can no longer be ridden by a terminal spoofing the gateway's IP or ARP: `firewall.sh` pins 172.30.0.2 to the gateway container's MAC with ebtables (IPv4 and ARP) and installs no rules if ebtables is missing or the gateway is not running. **Hosts now need `ebtables`.** (#13)
- `firewall.sh` loads `br_netfilter` and verifies `bridge-nf-call-ip(6)tables=1` before installing any DROP rule and exits without rules if it cannot; `deploy/sysctl.d/90-termiplus-bridge.conf` keeps the settings across reboots. Previously a missing module left the DROP rules in place but bypassed. (#17)
- The gateway verifies a persistent home volume's owner label before reusing it, as it already did for containers, so a user-hash collision cannot hand one user another user's home. (#16)
- The socket proxy refuses to start without `PROXY_TOKEN` (at least 32 characters) instead of running unauthenticated. (#15)
- With the netpolicy overlay, `firewall.sh` lets terminals reach the DNS forwarder (udp/tcp 53 only) and the forwarder reach its `DNS_UPSTREAM` (port 53 only), and pins the forwarder's IP to its MAC like the gateway's. Before, the #13/#14 rework dropped all DNS to the forwarder. (live validation)
- MCP: the binding between an OIDC subject and an Open WebUI user id is now one-to-one and immutable. A plugin call that would rebind either side is rejected (`-32003`) before any tool runs, and a call whose binding cannot be stored fails closed (`-32603`). Previously the newest pair won, so a valid token plus the plugin key could move a linked user's home to another subject.
- MCP: `MCP_OWUI_PLUGIN_KEY` now requires `MCP_IDENTITY_FILE`; without it the server refuses to start instead of trusting the plugin-supplied user id without a binding.
- MCP: the identity file is fsynced before and after the atomic rename.
- Logs quote every request-derived value (`%q`), so user ids, names, paths or error texts containing line breaks cannot forge extra log lines (CodeQL go/log-injection).
- Numeric settings are range-checked at startup and the program refuses to start outside the range, instead of wrapping on conversion or overflowing when scaled: `TERMINAL_PORT` 1-65535, `MAX_RUNNING` 0-100000, `SNAPSHOT_KEEP` 0-10000, `EXPORT_CONCURRENCY` 0-1024, `MAX_MEMORY_MB` 1-16777216, `MAX_CPUS` 1-4096, `MAX_PIDS` 1-4194304, `MCP_AUDIT_MAX_MB` 0-1048576 (CodeQL go/incorrect-integer-conversion).
- Gateway: a terminal's WebSocket upgrade response is read through a 64 KiB budget, so a container can no longer make the shared gateway buffer an endless status line or header (OOM of the gateway for all users).
- Gateway: the terminal HTTP proxy uses a dedicated transport with a 256 KiB response-header limit (was Go's 10 MiB default) and never an environment HTTP proxy.
- Gateway: container starts reserve their slot atomically, so concurrent requests can no longer exceed `MAX_RUNNING` or an ephemeral policy's `max_per_user`.
- Network policy: DNS entry IPs with an IPv6 zone are refused (they skipped the never-allowed check), and the hosts file is rendered only from the canonical, checked address.
- Home exports (admin API downloads, backups) have an absolute deadline (`EXPORT_TIMEOUT`, default 2h), and work that waits for a home's archive helper (removing or archiving the home) gives up with its context instead of waiting behind a slowly read download.
- **Desktops on their own origin** (alpha, breaking for the desktop overlay): desktop content is controlled by whoever runs code in the desktop, and on the console's origin it could call the console API as the signed-in user or register a service worker over the console. Desktops and share links now have their own listener (`STREAM_LISTEN_ADDR`), sign-in proxy (`desk-stream-auth`, cookie `_termiplus_dstream`) and URL (`DESKTOP_STREAM_URL`); the console proxy serves only `/ui/`. The MCP server refuses to start if `CONSOLE_PUBLIC_URL` and `STREAM_PUBLIC_URL` share an origin. Existing deployments need `DESKTOP_STREAM_URL`, a TLS route to `127.0.0.1:4183`, the secret `dstream_oidc_cookie_secret` (`setup-alpha.sh` creates it) and the redirect URI `${DESKTOP_STREAM_URL}/oauth2/callback` on the `termiplus-desktop` client (added to the realm template; existing realms need it added by hand).
- Desktops origin: service-worker script requests are refused, and `Set-Cookie`, `Service-Worker-Allowed` and `Clear-Site-Data` from desktops are dropped by the gateway and the MCP server.
- Desktop and port-forward relays use dedicated transports with response-header limits and deadlines, and a container can hold at most 32 proxied connections at once (429 beyond).
- Revoking a shared desktop link, or its expiry, ends the connections viewers have open through it.
- Port forwards: only container names are accepted as sessions, so the trailing-slash redirect can no longer point to another site.
- `manage_snapshots create` asks for confirmation when it would delete the oldest snapshot (`SNAPSHOT_KEEP` reached).
- Home exports stop at `EXPORT_MAX_BYTES` (default: `HOME_VOLUME_SIZE` + 1/8 + 64M), so a sparse file, which costs almost nothing against the home quota, can no longer stream an unbounded tar through the shared gateway and socket proxy. At most `EXPORT_CONCURRENCY` (4) exports run at once, and `EXPORT_TIMEOUT` now applies to snapshots and departed-user archives too, not only downloads.
- `setup-alpha.sh` and `add-mcp-admin-client.sh` make `deploy/secrets/` mode 0700.
- MCP (PR #18): a missing `MCP_ENTITLEMENTS_FILE` with `MCP_AUTH=proxy` stops startup instead of opening every workspace; the file is parsed strictly (unknown fields, unknown workspace names or empty group lists are refused), and entitlements are checked again when sessions are listed, reset, opened as desktops and port-forwarded, so a revoked entitlement also hides existing sessions.
- MCP (PR #18): console writes and desktop WebSocket upgrades compare the browser's full origin (scheme and host) against the configured public URL, the console's for console writes and the desktops' (`STREAM_PUBLIC_URL`) for desktop WebSockets.
- Firewall (PR #18): no global `ESTABLISHED,RELATED ACCEPT` in Docker's forward chain, which applied to every Docker network and let long-lived connections outlive the current egress policy. Only replies to the gateway's own connections and the DNS forwarder's answers are accepted inside the sandbox network (live validation V1: without them the gateway could not reach any terminal once the firewall was applied); Docker handles all other reply traffic.
- Network policy (PR #18): rendered files are staged and published together; if a later step fails, files already published are rolled back.
