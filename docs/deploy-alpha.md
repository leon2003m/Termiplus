# Deploying Termiplus

Release **1.1.2** includes these components on top of the hardened terminal stack:

- the MCP control plane
- native desktop workspaces
- the management console

You enable these components through Compose overlays. This guide and `setup-alpha.sh` keep their historical filenames for compatibility. They also apply to the stable release.

Follow the security guidance in the repository README.

## Terms

| Term | Meaning |
|---|---|
| workspace | An environment that a policy defines. The user works in it |
| session | A running terminal container of a workspace |
| terminal | A terminal container that runs user code |
| gateway | The termiplus service that authenticates requests and provisions containers |
| MCP server | The termiplus service that gives AI models and the console tools. It calls the gateway |
| console | The human web page for lifecycle, backups and access |
| overlay | An extra Compose file that adds a feature to the base stack |
| host source pin | A host firewall rule that ties one workspace to its bridge port, MAC address and IPv4 address. A binding is the same thing |
| source guard | A bridge firewall chain that drops every packet that does not match a host source pin |
| persistent | A workspace with a home volume. The files stay when the container stops |
| ephemeral | A workspace without a home volume. Docker deletes its container when it stops |
| persist role | The role `termiplus-persist`. A user needs it to start persistent workspaces |
| neighbour entry | An entry in the ARP table of a system. It maps an IPv4 address to a MAC address |
| poisoned entry | A neighbour entry that an attacker made false, so that requests go to the wrong container |
| network namespace | The private network stack of a container or of the host |
| origin | The scheme, host name and port of a web address. A browser keeps pages of different origins apart |
| OIDC | OpenID Connect, the single sign-on protocol of Keycloak |
| issuer | The URL that names the OIDC provider. Tokens carry it |
| digest reference | An image name that ends in `@sha256:` and a hash. It names exactly one image build |
| release assets | The files that the release page offers for download |
| ARP | The protocol that finds the MAC address of an IPv4 address |
| timer | The systemd timer `termiplus-firewall-watch.timer`. It checks the host firewall every 20 seconds |
| boot guard | The systemd unit `termiplus-firewall-boot.service`. It runs before Docker and drops all traffic from the sandbox and offline subnets until the full host firewall is applied |

## Overlays

| Overlay | Adds |
|---|---|
| `docker-compose.mcp.yml` | MCP server, `mcp-auth` (small request-buffering front that Open WebUI calls) and `mcp-oidc` (oauth2-proxy, bearer tokens from Open WebUI) |
| `docker-compose.desktop.yml` | `desk-auth` (oauth2-proxy, browser sign-in) for `/ui/` (console) |
| `docker-compose.keycloak.yml` | Keycloak and Postgres, if you do not already run an OIDC provider |

## 1. Prepare (once)

Keep the secrets outside the source checkout. Use a directory that only this deployment uses, for example `/opt/docker/termiplus/secrets`.

Every compose file reads the secrets from `TERMIPLUS_SECRETS_DIR`. This is an absolute path. The script stores it in `deploy/.env`. Without it, the secrets land in `deploy/secrets/`. Use that location only for tests and quick trials.

To prepare a new deployment, run this:

```sh
sudo install -d -o "$USER" -m 0700 /opt/docker/termiplus/secrets
TERMIPLUS_SECRETS_DIR=/opt/docker/termiplus/secrets \
WEBUI_URL=https://chat.example.com \
KEYCLOAK_PUBLIC_URL=https://sso.example.com \
DESKTOP_PUBLIC_URL=https://desk.example.com \
TERMIPLUS_VERSION=1.3.1 \
deploy/setup-alpha.sh
sudo chown -R 65534:65534 deploy/mcp-data deploy/backups
```

**Existing deployment with secrets in `deploy/secrets/`:** copy the secrets to the new directory *before* you run `setup-alpha.sh` with `TERMIPLUS_SECRETS_DIR`. Otherwise the script generates new secrets (new API keys, new Keycloak client and database passwords). These new secrets no longer match the running stack and its stored data.

