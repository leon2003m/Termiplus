---
type: object
cluster: control-plane
universe: live
status: verified
verified: 2026-11-08 (MCP App panel)
entity: internal/mcp/server.go
---

# MCP tools and human dispatcher

The model-facing JSON-RPC surface is an explicit allowlist in
`internal/mcp/server.go:modelTool`. It permits workspace/session listing,
request/destroy/reset lifecycle, and snapshot list/create. `listTools` filters discovery; `callTool` independently rejects direct
calls to every excluded tool, including admin callers with a real wire confirmation.

Snapshot delete/restore are refused at this transport. Model confirmation is
removed for snapshot creation so it can never request implicit pruning. A full
backup store returns a capacity error; the human console handles pruning.

Network policy, entitlements, user/group, audit and departed management stay in
the internal dispatcher for human administration/background services. They are
not model tools. `get_desktop_size` and `set_desktop_size`
(`internal/mcp/desktop_size.go`) are console-only in the same way; they need the
entitlement of the workspace, and the set needs a confirmation.
`internal/mcp/ui.go` checks OIDC, roles and CSRF before `invoke`.
The provider console handles user/group membership. `invoke` retains ownership,
RBAC, confirmation and audit behavior for all authorized paths.

Request chain: Open WebUI -> `mcp-auth` (`cmd/mcpfront`, buffers the body and forwards it chunked; no auth) -> `mcp-oidc` (oauth2-proxy) -> `mcp`. The front removes a Content-Length race in oauth2-proxy that truncated responses (`writeBody` comment in `internal/mcp/server.go`).

`GatewayBackend` calls `/control/v1/` using the control key and the linked
Open WebUI id. Plugin confirmation is normal UX, not cryptographic authorization
against a client that already holds credentials. Native desktop/browser/files/
execution are supplied by the selected Open WebUI connection, not these tools.
MCP provisioning does not automatically attach a chat to a connection.

Tool errors reach the caller through `clientError` (`server.go`): a backend
answer (gateway detail, validation text) passes through, but a failure to reach
the gateway or Keycloak (`*url.Error`/`net.Error`) is logged and returned as
`errBackendUnavailable`, so internal URLs and addresses never reach a chat model
or the console. The audit log keeps the full error for admins
(`error_leak_test.go:TestToolErrorsHideInternalAddresses`).

MCP App: `internal/mcp/app.go` adds the read-only `open_workspaces` entry
tool (model + app visible, `structuredContent`) and serves the embedded panel
`internal/mcp/app/workspaces.html` via `resources/list|read` (authenticated).
Open WebUI 0.13.5 and 0.14.3 drop the panel `_meta` and mask the -32010 refusal as
"MCP app request failed". The confirmed panel actions then fail closed. After
such a failure the panel shows the error and marks its one "Open console"
button in the header (`workspaces.html`, `consoleURL` from `console_url`). The
human confirms in the console. Confirmation never goes into the tool arguments.
The console routes `sessions/<id>/reset` and `sessions/<id>/wipe-home`
(`internal/mcp/ui.go`) run the tool with `_confirmed`. They pass the same-origin and CSRF check of `ui.api`.
`toolMeta` marks the seven management tools `visibility:["app"]` in
`tools/list` only; `callTool`/`invoke` gates are unchanged, so app-only is UX,
not authorization. The overview carries `console_url` (`uiBase + "/ui/"`, absent without a console base) so the panel can open the console for restores. The panel never calls `request_session`. JSON-RPC
notifications get HTTP 202 with no body.

The panel action tools (`destroy_session`, `reset_workspace`,
`manage_snapshots` create) return the freshly
rebuilt panel state plus a human `note` via `app.go:panelResult` (built on
`app.go:overview`), so the panel re-renders from the action's own response in
one `tools/call` — no second `open_workspaces` refresh, which halves a host's
per-call approval prompts. The merge keeps each tool's original result fields
for model-only hosts, so the change is additive and the
gates and confirmation rule are untouched. `cmd/mcp` under `MCP_STUB_BACKEND=1`
uses `NewStubDevBackend`+`ConfigureStubServer` (in-memory snapshots) so
every panel control works in the dev preview; the gateway path is unchanged.
Browser-level validation: `test/mcp-app/` drives the panel in headless chromium
through a host harness mirroring Open WebUI's AppBridge.

