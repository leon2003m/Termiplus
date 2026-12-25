---
type: object
cluster: identity
universe: live
status: verified
verified: 2026-11-04 (native integration)
entity: internal/mcp/mcp.go
---

# Principal

The caller of an MCP tool, the console or a desktop link: a user id plus roles (Keycloak groups). In code: `mcp.Principal`.

## Why this shape

termiplus never verifies tokens itself. oauth2-proxy does that and forwards the subject and groups as headers, and the MCP server trusts them only because it can be reached through that proxy alone. With the plugin key set, `UserID` is the **Open WebUI user id**, not the OIDC subject, so MCP sessions share homes with that user's Open WebUI terminals.

## Shape

- `UserID`: the key every container, volume and archive name is hashed from. It is passed to the gateway as `X-User-Id`.
- `Roles`: group names. `termiplus-persist` (RolePersist) is needed to *request* a persistent session. `termiplus-admin` (RoleAdmin) is needed for the admin tools. With `MCP_PERSIST_ROLES` / `MCP_ADMIN_ROLES` set, a [RoleMap](../../../internal/mcp/roles.go) normalises the forwarded groups (`/name`, `role:name`) and adds the two roles when a listed group is present; the authenticator applies it (`Server.identity` for the console), so every role and entitlement check sees the mapped list.
- `Subject`: the OIDC subject when `UserID` came from the plugin. It is recorded in the [IdentityStore](identity-store.md).
- Headers: `X-Forwarded-User` / `X-Forwarded-Groups` from the proxy, and `X-Termiplus-Owui-Key` / `X-Termiplus-Owui-User` from the plugin. The MCP listener (`MCP_TRUSTED_PEER`, default `mcp-oidc`) and the console listener (`UI_TRUSTED_PEER`) each answer only connections from their own proxy's address ([PeerFilter](../../../internal/mcp/peer.go)), so another container on the same network cannot forge them; every other peer gets 401. The one exception is `GET /readyz` from loopback on the MCP listener, which answers the container healthcheck with `ok` or a reason, without any identity ([Readiness](../../../internal/mcp/health.go)): the peer names resolve and the gateway answers `/healthz`.

Citations: `internal/mcp/mcp.go:22` (Principal), `internal/mcp/mcp.go:108-109` (RolePersist, RoleAdmin), `internal/mcp/auth.go:13-23` (headers), `internal/mcp/auth.go:49` (Authenticate), `internal/mcp/roles.go:20` (RoleMap), `internal/mcp/server.go:69-83` (WithRoles, identity), `cmd/mcp/main.go:47-55` (MCP_PERSIST_ROLES, MCP_ADMIN_ROLES), `internal/mcp/server.go:609` (persist check, RolePersist), `internal/mcp/server.go:747` (adminOnly)

## Connected to

- **owns:** nothing stored. It exists per request.
- **owned-by:** the authenticator chosen by `MCP_AUTH` (`proxy`, or `dev` = leftover StaticAuthenticator) in `cmd/mcp/main.go:49`
- **joins:** [Entitlements](entitlements.md) (which workspaces), [IdentityStore](identity-store.md) (subject ↔ Open WebUI id), [Terminal container](../workspaces/terminal-container.md) (names hash the user id)
- **looks-like-but-is-not:** the gateway's `X-User-Id`. The gateway trusts whoever holds the gateway or control key to name the user, and has no notion of roles.

## If you change this

- **Hits:** every name in `internal/naming/naming.go` (the user hash), [Entitlements](entitlements.md), the plugin headers in `integrations/openwebui/termiplus_workspaces.py`, the Keycloak group names in `deploy/keycloak/realm-termiplus.json.tmpl`
- **Does not hit:** sockproxy, firewall, netpolicy

## Surfaces

| Surface | Role |
|---|---|
| oauth2-proxy | writes the identity headers |
| Open WebUI plugin | names the Open WebUI user, with the plugin key |
| MCP tools and console listener | read |

## See

- Source: `internal/mcp/auth.go`, `internal/mcp/mcp.go`
- Tests: `internal/mcp/security_test.go` (`TestUIForgedIdentityNeverReachesGateway`: forged headers, query and body fields never change the console user sent to the gateway; `TestProxyIdentityHeaderLookalikes`: underscore look-alike headers and literal role names grant nothing)
- Rule: [../../../AGENTS.md](../../../AGENTS.md). Auth code is never hand-rolled; use oauth2-proxy.

## Native integration update (2026-11-04)

MCP administrative actions are unavailable to models even with RoleAdmin. Native interactive Desktop/Browser authenticates through Open WebUI. Source: internal/mcp/server.go.
