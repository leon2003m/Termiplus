---
type: process
status: verified
verified: 2026-11-07 (native integration; WS connection cap)
consumes: [../objects/workspaces/policy.md, ../objects/identity/service-keys.md]
produces: [../objects/workspaces/terminal-container.md, ../objects/workspaces/home-volume.md]
---

# request-to-terminal

An Open WebUI terminal request becomes a proxied call into that user's own container. The container is started or created on the way if needed.

## Input → Movement → Output

Open WebUI sends `/p/<policy>/<rest>` with the gateway API key, `X-User-Id` and (for chats) `X-Session-Id`. The gateway resolves the policy and the container name, makes sure the container exists, runs the current config and answers, then reverse-proxies the request. The output is the terminal's answer. The request reaches the container carrying that container's own key, and the caller's cookies and proxy token are stripped.

## Why this shape

Open WebUI thinks it talks to *one* Open Terminal. The gateway must therefore be a plain terminal from the outside (`/api/v1/` is 404 here) while fanning out per user inside. Every name is derived from the user id by hashing. If the container's owner label does not match, the gateway refuses to route rather than mix users. Paths are canonicalised *before* the policy split, so `..` cannot slip past the `/api/v1` deny.

## Steps

1. Reject encoded slashes and non-canonical paths: `internal/gateway/gateway.go:304-312` (ServeHTTP).
2. Admin and control APIs are tried first, each with its own key: `gateway.go:326-333` (serveAdmin, serveControl).
3. Split `/p/<policy>`, defaulting to `default`. An unknown policy is 404: `gateway.go:334-344` (splitPolicy).
4. Bearer check (a refusal is logged by `internal/denylog`), except for WebSockets, which authenticate in their first message (`ws.go:91`): `gateway.go:345-362` (isWebSocket, checkBearer), `:455` (checkBearer; it needs exactly one `Authorization` header).
5. Validate `X-User-Id` and `X-Session-Id`. Each may be sent at most once; a repeated one is 400 (`oneHeader`), so a proxy in front and the gateway cannot read different copies. Spec paths without `X-User-Id` use a shared spec user. `GET /openapi.json` always uses the spec user, also when the request names a user, because Open WebUI can cache the tool schema for all users: `gateway.go:364-416` (oneHeader), `duplicate_headers_test.go`, `TestOpenAPIAlwaysFromSpecContainer`.
6. `acquire` calls `ensure` and reserves the container for this request until it ends (HTTP and WebSocket), so neither the reaper nor an eviction takes it: `lifecycle.go:262` (acquire). `ensure`: name = `naming.Container` or `naming.Ephemeral`, lock per name. `ensure` runs the work detached from the request context, bounded by `startWait` plus `startHeadroom`: a client that disconnects mid-start returns at once, the start finishes, and the next request finds the workspace ready (a second request waits on the per-name lock and does not start twice; an abandoned ephemeral instance is recorded and reaped by the idle logic, `TestEnsureSurvivesClientCancel`). A cached instance whose recorded owner is not the requesting user is refused before anything is routed to it (hash collision or corrupted cache), then the fast path returns a ready instance: `internal/gateway/lifecycle.go:254-319` (ensure), `:337-343` (cached owner check).
7. Inspect. Refuse on an owner label mismatch. Recreate when the config hash differs, the container is on any network besides its policy's one (`networkOK`), an ephemeral sandbox is stopped, or a stopped persistent container's image moved: `lifecycle.go:320-395` (doEnsure), `:207` (networkOK).
8. `admit` (plans evictions and capacity under one lock, then deletes; `planRoom`), then `create` via [sockproxy-create](sockproxy-create.md), then start: `lifecycle.go:402-410` (admit, create), `:480` (admit), `:675` (create). If the policy's image is missing on the host, the error names it, and also a home whose quota does not fit: `images.go` (createError, unavailable). `watchImages` logs a missing image every time one disappears, checked once a minute.
9. Wait until ready, then record the instance: `lifecycle.go:437-456` (waitReady), `:766` (waitReady).
10. Proxy with `Authorization: Bearer <container key>`, removing `Cookie`, `X-Proxy-Token`, `X-Control-Key` and `X-Admin-Key` (`headers_test.go:TestProxyStripsServiceKeys`): `gateway.go:473-523` (proxyHTTP). A terminal `Location` header is confined to the terminal: its own `http://<addr>` becomes a path, a path gets the request's `/p/<policy>` prefix back (`policyPrefix`), any other host, `//x`, backslash or control-character form, or a repeated header is dropped (`gateway.go:535` (confineLocation), `:551` (policyPrefix), `:559` (terminalRedirect); `redirect_test.go:TestTerminalRedirectConfined`; `fuzz_test.go` fuzzes `terminalRedirect`, `splitPolicy` and the WebSocket first-frame reader, run by `make fuzz` and the Forgejo CI `fuzz` job; the MQTT packet reader and `config.ParseSize` have fuzz targets too). A proxied WebSocket counts against the per-container `maxProxiedConns` cap via `tryTouch` (like the preview/screen paths); the one past the cap is closed with 1013 so one user cannot pin the shared gateway with sockets: `ws.go:serveWebSocket`, `e2e_test.go:TestWebSocketConnectionCap`. Sockets that wait for their first frame are capped over all clients (`maxPendingWS`, 256; the next upgrade gets 503 before it is upgraded) and have a 10 s deadline (`wsAuthWait`): `export_limits_test.go:TestWebSocketPreAuthCap`. The HTTP proxy waits at most `terminalHeaderTimeout` (10 min) for a terminal's response headers; bodies stream without a limit (`upstream.go`, `TestTerminalTransportHasHeaderTimeout`).
11. Later the reaper stops idle persistent containers and removes idle ephemeral ones: `lifecycle.go:882` (reap). Every minute, before reaping, `checkNetworks` lists running managed containers from Docker and removes one that has gained a network its policy does not allow (`docker network connect`): `lifecycle.go:813` (checkNetworks), `:922` (runReaper).