Factory reset: `wipe_home` (`internal/mcp/homes.go`, tool; `GatewayBackend.WipeHome`
-> `POST /control/v1/sessions/<id>/wipe-home`, `internal/gateway/control.go`)
is a destructive, app-visible tool that always requires a wire confirmation (plugin header or panel `_meta`)
(same gate as `destroy_session`). It is distinct from `reset_workspace`, which
keeps the home. `gateway.wipeHome` (`internal/gateway/userhomes.go`) is
fail-closed and ordered (at the backup limit the control API answers 409, and
`app.js:wipeHome` says so before it asks): (0) known prerequisites are checked before anything
is stopped (`Config.AllowHomeRemove`, the gateway's copy of `ALLOW_HOME_REMOVE`, else `errHomeRemoveOff` -> 403 "factory reset is disabled"; backups configured, home exists, snapshot limit not reached via
`backupStore.wouldPrune`); (1) mandatory `g.snapshot(..., prune="")` of the
home; any error (backups not configured, snapshot limit reached, no home)
aborts and nothing is removed; (2) `manager.removeHomeLocked` under the same locks as the snapshot (the already-allowed
home-remove, `ALLOW_HOME_REMOVE=1`; sockproxy is not widened; a proxy 403 despite the gateway flag becomes `errHomeRemoveDenied`, the snapshot is kept; the MCP server's `WithHomeRemove` makes the panel hide the action via `home_remove` in the panel state); (3) `ensure`
starts a fresh container on a new empty volume. Only persistent workspaces
qualify (temporary ones: `errNotPersistent`). `lockHomeTracked`
(`internal/gateway/homes.go`) stops the home's containers and reports which were
running; if the snapshot or the removal then fails, `restartPolicies` starts
them again, so a refused wipe does not leave workspaces stopped. The result carries the snapshot
id in the panel note and `snapshot` field. The console route
`POST /ui/api/sessions/<id>/wipe-home` (`internal/mcp/ui.go`) runs `wipe_home`
as confirmed. It returns 404 when `WithHomeRemove` is off. `GET /ui/api/me`
reports `home_remove`, and `internal/mcp/ui/app.js` shows "Wipe home" for
persistent sessions only. Tests:
`internal/mcp/ui_test.go:TestUIWipeHome`, `TestPanelConsoleFallback`,
`internal/gateway/mcp_homes_e2e_test.go:TestMCPWipeHome*`,
`internal/mcp/app_test.go:TestWipeHomeIsAppOnlyAndNeedsConfirmation`.

Source: `internal/mcp/server.go:callTool`, `internal/mcp/server.go:invoke`,
`internal/mcp/homes.go`, `internal/mcp/gateway_backend.go`,
`integrations/openwebui/termiplus_workspaces.py`,
`integrations/openwebui/update_tool.py` (updates it in a running Open WebUI),
`internal/mcp/server_test.go:TestModelCannotInvokeConsoleToolsEvenAsAdmin`,
`internal/mcp/app_test.go`.
Destructive home and departed-user tools: `internal/mcp/homes_test.go`, `internal/mcp/departed_test.go`, `internal/mcp/departed_return_test.go`.

See [tool call](../../processes/mcp-tool-call.md).

Console admin routes, body limits, the same-origin check and downloads have
tests in `internal/mcp/ui_admin_test.go:TestUIAdmin*` and `TestUIDownload*`.

Console modal scroll locking and consistent heading/preview/action card layout
are in `internal/mcp/ui/app.js:ask` and `loadSessions`; failed desktop previews
keep the size of an image preview. A desktop younger than 25 s shows "Starting…"
(`refreshPreviews`, `PREVIEW_READY_MS`), because its taskbar is not painted yet.
For its first 2 minutes the gateway keeps a frame for 3 s, not 30 s
(`internal/gateway/preview.go:previewTTL`), so an early black frame does not stay.
Action results show in the sticky `#status` line (`done`, `status`), and
confirmation titles and danger styling come from `confirmAction` options.
Both UIs format dates as `YYYY-MM-DD HH:MM` (`fmtDate`). Styles are in `ui/app.css`.

The gateway, directory, home and preview clients have unit tests. The tests check
method, path escaping, identity headers, body, and that errors hide backend
addresses (`internal/mcp/backend_clients_test.go`, `homes_client_test.go`,
`directory_users_test.go`).
