# Open Terminal: API compatibility per tenant

> **Historical analysis before the migration (checkpoint `808cc87`).**
> The source evidence and the open tasks below describe the state at that time.
> They do not describe the current implementation. Since 2026-11-05, the working
> state uses Open WebUI 0.13.0 and Open Terminal 0.16.0 with native
> Desktop and Browser. The project removed KasmVNC, the own desktop player,
> port links and the AI admin tools.
> Screen sharing was removed in v1.2.0. Mentions of shares below are historical.
> Chromium is the only browser. Both default profiles use Sysbox.
> Note: The state now uses Open WebUI 0.14.3 and Open Terminal 0.19.4.
> Open WebUI now calls terminal servers "Machines" (`/api/v1/machines/<id>/`).
> This analysis was not written again for these versions.
> For the current contract and the migration status, see [native integration](native-integration.md),
> [tool validation](native-tool-validation.md) and [image comparison](open-terminal-image-review.md).
> The historical proposals below are not a current task list. They are not
> approval to change a security boundary.

State: 2026-11-04. This analysis is a pure local source-code analysis. It made no runtime check and no network call. It made no change to images, proxy, firewall or deployment.

## Terms

| Term | Meaning |
| --- | --- |
| Open WebUI | The upstream web interface that users and models use. |
| Open Terminal (OT) | The upstream terminal server. It provides the work API: terminal, files, Git, events, Desktop and Browser |
| termiplus (TP) | This project. It gives each Open WebUI user an isolated Open Terminal instance |
| gateway | The termiplus service between Open WebUI and the user containers. It routes each request to the container of the correct user |
| tenant | One isolated user. Each tenant has its own container |
| workspace | The environment of one user. It runs in a container |
| socket proxy | The termiplus service (sockproxy) between the gateway and the Docker socket. It refuses every Docker call that it does not allow |
| MCP | Model Context Protocol. The protocol of the termiplus management tools |
| control plane | The part that provisions, grants rights and manages. In termiplus, this is MCP |
| entitlement | A right that the operator grants to a user |
| relay | The Open WebUI component that forwards browser and model requests to the gateway |
| Desktop | The shared XFCE desktop of a workspace |
| Browser | The native Browser tab of an Open WebUI chat |
| Kasm / KasmVNC | The desktop stream product that termiplus used before the migration. The project removed it |
| Xtigervnc | The VNC server that Open Terminal starts for its Linux desktop |
| VNC | A protocol that sends the screen of a desktop and the input of a user |
| WS | WebSocket |
| WS extension | An optional feature that a client and a server agree on in the WS handshake, for example compression |
| WS subprotocol | A named message format that a client and a server agree on in the WS handshake |
| identity header | The HTTP header `X-User-Id`. It names the user for whom the request is made |
| resolver | The DNS server that a container uses to translate host names to IP addresses |
| `target_url` | The function in Open Terminal that checks a URL before the browser proxy opens it |
| PTY | A pseudo-terminal. It gives a shell a terminal connection |
| capability (URL token) | A secret token in a URL. Whoever has the URL has access. It is not a user identity |
| spec user | The fixed user that the gateway uses for requests that need no user, such as `/openapi.json` |
| policy | A named set of settings of a workspace. The start of the gateway path selects it. The default policy is `default` |
| persistent, ephemeral | A persistent workspace is one for each user and policy. An ephemeral workspace is also tied to one chat |
| UserFS | The Open Terminal file-system object of one user |
| CWD | Current working directory |
| CDP | Chrome DevTools Protocol. Chrome mode uses it to control the browser |
| CSP | Content Security Policy. A browser rule that limits what a web page can do |
| SSE | Server-sent events. A one-way HTTP stream from server to client |
| Sysbox, gVisor | Container runtimes that isolate a container from the host |
| egress | Network traffic that goes out of a container |
| share | A time-limited, revocable view-only access to a Desktop |
| `OT:path:line` | A source reference. The path is in the Open Terminal reference checkout. The numbers are the lines |
| `TP:path:line` | A source reference. The path is in the termiplus repository at commit `808cc87` |

## Positioning and target contract

The product requirement of the maintainer is: **termiplus is the free multi-tenant alternative to the paid Open WebUI product "Terminals".** This is the given positioning. This analysis did not research prices or products.

