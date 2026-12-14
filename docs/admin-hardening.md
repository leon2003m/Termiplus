# Admin guide: confidential workspaces

Read this guide before a production deploy. It has two parts:

1. what termiplus isolates in a confidential workspace, and what it does not
2. the Open WebUI items that termiplus depends on

The guide does not replace [SECURITY.md](../SECURITY.md) or the [deployment guide](deploy-alpha.md). The README warns that termiplus is experimental and that no independent party has reviewed its security. This guide does not change that warning.

## Terms

| Term | Meaning |
|---|---|
| Open WebUI (OWUI) | The chat web application in front of termiplus |
| workspace | The environment of one user. A policy in `deploy/policies.json` defines it. A terminal container runs it |
| gateway | The termiplus service that authenticates requests and starts terminal containers |
| socket proxy | The only holder of the Docker socket. It allows only the calls on its allowlist |
| MCP server | The termiplus service that gives the plugin and the console their tools |
| console | The human web page for lifecycle, homes, snapshots and access |
| home | The Docker volume at `/home/user` of one user |
| egress | Network traffic that leaves a workspace |
| entitlement | The permission of a user or group to use a workspace |
| connection | The link from OWUI to one gateway policy. OWUI 0.13.5 calls it a machine |
| SSO | Single sign-on. One identity provider signs the user in |
| OIDC | OpenID Connect. The protocol of the SSO sign-in |

## Part 1. Confidential workspaces

### What termiplus isolates

Termiplus keeps these things apart:

