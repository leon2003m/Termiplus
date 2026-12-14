---
type: process
status: verified
verified: 2026-11-04 (native integration)
consumes: [../objects/workspaces/policy.md, ../objects/sandbox/sockproxy-rules.md]
produces: [../objects/workspaces/terminal-container.md, ../objects/workspaces/home-volume.md]
---

# sockproxy-create

The gateway's wish for a container is checked field by field and *rebuilt* by the sockproxy. Only that rebuilt body reaches the Docker socket.

## Input → Movement → Output

The gateway sends `POST /volumes/create` (persistent only) and `POST /containers/create?name=…` with labels, the image, runtime, limits, one home mount, env and DNS. The sockproxy checks the proxy token and the name pattern, strictly decodes the body (unknown fields are an error), validates each field against `Rules`, and writes a fresh body with hard-coded hardening. Docker creates exactly that container. Nothing the gateway sent passes through unread.

## Why this shape

The gateway is internet-facing (through Open WebUI) and parses user traffic. If it is ever taken over, it must still be unable to create a privileged container, bind-mount the host, pick another network or resolver, or mount another user's home. So the policy lives in a separate small process with no other job. That process allows a body only if it can be expressed in the allow-list, and it writes the security fields itself instead of trusting them. The gateway runs its own checks too (owner label on the volume) as defense in depth.

## Steps

1. Gateway builds the spec. For persistent policies it first checks the volume's owner label, then creates the volume: `internal/gateway/lifecycle.go:518-595` (create).
2. Sockproxy: token check (`X-Proxy-Token`), path normalization, then the route switch: `internal/sockproxy/proxy.go:97-120` (handle), `:517` (normalizePath).
3. `/volumes/create` → `ValidateVolume` (no driver options; size from `HOME_VOLUME_SIZE`): `proxy.go:164-168` (ValidateVolume), `validate.go:268` (ValidateVolume).
4. `/containers/create` → `ValidateCreate`: `proxy.go:148-153` (ValidateCreate), `internal/sockproxy/validate.go:139` (ValidateCreate).
   - name must be a container, ephemeral or helper name: `validate.go:141-143`
   - strict decode, then image, runtime, network, memory, CPU and pids limits: `validate.go:148-165`, `:296` (strictDecode)
   - DNS empty, or exactly `ALLOWED_DNS`: `validate.go:174-180`
   - ephemeral: no mounts. Persistent: one writable volume at `/home/user` whose name carries the same user hash. A helper mounts only its own home: `validate.go:183-206`
   - env ≤ 32 entries matching a pattern; labels sanitized, duplicate keys refused: `validate.go:208-216`, `:319` (sanitizeLabels)
   - then, for a terminal or helper, the proxy inspects the home volume and refuses the create unless it exists, is managed and uses the `local` driver, and for a terminal also has a quota no larger than `HOME_VOLUME_SIZE`, so Docker never auto-creates an unchecked home: `proxy.go:159` (checkHome), `:412` (checkHome)
5. Rebuild: `Privileged:false`, `MemorySwap=Memory`, restart `no`, `AutoRemove` for ephemerals, capped json-file logs, storage size: `validate.go:222-252`.
6. Later calls (`start`, `stop`, `json`, `archive`, `DELETE`) are allowed only on owned names: `proxy.go:213-292` (containerOp), `:294` (ownedName), `:375` (resolveOwned).

## If you change this

- **Hits:** every gateway create (a field the gateway adds is refused until `Rules` knows it), `internal/sockproxy/*_test.go`, `test/integration/validate.sh` V-checks. **Security boundary:** see [AGENTS.md](../../AGENTS.md); a change needs a test and a Security impact section.
- **Does not hit:** MCP, Open WebUI

## Surfaces

| Surface | Role |
|---|---|
| gateway | caller with `PROXY_TOKEN` |
| sockproxy | validator, the only socket holder |
| Docker daemon | executes |

## See

- Objects: [Sockproxy rules](../objects/sandbox/sockproxy-rules.md), [Terminal container](../objects/workspaces/terminal-container.md), [Home volume](../objects/workspaces/home-volume.md), [DNS forwarder](../objects/sandbox/dns-forwarder.md)
- Source: `internal/sockproxy/validate.go`, `internal/sockproxy/proxy.go`

## Native integration update (2026-11-04)

Native desktop flags replace old desktop-password env values within the existing allowlist. Container hardening and Docker endpoint permissions are unchanged. Source: internal/gateway/lifecycle.go and image/desktop/Dockerfile.
