# Open WebUI workspace tool

This tool needs these items:

- Open WebUI **0.14.3+**
- OIDC sign-in
- the Termiplus MCP overlay

Open Terminal **0.19.4** supplies the desktop and browser interaction through the native terminal connection.

This tool manages only these items:

- the lifecycle of Termiplus workspaces
- the list of snapshots and the creation of snapshots

This tool does not give access to these administration functions:

- network
- user and group
- departed user
- entitlement
- backup deletion

## Terms

| Term | Meaning |
| --- | --- |
| administrator | The person who installs and runs Termiplus and Open WebUI. The administrator does the install steps or gives them to a script or AI agent |
| gateway | The Termiplus service between Open WebUI and the workspace containers |
| home | The persistent files of a user |
| Open WebUI | The web interface of the chat |
| Open Terminal | The terminal server. It provides the native tools |
| native terminal connection | The link from Open WebUI to the Termiplus gateway. The user selects it in the chat |
| workspace | The environment of a user. It runs in a container |
| tool | In this file, the tool is always the Python file `termiplus_workspaces.py`. It runs in Open WebUI. It is also called the plugin. The words "native tool" and "model tool" name other things: tools of the model |
| valve | A setting of a tool in Open WebUI |
| MCP | Model Context Protocol. The protocol that the tool uses to call the Termiplus server |
| MCP overlay | The Termiplus deploy files that add the MCP server |
| OIDC | OpenID Connect. The sign-in standard for users |
| snapshot | A backup of a home |
| admin credential | An API key of an Open WebUI administrator, or a sign-in token. A sign-in token expires after 15 minutes |
| human console | The Termiplus web page for human administration |
| tool ID | The identifier of the tool in Open WebUI |
| model ID | The identifier of a model in Open WebUI |

## Install in the Open WebUI interface

The administrator does these steps in Open WebUI and in its deployment settings. This is one way to install. The next sections give the other way, through the API.

1. Install `termiplus_workspaces.py` (version 0.7.0) under Workspace → Tools.
2. Set the valve `mcp_url`. The default is `http://mcp-auth:4180/`.
3. Set the valve `plugin_key`. Take it from `deploy/secrets/mcp_owui_plugin_key`.
4. Optional: set the valve `ui_url`. It points to the human console.
5. Make Open WebUI forward the signed-in OIDC token.
6. Make Open WebUI supply the user ID.
7. Set `OAUTH_SESSION_TOKEN_ENCRYPTION_KEY` for the stored OAuth session of Open WebUI.

## Update the tool

After an update of Termiplus, update the tool too. There are two ways. In both ways, the valves and the access grants stay.

### Update with the script

Use this way if Open WebUI runs in a Docker container and you can use Docker on that host. The script needs no admin credential.

1. Go to the checked-out release.
2. See if an update is available. This step changes nothing:

   ```sh
   integrations/openwebui/update_tool.py --check
   ```

3. Do the update. The old source goes into the backup file:

   ```sh
   integrations/openwebui/update_tool.py --backup termiplus_workspaces.old.py
   ```

If the container has a name other than `open-webui`, add `--container <name>`.

The script runs functions of Open WebUI in the container. It stops in these cases:

- The tool is not installed. Do the first install by hand.
- The installed tool is newer, or it has the same version but a different source. To replace it anyway, add `--force`.
- Open WebUI is too old for the tool.

The script replaces an older version also if somebody changed its source. The backup file and the version history of Open WebUI keep the old source.

You do not have to restart Open WebUI. It uses the new source at the next tool call.

To update the tool with each deploy, set `OWUI_CONTAINER=open-webui` in the configuration of `deploy/live-update.sh`.

### Update by hand

1. Open Workspace → Tools → "termiplus workspaces".
2. Replace the source with the contents of `termiplus_workspaces.py`.
3. Save. Do not change the valves.

## Use in a chat

1. Select the native terminal connection that you want in the chat.
2. Open Desktop or Browser in the chat.

The assistant then uses the native tools of that connection.

The call `request_session` does not select a connection. It does not attach a connection. The ephemeral sessions that it creates are separate from the automatic native session of a chat.

## Safety rules

- A destructive lifecycle operation uses the human confirmation dialog.
- Any answer other than an explicit yes cancels the operation.
- Roles, entitlements and ownership on the server still apply.
- Snapshot creation cannot prune old snapshots implicitly.
- A direct MCP call cannot bypass the exclusion of the administration tools.
- The tool removes legacy desktop passwords and stream URLs from tool results.

