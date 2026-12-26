# Workspace control plane (alpha)

Termiplus manages these items:

- isolated containers
- resource limits
- egress (network traffic that leaves a container)
- persistent homes
- backups
- workspace access

Open WebUI **0.14.3+** and Open Terminal **0.19.4** provide the interactive workspace. It has a terminal, files, Git, live events, Desktop and Browser automation. See [native integration](native-integration.md).

## Terms

| Term | Meaning |
|---|---|
| workspace | An environment that a policy defines (runtime, limits, persistence, desktop). The user works in it |
| session | A running terminal container of a workspace |
| home | The persistent volume at `/home/user` of a user |
| gateway | The termiplus service that provisions containers through the restricted socket proxy |
| MCP server | The termiplus service that gives AI models and the console tools. It calls the gateway |
| console | The human web page for lifecycle, backups and access |
| plugin | The Open WebUI tool that calls the MCP server |
| panel | The inline workspace view that the MCP App shows |
| confirmation | An explicit yes from a human for a gated call |
| entitlement | The permission of a user or group to use a workspace |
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

Model arguments cannot choose the container of another user.

## Model tools

| Tool | Behavior |
| --- | --- |
| `list_workspaces`, `list_sessions` | List the entitled workspaces and the sessions of the caller |
| `request_session` | Provision a workspace. Persistent provisioning needs the persist role and confirmation |
| `destroy_session` | Remove the container of the caller, with confirmation. Keep a persistent home |
| `reset_workspace` | Recreate a persistent container and keep `/home/user`, or remove a temporary sandbox. Confirmation is required |
| `manage_snapshots` | **List/create only.** When the backup store is at capacity, creation fails. The tool cannot delete, prune or restore an older backup |
| `open_workspaces` | Read-only overview. It opens the workspace panel in MCP Apps hosts (see below) |

The Open WebUI plugin also offers `open_console`. This tool returns a human console link. It does not run an administrative operation.

The [complete supported tool inventory](tool-support.md) lists these tools in three groups:

- six plugin MCP tools
- the `open_workspaces` panel entry and one plugin-only link
- 18 native Open Terminal tools

**These items are not model tools:**

- network policy
- entitlements
- users and groups
- audit queries
- departed-user management

The MCP transport rejects direct calls to these items. It rejects them for an admin account too. It also rejects them after a confirmation.

Human console routes call an internal dispatcher. They do this after OIDC, role and CSRF checks.

Only the human path can delete, restore or prune snapshots.

At the backup limit, the console asks before "Back up now" deletes the oldest backup. The console then sends `?prune=<id>` with the ID of the newest backup to delete. If that backup is no longer at the limit position, the request fails with HTTP 409 and nothing is deleted. A tool argument cannot set this. "Wipe home" never deletes a backup. Delete a backup first.

