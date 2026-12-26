---
type: process
status: verified
verified: 2026-11-04 (native integration)
consumes: [../objects/identity/principal.md, ../objects/identity/entitlements.md, ../objects/control-plane/mcp-tools.md]
produces: [../objects/control-plane/audit-log.md]
---

# mcp-tool-call

A tool call from the chat model reaches the gateway only after sign-in, an identity binding, a role/entitlement gate and, for destructive tools, a human "yes".

## Input → Movement → Output

The Open WebUI plugin forwards the model's call with the user's OAuth token, plus the plugin key and the Open WebUI user id. oauth2-proxy verifies the token and sets the identity headers. The MCP server binds subject to user id, gates, asks for confirmation if needed, runs the handler against the gateway control API, and audits the outcome. The model gets a JSON text result, or an error that says why.

## Why this shape

The model decides *what* to call, so nothing on the model's side may decide *whether* it runs. Token checks are done by oauth2-proxy, not hand-written code. The Open WebUI id is taken from the plugin only together with its key, and only once per subject (see [IdentityStore](../objects/identity/identity-store.md)). Confirmation is a round-trip that never travels in tool arguments, because the model writes those: `callTool` strips every `_`-prefixed argument. The server refuses with `codeConfirmRequired`; the plugin shows a modal and re-calls with exactly one `X-Termiplus-Confirmed: 1` header only after a human clicks yes. The MCP App panel instead sends `params._meta["io.termiplus/confirmed"]: true` on a destructive button's second click. A native connection with neither gets `codeConfirmRequired` on gated tools; never configure a static confirm header on one.

## Steps

1. Plugin: bearer token, plugin key and user headers. Model-supplied `_` arguments are stripped: `integrations/openwebui/termiplus_workspaces.py:187`.
2. `mcpfront` (`mcp-auth`) reads the whole body (at most 1 MiB) and forwards it chunked, with no auth and no header changes (responses have no total time limit, but each write to the client must finish within `writeIdle`, 2 min): `cmd/mcpfront/main.go:newHandler`, `deploy/docker-compose.mcp.yml:57`. oauth2-proxy (`mcp-oidc`) checks the token and sets `X-Forwarded-User`/`-Groups`: `deploy/docker-compose.mcp.yml:84`. The front exists because a Content-Length POST can race in oauth2-proxy's transport and cut the response (see the comment at `writeBody`, `internal/mcp/server.go`).
3. `ServeHTTP`: POST only, body ≤ 1 MiB, JSON-RPC 2.0, dispatch: `internal/mcp/server.go:279` (ServeHTTP).
4. `callTool`: `Authenticate` builds the [Principal](../objects/identity/principal.md); `ids.Record` binds subject → user id and fails closed on a conflict. Both refusals write a rate-limited `DENY` line (`internal/denylog`), before and apart from the tool audit: `server.go:376-396` (callTool, Record), `internal/mcp/auth.go:49` (Authenticate). It then strips every `_` argument (`server.go:410`) and sets `_confirmed` only from the wire (`server.go:414-415`, `wireConfirmed` at `:451`).
5. `invoke`: the tool's gate checks role and entitlement (refusal is audited `denied`): `server.go:471` (invoke).
6. Confirmation: static (`destructive`) or per-argument (`confirmIf`). Without a wire confirmation, `codeConfirmRequired` is returned and nothing is audited: `server.go:482-494` (confirmIf, codeConfirmRequired).
7. Plugin shows the modal and re-calls with the header on yes: `termiplus_workspaces.py:219-233` (_confirm).
8. Handler → `GatewayBackend.do` → `/control/v1/...` with `X-Control-Key` and `X-User-Id`: `internal/mcp/gateway_backend.go:181` (do).
9. Audit `ok` or `error`, then a text result: `server.go:501`, `internal/mcp/audit.go:208` (audit).

## If you change this

- **Hits:** the plugin and panel (error codes, the confirm header / `_meta` contract), the console (same `invoke`), [Audit log](../objects/control-plane/audit-log.md) entries, `internal/mcp/server_test.go`, `integrations/openwebui/test_termiplus_workspaces.py`, `test/integration/alpha-e2e.sh`. Auth headers are a security boundary: see [AGENTS.md](../../AGENTS.md).
- **Does not hit:** the plain terminal path ([request-to-terminal](request-to-terminal.md))

## Surfaces

| Surface | Role |
|---|---|
| chat model | picks the tool |
| user | confirms in the modal |
| plugin | forwards, strips, confirms |
| oauth2-proxy | verifies the token |
| MCP server | binds, gates, audits |
| gateway control API | acts |

## See

- Objects: [MCP tools](../objects/control-plane/mcp-tools.md), [Principal](../objects/identity/principal.md), [Entitlements](../objects/identity/entitlements.md), [Service keys](../objects/identity/service-keys.md)
- Source: `internal/mcp/server.go`, `integrations/openwebui/termiplus_workspaces.py`

## Native integration update (2026-11-04)

The external tools/list and tools/call paths now enforce modelTool independently of admin roles. Only the human console invokes administrative handlers. Snapshot model calls allow list/create and strip pruning confirmation. Source: internal/mcp/server.go:callTool and internal/mcp/ui.go.