## Test

The command `make test-plugin` runs the tool against the real MCP binary with a stub backend. It tests these items:

- authentication
- identity headers
- dialogs
- cancellation
- separation of administration tools from model tools

See [control plane](../../docs/mcp.md) for the complete contract.

## Install through the Open WebUI API

The following requests apply to Open WebUI 0.14.3. Send them in the order of the steps.

Before the administrator starts, the administrator prepares these items:

- An admin credential that the administrator supplies.
- An HTTPS origin, for example `https://chat.example.com`. All paths below are relative to that origin.

Rules for the credential. These rules are for the administrator and for any script or AI agent that runs the requests:

- Keep the credential in memory. For example, ask for it with Python `getpass.getpass()`.
- Send `Authorization: Bearer <ADMIN_TOKEN>` and `Content-Type: application/json` with each request.
- Do not put credentials in command arguments.
- Do not put credentials in request files.
- Do not put credentials in shell history.
- Do not put credentials in workspace containers.
- Do not print response bodies. Valve responses contain secrets.
- If the credential is not available or the server rejects it, stop. Ask the administrator.
- Do not recover credentials from the database.
- Do not mint a token as an install step.

1. Read `integrations/openwebui/termiplus_workspaces.py` from the checked-out release. Its header must say `version: 0.7.0`.
   Send `GET /api/v1/tools/`. Find the exact tool name `termiplus workspaces` or the ID
   `termiplus_workspaces`. Reuse an existing ID. Stop if the match is ambiguous.
2. Create the tool with `POST /api/v1/tools/create`. Or update it with
   `POST /api/v1/tools/id/<TOOL_ID>/update`. The JSON body is:

   ```json
   {
     "id": "<TOOL_ID>",
     "name": "termiplus workspaces",
     "content": "<ENTIRE_CONTENTS_OF_termiplus_workspaces.py>",
     "meta": {"description": "Manage termiplus workspaces through MCP."}
   }
   ```

   Generate the body with a JSON encoder. Use the actual file contents, not
   the placeholder. For an update, keep the existing `meta` and
   `access_grants`. Get them from `GET /api/v1/tools/id/<TOOL_ID>`.
3. Read `GET /api/v1/tools/id/<TOOL_ID>/valves` into memory. Merge these
   settings into it. Keep the other valves. Send the merged object directly to
   `POST /api/v1/tools/id/<TOOL_ID>/valves/update`. Do not use a `valves` wrapper.

   ```json
   {
     "mcp_url": "http://mcp-auth:4180/",
     "plugin_key": "<CONTENTS_OF_mcp_owui_plugin_key>",
     "ui_url": "https://desk.example.com/ui/"
   }
   ```

   The plugin key comes from the secret `mcp_owui_plugin_key` of the deployment.
   Normally the file is `deploy/secrets/mcp_owui_plugin_key`. When the deployment uses the external
   secrets directory, the file is
   `/opt/docker/termiplus/secrets/mcp_owui_plugin_key`. Read the file directly into memory. Remove its trailing
   newline. The MCP URL is a server-side URL on the Docker network of Open WebUI. The UI
   URL is the console URL for the browser. It includes `/ui/`. Neither one is an admin credential of Open WebUI.
4. Enable the tool on the target model. Send `GET
   /api/v1/models/model?id=<MODEL_ID>` (for example, `termiplus-test`). Append
   `<TOOL_ID>` to `meta.toolIds` only if it is not there. Keep the existing tool IDs
   and all other model settings, including access grants. POST that model
   object to `/api/v1/models/model/update`. Do not replace `meta` as a whole.
5. Verify with new GET requests. Check these items:
   - `/api/v1/tools/id/<TOOL_ID>` contains source that matches the local file and the header `version: 0.7.0`.
   - `/api/v1/tools/id/<TOOL_ID>/valves` has nonempty `mcp_url`, `plugin_key` and `ui_url`.
   - `/api/v1/models/model?id=<MODEL_ID>` includes the ID in `meta.toolIds`.

   Report only the version and the checks for presence and enabled state. Never report valve values or the admin credential.
   Discard the credential after the verification. These checks do not read chats. They do not send chats.
