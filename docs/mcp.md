# Workspace control plane (alpha)

Termiplus manages these items:

- isolated containers
- resource limits
- egress (network traffic that leaves a container)
- persistent homes
- backups
- workspace access

Open WebUI **0.13+** and Open Terminal **0.17.8** provide the interactive workspace. It has a terminal, files, Git, live events, Desktop, Browser automation and local app previews. See [native integration](native-integration.md).

## Terms

| Term | Meaning |
|---|---|
| workspace | An environment that a policy defines (runtime, limits, persistence, desktop). The user works in it |
| session | A running terminal container of a workspace |
| home | The persistent volume at `/home/user` of a user |
| gateway | The termiplus service that provisions containers through the restricted socket proxy |
| MCP server | The termiplus service that gives AI models and the console tools. It calls the gateway |
| console | The human web page for lifecycle, backups, access and screen shares |
| plugin | The Open WebUI tool that calls the MCP server |
| panel | The inline workspace view that the MCP App shows |
| confirmation | An explicit yes from a human for a gated call |
| entitlement | The permission of a user or group to use a workspace |
| screen share | An expiring, view-only link to a desktop |
| provision | Create and start the container of a workspace |
| persistent | A workspace with a home volume. The files stay when the container stops |
| ephemeral | A workspace without a home volume. Docker deletes its container when it stops. Each chat has its own ephemeral container |
| persist role | The role `termiplus-persist`. A user needs it to provision a persistent workspace |
| MCP Apps host | A program that supports [MCP Apps](https://modelcontextprotocol.io/extensions/apps) and shows the panel. Open WebUI 0.13+ is one. This document calls it the host |
| client | A program that calls the MCP server |
| MCP credential | A key or token that the MCP server accepts from a client |
| identity provider | The service that signs users in. The shipped setup uses Keycloak |
| origin | The scheme, host name and port of a web address. A browser keeps pages of different origins apart |
| peer | The system at the other end of a network connection |
| 401 | The HTTP status code for a request that is not authenticated |
| RBAC | Role-based access control. A user can do only what the roles of the user allow |
| CSP | Content Security Policy. A header that tells the browser what a page may load |

## Architecture

The MCP server has no Docker socket. Its `GatewayBackend` calls the `/control/v1/` API of the gateway. The call uses a separate control key and the Open WebUI id of the authenticated user.

Only the gateway provisions containers. It does this through the restricted socket proxy.

Neither model arguments nor share tokens can choose the container of another user.

## Model tools

| Tool | Behavior |
| --- | --- |
| `list_workspaces`, `list_sessions` | List the entitled workspaces and the sessions of the caller |
| `request_session` | Provision a workspace. Persistent provisioning needs the persist role and confirmation |
| `destroy_session` | Remove the container of the caller, with confirmation. Keep a persistent home |
| `reset_workspace` | Recreate a persistent container and keep `/home/user`, or remove a temporary sandbox. Confirmation is required |
| `manage_snapshots` | **List/create only.** When the backup store is at capacity, creation fails. The tool cannot delete, prune or restore an older backup |
| `share_desktop` | List, create or revoke the expiring view-only screen links of the caller. Creation needs confirmation |
| `open_workspaces` | Read-only overview. It opens the workspace panel in MCP Apps hosts (see below) |

The Open WebUI plugin also offers `open_console`. This tool returns a human console link. It does not run an administrative operation.

The [complete supported tool inventory](tool-support.md) lists these tools in three groups:

- seven plugin MCP tools
- the `open_workspaces` panel entry and one plugin-only link
- 23 native Open Terminal tools

**These items are not model tools:**

- network policy
- entitlements
- users and groups
- audit queries
- departed-user management

The MCP transport rejects direct calls to these items. It rejects them for an admin account too. It also rejects them after a confirmation.

Human console routes call an internal dispatcher. They do this after OIDC, role and CSRF checks.

Only the human path can delete, restore or prune snapshots. You administer the identity provider in its own console. In the shipped setup, this is the Keycloak admin console (see [Users](deploy-alpha.md#6-users)).

### How confirmation reaches the server

The model writes the tool arguments. Arguments therefore never confirm a call. The server drops every `_`-prefixed argument (`_confirmed`, `_model`, ...) before dispatch.

A gated call runs only with one of these two confirmations. Both are outside the arguments:

- Exactly one `X-Termiplus-Confirmed: 1` HTTP header. The Open WebUI plugin sends it only when it repeats a call after the user clicked yes in its dialog.
- `"_meta": {"io.termiplus/confirmed": true}` (a JSON boolean) in the `tools/call` params. The workspace panel sends it only on the second click of a destructive button.

Never configure `X-Termiplus-Confirmed` as a static header on a native MCP connection. Every model call would then count as confirmed.

The confirmation modal of the plugin protects against accidental destructive calls in normal chat use. It does not prove that a human consented. A client that holds an MCP credential can send the confirmation itself. Server-side allowlists enforce the administration and snapshot restrictions above, independently of the modal.

## Workspace panel (MCP App)

Hosts that support [MCP Apps](https://modelcontextprotocol.io/extensions/apps) (`io.modelcontextprotocol/ui`, Open WebUI 0.13+) get one model-visible entry tool: `open_workspaces`.

The tool is read-only. It returns these items of the caller:

- entitled workspaces
- sessions
- home backups (list)
- active screen links

The host renders them as an inline panel from the `ui://termiplus/workspaces` resource.

The panel has these properties:

- It is a single embedded HTML file.
- It has no remote scripts, styles, frames or network access (empty CSP domain lists).
- It renders data as text only.
- It opens backup downloads only as `http(s)` links through the host.

The buttons of the panel call these existing tools through the host:

- `reset_workspace`
- `destroy_session`
- `manage_snapshots` (create)
- `share_desktop`

These tools have `_meta.ui.visibility: ["app"]` in the tool list. An MCP Apps host therefore hides them from the model.

The panel never calls `request_session`. Opening the panel starts nothing.

A destructive button needs a second click in the panel. The panel then sends the `_meta` confirmation above. If a host does not forward `_meta`, these buttons get "confirmation required". The panel then points to the console.

Visibility is a host convention. It is not authorization. The server applies the same allowlist, RBAC, entitlement and confirmation rules to every caller. A forged call therefore gains nothing.

Over a native connection alone, the server refuses gated tools with "confirmation required", unless the panel confirms them. Use the plugin or the console for these calls.

Snapshot restore, snapshot delete, pruning and administration stay in the human console.

A native Open WebUI MCP connection (Streamable HTTP) goes through the same `oauth2-proxy` as the plugin. To set it up, edit the settings of that connection in Open WebUI:

1. Set the authentication to **OAuth** (the SSO token of the user).
2. Set the headers to `{"X-Termiplus-Owui-Key": "<shared key>", "X-Termiplus-Owui-User":
   "{{USER_ID}}"}`, so `ProxyHeaderAuthenticator` links the same Open WebUI id.

The shared key in the headers is the content of the file `mcp_owui_plugin_key` in your secrets directory. It is the same value as the `plugin_key` valve of the plugin.

Before you stop using the plugin, check in your Open WebUI version that `open_workspaces` opens the panel and that its buttons work.

## Working together in the native Desktop

To work with the assistant in the native Desktop, do these steps:

1. Configure an Open WebUI terminal connection with the gateway API key.
   - For Desktop, use `http://gateway:8080/p/default`.
   - For Temporary desktop, use `http://gateway:8080/p/scratch`.
2. Make sure that the policy enables `desktop` and selects the native desktop image.
3. Set the access of the Open WebUI connection to match the entitlements of your users (see [Console, homes and access](#console-homes-and-access)).
4. Select that connection in the terminal picker of the chat.
5. For an ephemeral policy, save the chat first. Open WebUI saves a chat after its first message. Use the same chat for every tab and tool.
6. Open **Desktop** in the native workspace.
7. Ask the assistant to use the native desktop screenshot and action tools of that connection.

The human and the assistant use the same display. Browser uses the native Browser tab and automation.

A session that you create through MCP or the console does **not** switch the connection of the chat. The chat keeps the connection that you selected.

- A persistent policy gives the same user/policy container to MCP, the console and the native connection. The chat therefore uses the session that you created.
- An ephemeral session that MCP creates is independent. The native connection does not use it. To work with the assistant in an ephemeral Desktop, select the connection in a saved chat. The first native request of that chat provisions its container.

This setup uses no VNC password, no separate owner Desktop URL and no `open_port` tool. Local apps appear through native `/ports`, `/proxy` and Browser.

Native app-preview WebSocket support depends on the upstream protocol. This migration does not promise generic WebSocket forwarding to arbitrary local ports.

## Browser and Desktop transport

HTTP requests carry the gateway bearer, `X-User-Id` and `X-Session-Id`. Open WebUI sets these on its authenticated relay.

The gateway does two things with these requests:

- It replaces the bearer with a derived container key.
- It strips cookies.

Desktop/audio, PTY, process and events WebSockets use first-message authentication. The optional `chat_id` in that message selects the same ephemeral container as HTTP. Conflicting contexts fail closed.

Only native `/browser/view/<session>/<capability>/{ws,stream,vnc}` WebSockets use header bearer authentication. This matches the browser relay of Open WebUI. The gateway validates its key before it provisions. It forwards application frames unchanged and does not inject the Desktop auth message.

A browser capability alone never replaces gateway authentication or user routing.

Observe these rules:

- Do not log URL capabilities.
- Do not give public clients the shared gateway key.
- Do not let public clients choose arbitrary identity headers.
- Keep the gateway behind the trusted Open WebUI relay.

## Console, homes and access

`deploy/docker-compose.desktop.yml` adds browser OIDC for the human console at `CONSOLE_PUBLIC_URL/ui/`.

Each user must use the plugin once. This links the OIDC subject of the user to the Open WebUI id. Binding conflicts fail closed.

The default entitlement file denies all workspaces until an admin grants access. Entitlements apply to MCP and console operations. Also configure the corresponding Open WebUI connection access. The terminal gateway trusts its authenticated relay.

Persistent homes are volumes. Termiplus derives them from the user id and the home profile.

- Policies can share a home profile, including terminal and desktop.
- Ephemeral policies have no persistent home.
- Stopping a container preserves a persistent home.
- Reset removes a persistent home only after confirmation.

Snapshots and departed-user archives live under the gateway `BACKUP_DIR`. They are not in the MCP data. `make check` covers lifecycle, archives, ownership, role checks and the human/model boundary.

The human console supports these functions:

- session lifecycle
- home downloads
- snapshots
- screen-share management

Admins manage entitlements and network policy in the console.

The console of the identity provider manages user and group membership. Internal directory support remains for the departure watcher and role checks.

## Expiring view-only screen shares

Open WebUI has no verified replacement for the owner-issued, expiring, revocable screen links of Termiplus. Termiplus keeps these links. They use authenticated native `/desktop/screenshot` images, **refreshed every five seconds**.

This replaces the old interactive VNC share transport. Recipients cannot access input, clipboard, audio, arbitrary container HTML or a WebSocket. A share is periodic viewing. It is not full-motion screen streaming.

A share has these properties:

- Recipients sign in on the separate share origin.
- A link can be limited to a named OIDC subject.
- Tokens are random and stored hashed.
- Expiry or revocation cancels in-flight reads.
- The gateway checks the owner, the desktop policy and the running state. It does not start a stopped container.
- Images have byte and dimension limits. The server re-encodes them.
- The viewer serves only its own restrictive HTML/CSP.

Console thumbnails use the same native display. The server normalizes them to at most 320 pixels. They use the existing 30-second cache. They do not capture a parallel legacy display.

## Deployment settings

Use the overlays and secret files in [deployment](deploy-alpha.md).

### MCP process settings

The MCP process accepts these settings:

- `GATEWAY_URL`
- `CONTROL_API_KEY[_FILE]`
- `MCP_AUTH=proxy`
- `MCP_OWUI_PLUGIN_KEY[_FILE]`
- `MCP_IDENTITY_FILE`
- `MCP_ENTITLEMENTS_FILE`
- `MCP_AUDIT_FILE`
- `UI_LISTEN_ADDR`
- `CONSOLE_PUBLIC_URL`
- `STREAM_LISTEN_ADDR`
- `STREAM_PUBLIC_URL`

The last two names remain for configuration compatibility. They now serve **only `/share/`**.

The console origin and the share origin must differ. Preferably, use another host name for each (see [TLS and names](deploy-alpha.md#2-tls-and-names)).

- The console listener answers only connections from the address of `UI_TRUSTED_PEER` (default `desk-auth`).
- The share listener answers only connections from the address of `STREAM_TRUSTED_PEER` (default `desk-stream-auth`).
- Every other peer gets 401. Only the sign-in proxy of a listener may set the identity headers that the listener trusts.

The optional `docker-compose.mcp-netpolicy.yml` gives the human console its network-policy backend. It does not expose a model tool.

**Screen-sharing kill-switch.** `MCP_SHARES=off` (case-insensitive; default and any other value: enabled) removes all desktop screen sharing from the MCP process. These changes apply:

- `share_desktop` is not registered. tools/list omits it. A call is an unknown tool.
- No `ShareStore` is opened.
- The `/ui/api/shares` console routes return 404.
- The panel hides "Share screen".
- The `STREAM_LISTEN_ADDR` handler and listener are never constructed. A set `STREAM_LISTEN_ADDR` is ignored with a warning.

A latent bug in share code is then unreachable.

For a binary without the `/share` handler, build with `go build -tags noshare ./cmd/mcp`. Sharing is then permanently off.

**Factory reset opt-in.** `wipe_home` (and "Reset (wipe home)" in the panel) deletes the home volume. The socket proxy allows this only with `ALLOW_HOME_REMOVE=1` (off by default). To enable it:

1. Set `ALLOW_HOME_REMOVE=1` once in `deploy/.env`.
2. Compose passes it to the sockproxy, the gateway and the MCP server.

With the setting off, these rules apply:

- The gateway refuses the call before it stops a workspace or takes the mandatory snapshot ("factory reset is disabled on this deployment (ALLOW_HOME_REMOVE)").
- The panel does not offer the action.

If the proxy and the gateway disagree, the gateway returns the same error. The workspaces start again. The snapshot that was taken before the refusal is kept.

`docker-compose.mcp-users.yml` supplies the directory service account.

`MCP_AUTH=dev` and the stub backend are for local tests only. Production proxy mode requires these items:

- the plugin key
- durable identity bindings
- an entitlement file

Keep the MCP listeners private to their oauth2-proxies. Never expose trusted identity headers directly to browsers.

The append-only audit log records changes through the dispatcher. Direct gateway admin calls appear in the gateway log instead.

**Your own group or role names.** `MCP_PERSIST_ROLES` and `MCP_ADMIN_ROLES` (comma-separated) name the groups that grant the `termiplus-persist` and `termiplus-admin` roles. Example: `MCP_PERSIST_ROLES=ki-nutzer` and `MCP_ADMIN_ROLES=ki-admin`.

- A user has the role when any of their groups is listed.
- `termiplus-persist` and `termiplus-admin` count only if you list them too.
- An unset variable keeps the default name for that role.

When either variable is set, the server normalises every forwarded group name first. This applies to these roles and to workspace entitlements. The server strips two prefixes, in this order:

1. One leading `role:` (the `keycloak-oidc` provider of oauth2-proxy adds it to realm roles).
2. One leading `/` (the "Full group path" of Keycloak).

Therefore `ki-nutzer`, `/ki-nutzer` and `role:ki-nutzer` are the same name.

The server does not flatten subgroups. `/org/ki-nutzer` stays `org/ki-nutzer`. It matches only if you list it as `org/ki-nutzer`.

With neither variable set, the server matches names exactly as forwarded.

The startup log prints the mapping in use (`roles: ...`).

`manage_user` and `manage_group` still manage only top-level `termiplus-*` groups. Manage the members of your own groups in your directory.

`manage_user` refuses to remove a user from an admin group when no other enabled user would remain in any top-level admin group. An obsolete admin group can therefore be emptied while admins remain elsewhere. Admins who are only in a subgroup do not count there.

## Migration from the alpha checkpoint

Checkpoint: `808cc87`.

To migrate, do these steps:

1. Rebuild the terminal and desktop images together.
2. Upgrade the Open WebUI tool to version 0.6.0.
3. Use the native terminal connection.
4. Recreate the workspace containers. Use `reset_workspace`, or use `destroy_session` and then `request_session`. The new feature flags then apply.
5. Keep the existing home volumes and backups.
6. Remove the old `FWD_LISTEN_ADDR`, `FORWARD_PUBLIC_URL` and `FORWARD_OIDC_CLIENT_ID` settings.

Do not run the old Kasm entrypoint beside the native desktop.

Removed items:

- KasmVNC, its passwords, themes and player
- owner stream routes
- the custom port proxy, `fwd-auth` and the port-link UI
- AI admin tools

You can retire the existing forward OIDC clients and secrets manually. Setup never deletes deployed credentials.

The old `/stream/`, `/control/v1/stream/` and `/control/v1/forward/` links return 404.

Existing screen-share links keep their stored token and expiry semantics. They use the new image-only viewer.

Native Chromium uses its sandbox. The migration adds no Docker capability, mount, host port, runtime exception or firewall allowance.

If a runtime cannot start Chromium securely, report that failure. Do not add `--no-sandbox` silently.
