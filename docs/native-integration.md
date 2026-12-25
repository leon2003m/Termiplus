# Native Open WebUI integration

Current architecture: Open WebUI 0.14 and Open Terminal 0.19 own the interaction with the workspace. The alpha checkpoint `808cc87` is the baseline from before the migration.

Termiplus supplies these functions:

- isolation
- routing
- lifecycle
- homes
- access

Termiplus does not add another implementation of desktop control or browser control.

Termiplus uses the standard terminal-server connection and the optional Workspace Tools extension. It does not use a core Open WebUI fork.

Termiplus is not a byte-for-byte transparent proxy:

- The gateway annotates the Desktop OpenAPI descriptions.
- The image supplies narrow command wrappers and startup wrappers.

See the [supported tool inventory and maintained adaptations](tool-support.md). It lists all 18 native tools, seven optional plugin methods and the precise compatibility boundary.

## Terms

| Term | Meaning |
| --- | --- |
| Termiplus | The product of this repository |
| model | The AI that answers in the chat |
| plugin | The Termiplus Workspaces plugin. The administrator installs it through the Workspace Tools extension of Open WebUI. It is also called the MCP plugin |
| picker | The menu in the chat where the user selects a connection |
| capability | A secret token that lets one client use one VNC stream |
| OIDC | OpenID Connect. The sign-in standard |
| human administration | The administrators of the deployment. They use the console |
| Open WebUI | The web interface of the chat. It is an upstream project |
| Open Terminal | The upstream terminal server. It provides the native tools |
| gateway | The termiplus service that sits between Open WebUI and the workspace containers |
| workspace | The environment of a user. It runs in a container |
| policy | The settings of a workspace. The user selects a policy in the connection picker |
| connection | The link from Open WebUI to the gateway. Each policy has one connection |
| native | Provided by Open Terminal or Open WebUI. Termiplus does not provide it |
| MCP | Model Context Protocol. The protocol that the Termiplus management tools use |
| Desktop | The shared XFCE desktop of a workspace |
| Browser | The native Browser tab of a chat |
| home | The persistent files of a user |
| snapshot | A backup of a home |
| Sysbox | The container runtime for the desktop image |
| alpha checkpoint | The commit `808cc87`. It is the state before the migration |

## Upgrade to Open WebUI 0.14.3 and Open Terminal 0.19.4

Before the upgrade, back up the Open WebUI database. Then apply these changes:

- Open Terminal 0.19 replaces the Browser, Desktop and user-terminal tools with `manage_browser`, `manage_desktop` and `manage_terminal`. See [supported tools](tool-support.md).
- The gateway reads the desktop preview through `POST /desktop/manage`.
- The gateway finds the Desktop action schema through the request body of `/desktop/manage`. Desktop and Browser both define `Action`.
- Open WebUI gives a browser no token to copy. A sign-in token for a script expires after 15 minutes. Use an API key for scripts that run longer.
- Open WebUI does not proxy the ports of a machine. `/api/v1/machines/<id>/proxy/...` answers 403. `/ports` still lists the ports. To see a local app, open it in the Browser tab. This needs the desktop image.
- Keep the machine setting "Open WebUI Access" off. Termiplus has not tested it.
- If Open WebUI reports `Not Found` for a tool, save the machine settings again or restart Open WebUI.

Since Open WebUI 0.13.5, terminal servers are called Machines:

- The admin API is `/api/v1/configs/machines` (key `MACHINE_CONNECTIONS`).
- The proxy path is `/api/v1/machines/<id>/`. Open WebUI stores the connections under `machines.connections`.
- The gateway still answers 404 on `/api/v1/*`. Open WebUI therefore treats the gateway as a plain machine.

The first WebSocket message can carry new numeric fields (for example `cursor`). The gateway keeps them exact.

The image has these settings:

- Coding agents are off.
- Shells survive a disconnect. The idle stop still ends them.
- The session limit is 16.
- A folder workspace uses the session id `folder:<id>:<user>`. Under ephemeral policies, it gets its own sandbox.

Status: the tests in this repository pass. A live check with Docker is still open.

## Ownership

| Feature | Current owner |
| --- | --- |
| Desktop display, screenshots, mouse and keyboard | Open WebUI 0.13.0 and Open Terminal 0.16.0. We removed the KasmVNC player and the relay |
| Browser automation and local app previews | The native Browser tab. We removed the separate port-link tool and the forwarding UI |
| Files, terminals, Git, installed skills, live events | The native Open Terminal connection. Pass the policy and the chat of the authenticated user in a consistent way |
| Container provisioning, runtimes, limits, egress and persistent homes | Termiplus. Keep them in termiplus |
| Snapshots and home archives | Termiplus. Keep them. The AI can list snapshots and create snapshots. The AI never deletes or prunes snapshots |
| Network policy, entitlements, identity groups and departed users | Human administration only. Remove these from the tool surface that the model sees |
| Console link | Termiplus. Keep it as a link to human administration |