Open Terminal supplies the work API. termiplus gives each Open WebUI user an isolated instance. The tabs Desktop, Browser, Git and live updates must find the same API contract through the gateway as with a normal Open Terminal.

The starting architecture is already this architecture. It has one Open WebUI connection that the administrator configures. It routes with the identity header `X-User-Id` to containers that belong to the user
(TP:internal/gateway/gateway.go:1–4,318–362).

"Open Terminal is single-user" has a specific meaning here. It means the target operating model: **one OT instance for each isolated user workspace**. It does not mean that the reference contains no multi-user code. The reference contains an optional `MULTI_USER` mode with OS user and home resolution. Without this mode, `get_filesystem` returns an ordinary `UserFS`. This mode does not replace the container separation, the runtime separation and the network separation that termiplus provides
(OT:open_terminal/dependencies.py:7–11,34–46;
TP:internal/gateway/lifecycle.go:513–534).

Therefore the goal is compatibility of the complete data path of a user. It is not only the embedding of a desktop. MCP stays the control plane for provisioning, entitlements and management. OT stays the work API
(TP:map/CLAUDE.md:25–29). The own console functions that this document describes below are an optional management benefit. They are not a condition for native Open WebUI tabs to reach the OT instances of the users.

## Sources and limit of the statements

`OT` means the unchanged local checkout of the Open Terminal reference, commit `1f2460a`. The checkout is outside this repository.
`TP` means this repository, commit `808cc87`, branch
`feat/native-workspace-integration`. The analysis did not evaluate the existing local change to
`deploy/policies.json` as an agreed configuration.
All statements `OT:path:line` and `TP:path:line` refer to these states.

During the analysis, more implementation changes became visible in the working tree in parallel (among them, removed desktop files). The analysis did not edit these changes. It did not rate them as a finished migration. Therefore read the TP evidence against
`git show 808cc87:<path>`, also when files have changed since.

The Open WebUI 0.13 frontend code and relay code are not among the sources that the analysis examined. The tables below prove the **contract that Open Terminal offers**. They do not prove which variant Open WebUI 0.13 selects. They do not prove which headers its relay adds. A later task must check these items against exactly this Open WebUI state: browser relay, prefix rewriting and capability discovery.

Our image installs Open Terminal **0.14.0** by default. Nothing proves yet that this version equals the local reference checkout
(TP:image/Dockerfile:9–35). Do not treat the version numbers of the two products as equal.

## 1. Endpoints and protocols

### Discovery and Desktop

The HTTP bearer check applies when an OT API key is set: OT:open_terminal/dependencies.py:14–31.
Our gateway sets one key for each container (TP:image/Dockerfile:74–75).

| Endpoint | Contract and source evidence |
|---|---|
| `GET /api/config` | `features.terminal/notebooks/system/git/events/browser/desktop`. Desktop is present only when the feature is enabled and the check `available()` passes. OT:open_terminal/main.py:497–512. |
| `GET /openapi.json` | The tool operations are available through FastAPI routers. When desktop dependencies are missing, the schema hides the desktop router. OT:open_terminal/main.py:217–222,2495–2502; see below for the Desktop operations. |
| `GET /desktop` | Bearer API key. It starts the Desktop when necessary. It returns JSON `{width,height,transport,platform,audio}`. OT:open_terminal/desktop.py:354–400. |
| `POST /desktop/manage` | **Current (0.19.4).** Bearer. The body `{"method":"screenshot"}` returns a PNG of the Desktop. It also starts the Desktop when necessary. The model rejects unknown fields. Source: `open_terminal/desktop/router.py` (`ManageDesktopRequest`, `manage_desktop`) in `ot-0.19.4`. |
| `GET /desktop/screenshot` | **Old route (up to 0.18.9).** 0.19.4 does not have it. The console preview of the gateway uses it only when `/desktop/manage` answers 404 or 405. Bearer. It returns a PNG. OT:open_terminal/desktop.py:403–416. |
| `POST /desktop/action` | **Old route (up to 0.18.9).** 0.19.4 does not have it. Use `POST /desktop/manage` with the method `update` and the same `actions` list. Bearer. It takes `{actions:[...]}` with 1–50 steps: click, double-click, move, drag, scroll, type and key. The server checks coordinates against the desktop size. At the end it returns a PNG. An error reports the actions that already ran and the index of the error. There is no rollback. OT:open_terminal/desktop.py:419–465,525–570. |
| `WS /desktop/stream` | After the upgrade, the client must send JSON `{"type":"auth","token":"…"}` within 10 s. Otherwise the server closes with code 4001. After that, the payload depends on the transport. OT:open_terminal/desktop.py:573–598. |
| `WS /desktop/audio` | Same authentication handshake. Without audio, the server closes with code 4004. The stream is binary WebM/Opus, 48 kHz stereo, 64 kbit/s. Audio is optional. It needs pulseaudio, ffmpeg and pactl. OT:open_terminal/desktop.py:232–234,275–306,573–598. |