```sh
sudo install -d -o "$USER" -m 0700 /opt/docker/termiplus/secrets
cp -a deploy/secrets/. /opt/docker/termiplus/secrets/
```

Keep the old directory until the stack has come up cleanly on the new path.

`setup-alpha.sh` does these things:

1. It creates every missing secret in that directory. It never overwrites a secret.
2. It renders the Keycloak realm. The clients are `owui`, `termiplus-mcp` and `termiplus-desktop`. The groups are `termiplus-users`, `termiplus-persist` and `termiplus-admin`.
3. It writes `deploy/.env`, with `TERMIPLUS_VERSION`. Compose needs this release tag. The script stops if it does not know the tag. On a re-run, it keeps the tag from the existing `deploy/.env` unless you set a new one. A re-run also keeps every other line of that file, such as `TERMINAL_IMAGE`. It only updates the keys it manages: `MCP_OIDC_ISSUER_URL`, `KEYCLOAK_PUBLIC_URL`, `DESKTOP_PUBLIC_URL`, `TERMIPLUS_VERSION` and `TERMIPLUS_SECRETS_DIR`.
4. It prints the Open WebUI settings.
5. It creates `deploy/mcp-data/entitlements.json`. This file denies every workspace until an admin grants them in the console.
6. It creates `deploy/backups/` for home snapshots (mode 0700).

The script starts nothing.

The script first compares CPU numbers. It stops if a policy in `deploy/policies.json` asks for more `cpus` than the Docker host has, or if `cpus` is not a positive number. Then it changes nothing. Lower `cpus` in that file and run the script again.

## 2. TLS and names

Put your TLS reverse proxy in front of these URLs:

- `KEYCLOAK_PUBLIC_URL` → `127.0.0.1:8180`
- `DESKTOP_PUBLIC_URL` → `127.0.0.1:4181` (console)

Open WebUI and the oauth2-proxies must reach the issuer (`KEYCLOAK_PUBLIC_URL/realms/termiplus`) under that same URL. They compare issuer URLs character by character. Use exactly the same URL in all of them.

## 3. Desktop workspaces

For the published amd64 desktop, set this value in `deploy/.env` after you run setup. `setup-alpha.sh` has already written `TERMIPLUS_VERSION`. Change it there if the tag is wrong. A re-run of the script keeps this line:

```dotenv
TERMINAL_IMAGE=ghcr.io/leon2003m/termiplus-desktop:1.3.1
```

When you pin deployed images, prefer digest references. The release assets list the digests.

Alternatively, build the images yourself:

1. Build the terminal image from `image/`. `make build` does this together with the other images.
2. Build `image/desktop` with that base. Pass it as `--build-arg BASE=<terminal image>`. The build fails without it.
3. Set `TERMINAL_IMAGE` to that complete desktop image.

Both images install Python packages from lock files with hashes. To choose the workspace packages of the desktop image, see [Workspace packages](workspace-packages.md). Edit `deploy/workspace-packages.in`, run `make lock-python`, then build again.

The socket proxy must allow the same image. Do not change connection keys. Do not rename home volumes.

The shipped `deploy/policies.json` offers two workspaces:

- **Desktop** (`default`, persistent)
- **Temporary desktop** (`scratch`, per chat)

Both use Sysbox and enable native Desktop and Browser. Their memory, CPU and PID limits remain in effect.

The image includes these items:

- XFCE
- TigerVNC over its private Unix socket
- Dolphin
- Kate
- Chromium as its sole browser
- audio support
- the dark Termiplus theme
- the Termiplus wallpaper

The native desktop starts on demand. When it starts, it seeds missing user preferences. It preserves personal themes and wallpaper choices. The Chromium sandbox stays enabled.

To consolidate an older installation, do these steps:

1. Keep `default` and its existing home volume name. `desk` and `sysbox` previously shared that home.
2. Back up container root filesystems before you remove those redundant policies.
3. Back up ephemeral workspaces before you retire `tempdesk` or recreate `scratch`. They have no home volume.
4. In Open WebUI, rename the existing `default` and `scratch` connections to Desktop and Temporary desktop.
5. Remove duplicate connections.
6. Keep connection credentials and access grants.

