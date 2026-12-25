# Supported tools and integration changes

This document lists the tools and integration changes that Termiplus supports. It is not a promise about every later upstream version.

The tables show the **target**: **Open WebUI 0.14.3**, **Open Terminal 0.19.4** and Termiplus Workspaces plugin **0.7.0**, with 18 native tools. The target was tested by hand on a live installation on 2026-12-25: browser, files, terminal, and desktop clicks at 2560x1440. A full live run of all 18 native tools is still open.

The last baseline with a full live run is older: **Open WebUI 0.13.0**, **Open Terminal 0.16.0** and plugin **0.6.0**, on 2026-11-05. It had 23 native tools. See [verification and upgrade boundary](#verification-and-upgrade-boundary).

## Terms

| Term | Meaning |
| --- | --- |
| Open WebUI | The web interface that users and models use. It is an upstream project |
| Open Terminal | The upstream terminal server. It provides the native tools |
| gateway | The termiplus service that sits between Open WebUI and the workspace containers |
| native | Provided by Open Terminal or Open WebUI. Termiplus does not provide it |
| native tool | A model tool that Open Terminal provides |
| plugin | The Termiplus Workspaces plugin. It is Python code that runs inside Open WebUI |
| workspace | The environment of a user. It runs in a container |
| MCP | Model Context Protocol. The protocol that the Termiplus management tools use |
| Desktop | The shared XFCE desktop of a workspace |
| Browser | The native Browser tab of a chat. It runs in Chrome mode |
| PTY | A pseudo-terminal. It gives a shell a terminal connection |
| OpenAPI specification | The machine-readable description of the tools of a connection. Open WebUI reads it to create the model callables |
| Sysbox | The container runtime for the desktop image |
| persistent home | The files of a user in `/home/user`. They stay when the container stops |
| confirmation | An explicit yes from a human for a gated call |
| policy prefix | The start `/p/<policy>` of a gateway path. It names the policy of the connection |
| exit status | The number that a command returns when it ends. Zero means success. Any other number means failure |
| viewport | The visible area of a Browser tab |
| persist role | The role `termiplus-persist`. A user needs it to get a persistent workspace. The operator grants it through the groups in `MCP_PERSIST_ROLES` |
| MCP Apps | An MCP extension. A host that supports it shows a server panel inline. Open WebUI 0.13 and newer support it |
| app-only | A tool that an MCP Apps host hides from the model. Only the buttons of the panel call it |
| allowlist | The list of tools that the MCP server accepts. The server checks it for every caller |
| singleton links | The files `SingletonLock`, `SingletonSocket` and `SingletonCookie` that Chromium creates in its profile |
| lease | The lock file `.open-terminal.lock` in a Chromium profile. Open Terminal holds it while it manages that profile |
| inventory | The list of the 18 native tools with their actions and parameters |
| contract checks | The live suite `.github/scripts/native-tool-contract.py`. See [native tool validation](native-tool-validation.md#reproduce) |
| Sysbox image checks | The script `.github/scripts/desktop-smoke.sh`. It starts the desktop image and checks its main functions |

Since the upgrade, Open WebUI calls terminal servers
Machines (`/api/v1/machines/<id>/`, `machines.connections`,
`get_machine_tools`). The Desktop schema annotation finds the Action schema
through the request body of `/desktop/manage`, because Open Terminal has
one Action model for the Desktop and one for the Browser. Coding agents are off
in the image (`OPEN_TERMINAL_ENABLE_AGENTS=false`); see the README to enable them.

## What “drop-in” means here

Termiplus is a **replacement terminal-server connection behind the normal Open WebUI interface**. To use it, do these steps:

1. In Open WebUI, configure the gateway URL and the connection key.
2. In the chat, select that connection.

Then Open WebUI discovers the native Open Terminal tools. Open WebUI supplies its own Desktop, Browser, Files, Git and terminal UI.

The repository does not build a fork of Open WebUI. It does not patch the core Python or frontend code of Open WebUI. The image installs the released `open-terminal` package. It does not patch the Python source of that package.

There are deliberate adaptations:

- The gateway rewrites routing and authentication.
- The gateway **edits descriptions in `/openapi.json`**.
- The custom workspace image changes desktop defaults and selected command behavior.

Therefore, "drop-in terminal-server integration" describes the connection interface. "An entirely transparent proxy" is not correct.

The optional Workspaces plugin is our Python code. You install it through the regular Workspace → Tools extension/API of Open WebUI. It runs inside Open WebUI through that supported extension mechanism. It adds lifecycle and storage tools. It does not add another Desktop or Browser implementation. Native workspace use does not require you to select the plugin on a model.

## Native model tools: 18

These names belong to Open Terminal. Open WebUI generates the model callables from the published OpenAPI specification of the connection. Open WebUI adds its own `display_file` adapter.

The paths below are native paths. A user calls them behind the policy prefix of the gateway. They are not public unauthenticated endpoints. For example, `/p/scratch/execute` routes to `/execute` in the saved-chat workspace of the authenticated user.

| Tool name | Native operation | Purpose / prerequisite |
| --- | --- | --- |
| `get_info` | `GET /info` | Workspace capabilities and environment |
| `run_command` | `POST /execute` | Command, cwd, environment, wait/output options |
| `list_processes` | `GET /execute` | Native command process list |
| `get_process_status` | `GET /execute/{process_id}/status` | State, exit code and output cursor/tail |
| `send_process_input` | `POST /execute/{process_id}/input` | Standard input of a running native command |
| `kill_process` | `DELETE /execute/{process_id}` | Stop a native command, optionally force |
| `write_file` | `POST /files/write` | Create/overwrite text and parent directories |
| `read_file` | `GET /files/read` | File contents, line ranges and supported image results |
| `list_files` | `GET /files/list` | Directory entries |
| `replace_file_content` | `POST /files/replace` | Targeted replacements, optional line bounds/multiple matches |
| `glob_search` | `GET /files/glob` | Filename globs, exclusions and type/limit filters |
| `grep_search` | `GET /files/grep` | Content search, regex/literal/case options and include filters |
| `match_files` | `GET /files/matches` | Ranked file matching and pagination |
| `search_files` | `GET /files/search` | Ranked filename search and file/directory filters |
| `display_file` | `GET /files/display` | File-viewer metadata; Open WebUI also adapts `page`/`inline` |
| `manage_terminal` | `POST /api/terminals/manage` | View, create, update or delete an interactive shell that the user can see. Distinct from a command process |
| `manage_desktop` | `POST /desktop/manage` | Screenshot or update the shared XFCE desktop; Desktop capability enabled |
| `manage_browser` | `POST /browser/manage` | View, screenshot, create, update or delete a Browser tab; Browser capability and Chromium necessary |

Open Terminal 0.19 replaced eight earlier tools with these three `manage_*` tools. The `method` parameter selects the operation. Open WebUI adds a parameter `open` to each of the three tools. It shows the session in a tab beside the chat.

Open Terminal publishes `manage_browser` and `manage_desktop` only when the image has a browser and a desktop. The plain image has neither.

`manage_desktop` supports the methods `screenshot` and `update`. An `update` supports **7** actions: `click`, `double_click`, `move`, `drag`, `scroll`, `type`, `key`.

`manage_browser` supports the methods `view`, `screenshot`, `create`, `update` and `delete`. An `update` supports **11** actions: those seven plus `navigate`, `back`, `forward`, `reload`.

`manage_terminal` supports the methods `view`, `create`, `update` and `delete`.

Desktop coordinates are raw pixels of the screen that the policy sets (`desktop_size`; the shipped policies use **1920×1080**, without the field the size is **1280×800**). A larger screen needs more CPU and sends larger screenshots to the model. These rules apply to the parameters:

- `click`, `double_click` and `move` require `x` and `y`.
- `drag` also requires `to_x` and `to_y`.
- `type` uses `text`.
- `key` uses `key`.

Browser can use native element refs where the tool advertises them. Do not use the viewport coordinates of Browser for the shared XFCE desktop. The Desktop uses only the raw coordinates above.

Follow these rules when you use the tools:

- Keep one connection selected in one saved chat.
- To automate the Browser, create a tab with `manage_browser` or in the Browser tab of the chat.
- To use `manage_terminal`, create a shell with it or in the terminal tab of the chat. A shell stays open after the interface disconnects.

These errors are expected: the HTTP 404 of `manage_terminal` without a shell, and the HTTP 404 of `manage_browser` without a tab. The tests cover both the positive paths and the error paths.

Git, notebooks, events, app previews, Docker, LibreOffice and other installed programs are available through native UI/API features or `run_command`. They are **not additional tool names** in this 18-tool inventory. See the [behavioral contract and parameter coverage](native-tool-validation.md).

## Optional Termiplus Workspaces plugin: 7

These are our own model-visible extension methods. Six methods call the MCP tools with the same name. `open_console` only returns a link and has no MCP counterpart. The methods supplement the selected native connection. They do not attach or switch it.

| Plugin method | Supported operation / human boundary |
| --- | --- |
| `list_workspaces` | List workspace profiles available to the caller |
| `list_sessions` | List the caller's entitled sessions |
| `request_session` | Provision a workspace; persistent provisioning requires the persist role (see Terms) and confirmation |
| `destroy_session` | Remove the caller's container with confirmation; keep a persistent home |
| `reset_workspace` | Recreate a persistent container while retaining `/home/user`; remove a temporary sandbox; confirmation required |
| `manage_snapshots` | `list`, `create` only; no implicit pruning, restore or delete |
| `open_console` | Return the human console link; execute no administration |

A native MCP Apps connection shows the model only the read-only `open_workspaces` panel entry. On that connection, the six management tools are app-only: the host hides them from the model, and only the buttons of the panel call them (see [Workspace panel](mcp.md#workspace-panel-mcp-app)).

The MCP server enforces the seven-tool allowlist. It checks the list of tools that it shows to a caller, and it checks every direct call. This also applies to admin accounts.

These items are outside the model surface:

- network policy
- entitlements
- user/group administration
- audit queries
- departed-user actions
- snapshot restore/delete/pruning

The human console and the provider administration have their own authentication and permission checks. See [MCP contract](mcp.md) and [plugin setup](../integrations/openwebui/README.md).

## Adaptations we maintain

| Area | Our change | Source / scope |
| --- | --- | --- |
| Connection routing and isolation | Select user/policy/chat container, create/start on demand; substitute a derived container key, strip cookies and adapt native WebSocket authentication. Discovery is shared only across equivalent runtime/image/egress/feature policies. | [gateway](../internal/gateway/gateway.go), [WebSocket relay](../internal/gateway/ws.go), lifecycle and socket-proxy boundaries |
| OpenAPI response descriptions | Add raw-pixel dimensions, required `x/y`, drag destinations and examples to Desktop schema fields and operations. The gateway requests an uncompressed discovery response. After the rewrite, the gateway adjusts the body length and the cache validators. Endpoints, field types, required lists and native validation remain upstream. | [native_schema.go](../internal/gateway/native_schema.go), invoked by the gateway for `GET /openapi.json` |
| Native model context | Add desktop/app availability and coordinate instructions through upstream `OPEN_TERMINAL_INFO` and execution-description settings. Configure model vision/settings through ordinary Open WebUI settings. | [base image](../image/Dockerfile), [desktop image](../image/desktop/Dockerfile), [startup](../image/start) |
| Desktop input command behavior | Bound `xdotool mousemove --sync` waits by checking the actual pointer position. Open Terminal 0.19 no longer sends `--sync`. The wrapper turns an unknown-key warning of `xdotool` into a nonzero exit status of the command. Upstream then reports HTTP 502 and the partial progress of the actions. The model sees that error. Other command forms pass through. | [xdotool wrapper](../image/desktop/files/usr/local/bin/xdotool); changes a command used by upstream, not its Python handler |
| Desktop defaults and applications | Chromium only, Dolphin, Kate, LibreOffice, XFCE Terminal, btop; wallpaper, Qt/GTK theme and dock; hide logout/switch-user/lock and unsupported menu entries. Retain valid personal settings, override inherited session/mail shortcuts, preserve malformed settings as `.invalid-*` before recovery. | [defaults.py](../image/desktop/defaults.py), [theme.py](../image/desktop/theme.py), [desktop startup](../image/desktop/files/usr/local/bin/startxfce4), [launcher compatibility](../image/desktop/files/usr/local/bin/thunar) |
| Chromium startup recovery | At startup, `prepare.py` removes stale singleton links. It does this only for native-managed profiles whose lease it can acquire. A profile with a held lease stays unchanged. | [prepare.py](../image/desktop/prepare.py) |
| Workspace runtime and packages | Sysbox desktop policies, private inner Docker with Compose/Buildx, developer/document tools, scientific Python and notebooks in a user venv separate from the API venv; Tini process reaping, PTY controlling-terminal and resolver startup helpers. | [image comparison](open-terminal-image-review.md), [base image](../image/Dockerfile), [desktop image](../image/desktop/Dockerfile), [bash helper](../image/bash-ctty) |
| Lifecycle and storage | Homes, snapshots/archives, entitlements and human administration; optional Workspaces/MCP extension. | [MCP](mcp.md), [plugin](../integrations/openwebui/termiplus_workspaces.py) |

We removed these items: KasmVNC (our separate interactive desktop player), the custom port-link tool `open_port` and its forwarding service. We also removed view-only desktop sharing. Humans and AI use the same native Desktop/Browser connection.

## Verification and upgrade boundary

On 2026-11-05, with Open WebUI 0.13.0 and Open Terminal 0.16.0, the [actual Open WebUI callable suite](native-tool-validation.md) passed all 23 tools of those versions, every published top-level parameter and all 7/11 action variants. It ran 40 cases. A case is one named check. A case can make several calls that Open WebUI must reject on purpose. The suite counts these rejection calls apart from the cases, and the total was 51. It also checks the rewritten coordinate descriptions.

The suite is changed for the 18 tools of Open Terminal 0.19.4. It has not run live with these versions.

A fresh DeepSeek session ran an [independent HTTP/PTY proof](../test/native-independent/INDEPENDENT_PROOF.md). It passed 42 checks, with one partial visual-viewer case and no failures.

Neither result proves that a model completes an arbitrary task. The second harness does not independently establish Desktop pointer effects. It does not independently establish Open WebUI callable conversion. The actual-callable suite covers those two separate obligations. These suites do not prove visual file-viewer rendering.

The [frontend acceptance](reviews/2026-11-05-frontend-acceptance.md) verified these items through the live UI:

- rendered text, image and PDF views
- real model-to-viewer delivery
- PDF download
- the shared Desktop
- the native Chrome browser

When you upgrade Open WebUI or Open Terminal, run these checks again before you claim support for that version: the contract checks and the Sysbox image checks (see Terms). New or renamed tools or actions make the contract checks fail, because the inventory changed. Do not claim support until a person reviews them. The schema annotation and the narrow command wrappers are explicit compatibility maintenance points, even though Termiplus needs no fork of the upstream core source.
