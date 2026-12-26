# termiplus

[![CI](https://github.com/leon2003m/termiplus/actions/workflows/ci.yml/badge.svg?branch=dev)](https://github.com/leon2003m/termiplus/actions/workflows/ci.yml)
[![Security](https://github.com/leon2003m/termiplus/actions/workflows/security.yml/badge.svg?branch=dev)](https://github.com/leon2003m/termiplus/actions/workflows/security.yml)
[![License: GPL-3.0](https://img.shields.io/badge/license-GPL--3.0-blue.svg)](LICENSE)

> [!WARNING]
> **Experimental. Do not use in production.** termiplus is a personal project and a test environment. Most of the code was written with AI assistance. No independent party has reviewed the security of the code. Expect serious security bugs. termiplus runs untrusted code and controls Docker on the host. One bug can expose the host, the files of other users or your network. Run termiplus only on a machine that you can wipe. Keep it off the public internet. Keep real users and real data away from it. Did you find a problem? See [SECURITY.md](SECURITY.md).

termiplus gives each Open WebUI user a private Open Terminal container. Each user gets an isolated desktop workspace with a browser, files and a terminal. The gateway starts the workspace on demand. The gateway stops the workspace when it is idle. The user can choose a **persistent** desktop. The home directory of a persistent desktop stays when the workspace stops. The user can also choose a **temporary desktop** for each chat. termiplus is a GPL-3.0 alternative to the "Terminals" orchestrator of Open WebUI. See [how they compare](#compared-with-open-webui-terminals).

## Terms

| Term | Meaning |
|---|---|
| Open WebUI | The chat web application of your users. It connects to the gateway as a terminal server |
| Orchestrator | A service that starts, stops and routes terminal containers for many users |
| Gateway | The termiplus service that Open WebUI connects to. It checks keys, sends each request to the container of the user, and starts and stops containers |
| Socket proxy | The termiplus service (`sockproxy`) between the gateway and the Docker socket. It refuses every Docker call that it does not allow |
| Workspace | The container of one user. It runs Open Terminal and the desktop |
| Terminal | The Open Terminal server in a workspace. A "terminal connection" is the connection that Open WebUI makes to the gateway |
| Persistent workspace | A workspace with a home volume. The files stay after the workspace stops or is recreated |
| Sandbox | An ephemeral workspace. It has no volume. Its files are lost when the sandbox is deleted |
| Policy | One entry of `deploy/policies.json`. It sets the runtime, the limits and the storage of a workspace. Each policy has its own URL prefix |
| Home | The directory `/home/user` of a workspace. In a persistent workspace it is a Docker volume |
| Desktop | The graphical desktop in a workspace (XFCE). Open WebUI shows it natively |
| Connection key | The key that Open WebUI sends to the gateway. It is the gateway key |
| Container key | The key of one workspace. The gateway derives it with HMAC from `KEY_SECRET` and the container name |
| Runtime | The Docker runtime that runs a workspace: gVisor (`runsc`) or Sysbox (`sysbox-runc`). gVisor puts its own user-space kernel between the workspace and the host kernel. Sysbox uses the host kernel directly and isolates the workspace with user namespaces. Sysbox also lets a workspace run its own Docker |
| Egress | Network traffic that leaves a workspace |
| Overlay | An extra Compose file that you add to the base Compose files to turn on one feature |
| Netpolicy | The admin network policy. It sets custom DNS entries and internal egress rules at runtime |
| Admin API | The HTTP API on the gateway that is protected by `ADMIN_API_KEY`. It manages the network policy and the homes |
| MCP server | The termiplus service `cmd/mcp`. It offers workspace lifecycle and storage tools and the management console |
| Management console | The web page for humans that manages backups, lifecycle and access |
| Snapshot | A stored backup copy of one home. To prune snapshots means to delete old ones |
| Spec container | A shared workspace that answers the requests of Open WebUI that come without a user |
| MQTT | A message protocol. A broker receives the messages that the gateway publishes |
| MAC address, ARP | The hardware address of a network port, and the message that links an IP address to that address. To pin an address means to accept it only from one fixed bridge port. An unresolved port is a port whose MAC is not known yet |
| Archive helper | A short-lived container that mounts one home volume. The gateway creates it but never starts it. Docker can read and write the files of a created container that does not run. The gateway uses this to read or write the home |

## Focus since Open WebUI 0.13

The native workspace of Open WebUI now gives Desktop, Browser, files, Git and terminals. It does this through Open Terminal. Termiplus focuses on these areas:

- isolation of the workspace of each user
- routing of requests to that workspace
- the lifecycle of the workspace
- persistent homes
- backups
- access management

**We removed KasmVNC, the earlier remote-desktop service of termiplus. We also removed our separate interactive desktop player and our port-forwarding UI.**

In Open WebUI, choose **Desktop** or **Temporary desktop**. Both include the same native desktop support. The management console for humans remains. See [native integration](docs/native-integration.md) and [tool validation](docs/native-tool-validation.md).

Termiplus works through a normal terminal-server connection. It does not need a fork of the Open WebUI core. It supports **18 native model tools**. These are the tools that Open WebUI offers to its models. It also supports **7 optional Workspaces plugin methods**. These are calls of the termiplus plugin for Open WebUI. Six of these methods use the MCP server. One method is a console link. The gateway annotates the Desktop descriptions in `/openapi.json`. The workspace image has desktop and input wrappers. See [supported tools and maintained adaptations](docs/tool-support.md). That page lists the exact names, the prerequisites and the integration boundaries.

```
                        Bearer key + X-User-Id (+ X-Session-Id)
Open WebUI backend ───────────────────────────────▶ gateway :8080
                                                     │   │
                     per-user key, HTTP + WebSocket  │   │  filtered Docker API
                                                     ▼   ▼
                  ot-u-<user>-<policy>  (persistent)    sockproxy :2375 ──▶ /var/run/docker.sock
                  ot-e-<user>-<chat>-<policy>  (ephemeral)
                  Open Terminal under gVisor or Sysbox, network ot-sandbox
```

| Component | What it does |
|---|---|
| `cmd/gateway` | Checks the key of Open WebUI. Sends each request to the container of that user and creates or starts the container. Proxies HTTP and the interactive terminal WebSocket. Stops or deletes idle containers |
| `cmd/sockproxy` | A deny-by-default filter in front of the Docker socket. It lets the gateway create and manage terminal containers. It allows nothing else |
| `image/` | The base image: Debian, common development tools, passwordless sudo and the Open Terminal server |
| `image/desktop/` | The complete default workspace: XFCE, Chromium, Dolphin, office tools, Python and notebooks, and Docker inside Sysbox |
| `cmd/mcp` | Workspace lifecycle tools and storage tools, the management console for humans |
| `deploy/` | The Compose file, the policies, the Docker runtime configuration and the firewall script |

termiplus uses only the Go standard library. It has no third-party modules.

## Compared with Open WebUI Terminals

Open WebUI has its own orchestrator, [Terminals](https://github.com/open-webui/terminals). Since version 0.4, Terminals also gives each user a terminal. This comparison is based on the source code of Terminals 0.4.4 and Open Terminal 0.17.20 (2026-11-19). We did not run them. Check upstream for changes since that date.

**What both do:**

- Both give each user a terminal. Terminals can also give a terminal for each chat or each model.
- Both set CPU, memory and storage limits.
- Both stop idle terminals and set a maximum lifetime.
- Both use an image allowlist and network settings that the admin defines.
- Both trust the shared key of Open WebUI plus `X-User-Id`.

**Where they differ:**

| | termiplus | Terminals 0.4.4 |
|---|---|---|
| License | GPL-3.0 | Open WebUI Enterprise License. It is free for personal, non-commercial use. Organizations need a license |
| Docker access | Through `sockproxy`, a deny-by-default filter | Direct socket access (`aiodocker`) |
| Runtime | gVisor or Sysbox. The socket proxy refuses other runtimes by default (`ALLOWED_RUNTIMES`) | The default Docker runtime |
| Egress filtering | The host enforces it (`deploy/firewall.sh`), outside the container | Optional, inside the container. The entrypoint sets iptables/dnsmasq rules when `OPEN_TERMINAL_ALLOWED_DOMAINS` is set. The rules need `NET_ADMIN` |
| Ports | Terminals stay on the internal `ot-sandbox` network | Without a network setting, Docker publishes the container ports on the host (`PublishAllPorts`) |
| Homes | Backup, restore and delete through the admin API | Persistent storage. No backup and no restore |
| Access | Console and MCP tools: Keycloak/OIDC groups and entitlements for each workspace. Native connection: only the access grants in Open WebUI, see [how to remove a user](docs/deploy-alpha.md#remove-the-access-of-a-user) | Access to the terminal connection in Open WebUI |
| Outside Open WebUI | MCP server, management console | None |
| Kubernetes | No | Yes |
| Setup | Compose files and `deploy/.env` | The Open WebUI admin UI |

Choose Terminals for the simplest setup inside Open WebUI or for Kubernetes. Termiplus aims at stronger isolation on a single Docker host. It also aims at use outside Open WebUI. But termiplus is still experimental (see the warning above).

## Layout

```
cmd/gateway/main.go         gateway entrypoint (env config)
cmd/sockproxy/main.go       socket proxy entrypoint (env config)
internal/gateway/           routing, lifecycle, idle reaper, WebSocket proxy, e2e tests
internal/sockproxy/         request filter and body validation, escape-attempt tests
cmd/mcp/main.go            MCP control plane entrypoint
internal/mcp/              tools, identity, entitlements and console
internal/dockerapi/         minimal Docker API client used by the gateway
internal/naming/            container/volume naming shared by gateway and proxy
internal/config/            env and *_FILE secret helpers
image/Dockerfile            base terminal image
image/desktop/             complete default workspace image
Dockerfile                  gateway and sockproxy images (--target)
deploy/                     docker-compose.yml, policies.json, daemon.json, firewall.sh,
                            termiplus-firewall-watch.{service,timer}, termiplus-firewall.path,
                            termiplus-firewall-reload.service,
                            termiplus-firewall-boot.service, termiplus-portlock.service,
                            install-firewall.sh (installs the firewall and these units),
                            docker-compose.netpolicy.yml (opt-in), dns-forwarder/,
                            docker-compose.mcp-netpolicy.yml (opt-in: human console network policy),
                            docker-compose.mcp-users.yml (opt-in: identity directory backend),
                            docker-compose.offline.yml (opt-in: offline workspaces)
internal/netpolicy/         admin network policy: validation, persistence, config rendering
```

## Release images

The current stable release is **1.3.1** on `main`. It is a security release. It targets Open WebUI 0.13.5 and Open Terminal 0.18.9. It builds with Go 1.27.5, updates Keycloak to 26.8.4 and the Debian and PostgreSQL base images, and adds the hardening fixes for the socket proxy, the gateway, the MCP listener and the host firewall. Before you upgrade, read the upgrade notes in [the changelog](CHANGELOG.md#131---2026-12-22): Docker Engine 26.0 or newer is now required, and the host needs the new `termiplus-firewall-boot.service` unit. See the [deployment guide](docs/deploy-alpha.md) for notes on installation and upgrade. The security warning of the project above still applies.

The next release targets Open WebUI 0.14.3 and Open Terminal 0.19.4. Before you use it, read the upgrade notes under `Unreleased` in [the changelog](CHANGELOG.md).

To use the published images, set these values in `deploy/.env`:

```dotenv
TERMIPLUS_VERSION=1.3.1
TERMINAL_IMAGE=ghcr.io/leon2003m/termiplus-desktop:1.3.1
```

Follow these rules for published images:

- Pin the images to the digest references that are attached to the release. This gives reproducible rollouts. See below.
- The complete desktop needs amd64 and Sysbox.
- The service images and the base terminal images also support arm64.
- Use Compose with `--no-build` to deploy published images.
- To change the Python packages of the released desktop image, see [Workspace packages](docs/workspace-packages.md).
- Before a production deploy, read the [admin guide](docs/admin-hardening.md) for confidential workspaces and the Open WebUI items that termiplus depends on.

### Images pinned by digest

A tag can move. A digest names exactly one image build. Releases after 1.3.1 attach Compose overlays that set each image by digest. There is one overlay for each Compose file that uses termiplus images:

| Release file | Add it if you use | Pins |
|---|---|---|
| `docker-compose.images.yml` | `docker-compose.yml` (always) | gateway, sockproxy |
| `docker-compose.images.mcp.yml` | `docker-compose.mcp.yml` | mcp, mcp-auth |
| `docker-compose.images.netpolicy.yml` | `docker-compose.netpolicy.yml` | dns-forwarder |

Do not add an overlay for a Compose file that you do not use. It would create a broken service.

1. Download the files from the release of your version into `deploy/`.
2. Copy the `TERMINAL_IMAGE` line from the comment in `docker-compose.images.yml` to `deploy/.env`. Remove the `#`.
3. Keep `TERMIPLUS_VERSION` in `deploy/.env`. Compose still needs it.
4. Add the overlays after your other files:

```bash
cd deploy
docker compose -f docker-compose.yml -f docker-compose.mcp.yml \
  -f docker-compose.images.yml -f docker-compose.images.mcp.yml up -d --no-build
```

When you upgrade, download the files of the new release again.

The local builds below are an alternative for development.

## Quick start (dedicated VM)

Requirements:

- A Linux VM
- Docker Engine 26.0 or newer, and Sysbox for the bundled desktop policies. `deploy/setup-alpha.sh` refuses an older engine. `deploy/firewall.sh` refuses it while the `ot-offline` network exists. Older engines send DNS queries from internal networks to the host resolvers (CVE-2024-29018), so an offline workspace could leak data
- Open WebUI 0.14.3+ and Open Terminal 0.19.4
- Go 1.24+ for the Go checks

```bash
# 1. Runtime: install Sysbox for the bundled desktop policies, then
sudo cp deploy/daemon.json /etc/docker/daemon.json   # or merge into your existing one
sudo systemctl restart docker
docker info | grep -i runtimes                       # must list sysbox-runc for the bundled policies
#    deploy/daemon.json starts runsc with --allow-suid, without it sudo inside gVisor fails
#    (gVisor ignores setuid bits by default). If you merge by hand, keep that runtimeArgs entry.
#    gVisor terminals have no DNS without the netpolicy overlay (internal DNS forwarder, see
#    "Custom DNS and internal egress" below): deploy it whenever a policy uses runsc. Sysbox
#    terminals resolve with or without it.

# 2. Build the base and complete workspace (pin your deployed image by digest)
docker build -t ot-terminal:0.19.4 image/
image/build-desktop.sh ot-desktop:0.19.4 ot-terminal:0.19.4
#    The desktop packages: see docs/workspace-packages.md. To change them, edit
#    deploy/workspace-packages.in and run make lock-python before this build.

# 3. Secrets, each 64 hex chars. gateway and sockproxy run as uid/gid 65534 and
#    read them through Compose's file secrets, which keep the host file mode:
#    readable for you and group 65534 only, independent of your umask.
#    For a real deployment keep them outside the checkout: create the files in
#    e.g. /opt/docker/termiplus/secrets and set TERMIPLUS_SECRETS_DIR to it in
#    deploy/.env (docs/deploy-alpha.md).
mkdir -p deploy/secrets
for s in proxy_token gateway_api_key key_secret; do
  openssl rand -hex 32 | sudo install -m 0640 -o "$USER" -g 65534 /dev/stdin deploy/secrets/$s
done

# 4. Settings for compose (deploy/.env is gitignored)
cat > deploy/.env <<ENV
TERMIPLUS_VERSION=local   # required: tag for the images that --build creates
TERMINAL_IMAGE=ot-desktop:0.19.4
DOCKER_GID=$(stat -c %g /var/run/docker.sock)
ENV

# 5. Host firewall, before the first start. This command installs a root-owned copy of
#    firewall.sh in /opt/termiplus/deploy and the systemd units, starts the boot guard
#    and applies the rules. It needs iptables, ebtables, Linux and iproute2 >= 6.2.
#    The checkout must not be in /opt/termiplus. Run the command again after a change
#    of DNS_UPSTREAM or FORWARDER_IP in deploy/.env:
sudo deploy/install-firewall.sh

# 6a. Open WebUI on the same host, sharing the "owui" Docker network:
docker network create owui        # skip if Open WebUI already has one; set OWUI_NETWORK
cd deploy && docker compose up -d --build

# 6b. Recommended: termiplus on its own VM, gateway published on a private address:
cd deploy && GATEWAY_BIND=10.20.30.40:8080 \
  docker compose -f docker-compose.yml -f docker-compose.separate-vm.yml up -d --build
```

7. In Open WebUI, go to Admin Settings → Integrations → Open Terminal. Add a connection:
   - Set the URL to `http://gateway:8080`. Set the auth type to **Bearer**. Set the key to the contents of `deploy/secrets/gateway_api_key`.
   - Optionally, add a second connection with the URL `http://gateway:8080/p/scratch`. Name it "Temporary desktop".
   - Use access grants to restrict who sees which connection.

The units keep the firewall correct:

- `termiplus-firewall-boot.service` is the boot guard. It runs before Docker and drops all traffic from the sandbox and offline subnets. A full apply removes it when its own rules are in place and the bridge ports are locked.
- `termiplus-firewall.service` applies the full rules as soon as Docker is up.
- `termiplus-firewall-watch.timer` checks the rules every 20 seconds. It applies them again when something is missing or old, for example after a restart of the gateway.
- `termiplus-portlock.service` pins each new bridge port to its Docker MAC and IPv4 address.
- `termiplus-firewall.path` applies the rules when the network policy changes.

To apply the rules by hand, run `sudo systemctl restart termiplus-firewall.service`. More about the layout: [Run the firewall from a root-owned copy](docs/admin-hardening.md#run-the-firewall-from-a-root-owned-copy).

With 6a, Open WebUI must run in the `owui` network. With 6b, the gateway speaks plain HTTP on `GATEWAY_BIND`. Put `GATEWAY_BIND` on a private interface (VLAN, WireGuard) or behind a TLS reverse proxy. Allow only the Open WebUI host in the VM firewalls and the Proxmox firewalls. Never show the gateway key to browsers.

With 6b, you can add the netpolicy, offline and MQTT overlays. List them after `docker-compose.separate-vm.yml`. The MCP, desktop (console), Keycloak, `mcp-users` and `mcp-netpolicy` overlays need the shared `owui` network and do not work with 6b. See [the supported combinations](docs/deploy-alpha.md#open-webui-on-another-machine).

### Container hardening

| Service | User | Filesystem | Capabilities | Other |
|---|---|---|---|---|
| gateway | 65534 (nobody) | Read-only. The image is `scratch` with one static binary | All dropped | `no-new-privileges`, memory/CPU/PID limits, healthcheck |
| sockproxy | 65534 plus the group of the socket (`DOCKER_GID`). Not root | Read-only, `scratch` | All dropped | `no-new-privileges`, limits, internal network only |
| terminals | 1000 with sudo inside the sandbox. In gVisor, sudo needs `--allow-suid` and is root only of the sandbox kernel | Writable | Docker defaults | gVisor or Sysbox, default seccomp/AppArmor (the proxy refuses overrides), memory/CPU/PID limits, no ports, sandbox network behind `firewall.sh` |

## How it works with Open WebUI

The admin terminal connection of Open WebUI already sends the user id:

- HTTP: `Authorization: Bearer <connection key>` and `X-User-Id`. When a chat exists, Open WebUI also sends `X-Session-Id` (the chat).
- PTY/Desktop/events WebSocket: Open WebUI sends identity and context headers. Then it sends a first message `{"type":"auth","token":"<connection key>"}`. The gateway checks that the chat fields in the headers and in the first message match.
- Native Browser capability WebSocket: Open WebUI sends the connection bearer and the identity and context headers. Application frames pass through. The gateway does not inject a Desktop auth message.

The gateway verifies the connection key. Then it calls the container of the user with the own key of that container (HMAC of `KEY_SECRET` and the container name). For WebSockets that authenticate in the first frame, the gateway reads the auth message and checks it. Then it sends the message again upstream with the container key. Browser capability relays use the matching upstream header-authentication protocol. The gateway starts no container before authentication succeeds.

Open WebUI also sends a few requests without a user: a connection check, the OpenAPI spec and the system prompt. The gateway sends these requests to a spec container. Only policies with the same runtime, image, egress and Desktop/Browser flags share a spec container. The gateway allows only `GET /openapi.json`, `/api/config` and `/system` there. `GET /openapi.json` always comes from the spec container, also when the request names a user. A user therefore cannot change the tool schema that Open WebUI shows to other users. The gateway itself answers `/health`. `/api/v1/*` returns 404. So Open WebUI treats the gateway as a normal terminal and not as an orchestrator. The gateway annotates the Desktop descriptions in the returned OpenAPI schema. The [integration contract](docs/tool-support.md) describes this.

## Native Desktop and Browser

Use Open WebUI **0.14.3+** and the bundled Open Terminal **0.19.4** image. Native machine connections give Desktop, Browser, files, Git and events. To see a local app, open it in the Browser tab. Open WebUI 0.14 does not proxy the ports of a machine. Before Open WebUI 0.13.5, these were called terminal servers. Termiplus gives isolation, routing by user and chat, homes and lifecycle.

Open WebUI 0.13.5 renamed "Terminals" to "Machines" (admin API `/api/v1/configs/machines`, proxy `/api/v1/machines/<id>/`). The gateway URL and key are unchanged.

These are the Open Terminal settings in the image:

- Coding agents are off (`OPEN_TERMINAL_ENABLE_AGENTS=false`). Open WebUI asks for them on every model list. That would start agent CLIs as the user. To allow some, set `OPEN_TERMINAL_ENABLE_AGENTS=true` in the container environment. Optionally, also set `OPEN_TERMINAL_AGENTS=claude-code,codex`.
- Each container has at most 16 terminal sessions (`OPEN_TERMINAL_MAX_SESSIONS=16`). Open Terminal has no limit by default.
- Shells survive a client disconnect. The idle timeout of the gateway still stops an idle container. That ends its shells and background jobs.
- A folder workspace sends the session id `folder:<id>:<user>`. Under an ephemeral policy it gets its own sandbox. It does not get the sandbox of a chat in that folder.

Both shipped policies include desktop and browser support. In the chat, select the connection of the workspace. Then the human and the assistant use the same native display and tools. MCP provisioning does not switch connections.

The management console for humans keeps backups, lifecycle and access. AI tools cannot administer the network policy, the users or the groups. AI tools cannot delete, restore or prune snapshots (delete old ones to make room). We removed the legacy Kasm player and the separate port-forwarding service. Screen sharing is also removed. See [native integration](docs/native-integration.md), [deployment](docs/deploy-alpha.md) and [MCP](docs/mcp.md).

## Policies and storage profiles

`deploy/policies.json` defines the environments. Each policy has its own URL prefix. Each policy becomes one connection in Open WebUI:

| URL | Policy | User gets |
|---|---|---|
| `http://gateway:8080` | `default` | **Desktop**, persistent home, Sysbox |
| `http://gateway:8080/p/scratch` | `scratch` | **Temporary desktop**, a fresh workspace for each chat, Sysbox |

Both policies include these items:

- XFCE, Dolphin, Chromium and Kate
- the Termiplus theme and wallpaper
- Chromium for native Browser automation
- Docker, Compose and Buildx. Sysbox runs a private Docker daemon inside each workspace.
- Scientific Python, Jupyter, LibreOffice, PDF/media converters and standard CLI utilities. See the [image comparison](docs/open-terminal-image-review.md).

The base `image/` is a build dependency. Deploy the complete `image/desktop` image. The shipped configuration has no separate terminal-only choices.

```json
{
  "default": { "runtime": "sysbox-runc", "memory_mb": 2048, "cpus": 4, "pids": 2048,
               "desktop": true, "desktop_size": "1920x1080", "desktop_size_choice": true },
  "scratch": { "runtime": "sysbox-runc", "memory_mb": 2048, "cpus": 4, "pids": 2048,
               "desktop": true, "desktop_size": "1920x1080",
               "storage": "ephemeral", "idle_timeout": "15m", "max_per_user": 3 }
}
```

| Field | Meaning |
|---|---|
| `runtime`, `memory_mb`, `cpus`, `pids` | Required. The values must stay within the caps of the proxy. `pids` counts processes and threads. A desktop with two browsers needs more than 512 |
| `label`, `description` | Optional. The name and the short help text. The console and `list_workspaces` show them. Each is at most 60 and 300 bytes, on one line. A change does not recreate containers |
| `desktop` | Turns on native Desktop and Browser. It is true in both shipped policies |
| `desktop_size` | Desktop only. The screen size in pixels. The shipped policies use `1920x1080`; without the field the size is `1280x800`. The width is 1024 to 2560 and the height is 720 to 1600. Both must be even numbers. A larger screen needs more CPU, and the model gets larger screenshots. A change recreates the workspaces on their next use; the homes stay |
| `desktop_size_choice` | Persistent desktop only; default `false`. An admin turns the choice of the desktop size on or off here. With `true`, each user can choose another size in the console, and `desktop_size` is the default. Set it only for an image that supports `desktop_size`: an older or custom image stays at 1280x800, and clicks then land in the wrong place. The gateway refuses to start when it is set without `desktop` or on an ephemeral policy. A change does not recreate workspaces by itself. While it is off, stored choices are ignored; they apply again when it is on. The shipped `default` policy has `true` |
| `storage` | `persistent` (default) or `ephemeral` |
| `home` | Persistent only. Policies with the same `home` share the volume of the user |
| `idle_timeout` | Replaces `IDLE_TIMEOUT` for this policy. The minimum is `1m` |
| `max_per_user` | Ephemeral only. The number of concurrent sandboxes for each user. The default is 3 |
| `locale` | Optional. Sets `LANG` in the workspace, for example `de_DE.UTF-8`. The default is `C.UTF-8` |
| `keyboard` | Desktop only. Sets the XKB layout of the desktop, for example `de` |
| `record` | Desktop only. `true` records the desktop at 2 fps into `~/recordings`. The recordings stay for 2 days. The user can review what a model did |
| `image` | Optional. Runs this policy on another image than `TERMINAL_IMAGE`, for example a Python or Node image. The socket proxy must list the image in `EXTRA_IMAGES` |
| `egress` | `internet` (default) or `offline`. Offline means no internet, no LAN and no DNS. It needs the offline overlay. See *Offline workspaces* |

**Desktop size per user.** In the console, the card of a persistent desktop with `desktop_size_choice` in its policy has the setting *Desktop size*. It offers 1280x800, 1920x1080 and 2560x1440. The size changes only when the user presses *Apply*. A running workspace then restarts: open programs close and programs installed outside the home folder are lost. The files in the home folder stay. A choice that equals the default can be applied to clear it; nothing restarts then. Temporary desktops and policies without `desktop_size_choice` always use the size of the policy. The gateway stores the choices in `BACKUP_DIR/settings/desktop-sizes.json`; without `BACKUP_DIR` there is no setting. If this file is damaged, every workspace has the size of its policy and no new choice is saved until an administrator repairs or removes the file and restarts the gateway.

The shipped desktop policies use 4 CPUs. Docker refuses a container with more CPUs than the host has. On a smaller host, lower `cpus`. `setup-alpha.sh` and `live-update.sh` check this and stop before they change anything.

**Persistent.** A persistent policy uses one container for each user and policy (`ot-u-<user>-<policy>`). The container has a volume (`ot-home-<user>-<home>`) at `/home/user`.

- The gateway stops idle containers. It does not delete them. They start again on the next request.
- A change to the image reference, a policy or `KEY_SECRET` recreates the container on its next use. The volume stays.
- A new image under the same tag (after a pull or a rebuild) is used when a stopped workspace starts again. The gateway recreates the workspace on the new image with the same volume.
- The gateway never recreates a running workspace for this reason.
- Anything that you install outside `/home/user` is lost on recreation.

**Ephemeral.** An ephemeral policy uses one container for each user, chat and policy (`ot-e-<user>-<chat>-<policy>`). It has no volume.

- The files live in the container. They disappear with the container.
- Docker deletes the container as soon as it stops (`AutoRemove`, forced by the proxy).
- The same chat keeps its sandbox until the sandbox goes idle. Then the chat gets a fresh sandbox.
- At `max_per_user`, the gateway deletes the least recently used sandbox of the user that has no open terminal and no request in progress. If all sandboxes are in use, the request fails with HTTP 429 (too many requests). If `MAX_RUNNING` does not allow the new sandbox either, the request fails with HTTP 503 and the gateway deletes nothing.
- Requests without a chat id share one `nochat` sandbox for each user.
- The file browser of Open WebUI sends the chat id only after the chat is saved (after the first message). In a new chat, the file browser shows the `nochat` sandbox. The first tool call of the model already gets the own sandbox of the chat.

### More than one image

Each policy can name its own `image`. For example, use a data-science image next to the default terminal:

```json
"python": { "runtime": "runsc", "memory_mb": 4096, "cpus": 2, "pids": 512,
            "home": "default", "image": "ghcr.io/you/termiplus-python:1.0" }
```

Follow these rules:

- List every such image in `EXTRA_IMAGES` of the socket proxy. Use a comma-separated list with exact references. Pin the images by digest if possible. The proxy refuses any other image.
- Build the images `FROM` the termiplus terminal image (`image/Dockerfile`). Then Open Terminal, the start script and the user stay the same.
- Policies with the same `home` share the files of the user across images.
- A change to the image of a policy recreates its containers on their next use. The home stays.
- Policies without `image` keep using `TERMINAL_IMAGE`. This feature does not recreate them.

### Offline workspaces

A policy with `"egress": "offline"` runs its terminals on a second network, `ot-offline`. That network has no route out. It has no internet, no LAN, no DNS and no host services. Only the gateway can reach the terminals. So Open WebUI, the file browser and the console keep working. Use it for untrusted code or for data that must not leave the machine.

Docker's embedded resolver (127.0.0.11) does not forward outside names on an internal network. A lookup there fails with SERVFAIL (a DNS server error). So an attacker cannot send data out through DNS lookups.

```json
"offline": { "runtime": "runsc", "memory_mb": 2048, "cpus": 2, "pids": 512, "egress": "offline" }
```

To turn it on, follow these steps:

1. Add `deploy/docker-compose.offline.yml`. If you use `docker-compose.separate-vm.yml`, add it after that file.
2. Apply the firewall again: `sudo systemctl restart termiplus-firewall.service`.

How the isolation works:

- The network is a Docker internal network with `enable_icc:false`.
- `firewall.sh` drops everything on its bridge except gateway → terminal. The address of the gateway is pinned to its MAC and its bridge port.
- Root inside a sandbox can forge its IP or MAC. But root cannot move its container to another bridge.
- Without the overlay, a policy with `"egress": "offline"` makes the gateway refuse to start. The gateway never falls back to the internet.

What happens when something changes:

- If you switch a policy between `internet` and `offline`, the gateway recreates its containers on their next use. The home stays.
- A container is on the wrong network when it has a network that its policy does not allow. The gateway deletes such a container and creates it again on its next use. The home stays.
- If a running container gains an extra network (`docker network connect` on the host), the gateway removes it within a minute.
- Installing packages in an offline workspace does not work. Build the packages into an image (`image`) instead.

### Disk quota for home volumes

Set `HOME_VOLUME_SIZE` on the socket proxy. For example, set `20G`. The units are `M`, `G` and `T`. The minimum is `64M`. Every **new** home volume then gets that hard limit. When a home is full, the workspace shows "No space left on device". The full home does not fill the host. We verified this under gVisor, Sysbox and runc. The proxy adds the limit itself. So the gateway cannot ask for a different size or other driver options.

Docker enforces the limit with XFS project quotas. So `/var/lib/docker/volumes` must be on XFS that is mounted with `prjquota`. Docker checks this when it starts. Without it, Docker refuses to create the volume and the workspace does not start ("quota size requested but no quota support"). The limit is never skipped silently.

If the host is not on XFS, a loopback file works on any filesystem. The file is sparse, so it uses only what is written:

```bash
sudo systemctl stop docker.socket docker
sudo touch /var/lib/termiplus-volumes.xfs
sudo chattr +C /var/lib/termiplus-volumes.xfs 2>/dev/null || true   # btrfs: no copy-on-write for the image
sudo truncate -s 500G /var/lib/termiplus-volumes.xfs                 # upper bound for all volumes together
sudo mkfs.xfs -q /var/lib/termiplus-volumes.xfs
sudo mv /var/lib/docker/volumes /var/lib/docker/volumes.old
sudo mkdir /var/lib/docker/volumes
echo '/var/lib/termiplus-volumes.xfs /var/lib/docker/volumes xfs loop,prjquota 0 0' | sudo tee -a /etc/fstab
sudo mount /var/lib/docker/volumes
sudo cp -a /var/lib/docker/volumes.old/. /var/lib/docker/volumes/
sudo systemctl start docker
```

This moves **all** Docker volumes on the host, not only termiplus volumes. Remove `volumes.old` when everything works.

Limits:

- Docker sets the quota only when it creates a volume. An existing home does not get one. See *Homes from before the quota* below.
- The limit does not cover ephemeral sandboxes. It does not cover the container layer of persistent workspaces (everything outside `/home/user`).
- `df` inside the workspace shows the whole filesystem, not the quota.

#### Homes from before the quota

If you set or lower `HOME_VOLUME_SIZE` later, some homes do not fit the new value:

| Home volume | What happens |
|---|---|
| It has no quota | The socket proxy refuses a new workspace container on it. The user sees "the home of this workspace has no disk quota" |
| Its quota is larger than `HOME_VOLUME_SIZE` | The proxy refuses it too. The user sees both facts: the quota of the home, and that it is too large |
| Its quota is smaller or equal | The workspace works. The home keeps its own quota, also when you raise `HOME_VOLUME_SIZE` |

The files are not lost. An existing container still starts, so the error can appear later, when the gateway creates the container again (for example after an update). To make such homes work again at once, set `HOME_VOLUME_SIZE` back to its old value and run `docker compose up -d` with your compose files.

To move a refused home to a volume with the quota, do these steps for each user and home. They need the admin API (see *Back up, restore and delete homes*). `default` is the name of the home here.

1. Tell the user not to open the workspace until you are done. Run `docker system df -v` and compare the size of the home volume with `HOME_VOLUME_SIZE`. If the home is larger, it does not fit. Choose a larger quota or delete files first.
2. Keep `HOME_VOLUME_SIZE` set. Set `ALLOW_HOME_REMOVE=1` in `deploy/.env`. Run `docker compose up -d` with your compose files.
3. Stop all writers. Remove the persistent workspace containers of the user. The homes stay. The proxy refuses a new container on the old home, so nothing can write to it now:

   ```sh
   docker ps -aq --filter label=termiplus.user=<id> --filter label=termiplus.storage=persistent | xargs -r docker rm -f
   ```

4. Export the home and check the copy. Continue only if this prints `export ok`:

   ```sh
   # home.tar changes only after a complete download; a redirect counts as an error
   if status="$(curl -sS -H "X-Admin-Key: $ADMIN_API_KEY" -H "X-User-Id: <id>" \
          -w '%{http_code}' -o home.tar.part http://gateway:8080/admin/homes/default/archive)" &&
      [ "$status" = 200 ] && [ -s home.tar.part ] && tar -tf home.tar.part >/dev/null; then
     mv home.tar.part home.tar && tar -tf home.tar >home.list && echo "export ok"
   else
     rm -f home.tar.part
     echo "download failed (HTTP status: $status), home.tar was not changed" >&2
     false
   fi
   ```

   Read `home.list` and make sure that the files of the user are in it. Keep `home.tar` until the last step. It is the only copy after step 5.
5. Delete the old home. This cannot be undone:

   ```sh
   curl --fail-with-body -X DELETE -H "X-Admin-Key: $ADMIN_API_KEY" -H "X-User-Id: <id>" http://gateway:8080/admin/homes/default
   ```

6. Import the copy. The gateway creates the new home, and the proxy adds the quota:

   ```sh
   curl --fail-with-body -X PUT --data-binary @home.tar -H "X-Admin-Key: $ADMIN_API_KEY" -H "X-User-Id: <id>" \
        http://gateway:8080/admin/homes/default/archive
   ```

   If this fails, the new home is removed again or is not complete. Correct the cause (often the quota is too small). Then do steps 5 and 6 again with the same `home.tar`.
7. Run `docker volume ls --filter label=termiplus.user=<id>`. Then run `docker volume inspect` on the home volume. `Options` must show the `size`. Open the workspace and check the files. Only then delete `home.tar`. Set `ALLOW_HOME_REMOVE` back to its old value.

### Disk quota for everything else (container layer)

`CONTAINER_ROOTFS_SIZE` has the same format, for example `10G`. It caps the writable container layer of each terminal. This layer holds everything outside `/home/user`, and all of an ephemeral sandbox. The proxy forces the value as `HostConfig.StorageOpt` on every container that it creates.

- Docker supports this with the `overlay2` storage driver. The data root of Docker (`/var/lib/docker`) must be on XFS that is mounted with `pquota`.
- Otherwise Docker refuses to create the container. So nothing runs without the limit.
- The loopback-XFS recipe above also works for the whole data root. Mount it at `/var/lib/docker` instead of `/var/lib/docker/volumes`, with `pquota`.
- This moves all images and containers.
- Docker installations that use the containerd image store may not support the option at all.

We verified this in a VM with Docker 26 and `overlay2` on XFS. Writes stop at the limit with "No space left on device". This holds under gVisor (its root overlay is file-backed, `overlay2=root:self`), under Sysbox and in ephemeral sandboxes. A change of the setting applies to containers that Docker creates afterwards.

## What the socket proxy allows

The proxy answers 403 to everything that this table does not list.

| Call | Restriction |
|---|---|
| `GET /_ping`, `/version` | None |
| `GET /containers/json` | The proxy forces a label filter for termiplus containers |
| `POST /containers/create` | The name must be `ot-u-...` or `ot-e-...`. The proxy decodes the body strictly (it rejects unknown fields) and rebuilds it from checked values. It allows only the configured image, a runtime from the allowlist (runc is refused), the sandbox network, and capped memory/CPU/PIDs. Persistent: exactly one volume at `/home/user` that belongs to the same user. Ephemeral: no mounts, `AutoRemove` forced. Env only `OPEN_TERMINAL_*`. `Privileged:false` forced. No ports, binds, capabilities, devices, security options or namespaces |
| `POST /volumes/create` | The name is `ot-home-...`. The driver is local. The caller gives no driver options (this blocks `o=bind,device=/`). With `HOME_VOLUME_SIZE`, the proxy adds exactly `size=<that value>` |
| `GET /volumes/<name>` | Termiplus volumes only |
| `DELETE /volumes/<name>` | Only with `ALLOW_HOME_REMOVE=1` (off by default). Only `ot-home-...`. Never forced: Docker refuses a volume that a container still uses |
| `GET /images/<image>/json` | Exactly `TERMINAL_IMAGE` or an `EXTRA_IMAGES` entry, with no query. The proxy answers with the image ID only. It does not pass on labels, environment or history |
| `GET .../json`, `POST .../start`, `POST .../stop`, `DELETE` | The daemon resolves the target first. The target must carry the termiplus label and name. Then the proxy addresses it by full ID. `DELETE` without `v` |
| `GET`/`PUT .../archive?path=/home/user` | Only on archive helpers (`ot-a-...`). These are containers that mount exactly one home of the same user. The proxy never starts them. Exactly that path. The proxy rewrites uploaded tars entry by entry. It allows only files, directories, symlinks and hard links with clean relative names. It allows nothing below a symlink of the same archive. It allows no device files, no extended attributes and no setuid bits |
| `GET /termiplus/stats` | The own counters of the proxy: allowed, denied and failed (for the metrics of the gateway) |

The proxy creates containers with the configured images only. `CONTAINER_ROOTFS_SIZE` adds a forced `StorageOpt` size. The proxy creates archive helpers like persistent terminals. But they must mount the home that gives them their name.

The proxy also rejects:

- `exec`, `attach` and any other image call
- image pulls and builds
- connection upgrades
- encoded paths, `..` and `//`
- a missing or duplicate `X-Proxy-Token`

## Network isolation

`deploy/firewall.sh` adds iptables rules for the `ot-sandbox` bridge (172.30.0.0/24):

- Terminals can reach the internet.
- Terminals cannot reach each other. They cannot reach private ranges (10/8, 172.16/12, 192.168/16, 100.64/10, 169.254/16) or special-use ranges (0/8, 192.0.0/24, 198.18/15, 224/4, 240/4). They cannot reach the VM itself.
- The gateway (172.30.0.2) can reach every terminal.
- Every container on `ot-sandbox` and `ot-offline` is bound to its bridge port, MAC and IPv4/ARP sender address. Docker assigns the bridge port. The binding exists before the bridge can learn addresses by itself. The firewall denies unknown ports. So one workspace cannot claim the address of another workspace.
- There is no IPv6. The firewall drops v6 on FORWARD and INPUT. It also drops v6 between containers (through the v6 bridge-netfilter sysctl). So terminals have no IPv6 to each other, to the host or beyond.

The source guards need the host script and both firewall/port watcher services. Updates of the container image alone do not install them. See the [host source-identity update](docs/deploy-alpha.md#host-source-identity-update).

Host-wide effect: the script loads `br_netfilter` and sets `net.bridge.bridge-nf-call-iptables=1`. From then on, traffic on **every** Linux bridge of the host passes iptables `FORWARD`. This includes VM bridges and LAN bridges, not only `ot-sandbox`. This is why termiplus expects a dedicated VM. On a shared host, first check your `FORWARD` policy and your other bridges.

## Custom DNS and internal egress (admin network policy)

This feature is optional. It is opt-in. An operator can set these items at runtime, without a redeploy:

- **custom DNS entries** (internal names, split-horizon) that terminals can resolve
- **per-destination internal egress**: allow a terminal to reach one internal service (for example a database at `10.0.0.5:5432`)

The egress model for the internet does not change. The model is tighter for everything else. **Public egress stays allowed by default. Private and internal destinations are denied by default.** Only an explicit entry opens them. **No entry can open anything on the fixed deny-list.** The deny-list holds these items:

- loopback
- link-local, including the metadata address `169.254.169.254`
- the CGNAT range
- the sandbox subnet itself (other terminals, the gateway, the forwarder, the host bridge)
- the offline subnet `172.30.1.0/24`
- special-use ranges: `0.0.0.0/8`, `192.0.0.0/24`, `198.18.0.0/15`, multicast `224.0.0.0/4` and reserved `240.0.0.0/4`

How the parts work together:

- An internal **DNS forwarder** (`dnsmasq`) forwards to *your* resolver (`DNS_UPSTREAM`). It never uses a hardcoded public resolver. It also serves the custom records.
  - The gateway renders the records into the watched `hostsdir` of the forwarder. The forwarder reloads it automatically.
  - `HostConfig.Dns` pins the terminals to this forwarder. The socket proxy accepts no other resolver address.
  - The forwarder also gives terminals a working resolver under gVisor.
  - The forwarder runs with `--bogus-priv` and `--stop-dns-rebind`. It answers reverse lookups of private ranges with `NXDOMAIN`. It drops upstream answers in private ranges. So terminals cannot resolve private addresses or private PTRs.
  - So internal names do not resolve in terminals. You have two ways to change this. Set the names as DNS entries (these are local data and always resolve). Or opt a domain in with `DNS_REBIND_OK_DOMAINS`. Do this only if netpolicy also allows egress to those hosts.
  - The forwarder never sends names inside zones in `DNS_LOCAL_ZONES` upstream. Everything that is not a DNS entry gets `NXDOMAIN`. So nobody can enumerate these names.
  - In other internal zones, a terminal can still tell which names exist. For example, a blocked answer differs from `NXDOMAIN`, or SRV records exist. So list your internal zones in `DNS_LOCAL_ZONES`.
- The gateway renders the egress allowances into `deploy/netpolicy/egress.rules`.
  - `firewall.sh` turns each validated line into a `RETURN` rule. The rule comes **after** the drops of the fixed deny-list. So no entry can reach a never-allowed range.
  - `termiplus-firewall.path` starts the repeatable `termiplus-firewall-reload.service` when the file changes. The boot service can already be active.

To turn it on, add the overlay to either base Compose file:

```sh
# in deploy/
mkdir -p netpolicy && sudo chown 65534:65534 netpolicy       # the gateway writes here
openssl rand -hex 32 > secrets/admin_api_key                 # distinct from gateway_api_key
echo "DNS_UPSTREAM=192.168.1.1" >> .env                       # your resolver

sudo ./install-firewall.sh                                    # gives the new settings to the firewall

docker compose -f docker-compose.yml -f docker-compose.netpolicy.yml up -d
```

The admin API lives on the gateway. The `X-Admin-Key` header carries `ADMIN_API_KEY` to protect it. Never use the connection key. The two keys must differ. The admin API returns 404 unless you configure the key and the store.

```sh
# read the current policy
curl -H "X-Admin-Key: $ADMIN_API_KEY" http://gateway:8080/admin/netpolicy

# set DNS records and internal egress (a rejected policy changes nothing)
curl -X PUT -H "X-Admin-Key: $ADMIN_API_KEY" http://gateway:8080/admin/netpolicy -d '{
  "dns_entries":  [{"name": "db.internal", "ip": "10.0.0.5"}],
  "egress_allow": [{"cidr": "10.0.0.5/32", "port": 5432, "proto": "tcp"}]
}'
```

`cidr` is a single host (`/32`) or a subnet. `port` `0` means every port. `proto` is `tcp` or `udp`. If an entry overlaps the deny-list, the gateway refuses it with a 400 and changes nothing.

### Back up, restore and delete homes (admin API)

With the admin API on, an operator can copy the home of a user out and back in. Use this for backups or to move a user. The operator can also delete a home:

```sh
# the home "default" of Open WebUI user <id> as a tar (entries start with user/)
# home.tar changes only after a complete download; a redirect counts as an error
if status="$(curl -sS -H "X-Admin-Key: $ADMIN_API_KEY" -H "X-User-Id: <id>" \
       -w '%{http_code}' -o home.tar.part http://gateway:8080/admin/homes/default/archive)" &&
   [ "$status" = 200 ] && [ -s home.tar.part ] && tar -tf home.tar.part >/dev/null; then
  mv home.tar.part home.tar
else
  rm -f home.tar.part
  echo "download failed (HTTP status: $status), home.tar was not changed" >&2
  false
fi
# put it back (creates the home if needed; the user's workspaces using it are stopped first)
curl -X PUT --data-binary @home.tar -H "X-Admin-Key: $ADMIN_API_KEY" -H "X-User-Id: <id>" \
     http://gateway:8080/admin/homes/default/archive
# delete the user's containers using the home and the home itself (needs ALLOW_HOME_REMOVE=1 on the proxy)
curl -X DELETE -H "X-Admin-Key: $ADMIN_API_KEY" -H "X-User-Id: <id>" http://gateway:8080/admin/homes/default
```

The check with `tar -tf` does not find every incomplete archive: a file that ends exactly between two entries looks complete. The gateway therefore breaks the connection when an export fails, and `curl` reports that as an error. Keep both checks, and use this only with a gateway of release 1.4.0 or newer: an older gateway ends a failed export like a complete one.

An import finds such an archive: a `home.tar` without its end marker is refused with status 502. If the home did not exist before, the gateway removes it again after a failed import. This needs `ALLOW_HOME_REMOVE=1`. Without it, the answer says that the new home is incomplete. If the home existed, it can hold a mix of old and restored files.

The gateway reads and writes the home through a short-lived archive helper container. The helper mounts only that volume. The gateway only creates the helper and never starts it. Docker copies the files of the stopped helper. So a process in the running workspace cannot interfere with the copy. A running workspace keeps running during a backup. Files that change meanwhile can be caught half-written. A restore adds and overwrites files. Files that are not in the archive stay. The proxy checks every uploaded tar (see the table above).

## Metrics and MQTT

The gateway counts what it runs and does. It records no user ids and no names. The counts are:

- running and stopped workspaces
- running sandboxes
- open sessions
- users with something running
- starts
- failed requests
- idle stops
- deleted sandboxes
- refusals at `MAX_RUNNING`
- recreations after an image update
- the allowed, denied and failed calls of the socket proxy

There are two ways to read the counts:

- **Prometheus:** Set `METRICS_LISTEN_ADDR` (for example `:9100`). Scrape `/metrics` on that port. It is a separate listener. Publish it only to your monitoring network.
- **MQTT:** Add `deploy/docker-compose.mqtt.yml` with `MQTT_URL` (for example `mqtt://broker.local:1883`). Optionally set `MQTT_USERNAME` and `deploy/secrets/mqtt_password`. MQTT is off by default.
  - The gateway publishes the numbers as JSON to `termiplus/state`. The message is retained. The gateway sends it every `MQTT_INTERVAL` (default 30s).
  - The gateway publishes `online` or `offline` to `termiplus/status`. This is also its last will: the broker publishes `offline` when the gateway disconnects without notice.
  - To also send MQTT discovery messages, set `MQTT_DISCOVERY_PREFIX` to the discovery prefix of your hub. The values then appear as sensors of a "termiplus" device.
  - `mqtts://` uses TLS. `MQTT_CA_FILE` adds your own CA.
  - The overlay gives the gateway a network with a route out to reach the broker.

## Settings

`deploy/.env.example` lists every setting that the Compose files read, with its default. Copy the lines that you need into `deploy/.env`. The table below also has settings that you can change only in a Compose file.

| Variable | Used by | Default |
|---|---|---|
| `TERMINAL_IMAGE` | both | Required. It must be identical in both |
| `SANDBOX_NETWORK` | both | `ot-sandbox` |
| `PROXY_TOKEN` / `PROXY_TOKEN_FILE` | both | Required, at least 32 characters. The sockproxy does not start without it |
| `ALLOWED_RUNTIMES` | sockproxy | `runsc,sysbox-runc`. Only `runsc`, `sysbox-runc` and `io.containerd.runsc.*` are accepted. Other names (also `io.containerd.runc.v2` and aliases of runc) stop the start |
| `MAX_MEMORY_MB`, `MAX_CPUS`, `MAX_PIDS` | sockproxy | `8192`, `4`, `2048` |
| `EXTRA_IMAGES` | sockproxy | Empty. Comma-separated list of further images that policies can name with `image` |
| `CONTAINER_ROOTFS_SIZE` | sockproxy | Empty (no limit). A cap on the container layer of each terminal, for example `10G` |
| `ALLOW_HOME_REMOVE` | sockproxy, gateway, mcp | Empty (off). `1` lets the gateway delete home volumes. The factory reset (`wipe_home`) needs it. Deleting the homes of departed users needs it too. Set it once in `deploy/.env`. Compose passes it to all three services. If it is off, the factory reset is refused up front with a clear error (no workspace stopped, no snapshot taken). The panel does not offer the reset |
| `EXPORT_TIMEOUT` | gateway | `2h`. The upper bound for one home export (download, snapshot, archive) |
| `EXPORT_MAX_BYTES` | gateway | Derived from `HOME_VOLUME_SIZE` (quota + 1/8 + 64M). Otherwise `0` (no cap for downloads, 64 GiB for backups). It caps the raw tar bytes and the cumulative logical member sizes, for example `25G`. The gateway refuses oversized members at their header. Sparse holes count at full size. They barely charge the home quota |
| `EXPORT_CONCURRENCY` | gateway | `4`. The number of home exports that run at once across all users. Further users wait within their deadline. Each user can have only one running or queued export. Overlapping requests return 429 |
| `METRICS_LISTEN_ADDR` | gateway | Empty (off). The Prometheus `/metrics` listener, for example `:9100` |
| `MQTT_URL`, `MQTT_USERNAME`, `MQTT_PASSWORD` / `_FILE`, `MQTT_CLIENT_ID`, `MQTT_TOPIC_PREFIX`, `MQTT_DISCOVERY_PREFIX`, `MQTT_INTERVAL`, `MQTT_CA_FILE` | gateway | MQTT is off unless `MQTT_URL` is set. The defaults are `termiplus-gateway`, `termiplus`, empty (no discovery) and `30s` |
| `HOME_VOLUME_SIZE` | sockproxy | Empty (no limit). The quota for new home volumes, for example `20G`. It needs XFS project quotas. See *Disk quota for home volumes* |
| `DOCKER_SOCKET` | sockproxy | `/var/run/docker.sock` |
| `GATEWAY_API_KEY` / `_FILE` | gateway | Required, at least 32 characters |
| `KEY_SECRET` / `_FILE` | gateway | Required, at least 32 characters |
| `POLICIES_FILE` | gateway | One `default` gVisor policy |
| `DOCKER_API` | gateway | `http://sockproxy:2375` |
| `IDLE_TIMEOUT` | gateway | `30m`. Set it in `deploy/.env`, for example `IDLE_TIMEOUT=2h`. After this time without use, the gateway stops a persistent workspace (it keeps the container and the home) and deletes a temporary one. An open terminal, desktop or events connection counts as use. A request in progress, for example a long download, counts too |
| `MAX_RUNNING` | gateway | `50` running containers in total. `0` means no limit. Set it in `deploy/.env` |
| `START_TIMEOUT` | gateway | `90s` |
| `TERMINAL_PORT` | gateway | `8000` |
| `ALLOWED_DNS` | both | Empty. The forwarder address that the terminals are pinned to (the netpolicy overlay sets it) |
| `OFFLINE_NETWORK` | both | Empty. The internal-only network for policies with `"egress": "offline"` (the offline overlay sets it to `ot-offline`) |
| `ADMIN_API_KEY` / `_FILE` | gateway | Empty (admin API off). At least 32 characters. It must differ from `GATEWAY_API_KEY` |
| `NETPOLICY_FILE`, `NETPOLICY_DNSMASQ_FILE`, `NETPOLICY_EGRESS_FILE` | gateway | Under `/data/netpolicy/` |
| `DNS_UPSTREAM` | dns-forwarder | Required with the overlay. Your resolvers, comma-separated. Never a public resolver |
| `DNS_REBIND_OK_DOMAINS` | dns-forwarder | Empty. Comma-separated domains (lowercase DNS names). Upstream answers for these domains can be private addresses. The forwarder ignores malformed entries |
| `DNS_LOCAL_ZONES` | dns-forwarder | Empty. Comma-separated zones (lowercase DNS names). The forwarder never sends them upstream. Only DNS entries answer. Everything else in the zone is `NXDOMAIN`. The forwarder ignores malformed entries |
| `FORWARDER_IP` | overlay | `172.30.0.3`. A static service address from `172.30.0.3` to `172.30.0.127`. The firewall refuses any other value. After a change, run `sudo deploy/install-firewall.sh` before you start the stack |

## Testing

```bash
go test -race ./...
```

The tests cover 30+ escape attempts against the proxy. They also cover an in-process chain (client → gateway → real sockproxy → fake dockerd → fake terminals). The chain tests:

- routing for each user
- auth and WebSocket auth rewrite
- capacity limit
- idle stop and restart
- recreation after a config change
- both storage profiles
- the sandbox cap for each user

The end-to-end test runs against a real Docker daemon. It builds images, starts the stack and applies the firewall. It checks isolation, storage profiles, WebSocket and proxy refusals. It also checks that terminals run under the requested runtime:

```bash
test/integration/run.sh                     # gVisor
RUNTIME=sysbox-runc test/integration/run.sh
```

CI runs this test under gVisor for every pull request to `main` and before each release.

The same workflow also runs the live security validation under Sysbox (`test/integration/validate.sh`), the firewall tests on a real kernel, and the firewall installer with a simulated reboot (`test/integration/install-firewall.sh`). These scripts change the firewall of the host and need root: run them only on a throwaway VM.

For a quick manual test without gVisor or Sysbox, run the proxy with `ALLOWED_RUNTIMES=runc ALLOW_RUNC_INSECURE=1`. Use policies with `"runtime": "runc"`. `ALLOW_RUNC_INSECURE=1` also lifts the check on runtime names. Never do this in production. With runc, sudo inside the container is real root on the host kernel.

For a smoke test, run these commands from any container in the `owui` network:

```bash
KEY=$(cat deploy/secrets/gateway_api_key)
curl -H "Authorization: Bearer $KEY" http://gateway:8080/api/config
curl -H "Authorization: Bearer $KEY" -H "X-User-Id: alice" http://gateway:8080/files/cwd
curl -H "Authorization: Bearer $KEY" -H "X-User-Id: alice" -H "Content-Type: application/json" \
     -d '{"command":"sudo id -u; ls ~"}' http://gateway:8080/execute
```

## Status

We verified the native integration locally on 2026-11-05. We used Open WebUI 0.13.0, Open Terminal 0.16.0 and Sysbox. These checks pass:

- `make check`
- the complete native image smoke test
- two consecutive deterministic runs that cover all 23 published native tools

The move to Open WebUI 0.14.3 and Open Terminal 0.19.4 was tested by hand on a live installation on 2026-12-25: browser, files, terminal, and desktop clicks at 2560x1440. A full live run of all 18 native tools is still open.

See [validation scope and reproduction](docs/native-tool-validation.md) and [migration status](docs/native-integration.md). These checks do not prove that every model completes arbitrary GUI tasks.

The [code review by the AI model DeepSeek](docs/reviews/2026-11-05-deepseek-native-review.md) records five addressed findings. A fresh session of the same model also built and ran an [independent native HTTP/PTY proof](test/native-independent/INDEPENDENT_PROOF.md). 42 checks passed. The proof did not cover file-viewer rendering.

### Historical runtime baseline (October 2026)

The results below describe the earlier terminal stack. They come from before the native Desktop/Browser migration. They are not a current image validation.

We verified on 2026-10-09 on a single Linux host (kernel 6.12 LTS). The host used Docker 29.2.1 with the containerd image store, gVisor `release-20260921.0`, Sysbox CE 0.7.1, Open Terminal 0.14.0 and Open WebUI 0.11.4. Earlier runs against Docker 29 with runc covered the same functions without a sandbox runtime.

### Historical integration tests (`test/integration/run.sh`)

| Runtime | Result |
|---|---|
| `sysbox-runc` | **All checks pass**: auth, user isolation, sudo inside, firewall (private ranges and host blocked, internet reachable), ephemeral sandboxes, terminal WebSocket, runtime and `Privileged:false` on every terminal, persistent home survives recreation, all proxy escape attempts refused |
| `runsc` (gVisor) | **Fails 2 of 16 functional checks**. So the later steps (runtime, persistence, proxy) do not run |

The two gVisor failures are runtime behaviour. They are not termiplus bugs. You can reproduce them with a plain `docker run --runtime runsc` of the terminal image:

1. **`sudo` does not work** unless you start runsc with `--allow-suid`. `deploy/daemon.json` now sets it (see Security in the changelog).
2. **There is no DNS on the `ot-sandbox` network without the forwarder.** The network stack of gVisor cannot reach the embedded resolver `127.0.0.11` of Docker on user-defined networks. See [google/gvisor#7469](https://github.com/google/gvisor/issues/7469).
   - Direct DNS to public resolvers works. Connections by IP work.
   - The `--reproduce-nat` option of runsc needs the legacy iptables API. It fails to start containers on an `nf_tables` host.
   - `--reproduce-nftables` did not restore DNS.
   - With the netpolicy overlay (internal DNS forwarder), DNS works under gVisor. The gateway passes the forwarder to the image. The entrypoint of the image writes it into `resolv.conf`.

The full security acceptance set (`test/integration/VALIDATION.md`, automated by `validate.sh`) passed under both Sysbox and gVisor on 2026-10-13. See the results there.

### Historical Open WebUI checks

We deployed with the quick start, variant 6b (`docker-compose.separate-vm.yml`). Open WebUI ran on the same host and reached the gateway on a private bridge address. We made two admin terminal connections with Bearer auth: the root URL (persistent) and `/p/scratch` (sandbox for each chat). We tested through the real web UI (headless Chromium) as two regular users. The terminals ran under gVisor (`runsc` with `--allow-suid`, see above):

- **File browser:** It lists the home directory. It shows files that the terminal or the model wrote.
- **Interactive terminal:** It works over the WebSocket. Commands run. `sudo` gives uid 0 (with `--allow-suid`).
- **Model running commands:** Tool calls (`run_command`) run in the own terminal of the user. The output comes back.
- **Isolation:** Each user gets their own container and home volume. Neither user sees the files of the other user.
- **Sandbox for each chat:** The tool calls of the model send `X-Session-Id` (the chat id). Each chat gets a fresh sandbox.
- **`X-Session-Id` from the file browser:** The file browser sends it after the chat is saved (after the first message). In a new, unsaved chat, the file browser sends no session id. It lands in the `nochat` sandbox of the user. So it shows a different sandbox than the model uses, until the first message is sent.
- The gateway logs and the proxy logs showed no errors and no denials during normal use.

### Issues recorded in that baseline

- **Interactive shell/job control:** The old image fell back to `/bin/sh` and gave a job-control warning. The current image sets `SHELL` to its Bash wrapper and initializes the controlling PTY. See `image/Dockerfile` and `image/bash-ctty`.
- **gVisor DNS and sudo:** See above. Configuration solves both problems: `deploy/daemon.json` (`--allow-suid`) and the netpolicy overlay (DNS). With both, gVisor passes the full acceptance set. The base stack alone has no DNS under gVisor.

## Known limits

- gVisor policies need the netpolicy overlay for DNS (#3). Without it, terminals under runsc connect by IP only.
- The state of an instance lives in the memory of the gateway. Run one gateway replica. After a restart, the gateway finds the running workspaces again, so the idle reaper can stop them.
- The gateway trusts `X-User-Id` because only Open WebUI knows the gateway key. Use an admin connection (Admin Settings, step 7 above). Never use a user connection. Then the gateway key never reaches a browser.
- Disk usage is capped only where `HOME_VOLUME_SIZE` (homes, set at creation) and `CONTAINER_ROOTFS_SIZE` (container layers) apply. These need XFS project quotas.
- The audit log (`get_audit_log`) covers changes through the MCP server: chat and the management console. Direct calls to the admin API of the gateway appear only in the gateway log.

## Development

- Branches: Work happens on `dev`. `main` changes only through reviewed pull requests from `dev`. Releases are tags `vX.Y.Z` on `main`.
- `make check` runs everything that CI checks. See [CONTRIBUTING.md](CONTRIBUTING.md).
- AI agents follow [AGENTS.md](AGENTS.md).
- Security issues: See [SECURITY.md](SECURITY.md). Report them privately.
- Changes: [CHANGELOG.md](CHANGELOG.md).

## Licensing

termiplus is licensed under the GNU General Public License v3.0. See [LICENSE](LICENSE).

- **This code:** We wrote it from scratch for this project. It uses only the Go standard library (BSD-3-Clause). We did not copy code from Open WebUI, Open Terminal or the Terminals project. We only read their sources to learn the request and WebSocket protocol for interoperability.
- **Terminal image:** Open Terminal is MIT. Its Python dependencies are permissive. The Debian base contains GPL tools (bash, coreutils, ...). Internal use creates no obligations. If you ship the image to customers, keep the MIT notices. Also be able to point to the Debian sources for the GPL packages.
- Not legal advice.