Linux returns `transport="vnc"`. Binary WS payloads carry raw VNC bytes to the local Unix socket. There is no Kasm web client and there are no JSON mouse commands
(OT:open_terminal/desktop.py:57–59,313–338).
macOS and Windows select `NativeDesktop` with `transport="frames"`. The client sends JSON input and `frameAck`. The server sends binary image changes. This is not an alternative Linux mode of the current code
(OT:open_terminal/desktop.py:369–374; desktop_native.py:106–113,256–280).
The image format is a 12-byte header followed by JPEG data. The header has six unsigned 16-bit values in network byte order: total width, total height, patch x, patch y, patch width and patch height.
The server sends no unchanged images (OT:open_terminal/frames.py:13–35).

### Terminal, files, Git and live updates

These API areas also belong to the compatibility goal. Read the table together with Desktop and Browser. It is not sufficient to take over only the OpenAPI tools. Several UI endpoints explicitly have `include_in_schema=False` (OT:open_terminal/main.py:741–778,2122,2299–2345).

| API area | Expected OT contract | Gateway rating for the TP baseline |
|---|---|---|
| Terminal tabs | POST/GET `/api/terminals`, GET/DELETE `/api/terminals/{session_id}`, GET `/api/terminals/user/output`, POST `/api/terminals/user/input`. WS on `/api/terminals/{session_id}`: auth JSON, then binary PTY input and output, and JSON `resize`, `activity`, `chat`. OT:open_terminal/main.py:2122,2276–2390. | The gateway can route HTTP and WS in a generic way. The block on `/api/v1/` does **not** apply to `/api/terminals`. The selection of container, user and chat must be identical before the upstream access. TP:internal/gateway/gateway.go:311–362; ws.go:64–114. |
| Shell and file tools | `/execute` HTTP and WS, WS `/execute/{process_id}/status`. HTTP file operations under `/files/…`, for example `/files/list`. After authentication, the process WS send lists or output status. OT:open_terminal/main.py:675–697,1634–1750; more file routes: 849–1633. | Pass HTTP bodies, queries and WS payloads through. Insert the container key only at the upstream. No second MCP file or exec implementation is necessary. TP:internal/gateway/gateway.go:393–415; ws.go:91–114. |
| Git tab, read | GET `/git/status`, `/git/diff`, `/git/log`, `/git/show`, `/git/branches`, `/git/worktrees`, `/git/pr/{view}`. Bearer, UserFS and chat CWD. OT:open_terminal/main.py:741–782. | There is no own Git block. The existing HTTP proxy forwards these paths. The gateway does not need a Git server. TP:internal/gateway/gateway.go:303–362,393–415. |
| Git actions | POST `/git/pr/{action}`. POST/PATCH/DELETE `/git/{action}` with a limited list of actions (among them stage, commit, checkout, fetch, pull and push). OT:open_terminal/main.py:797–840. | Carry methods, JSON and errors unchanged. The repository and the credentials stay in the OT of the user. The egress rules of that OT apply to remote fetch and push. There is no read-only promise for the whole Git API. TP:internal/gateway/gateway.go:393–415; lifecycle.go:170–175. |
| Live updates | WS `/events`: auth JSON, then `subscribe` with optional `path` and `ports`. The replies are `fs:ready`, `fs:change` and `ports:change`. UserFS and chat CWD select the context. OT:open_terminal/main.py:700–738; utils/events.py:30–91. | The authentication translation and the later frame relay already fit. No conversion to polling or SSE is necessary. A test must still check real delivery, reconnect and watchers under Sysbox and gVisor. TP:internal/gateway/ws.go:64–124. |
| App and port preview | GET `/ports`. HTTP `/proxy/{port}/{path}` for GET/POST/PUT/PATCH/DELETE/HEAD/OPTIONS. OT checks that the port is visible and connects to **localhost in the OT container**. The code that the analysis read shows no own WS handler for this route. OT:open_terminal/main.py:1958–2023. | The gateway can route HTTP in a generic way. The native app preview can partly replace the existing own port-link UI. Do not conclude WS or hot-reload parity from HTTP support. A gateway host proxy is not an equal replacement. TP:internal/gateway/gateway.go:393–415. |