You administer the identity provider in its own console. In the shipped setup, this is the Keycloak admin console (see [Users](deploy-alpha.md#6-users)).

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

These tools have `_meta.ui.visibility: ["app"]` in the tool list. An MCP Apps host therefore hides them from the model.

The panel never calls `request_session`. Opening the panel starts nothing.

A destructive button needs a second click in the panel. The panel then sends the `_meta` confirmation above. If a host does not forward `_meta`, these buttons get "confirmation required". The panel then points to the console.

Visibility is a host convention. It is not authorization. The server applies the same allowlist, RBAC, entitlement and confirmation rules to every caller. A forged call therefore gains nothing.

Over a native connection alone, the server refuses gated tools with "confirmation required", unless the panel confirms them. Use the plugin or the console for these calls.

Snapshot restore, snapshot delete, pruning and administration stay in the human console.

The desktop size is also a console setting only, for persistent desktop workspaces whose policy has `desktop_size_choice`; for others the gateway refuses it and the console shows no control. The tools `get_desktop_size` and `set_desktop_size` are not model tools: `tools/list` does not show them and `tools/call` refuses them. The console route `desktop-size/<workspace>` needs the same sign-in, origin and CSRF checks as the other console actions, and the entitlement for the workspace. A change needs a confirmation in the page and gets an audit entry. The gateway control API is `GET`, `POST {"size":"1920x1080"}` and `DELETE` on `/control/v1/workspaces/<workspace>/desktop-size`. See [native integration](native-integration.md).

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

A backup holds only files, folders and links with plain names. If a home has another entry, for example a named pipe or a name with a backslash, the backup is refused. The message names the entry. Remove or rename it and try again. A backup is also refused if the home is larger than `EXPORT_MAX_BYTES` (64 GiB if this is not set).

A restore first checks the whole backup. A damaged backup changes nothing. If the restore itself stops partway, the home can hold a mix of old and restored files. The message then names the backup. The backup stays. Restore it again.

### How termiplus finds departed users

At every check, termiplus reads the list of all users from the identity provider. A disabled user is departed. A user whom termiplus knows, but who is not in the list, can be deleted. The list can be wrong or incomplete, so termiplus asks for each missing user directly. Only the answer "not found" (404) counts as deleted. After any other error, termiplus leaves this user alone and asks again at the next check.

termiplus stops the check without any change in these cases:

- The list cannot be read, or it is empty.
- More than half of the known users without a departure record are missing. This also applies if there is only one such user and this user is missing. A wrong realm looks exactly like this.

The log of the MCP server then has a line that starts with `departed users:`. Check `MCP_KC_ADMIN_URL` and `MCP_KC_REALM`. While the check stops, termiplus archives and restores no homes automatically.

If the users are really deleted, do these steps:

1. Back up the homes that you want to keep. Use the [admin API](../README.md#back-up-restore-and-delete-homes-admin-api).
2. Stop the MCP server.
3. Remove the deleted users from the file that `MCP_IDENTITY_FILE` names. Keep a copy of the file.
4. Start the MCP server. termiplus no longer knows these users, so it does not archive their homes. Delete the homes with the admin API.

To avoid this, disable users first and delete them after their homes are archived.

If one home cannot be archived, termiplus still archives the other homes and removes the other containers of the user. The home and its workspaces stay. It tries again at every check. "It is not known if it was removed" means that Docker gave no clear answer. The record keeps the backup ID, and termiplus checks again.

### Departed users who come back

When a departed user is enabled again, termiplus restores the homes that it removed. It uses the archives in the record of that user. It never writes over a home that exists. The record stays open until all these homes are restored. termiplus tries again at every check.

An open record appears in the console under **Homes that were not restored**. The usual cause is that the user started a workspace before the check ran. The user then has a new, almost empty home. Do these steps:

1. Read the message in the record. It names the home and the backup ID.
2. Ask the user which files they need.
3. Find the archive. Run this command in the checkout: `sudo find deploy/backups/archived -name '<backup ID>.tar.gz'`. The folder name is the name of the home volume. Two users can have the same backup ID. To see the owner of a volume, run `docker volume inspect <volume name>` and read the label `termiplus.user`.
4. Download the current home with the [admin API](../README.md#back-up-restore-and-delete-homes-admin-api) before you change it.
5. Do one of these:
   - **The user needs only the archived files.** Delete the current home with the admin API. Then select **Restore again**.
   - **The user needs both.** Unpack the archive with `gunzip -c <file> > home.tar`. Then send `home.tar` with `PUT` in the admin API. Files with the same name are replaced. Then select **Mark as resolved**.
   - **The user needs only the current files.** Select **Mark as resolved**.

"A restore did not finish" means that an earlier restore stopped and the home can be incomplete. The message stays until the home is restored or you resolve the record. Without `ALLOW_HOME_REMOVE=1`, termiplus cannot remove such a home itself. Download the current home if the user has worked in it. Then set `ALLOW_HOME_REMOVE=1`, delete the home with the admin API and select **Restore again**.

"An archive attempt ended without an answer" means that termiplus does not know if a home was removed. Compare the homes of the user with the archives. Then select **Mark as resolved**.

**Mark as resolved** closes the record. It changes no home and deletes no archive. termiplus then stops its attempts to restore these homes. The audit log records the action.

The human console supports these functions:

- session lifecycle
- home downloads
- snapshots

Admins manage entitlements and network policy in the console. They also see departed users whose homes were not restored.

A user can choose the size of a persistent desktop in the session card. The choice needs a click and, when the workspace runs, a restart, so the pixel coordinates of the agent match the screen. Open programs close and programs installed outside the home folder are lost. Home files stay. A larger size needs a faster connection. When a departed user's homes are archived, the stored sizes are removed.

The console of the identity provider manages user and group membership. Internal directory support remains for the departure watcher and role checks.

## Console thumbnails

Console thumbnails use the same native display. The server normalizes them to at most 320 pixels. They use the existing 30-second cache. They do not capture a parallel legacy display.

## Deployment settings

Use the overlays and secret files in [deployment](deploy-alpha.md).

### MCP process settings

The container healthcheck (`/mcp -healthcheck`) asks the running server at `GET /readyz`. The server answers this path only to loopback connections. It answers 200 when the peer names of the enabled listeners (`MCP_TRUSTED_PEER`, `UI_TRUSTED_PEER`) resolve and the gateway answers `/healthz`, else 503 with a short reason. With `MCP_AUTH=dev` no peer is needed, and with `MCP_STUB_BACKEND=1` no gateway. A request from any other address goes to the peer filter as before.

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

- With `MCP_AUTH=proxy`, the MCP listener answers only connections from the address of `MCP_TRUSTED_PEER` (default `mcp-oidc`).
- The console listener answers only connections from the address of `UI_TRUSTED_PEER` (default `desk-auth`).
- Every other peer gets 401. Only the sign-in proxy may set the identity headers that the listener trusts.

The optional `docker-compose.mcp-netpolicy.yml` gives the human console its network-policy backend. It does not expose a model tool.

**Factory reset opt-in.** `wipe_home` (and "Wipe home" in the panel) deletes the home volume. The socket proxy allows this only with `ALLOW_HOME_REMOVE=1` (off by default). To enable it:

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
2. Upgrade the Open WebUI tool to version 0.7.0.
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

Screen sharing is removed. Delete the old `DESKTOP_STREAM_URL` and `STREAM_*` settings and the `desk-stream-auth` service. Old `/share/` links return 404.

Native Chromium uses its sandbox. The migration adds no Docker capability, mount, host port, runtime exception or firewall allowance.

If a runtime cannot start Chromium securely, report that failure. Do not add `--no-sandbox` silently.