## If you change this

- **Hits:** Open WebUI terminal connections (path layout, headers), `naming` (every existing container and volume name), the config hash (a change recreates every container on next use), `internal/gateway/e2e_test.go`, `test/integration/run.sh`
- **Does not hit:** the MCP server, except that `request_session` reaches `ensure` through the control API

## Surfaces

| Surface | Role |
|---|---|
| Open WebUI | caller |
| gateway | routes, creates, proxies |
| sockproxy | executes the Docker calls |
| Open Terminal in the container | answers |

## See

- Objects: [Policy](../objects/workspaces/policy.md), [Terminal container](../objects/workspaces/terminal-container.md), [Home volume](../objects/workspaces/home-volume.md), [Service keys](../objects/identity/service-keys.md)
- Source: `internal/gateway/gateway.go`, `internal/gateway/lifecycle.go`, `internal/gateway/ws.go`

## Native integration update (2026-11-04)

Native HTTP and Desktop/PTY/events/process sockets preserve user and chat. Optional first-frame chat_id must agree with an existing header. Browser view ws/stream/vnc instead use header bearer authentication, checked before provisioning. Discovery is shared only across equal runtime, image, egress and Desktop feature flags. Source: internal/gateway/gateway.go:specPolicies, internal/gateway/ws.go, internal/gateway/native_test.go.

`proxyHTTP` annotates successful GET `/openapi.json` responses with the native
Desktop action coordinate requirements (`native_schema.go`). This adds model
descriptions only, preserving endpoints, schemas' constraints, auth and request
validation. Non-schema, compressed and oversized bodies pass through unchanged.
The annotated operation is `POST /desktop/manage` (`manage_desktop`). The Action
schema is found through the `$ref` of its request body, inside the optional
`actions` array. Open Terminal names the component after its module because the
Browser also has an `Action`; the component names are a fallback, and the
operation description is edited even when no schema is found
(`desktopActionSchema`).
The first WebSocket frame is decoded with `UseNumber`, so numeric fields such
as `cursor` survive re-encoding (`ws.go:116`, `native_test.go:TestNativeFirstFrameKeepsLargeIntegers`).

Bound (2026-11-10): the body comes from a user-controllable container, so only
bodies up to `schemaLimit` (512 KiB) are decoded. Each upstream address
(`response.Request.URL.Host`) has its own refcounted slot, taken before the body
is read: one buffer per instance, waiters hold none, and a trickling instance
stalls only its own `/openapi.json`. An oversized body keeps only that instance
slot until its buffered prefix is replayed or the body is closed. The
gateway-wide `schemaSlot` admits one decode at a time and covers only the
CPU-bound decode of a fully buffered body, never network I/O. A waiter whose
request context ends returns an error, which the proxy ErrorHandler turns into
502. Worst measured live heap per decode at the limit is about 30 MiB.
Source: `internal/gateway/native_schema.go:describeDesktopActions`.

## Screen size in the model text (2026-12-25)

For a desktop instance of a real user, `proxyHTTP` also rewrites a successful
`GET /system` (`describeDesktopScreen`): it appends the screen size to `prompt`,
with the same size limit and slots as the schema. Other bodies pass through.
For a requested policy whose size users can choose (`desktop_size_choice`), the schema names no size,
also when the spec container of another policy answers.