You do not rename or delete a home volume.

## 4. Start

```sh
cd deploy
docker compose -f docker-compose.yml -f docker-compose.mcp.yml \
  -f docker-compose.desktop.yml -f docker-compose.keycloak.yml pull
# Use the same overlay list, including existing host/network policy overlays.
docker compose -f docker-compose.yml -f docker-compose.mcp.yml \
  -f docker-compose.desktop.yml -f docker-compose.keycloak.yml up -d --no-build
cd ..
sudo deploy/firewall.sh   # as for the base stack
```

The last command applies the host firewall in the same way as for the base stack. See the egress rules step in the repository README.

`mcp-oidc` or `desk-auth` can start before Keycloak has finished its first boot. Their OIDC discovery then fails ("Bootstrap in progress"). The failed container restarts until Keycloak answers. To skip the back-off, run `docker restart` on the failed container.

`desk-auth` runs with `--reverse-proxy`. It therefore trusts `X-Forwarded-*` from any client that can reach it. Keep it reachable only from your TLS proxy. It listens on 127.0.0.1 and the Open WebUI network.

Run `firewall.sh` again whenever the gateway container is recreated (new image or config). The gateway then gets a new MAC address. Until the firewall pins the new MAC address, terminals cannot be reached.

### Keep the workspace image

The gateway creates workspaces on demand. While no workspace container exists, Docker sees the workspace image as unused, and `docker image prune -a` or `docker system prune -a` deletes it. Then no workspace starts until you pull or build the image again. The homes are not affected. The gateway log shows `WARNING: workspace image ... is missing`.

### Host source-identity update

The MAC port locks of the original 1.0.0 release do not prevent one attack. In this attack, a Sysbox workspace claims the IPv4 address of another workspace in ARP.

Install the updated host script before you allow untrusted workspaces to run. Container image updates alone are insufficient. No Open WebUI change is required.

The republished 1.0.0 release includes the fix. Replace any digest pins from the withdrawn release with the digest assets of the new release.

#### Host requirements

The host needs these items:

- `ebtables`
- `flock`
- `lsns` with the `NETNSID` output column
- Linux and iproute2 6.2 or newer, for locked bridge ports

Discovery matches the `link-netnsid` of the host to the PID namespace of Docker. It uses `lsns` for this. It does not trust workspace-owned interface names, indices and MAC addresses. Failed or ambiguous discovery leaves the affected ports denied.

Docker must use its **iptables firewall backend**, with `DOCKER-USER` present.

- The iptables tools can use either the legacy or the nft compatibility implementation.
- Docker's native nftables backend is unsupported.
- Without `DOCKER-USER`, validation fails before any L3 transaction commits. This includes the static denies.
- Docker can move its IPv6 jump above `TERMIPLUS6` on restart. The next timer apply restores the first-position hook of Termiplus.

#### Network ranges

Both Compose networks allocate workspace addresses only from their upper `/25` (`172.30.0.128/25` and `172.30.1.128/25`). An upper `/25` is the second half of a network. Its addresses end in a number from 128 to 255. A new deployment needs no action. An existing deployment needs the steps below.

Low addresses are reserved for static services, even when those services are stopped. Examples: the gateway `.2` and the DNS forwarder `.3`.

**Updating Compose does not change the IPAM of an existing network.** To apply the new ranges, do these steps during maintenance:

1. Stop and remove the attached containers.
2. Recreate both sandbox networks with the new ranges.
3. Recreate the services and the workspaces.

Preserve all home volumes. Do not use `down -v`. You must recreate existing workspaces that have low addresses.

The forwarder allowance needs all of these items:

- the Docker Compose service label `com.docker.compose.service=dns-forwarder`
- a matching IP and MAC address
- a resolved host port

A `termiplus.managed=true` container never qualifies.