### Browser

All paths below have the prefix `/browser`
(OT:open_terminal/browser/router.py:42).

| Endpoint | Contract and source evidence |
|---|---|
| `POST /sessions` | Bearer. URL. It creates a session and returns `id,token,url,title,mode,chrome_available`. OT:open_terminal/browser/router.py:141–156,173–197. |
| `GET`, `PATCH`, `DELETE /sessions/{sid}` | Bearer and a match of owner and chat. PATCH supports URL, title, mode `proxy`/`chrome`, active status and chat binding. OT:open_terminal/browser/router.py:117–130,158–163,200–250. |
| `GET /view/{sid}/{token}/runtime.js` | A capability in the URL instead of a bearer. This is the runtime script for rewritten web pages. OT:open_terminal/browser/router.py:133–138,291–298. |
| `/view/{sid}/{token}/frame/{scheme}/{host}/{path}` | GET/POST/PUT/PATCH/DELETE/HEAD/OPTIONS. Capability. HTTP(S) proxy with relative browser paths and a CSP sandbox. OT:open_terminal/browser/router.py:273–311. |
| `WS /view/{sid}/{token}/ws` | Capability. The first JSON message is `{url:"ws(s)://…",protocols:[…]}`. The reply is `{type:"open",protocol:…}`. Then text and binary relay follows. **There is no API-key auth frame.** The upstream message limit is 16 MiB. OT:open_terminal/browser/router.py:399–479. |
| `WS /view/{sid}/{token}/stream` | Capability. Chrome is necessary. The server sends JSON `state` and an initial JSON `frame` with a Base64 image. `{"type":"frames"}` enables binary JPEG patches. `frameAck` releases the next patch. Client commands include navigate, back, forward, reload, visibility, viewport, mouse and key. OT:open_terminal/browser/router.py:482–499; chrome.py:601–710,724–782. |
| `WS /view/{sid}/{token}/vnc` | Capability. Chrome with its own display is necessary. Otherwise the server closes with code 4004. The endpoint forwards binary VNC data. OT:open_terminal/browser/router.py:482–499; chrome.py:578–599. |
| `GET /tabs`, `/snapshot`, `/screenshot`; `POST /action` | Bearer. Tab and chat context. Accessibility snapshot with element references. PNG. Action batch with references or pixel coordinates. OT:open_terminal/browser/router.py:558–620,851–868. |

Chrome mode looks for Chromium, Chrome or Edge, or for a configured executable. It controls the browser through `--remote-debugging-pipe`. It uses one profile for each owner in the home directory. With Xtigervnc, xauth, xrandr and xdotool, it starts its own display. Without them, it runs headless. Firefox and geckodriver do not implement this CDP contract
(OT:open_terminal/browser/chrome.py:27–56,231–285).
`OPEN_TERMINAL_ENABLE_BROWSER` and `…ENABLE_DESKTOP` are active by default. `…BROWSER_NO_SANDBOX` is off by default (OT:open_terminal/env.py:142–154).

## 2. What our gateway passes through or blocks

