---
type: process
status: verified
verified: 2026-12-22 (Open WebUI 0.14.3 source read; not live)
consumes: [../objects/identity/principal.md, ../objects/identity/identity-store.md]
produces: []
---

# Native app preview (legacy port forward removed)

Open WebUI 0.14 lists a machine's ports through Open Terminal `/ports`, but
refuses `/proxy/<port>/...` with 403: a local app opens only in the Browser tab,
whose Chrome runs inside the container (desktop image). The gateway routes to
the caller's policy/chat container, replaces the bearer and still forwards
`/proxy/<port>/...` to Open Terminal.

The custom MCP forward listener, gateway control forward routes, `fwd-auth`,
console port links and `open_port` tool are removed. They return no equivalent
legacy URL. There is no host-side arbitrary-port proxy. Native browser
capability WebSockets are handled by `internal/gateway/ws.go` with header bearer
authentication; generic app-port WebSocket parity is not claimed.

Source: `internal/gateway/gateway.go:proxyHTTP`,
`internal/gateway/ws.go:nativeBrowserSocket`, `internal/gateway/native_test.go`,
`internal/gateway/forward_test.go`, `deploy/docker-compose.desktop.yml`.
See [native migration](../../docs/native-integration.md).