- **Users from each other.** Each user and policy gets its own terminal container. Each container has its own API key. The gateway key never reaches a container. See [README, How it works with Open WebUI](../README.md#how-it-works-with-open-webui).
- **Workspaces from Docker.** Only the socket proxy holds the Docker socket. It denies every call that its allowlist does not name. It rebuilds each create request from checked fields. It refuses the runtime `runc`. See [README, What the socket proxy allows](../README.md#what-the-socket-proxy-allows).
- **Workspaces from the host and from the LAN.** The host firewall (`deploy/firewall.sh`) blocks other terminals, private ranges, the metadata address and the host itself. It also pins every container to its bridge port, MAC address and IPv4 address. See [README, Network isolation](../README.md#network-isolation) and [SECURITY.md, Workspace source identity](../SECURITY.md#workspace-source-identity).
- **Workspaces from the service containers.** The gateway and the socket proxy run as non-root, with a read-only file system, all capabilities dropped and `no-new-privileges`. See [README, Container hardening](../README.md#container-hardening).
- **Models from administration.** Network policy, entitlements, users, groups and audit queries are not model tools. The MCP transport rejects direct calls to them, also for an admin account. A model cannot delete, restore or prune snapshots. See [MCP](mcp.md#model-tools).

### Choose the egress policy

A policy has the field `egress`. It has two values.

| Value | Effect | Use it for |
|---|---|---|
| `internet` (default) | The workspace can reach the public internet. It cannot reach private ranges, other terminals or the host | Normal work |
| `offline` | The workspace runs on the network `ot-offline`. That network has no route out: no internet, no LAN, no DNS, no host services. Only the gateway can reach it | Data that must not leave the machine. Untrusted code |

Follow these rules for confidential data:

1. Give the workspace `"egress": "offline"`.
2. Add `deploy/docker-compose.offline.yml`. If you use `docker-compose.separate-vm.yml`, add it after that file.
3. Run `deploy/firewall.sh` again.
4. Build the packages that the workspace needs into an image (policy field `image`). Package installation does not work offline.

Offline workspaces need Docker Engine 26.0 or newer. Older engines forward DNS queries from an internal network to the resolvers of the host (CVE-2024-29018). A workspace could then send data out in DNS names. `deploy/setup-alpha.sh` refuses an older engine. `deploy/firewall.sh` refuses it while the `ot-offline` network exists. Both scripts also refuse a version that they cannot read. There is no override. Check the version with `docker version --format '{{.Server.Version}}'`.

Without the overlay, the gateway refuses to start a policy with `"egress": "offline"`. It never falls back to the internet. See [README, Offline workspaces](../README.md#offline-workspaces).

For `internet` policies, you can open single internal destinations with the optional admin network policy. Public egress stays allowed. Private and internal destinations stay denied until you add an entry. No entry can open the fixed deny-list (loopback, link-local, the CGNAT range, the sandbox subnet and the offline subnet). Add only the destinations that the workspace needs. See [README, Custom DNS and internal egress](../README.md#custom-dns-and-internal-egress-admin-network-policy).

Limits of egress control:

- On an `internet` workspace, the user and the model can send any data to any public destination. The firewall does not inspect content.
- Termiplus does not ship an egress proxy. If you add an external egress proxy, that proxy must check TLS server names and HTTP Host headers. The host source pins do not check them. See [SECURITY.md, External egress proxies](../SECURITY.md#external-egress-proxies).
- Termiplus has no function to send email. Do not give the model mail credentials that it must not use. See [Models in a workspace](agents.md#limits).

### Homes, snapshots and exports

- A persistent policy keeps one Docker volume per user and home group (`ot-home-<user>-<home>`) at `/home/user`. Stopping a container keeps the home.
- An ephemeral policy (`"storage": "ephemeral"`) has no volume. The container and its files disappear when the container stops or goes idle. Use it when no data may stay.
- Policies with the same `home` value share the files of one user. Give confidential workspaces their own `home` value.
- Set `HOME_VOLUME_SIZE` on the socket proxy to cap new home volumes. It needs XFS project quotas. Set `CONTAINER_ROOTFS_SIZE` to cap the container layer.
- Snapshots and departed-user archives live under the gateway `BACKUP_DIR`. Protect that directory. It holds complete copies of homes. The setup script creates `deploy/backups/` with mode 0700.
- The socket proxy allows the delete of a home volume only with `ALLOW_HOME_REMOVE=1`. The default is off. Turn it on only if you need factory reset or the removal of departed users. See [MCP, Console, homes and access](mcp.md#console-homes-and-access).

### Who can open a workspace

Four checks decide this. Set all four.

1. **OWUI connection access.** The gateway trusts the OWUI relay. The relay sends the gateway key and the user id (`X-User-Id`). Anyone who has the gateway key can act as any user. The gateway cannot tell the difference. Use an admin connection in OWUI. Never use a user connection. Then the gateway key never reaches a browser. See [README, Known limits](../README.md#known-limits).
2. **Entitlements.** The file `deploy/mcp-data/entitlements.json` denies every workspace by default. An admin grants workspaces to users or groups in the console. Entitlements apply to MCP tools and console operations. They do not replace the connection access of OWUI. See [MCP, Console, homes and access](mcp.md#console-homes-and-access).
3. **Roles.** The Keycloak group `termiplus-persist` lets a user request persistent workspaces. The group `termiplus-admin` gives console administration. See [Deployment, Users](deploy-alpha.md#6-users).
4. **Sign-in.** The console and the MCP plugin use OIDC through oauth2-proxy. A change of a group takes effect in the console within about 5 minutes. A sign-in lasts at most 8 hours.

### What the administrator can see and do

Termiplus does not hide a workspace from its administrators. Tell your users this before they store confidential data.

An administrator of termiplus can:

- download the home of any user with the admin API, and put a home back. See [README, Back up, restore and delete homes](../README.md#back-up-restore-and-delete-homes-admin-api).
- download homes and create snapshots in the console. Console admins also see sessions and manage entitlements and network policy.
- read the backup directory and the Docker volumes on the host.
- read the audit log. It covers changes through the MCP server. Direct calls to the admin API appear only in the gateway log.
- read the recordings in `~/recordings` of a workspace, if the policy sets `"record": true`. This is a policy choice. Turn it off for confidential work if you do not need it.
- read metrics. The gateway counts workspaces, sessions and refusals. It records no user ids and no names.

An administrator of the host can read everything above and all container data. Treat the host as inside your trust boundary.

An administrator of Open WebUI can:

- see chats, files and prompts of users, depending on the settings of the instance. Check the OWUI documentation for the settings of your version.
- change connections, tool servers, functions and tools. A changed tool or function runs with the rights of OWUI and can see the data that passes through it.
- change the access grants of connections.
- read the gateway key in the connection settings, if OWUI shows it to admins (not verified for 0.13.5). The key allows access as any user.

### What a workspace user can still do

Termiplus runs the code of the user. It does not limit what that code does inside its sandbox. [SECURITY.md](../SECURITY.md#out-of-scope) lists this as out of scope.

A workspace user, and a model that works for that user, can:

- become root in the sandbox with `sudo`. This is by design. Under gVisor, root is only root of the sandbox kernel.
- read and change every file in the workspace, including the manifest `~/AGENTS.md` and the skills. None of these is a security boundary. See [Models in a workspace](agents.md).
- copy any data in the workspace to a public destination, if the policy has `internet` egress.
- keep processes running after a client disconnect. The idle timeout stops them.
- use the CPU, memory and process limits of the policy. The limits stay in effect, but the user can use all of them.

A workspace user cannot:

- reach other terminals, private ranges, the host or the Docker socket by the documented design
- choose the container of another user with model arguments

Two limits apply to the isolation itself:

- The Sysbox policies in this repository are affected by the 1.0.0 source-address attack. The host source pins fix it. Install them before you allow untrusted workspaces. Without them, treat workspace source IPs as untrusted. See [SECURITY.md, The 1.0.0 problem](../SECURITY.md#the-100-problem).
- The gateway does not verify the identity of a terminal. It authenticates its own requests with a per-container key. The firewall pins prevent redirection. They do not add a proof of identity. If you suspect interception, rotate `KEY_SECRET` and recreate the workspaces.

### Confidential workspace checklist (summary)

1. Put the workspace on `"egress": "offline"` with its own `home` value, or make it ephemeral.
2. Keep the entitlement default at `deny`. Grant only named users or groups.
3. Install the host firewall, the boot guard, the port watcher and the firewall timer. Keep them enabled.
4. Use `gVisor` or Sysbox. Never use `runc`.
5. Pin images by digest and verify the release signatures. See [SECURITY.md, Verifying a release](../SECURITY.md#verifying-a-release).
6. Set `HOME_VOLUME_SIZE`. Protect `BACKUP_DIR`.
7. Tell users what the administrators can see.

## Part 2. Open WebUI items that termiplus depends on

Termiplus trusts Open WebUI to sign users in. The gateway uses the user id that Open WebUI sends. A weak Open WebUI login is a weak workspace login. Harden Open WebUI with its own documentation for your version. This part lists only the items where termiplus depends on Open WebUI.

### 1. Sign in through SSO only

1. Use the OIDC settings that `deploy/setup-alpha.sh` prints (see [Deployment, Open WebUI](deploy-alpha.md#5-open-webui)).
2. Turn off local sign-up and the local password login in Open WebUI. The names of these settings are in the Open WebUI documentation.
3. Require verified e-mail addresses in the identity provider. The printed settings include `OAUTH_MERGE_ACCOUNTS_BY_EMAIL=true`. That setting merges an OIDC login into a local account with the same address. An unverified address would let someone take over that account.
4. Do not copy the settings of the browser test fixture (`test/integration/owui-browser/run.sh`). It turns sign-up on. It is a throwaway test.

### 2. Keep the gateway key in an admin connection

Anyone who has the gateway key can act as any user. Add the termiplus connection as an admin connection. Never use a user connection. Then the key never reaches a browser. See [README, Known limits](../README.md#known-limits).

### 3. Test Open WebUI updates first

1. Pin the Open WebUI image by version or digest.
2. Run the browser end-to-end test (`test/integration/owui-browser/run.sh`) against the new version before production. It covers the terminal, the Desktop, the Browser and the file browser.
3. Read the release notes for changes to terminals and machines. See [Native integration](native-integration.md#upgrade-to-open-webui-0135-and-open-terminal-0189).

### 4. Keep one API key per service

Termiplus uses separate secrets. Never reuse one for another purpose. See the [service keys card](../map/objects/identity/service-keys.md).

- `GATEWAY_API_KEY` is the connection key that OWUI uses. It is at least 32 characters.
- `ADMIN_API_KEY` must differ from the gateway key. Never use the connection key for it.
- `KEY_SECRET` derives the per-container keys.
- The control key of the MCP server, the plugin key of the OWUI tool and the proxy token are separate secrets.
- Keep the secrets outside the checkout (`TERMIPLUS_SECRETS_DIR`). Rotate them on a schedule and after any suspected leak.
- Never type a secret into a chat. The model and the OWUI admin can read it.

### 5. Known gap: folder defaults and machine access in OWUI 0.13.5

In OWUI 0.13.5, a folder can name a model and a machine as defaults. These defaults are only **preselected** in the interface. They are not enforced. A client can send its own `folder_id` with a request. OWUI then does not apply the `machine_id` check that you expect from the folder. A user can reach a machine through a different folder id, or without a folder.

Termiplus does not fix this in OWUI. It can only check what the gateway receives. A folder workspace reaches the gateway with the session id `folder:<id>:<user>`. See [Native integration](native-integration.md#upgrade-to-open-webui-0135-and-open-terminal-0189).

Do not use folder defaults as an access control. To separate machines:

1. Give each machine (connection) its own **access grants** in OWUI. Grant it only to the users or groups that may use it. Do not grant a confidential machine to all users.
2. Set the termiplus entitlements for the same users and groups. This covers the MCP tools and the console.
3. Keep the gateway checks on. The gateway authenticates the connection key, uses the user id that OWUI sends and never starts a container before authentication succeeds. The gateway routes each user to the own container of that user. The gateway does not read the folder defaults of OWUI. The user id picks the container, so a wrong folder id cannot give a user the container of another user. The connection that the request uses picks the policy. That connection must carry the access grants of step 1.
4. Use a separate OWUI instance, or a separate gateway with a separate policy set, for data with a very strict separation need.

The gateway has no check that compares a folder machine default with the connection that a request uses. Do not assume that one exists. Test your grants: sign in as a user without the grant and try to reach the machine with a changed `folder_id`.

## Checklist

| Item | Where | How to verify |
|---|---|---|
| Release images pinned by digest and signature verified | compose files, `deploy/.env` | Run the `cosign verify` commands in SECURITY.md. Compare the digests with the release assets |
| Docker Engine is 26.0 or newer | `docker version --format '{{.Server.Version}}'` | The version is 26.0.0 or higher. `deploy/firewall.sh` also refuses to run on an older engine while `ot-offline` exists |
| Runtime is gVisor or Sysbox, never `runc` | `deploy/policies.json`, `ALLOWED_RUNTIMES` of the socket proxy | Read both. `docker inspect` a workspace and check its runtime |
| Host firewall, boot guard, port watcher and firewall timer installed and enabled | host, `deploy/firewall.sh`, `deploy/termiplus-*.service` | `systemctl status` of the units. `ebtables -t nat -L PREROUTING` shows the `TERMIPLUS-IP-S*` and `TERMIPLUS-IP-O*` chains. After the full apply, `iptables -S TERMIPLUS-BOOT` fails (the boot guard is gone) |
| Confidential policy uses `"egress": "offline"` | `deploy/policies.json`, `docker-compose.offline.yml` | From inside the workspace, try to reach a public address and a DNS name. Both must fail |
| Internal egress entries are minimal | admin network policy, `deploy/netpolicy/egress.rules` | `GET /admin/netpolicy` with the admin key. Check each entry |
| Home quotas set | `HOME_VOLUME_SIZE`, `CONTAINER_ROOTFS_SIZE` on the socket proxy | Fill a test home. The workspace shows "No space left on device" and the host stays healthy |
| `ALLOW_HOME_REMOVE` is off unless needed | `deploy/.env` | Read `deploy/.env`. Without it, a delete call of a home volume is refused |
| Backup directory protected | `BACKUP_DIR`, `deploy/backups/` | `ls -ld` shows mode 0700 and the owner of the gateway |
| Entitlements default to `deny` and list only named users | `deploy/mcp-data/entitlements.json`, console | Read the file. Sign in as a user without a grant. The workspace list is empty |
| Gateway key only in an admin connection of OWUI | OWUI admin settings, machines | Check that no user connection exists. Check that the key is not in any browser-visible setting |
| Separate keys per service | secrets directory (`TERMIPLUS_SECRETS_DIR`) | Compare the files. `admin_api_key` and `gateway_api_key` differ. Permissions are strict |
| OWUI signs in by SSO only | OWUI environment, identity provider | Open the sign-in page. It shows no password form. A password request to the OWUI sign-in API fails |
| Verified e-mail required at the identity provider | Keycloak realm | Create a test user without a verified address. The sign-in to OWUI must fail or must not merge |
| OWUI updates staged and pinned | OWUI image reference, CI or test host | The image has a version or digest. A browser end-to-end run passed before the change |
| Folder default gap covered | OWUI access grants, termiplus entitlements | As a user without the grant, send a request with a changed `folder_id`. The machine must refuse |
| Users know what admins can see | your policy | Your users have read the section "What the administrator can see and do" |