| Path or behavior | Present state |
|---|---|
| Routing | `/p/<policy>/…` removes the policy prefix. Without a prefix, the policy is `default`. The target is the OT port, 8000 by default. It is not Kasm 6901. TP:internal/gateway/gateway.go:393–429; cmd/gateway/main.go:64–66. |
| Desktop HTTP, Browser sessions and tools | There is no own Desktop block and no own Browser block. After the gateway bearer check and the user and chat check, the gateway is a generic reverse proxy. The container key replaces Authorization. The gateway removes the cookie. This works on the routing level when the target OT provides these endpoints. TP:internal/gateway/gateway.go:303–362,393–415. |
| Desktop WS and audio | The handshake is compatible. The gateway checks the first auth frame and replaces the token with the container key. After that, the frames stay unchanged. Binary VNC, JPEG and audio need no transcoding in the gateway. This is no proof of a working desktop image. TP:internal/gateway/ws.go:23–27,64–114. |
| Browser capability HTTP | The gateway still requires a bearer and `X-User-Id`. A capability alone is not sufficient here. If a header is missing, the result is 401/400. It is open whether Open WebUI adds the headers. TP:internal/gateway/gateway.go:303–328; OT:open_terminal/browser/router.py:133–138,291–309. |
| Browser capability WS | **Protocol conflict:** The gateway requires an auth frame and also sends one upstream. `/ws` expects URL and protocols instead. `/vnc` expects raw binary data. `/stream` expects browser commands. Therefore the gateway does not support a browser with the native OT contract without changes. TP:internal/gateway/ws.go:64–104; OT:open_terminal/browser/router.py:410–426; chrome.py:589,663–670. |
| Discovery without a user | `/openapi.json`, `/api/config` and `/system` use the spec user. The gateway shares the spec policy only for each runtime. Therefore different images or feature flags of the same runtime can give wrong Desktop and Browser capabilities. This is a conclusion from TP:internal/gateway/gateway.go:227–253,318–344 and OT:open_terminal/main.py:503–512. |
| Path limits | The gateway rejects an encoded slash, noncanonical paths and `/api/v1/…`. The relay must keep these limits for browser URLs. Do not relax them in general for arbitrary target paths. TP:internal/gateway/gateway.go:267–279,311–315. |
| Kasm stream | A separate control path `/control/v1/stream/<container>/…`. It serves only the running Desktop of the owner. It uses Kasm basic authentication on port 6901. Shares use a separate viewer. There is no adapter for `/desktop/stream`. TP:internal/gateway/stream.go:14–37,41–77,95–105. |

In the WS handshake from the gateway to OT, the gateway copies only the user, session and terminal-context headers. The gateway does not pass on any WS extension or WS subprotocol that the client requests. The target subprotocols of the browser belong to the JSON relay contract. They do not necessarily belong to the outer WS handshake. Do not add subprotocol passthrough too early (TP:internal/gateway/ws.go:57–59,129–148;
OT:open_terminal/browser/router.py:426–441).

### Tenant separation along the data path

1. **The identity comes from the trusted relay.** The gateway bearer or the WS token authenticates the Open WebUI connection. `X-User-Id` selects the tenant. The gateway checks the format. It does not bind this value to the token of an individual user. Therefore an end user must not be able to set any user header with the shared gateway key. The Open WebUI relay must set the identity header on the server side. It must replace identity headers that the client supplies. This is an integration requirement. It is not a finding that the analysis checked in Open WebUI
   (TP:internal/gateway/gateway.go:303–338,380–390; ws.go:72–84).
2. **One routing context for all tabs.** The Open WebUI user and the policy select the persistent workspace. For an ephemeral workspace, the chat also counts. HTTP, PTY, events, Desktop and Browser must keep the same selection. A fallback for a "missing header" must not create a shared user instance. The present spec user is only for the explicitly allowed discovery GET requests
   (TP:internal/gateway/gateway.go:318–353;
   lifecycle.go:220–222; map/CLAUDE.md:25,35–38).
3. **Three separate key roles.** The Open WebUI connection key ends at the gateway. The derived container API key ends at the OT of the user. The present stream password is an additional, separately derived Kasm credential. The gateway also derives a separate password for the view-only viewer of a share. The gateway derives each of the two passwords with its own label, so the two passwords differ. The Kasm password is not the OT key. The Kasm password is not a tenant identifier. Native OT streams use the API-key handshake or the browser capability. They do not automatically need this Kasm password. When the project removes Kasm, it must replace the protection of the password (owner rights and viewer rights). Do not move the password blindly into the new WS contract
   (TP:internal/gateway/lifecycle.go:146–167,524–534;
   gateway.go:402; stream.go:28–37,49–69;
   OT:open_terminal/desktop.py:573–586;
   browser/router.py:133–138,482–499).
4. **A capability is not an Open WebUI identity.** OT management binds browser sessions to an owner and a chat. The view routes check only the session and the URL token. The gateway must still select the correct user instance before these routes. A URL token alone must never make the container or the policy of another tenant selectable. The cookie and URL rewriting in the Open WebUI relay must keep this binding. The gateway key and the container key must not be in embedded web pages or in their URLs
   (OT:open_terminal/browser/router.py:121–150,273–309;
   TP:internal/gateway/gateway.go:318–362,402–404).