A replacement is valid only if there is a released feature or an explicit upstream implementation or commit. A guessed roadmap is not a basis to delete working behavior.

## Compatibility and migration requirements

- Keep the per-user containers, the existing home volumes and the Docker allowlist.
- Select the same policy in the terminal picker of Open WebUI for shell, desktop, browser and files. A separate MCP session is not an automatic attachment.
- Verify native HTTP and WebSockets that authenticate with the first message. Verify these items:
  - chat scoping
  - wrong keys
  - isolation between users
  - use of long-lived connections
- Keep the desktop credentials and the browser credentials inside the existing terminal connection.
- Do not expose HTML that the workspace controls on the administration origin.
- Remove these items together:
  - obsolete implementation
  - tests for removed contracts
  - deploy settings
  - documentation
- Keep the security coverage for the paths that remain.
- Run `make check` before each commit.
- Report the image validation and the real Open WebUI validation separately from the in-process tests.

## Upstream evidence

- [Open WebUI 0.13.0 release](https://github.com/open-webui/open-webui/releases/tag/v0.13.0)
- [Open Terminal 0.15.0 release](https://github.com/open-webui/open-terminal/releases/tag/v0.15.0)
- [Open Terminal 0.16.0](https://github.com/open-webui/open-terminal/tree/v0.16.0)

You can read the upstream source to understand the protocol. Implement termiplus changes independently. Do not copy Open WebUI code.

## Validation status (2026-11-05)

Release and checks:

- Alpha checkpoint: `808cc87`. The integrated native workspace changes are in stable release `1.0.0`.
- `make check` passes. This includes race detection and all 30 plugin tests.
- The native gateway tests cover these items:
  - first-frame authentication and Browser header authentication
  - chat scoping
  - routing for each user
  - capability discovery
  - denied legacy routes

Images and Sysbox:

- Both Open Terminal 0.16.0 images build.
- Under Sysbox, the image smoke test passes these checks, with the sandbox of Chromium enabled:
  - authenticated screenshots
  - keyboard actions
  - the VNC stream with first-frame authentication
  - rejection of a wrong key
  - native app previews
  - Chromium automation snapshots
- Plain policies deny Desktop.
- The Chromium sandbox fails with the ordinary Docker runtime on this host.
- The desktop CI job installs Sysbox 0.7.1 with a pinned checksum. It runs the same smoke test with `sysbox-runc`. The build and the smoke test pass on the hosted runner.
- No test and no image disables the Chromium sandbox for the runner.

Running Open WebUI installation:

- The running Open WebUI 0.13.0 installation now uses the new gateway, the MCP and the desktop image.
- It has explicit Desktop connections and Temporary desktop connections, and plugin 0.6.0.
- These items pass through the actual Open WebUI proxy:
  - capability discovery
  - screenshots
  - keyboard actions
  - the authenticated desktop WebSocket
- Before the rollout, we backed up these items:
  - rollback images
  - deployment settings
  - the Open WebUI database
  - existing ephemeral home data

Browser check:

- Both connections appear in the picker.
- When you select Desktop, Browser and Desktop appear in the native tab menu.
- When you open Desktop, it renders the live canvas at the size of the desktop (the choice of the user in the console where the policy has `desktop_size_choice`, else `desktop_size` of the policy; the shipped policies use 1920 × 1080, without the field it is 1280 × 800).
- These items also pass through the actual Open WebUI proxy and the gateway:
  - creation of a native Browser
  - sandboxed Chromium
  - automation snapshots
  - the VNC WebSocket of the Browser, which authenticates with a capability

Other suites:

- The Docker-backed OIDC and proxy integration suite passes all 33 checks.
- GitHub CI, Security, CodeQL and gVisor integration checks pass on the integrated code.
- We did not rerun the production host-firewall scenarios for this release.
- These documents separate the coverage of native callables, HTTP and PTY, and the real viewer:
  - the [tool inventory](tool-support.md)
  - the [deterministic validation](native-tool-validation.md)
  - the [independent review](reviews/2026-11-05-deepseek-native-review.md)
  - the [frontend acceptance](reviews/2026-11-05-frontend-acceptance.md)

We keep the existing home volumes, the backup data and the deployed credentials. The system adopts running workspaces. A running workspace gets the updated image when its normal lifecycle recreates it.

Stable release `1.0.0` packages this native integration. See [the changelog](../CHANGELOG.md#100---2026-11-05) for upgrade notes.

## Context size of the model

The workspace tools need a model with a large context window.

- In a test with Open WebUI 0.14.3, all tool definitions together used about 15,700 tokens. About 5,800 of them came from the workspace tools. A model with a window of 16,384 tokens failed with `request exceeds the available context size`.
- `manage_browser` returns the text of the whole page after each action. Open Terminal 0.19.4 has no limit for this text. One long Wikipedia article gave about 104,000 characters.

Do this:

1. Use a window of at least 32,768 tokens. Use more if the model must read long pages in the browser.
2. In the model settings of Open WebUI, turn off the built-in tools that you do not need.
3. Let the model read long pages in the terminal. The `desktop` skill in the image shows how.

The model also needs the capability "Terminal" in Open WebUI. Without it, Open WebUI removes the workspace from the chat when you select this model. Select the workspace again after you change to another model.

## Testing in Open WebUI

1. Reload Open WebUI.
2. Open a new chat.
3. Find the connection picker beside the message input.
4. Choose **Desktop** (persistent) or **Temporary desktop** (per chat).
5. In the workspace tab bar, choose **+**.
6. Choose **Desktop**. The same menu also offers **Browser**, terminals and files.
7. Keep that connection selected when you ask the model to use the workspace.
8. Then the model and the visible native tabs use the same user, the same policy and the same chat.

When you request a session with the MCP plugin, it provisions the session. It does not select a native connection in the frontend.

Both shipped connections now advertise Desktop and Browser. The default configuration no longer offers policies that have a terminal only.

## Desktop defaults restored (2026-11-04)

The transport migration first dropped the existing desktop applications and the branding. Restore these items:

- Dolphin
- Chromium
- Kate
- the app dock
- the Qt/GTK theme
- the wallpaper

Keep native TigerVNC and audio.

The native startxfce4 launcher does these steps:

1. It seeds user preferences that are missing.
2. It initializes the wallpaper for the monitor name of TigerVNC.
3. It keeps existing valid choices.

The shipped policies are now only `default` (Desktop) and `scratch` (Temporary desktop). Both use Sysbox with desktop and browser enabled. The name of the persistent home is unchanged.

The complete image also contains:

- inner Docker with Compose and Buildx
- scientific Python and Jupyter
- Office, PDF and media tools
- the standard CLI set

See the [image comparison](open-terminal-image-review.md) for coverage and for the deliberate architecture differences.

Rules for the model and its prompt:

- The native model context explains the Desktop coordinates.
- A model with vision capability must have vision enabled in Open WebUI.
- The saved system prompt of the model must describe the shared graphical XFCE desktop and its native screenshot tools and action tools.
- Remove old instructions for a terminal only.
- Remove references to removed tools.

Browser automation is separate from the shared desktop applications.

Other facts about the image:

- Chromium is the only installed browser.
- btop replaces htop.
- We omit Ristretto and ImageMagick on purpose.

On saved homes and on new desktops, startup does these steps:

- It repairs obsolete app defaults.
- It hides logout controls and lock controls.
- It also disables inherited logout and lock shortcuts that are absent from partial saved files.

Startup keeps malformed MIME settings, panel settings and shortcut settings as `.invalid-*` backups. Then it restores valid defaults.

Other fixes:

- The pointer synchronization has a bound. Repeated clicks at the current position no longer hang. They no longer time out with HTTP 502.
- Unknown X11 key names fail with HTTP 502. They report the progress of a partial batch.
- Linux screenshots use raw pixel coordinates at the size of the policy (`desktop_size`; the shipped policies use 1920×1080, without the field the size is 1280×800). The schema of a temporary desktop names the size. Where users choose the size (a persistent desktop with `desktop_size_choice` and `BACKUP_DIR` set), Open WebUI shows one schema to all users, so the schema names no size. It gives the conversion with width and height and one example. The gateway adds the size of the user's desktop to the answer of `GET /system`, which Open WebUI loads for each chat. No text assumes a normalized vision coordinate scale. A larger screen needs more CPU and sends larger screenshots to the model. For the earlier size, remove `desktop_size` from the policy (or set `"1280x800"`) and restart the gateway. An older or custom image stays at 1280×800: rebuild it before a policy sets `desktop_size` or `desktop_size_choice`.

Validated on 2026-11-05:

- `make check`
- the complete Sysbox native smoke test, including notebook analysis, Office-to-PDF and a nested Docker build and run
- real Open WebUI Desktop HTTP and VNC, and Browser automation
- visible Chromium rendering
- repeated native clicks at the same pointer position, which return HTTP 200

A local model that selects tools is a separate check from a model that completes a browser task. Full chat tests must verify these actions against the observed browser state, with budgets for tool calls and time:

- page reads
- button clicks
- navigation

The live test model has its supported vision capability enabled. To discard old connection selections and failed tool-call history, reload Open WebUI and start a new chat.

The [deterministic native tool suite](native-tool-validation.md) extracts the actual Open WebUI callables. It covers all 18 model tools without inference. It has not run live with these versions. This includes independent DOM observations for Desktop input and Browser input.