An absent or unverified forwarder receives no DNS allowances. It also receives no special source-address DROP. Ordinary terminal isolation rules still apply to it.

#### Install the update

1. During a maintenance window, stop the untrusted workspace workloads.
2. Update the host checkout to the fixed revision.
3. Use the paths of that checkout in the commands below. If necessary, adjust the `ExecStart` of the installed unit.

```sh
sudo deploy/firewall.sh
sudo cp deploy/termiplus-portlock.service deploy/termiplus-firewall-reload.service \
  deploy/termiplus-firewall.path deploy/termiplus-firewall-watch.service \
  deploy/termiplus-firewall-watch.timer deploy/termiplus-firewall-boot.service \
  deploy/termiplus-firewall.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable termiplus-firewall-boot.service termiplus-firewall.service
sudo systemctl restart termiplus-portlock.service
sudo systemctl enable --now termiplus-firewall-watch.timer
sudo systemctl enable --now termiplus-firewall.path
sudo systemctl restart termiplus-firewall.path
sudo deploy/firewall.sh --lock-ports
sudo deploy/firewall.sh --if-needed
```

Both final commands must succeed after the containers have settled. The units run the script from `/opt/termiplus/deploy`. That directory should be writable by root only: see [Run the firewall from a root-owned copy](admin-hardening.md#run-the-firewall-from-a-root-owned-copy).

The boot guard closes a gap after a reboot. Docker starts the gateway again, and the gateway can start terminals before the full rules are back. The boot guard runs before Docker. It needs no Docker. It drops all forwarded and host-bound traffic from 172.30.0.0/24 and 172.30.1.0/24 (chain `TERMIPLUS-BOOT`). A full apply of `firewall.sh` removes the guard after its own rules are in place. If the full apply fails, the guard stays and the terminals have no traffic. Do not delete `TERMIPLUS-BOOT` by hand. Run `sudo deploy/firewall.sh` and correct the error that it shows.

To check the result, inspect `ebtables -t nat -L PREROUTING`. Look for these chains when they are present:

- a bridge-scoped `TERMIPLUS-IP-S*` guard on `ot-sandbox`
- a bridge-scoped `TERMIPLUS-IP-O*` guard on `ot-offline`

Each active chain must contain exactly these items, followed by an explicit `DROP`:

- the resolved port/MAC/IPv4 tuples
- the ARP sender tuples

Never flush an attached source guard to resolve connectivity problems. Inspect Docker/namespace discovery and the watcher logs instead.

#### How policy updates work

- IP policy updates render and validate complete IPv4 and IPv6 snapshots. They then commit each family atomically.
- An interrupted update retains the previous complete rules of that family.
- The update replaces only Termiplus chains and hooks. It preserves Docker rules and unrelated rules.
- A completion marker in `/run/termiplus-portlock/policy.applied` binds the full chain contents to the script, the egress file, the upstreams and the service identities.
- Each apply or current-state check uses one port-discovery snapshot per bridge. The snapshot serves source guards, service pins, rendering and the marker.
- A service can appear during an apply. This changes the fingerprint of the next check. The apply does not certify rules that omitted the service.
- The check also hashes the contents of legacy service pin chains.
- Missing rules or changed policy inputs cause the timer to retry.
- Static denies remain installed when the gateway is absent.
- The DNS forwarder may reach only validated upstreams on TCP/UDP 53. Admin exceptions do not widen its access.

The policy path now starts the repeatable `termiplus-firewall-reload.service`. On existing hosts, install that unit and restart the path. Starting an already-active boot service does not reapply a changed policy.

#### If the bridge was attacked

If an attacker already used the bridge, do one of these actions after you install the source pins:

- Clear the neighbour entry of the affected workspace IP inside the network namespace of the gateway.
- Recreate the gateway and apply the firewall again.

Either action removes a poisoned entry. A poisoned entry can send requests to the wrong port.

If you suspect that an attacker obtained a container key, follow [the security policy](../SECURITY.md#workspace-source-identity).

## 5. Open WebUI

Set the environment that `setup-alpha.sh` printed, then restart Open WebUI. The environment contains these items:

- OIDC client `owui`
- `OAUTH_MERGE_ACCOUNTS_BY_EMAIL=true`, so that existing accounts keep their id and terminal homes
- `OAUTH_SESSION_TOKEN_ENCRYPTION_KEY`

Two more settings are needed:

- `OAUTH_CODE_CHALLENGE_METHOD=S256`. The shipped Keycloak client `owui` requires PKCE with S256. Without this variable, Open WebUI sends no challenge method. Sign-in then fails with `Missing parameter: code_challenge_method`.
- `AIOHTTP_CLIENT_TIMEOUT_TOOL_SERVER_DATA=60` (seconds). Without this variable, Open WebUI waits 10 s for tool-server data and 60 s for terminal calls. When you set it, Open WebUI uses the value for both. Do not set a value lower than 60: a cold workspace start can take more than 10 s, and the first terminal call would then fail.

Install `integrations/openwebui/termiplus_workspaces.py` as a tool. Set its valves `mcp_url`, `plugin_key` and `ui_url` (see its README).

## 6. Users

To add users, do these steps:

1. In the Keycloak admin console (realm `termiplus`), create users with verified e-mail addresses.
2. Add each user to `termiplus-persist` (persistent workspaces) or `termiplus-admin` (console administration).
3. Edit the workspace entitlements in the console.

Each user must use the Open WebUI tool once. This links the single sign-on identity of the user to the Open WebUI id. Only then can the console show their sessions (see [MCP doc: Console, homes and access](mcp.md#console-homes-and-access)).

A change takes effect in the console within about 5 minutes. This applies when you remove a user from a group or disable the user. `desk-auth` refreshes its session with Keycloak every 5 minutes. That refresh fails for a disabled user.

A signed-in session lasts at most 8 hours (realm `ssoSessionMaxLifespan`). Keycloak imports the realm file only on its first start. On an existing deployment, set **Realm settings → Sessions → SSO Session Max** to 8 hours by hand.

## 7. Native connection and migration

To use the native connection, do these steps:

1. Configure a terminal connection to `http://gateway:8080/p/default`. Use the gateway API key (the file `gateway_api_key` in your secrets directory) and appropriate Open WebUI connection access rules.
2. Select the connection in the chat.
3. Open the native Desktop and Browser tabs.

For Temporary desktop, use `/p/scratch`. The assistant uses the native tools of the same connection.

For ephemeral profiles, use a saved chat. Let native requests (requests that come through the native connection) create the workspace of that chat. Sessions that MCP creates for ephemeral profiles are separate.

The console manages lifecycle, backups and access. It no longer opens its own interactive desktop. It no longer forwards arbitrary app ports. It does not offer screen sharing.

When you upgrade, remove the old `DESKTOP_STREAM_URL` setting and the old forward-service settings and routes. See [migration](mcp.md#migration-from-the-alpha-checkpoint).

### Image limits

These limits apply to console thumbnails and native image requests. They also apply behind a proxy.

| Item | Limit |
|---|---|
| Console thumbnail request | five-second deadline |
| Workspace fetch, including headers and body | separate three-second deadline; 504 on timeout |
| Write, after normalization | two seconds plus one second per 4 MiB, at most four seconds, capped by the request deadline |
| Gateway image responses | eight in total, at most four per user |

Observe these rules:

- Only decoding and encoding are serialized. Slow workspace fetches and cache hits do not hold that slot.
- Excess responses return 429 with `Retry-After: 1`.
- A decoder timeout selects 504. A write-start error selects 503.
- An already closed socket can prevent error delivery.

## Verification

- `make check` validates Go, plugin and configuration code.
- The native image smoke test is `.github/scripts/desktop-smoke.sh IMAGE [RUNTIME]`.
- OIDC fixture tests are in `test/integration/oidc/`.
- `alpha-e2e.sh` requires a dedicated throwaway host. It applies the host firewall.

Historical alpha desktop results do not establish native Desktop/Browser compatibility. Report the actual checks that you ran.