5. **Network and runtime stay the outer boundary.** The HTTP browser proxy, Chromium, Git and the processes that the model starts must work inside the same Sysbox or gVisor sandbox and its egress policy. An allowed stream from gateway to OT does not allow traffic from OT to other tenants or to the LAN. The offline policy selects its own network. The gateway sets no resolver for the containers of this policy. The check of a browser URL does not replace a firewall. It does not replace a DNS block
   (TP:internal/gateway/lifecycle.go:170–175,513–530;
   deploy/firewall.sh:9–33;
   OT:open_terminal/browser/rewrite.py:30–48).

**Compatibility gate:** Later tests must show this for two users. The two users have the same policy name and chat name. Their local tab IDs and process IDs collide where possible. The tests must show that HTTP, PTY, events, Git diffs, browser frames and Desktop/audio reach only the correct instance. The negative tests are: a manipulated
`X-User-Id`, a foreign browser token, a missing chat, an expired stream, misuse of the spec user and viewer input. These negative tests are required. The analysis does not claim any result of them. The tests come from the routing boundaries, key boundaries and capability boundaries that the analysis proved above.

## 3. Does our KasmVNC image fit?

**Our KasmVNC image does not fit the proven OT Linux desktop contract directly.** Our start script creates KasmVNC HTTP/WS on `0.0.0.0:6901`, display `:1`, with separate user rights and viewer rights
(TP:image/desktop/start-desktop.sh:34–66). OT instead creates a new display from `:40` upward. It explicitly starts **Xtigervnc** with a Unix VNC socket, `-rfbport -1`, `-nolisten tcp`, Xauthority and `SecurityTypes None`. In this setup, Xtigervnc does not ask for a VNC password. This is safe only because the VNC server listens on a local Unix socket inside the container (not on a network port) and because OT authenticates each client first. This setup is not a model for an open TCP port
(OT:open_terminal/desktop.py:162–205).

OT needs Xtigervnc, startxfce4, dbus-run-session, xauth, xdotool, scrot and xclip
(OT:open_terminal/desktop.py:38–54). Our Dockerfile declares other items: Kasm, XFCE, maim/Pillow and Firefox. It does not declare all these dependencies. It declares no Chromium browser (TP:image/desktop/Dockerfile:24–35). The analysis did not take an inventory of transitive packages in a built image. Therefore the analysis claims no runtime finding about binaries that are really missing. In the OT code, `maim` replaces neither `scrot` nor Xtigervnc. If someone only installs the missing packages later, OT starts a **second** desktop. The Kasm preview on `DISPLAY=:1` and the OT image can then show different sessions (OT:open_terminal/desktop.py:168,376;
TP:internal/gateway/preview.go:21). A port rewrite does not solve the problem of two different desktops.

Recommendation: Investigate one OT-native desktop for each sandbox as the target. Do not rebuild the Kasm web client and the OT desktop in parallel for a long time. Replace Kasm only after the project has replaced view-only sharing or has deliberately given it up. Today, Kasm enforces separate write rights and read rights. OT on Linux passes incoming VNC bytes through unchanged (TP:image/desktop/start-desktop.sh:54–60;
OT:open_terminal/desktop.py:319–326).

## 4. Classification of our features

The statements below are architecture proposals. They are not approval to delete. The analysis rated the implementation in the current checkout. It did not rate each historical branch.

| Area | Can OT possibly replace it | Stays with termiplus |
|---|---|---|
| `feat/desktop-preview` | The own full-screen and desktop interaction. OT could take over the creation of screenshots in the future. | Overview tiles, owner check, offline behavior, 30-s cache (3 s while a new Desktop settles), size and format validation. The OT screenshot starts the Desktop. The present preview needs a running Desktop of the owner. TP:internal/gateway/preview.go:28–66,69–112; OT:open_terminal/desktop.py:403–416. |
| `console-ux` | The separate interactive Desktop and Browser client, when Open WebUI really covers these views. | Workspace and session selection, start and stop, port links, share management (since removed) and their dialogs. These functions exist in TP:internal/mcp/ui/app.js:95–139,155–184,272–283. An OT browser session is a tab session. It is not a sandbox lifecycle: OT:open_terminal/browser/router.py:173–197,246–250. |
| `workspace-tools` | The proposed own tool layer for screenshot, click, type and key. The generic browser accessibility control and image control are already in the OT API. TP:docs/workspace-tools.md:30–55; OT:open_terminal/desktop.py:525–561; browser/router.py:588–620,851–868. | CLI tools and app tools. Firefox-specific tests when necessary. Rules for owner, entitlements, consent and stop, and for untrusted image data and page data. Native APIs do not replace these rules. TP:docs/workspace-tools.md:32–70,243; internal/mcp/entitlements_test.go:61–96. |
| Platform | No own rebuild of tab rendering or image transport is necessary when the native relay is integrated. | Runtime isolation, tenant assignment, container and home lifecycle, egress, DNS and firewall, entitlements, the MCP control plane and revocable view-only sharing. TP:map/CLAUDE.md:25–29; internal/gateway/stream.go:14–37; internal/mcp/shares.go:138–157,181–204. |

## 5. Order and security impact

The priority is the complete native Open WebUI API for each user. Console polish and more MCP work tools follow only after this compatibility.

1. **Do this step first: record the versions and the actual Open WebUI relay contract.** The maintainers add the local Open WebUI 0.13 sources to the analysis. Then they document HTTP headers, first frames, prefixes, tabs and capability discovery as tests. The tests cover terminal, files, Git, events, app preview and both streaming families. Identity headers must come from the authenticated Open WebUI relay. They also compare the reference with the installed OT 0.14.0 code. **Security impact:** at first only tests and inventory. No auth bypass. Reason: the version gaps and relay gaps above.
2. **Correct discovery for each real image and feature profile.** Today the gateway shares one discovery answer (the spec) between all workspaces that have the same runtime. Do not do this any more. Build the discovery answer for each real image and feature profile. Add tests for terminal and Desktop with the same runtime and different capabilities. **Security impact:** do not start a Desktop session through discovery. Do not move the spec user into a user context. Starting point: TP:internal/gateway/gateway.go:227–253,318–344.
3. **Test an OT-native image in isolation.** Include the complete desktop dependencies, optionally Chromium, and one display instead of a parallel Kasm desktop and OT desktop. Add audio only when necessary. Test under Sysbox and gVisor, without extra host ports and without Docker exec. **Security impact:** the attack surface of packages and browser grows. Keep the Chromium sandbox on. Do not add capabilities, mounts or runtime exceptions. Do not use `--no-sandbox` as a silent workaround. Basis: OT:open_terminal/browser/chrome.py:248–277;
   TP:image/desktop/Dockerfile:24–35.
4. **Adapt the browser relay in a targeted way.** First prove the Open WebUI header flow. Then design a narrow adapter for capability HTTP and WS. The adapter binds owner, policy and chat. It gives the upstream the correct first frame. Do not switch off WS authentication globally. **Security impact:** a change of the auth boundary or routing boundary needs negative tests and explicit approval when it relaxes a rule. The tests are: cross-user, cross-chat, token replay, expiry, path and handshake. Do not log URL tokens. Basis: OT:open_terminal/browser/router.py:121–138;
   TP:internal/gateway/ws.go:64–104.
5. **Check egress and shares as gates.** The browser proxy and Chrome must work from the network of the sandbox of the user. Test public, LAN, host and metadata targets, redirects, WebSockets and offline DNS. OT validates the HTTP(S) URL and its credentials with `target_url`. But `target_url` does not check private target networks. Therefore never replace the firewall with the browser proxy. Check the existing entitlements against newly reachable paths. **Security impact:** no general browser network exceptions. Relax firewall, socket proxy or hardening only with a test of necessity and maintainer approval. Sources:
   OT:open_terminal/browser/rewrite.py:30–48; chrome.py:261–317;
   TP:deploy/firewall.sh:9–33; internal/mcp/entitlements_test.go:61–96.
6. **Migrate and remove only after parity.** Prove the same desktop image in the tab, in the screenshot and in the optional tile. Keep the preview limited and validated. Share viewers must receive no input, also through new action paths and VNC paths. Test revocation and stop. After that, replace the own interaction tools and, if necessary, Kasm. Keep the console and the MCP management.
   **Security impact:** an OT capability does not replace our time-limited, revocable view-only share. Give the browser no direct access to the container key or to the unprotected VNC socket. Sources:
   TP:internal/gateway/preview.go:28–112; stream.go:28–37;
   internal/mcp/shares.go:198–204; OT:open_terminal/desktop.py:319–326.

These steps are a work proposal. This analysis did not report any gate as passed. It changed no security boundary.
