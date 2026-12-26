---
type: object
cluster: workspaces
universe: live
status: verified
verified: 2026-11-04 (native integration)
entity: internal/gateway/lifecycle.go
---

# Policy (workspace)

One kind of terminal environment, reached at `/p/<name>/`. The MCP tools, the plugin and the console call it a **workspace**. In code: `gateway.Policy`, loaded from `policies.json`.

## Why this shape

Open WebUI only knows "a terminal connection with a URL". Putting runtime, limits, storage mode and image behind a URL prefix lets an admin offer several terminals (gVisor, sysbox, desktop, ephemeral scratch) with no change in Open WebUI beyond adding a connection. Every field except `label` and `description` ends up in the container's config hash, so editing a policy recreates its containers on their next request.

## Shape

- `runtime` (`runsc` | `sysbox-runc`, must be in the sockproxy's `ALLOWED_RUNTIMES`), `memory_mb`, `cpus`, `pids`
- `storage`: `persistent` (default: one container per user plus a home volume) | `ephemeral` (one container per chat, no volume, deleted when idle)
- `home`: groups policies that share one home volume (default: the policy name; ignored for ephemeral)
- `idle_timeout`, `max_per_user` (ephemeral cap, default 3; the least recently used idle sandbox is evicted)
- `desktop`: native Open Terminal Desktop/Browser with XFCE (needs the desktop image)
- `desktop_size`: desktop screen in pixels; the shipped policies use 1920x1080, without the field it is 1280x800, see [native Desktop](../../processes/desktop-stream.md)
- `locale` (`LANG`), and for desktops `keyboard` (XKB layout) and `record` (screen recording into `~/recordings`). Validated in `gateway.New`, passed as `OPEN_TERMINAL_LOCALE/KEYBOARD/RECORD`; see [Agent manifest](agent-manifest.md) and [docs/agents.md](../../../docs/agents.md).
- `label`, `description`: display name and one-line help shown by the console and `list_workspaces` (at most 60 and 300 bytes, printable, checked at start). Not hashed.
- `image`: another image built on the terminal image. It must be in the sockproxy's `EXTRA_IMAGES`.
- `egress`: `internet` (default) | `offline`. Offline terminals join `OFFLINE_NETWORK` (ot-offline, internal-only) with no resolver; without that network the gateway refuses to start. A container found on the wrong network is recreated (`manager.networkFor`, adoption check in `ensure`).
- Name: `[a-z0-9]{1,24}` (`internal/naming/naming.go:41`)

Citations: `internal/gateway/lifecycle.go:25-78` (Policy, localeRe, keyboardRe), `internal/gateway/lifecycle.go:228-252` (configHash), `internal/gateway/gateway.go:269` (specPolicies), `cmd/gateway/main.go:34-37` (POLICIES_FILE), `deploy/policies.json`

## Connected to

- **owns:** nothing at runtime. It is a template for [Terminal containers](terminal-container.md).
- **owned-by:** the operator's `policies.json` (mounted read-only into the gateway, `deploy/docker-compose.yml:67,76`)
- **joins:** [Entitlements](../identity/entitlements.md) (by name), [Home volume](home-volume.md) (via `home`), [sockproxy rules](../sandbox/sockproxy-rules.md) (runtimes, images, limits must fit)
- **looks-like-but-is-not:** `netpolicy.Policy` ([Network policy](../sandbox/network-policy.md))

## If you change this

- **Hits:** `egress` also picks the network (sockproxy `OfflineNetwork`, firewall offline rules); (except for `label`/`description`) the config hash, so every container of that policy is recreated; sockproxy limits (a policy above `MAX_MEMORY` and the like is refused at create); Open WebUI connection URLs (outside the repo); entitlements keyed by the name
- **Does not hit:** home contents (renaming `home` points at a *different* volume, the old one stays)

## Surfaces

| Surface | Role |
|---|---|
| operator | writes `policies.json` |
| gateway | reads at startup |
| MCP `list_workspaces`, console | read via `/control/v1/workspaces` |

## See

- Source: `internal/gateway/lifecycle.go`, `deploy/policies.json`
- The live host keeps a local uncommitted edit of `deploy/policies.json`; see [effects](../../effects/CONTEXT.md).

## Native integration update (2026-11-04)

Desktop now enables native OPEN_TERMINAL_ENABLE_DESKTOP and OPEN_TERMINAL_ENABLE_BROWSER. Plain policies explicitly disable both. Discovery separates runtime, image, egress and feature flags; no added Docker capability, endpoint, mount or network. Source: internal/gateway/lifecycle.go and gateway.go:specPolicies.

## Desktop defaults (2026-11-04)

`deploy/policies.json` now ships only `default` and `scratch`, both Sysbox with
desktop/browser enabled. The original `default` home group stays unchanged;
legacy `desk`/`sysbox` share that home and are retired from the shipped picker.
Custom policies may still disable capabilities explicitly. Resource limits are
unchanged from the original default/scratch policies.

## Desktop size per user (2026-12-25)

`desktop_size` is the default. For a persistent desktop with
`desktop_size_choice: true` (off by default; on in the shipped `default` policy)
and `BACKUP_DIR` set, a
user's choice replaces it in `manager.userPolicy` (`internal/gateway/user_size.go`),
which `ensureLocked` applies before the config hash. The field itself is not
hashed; while it is off, stored choices are ignored. `New` refuses it without
`desktop` or on an ephemeral policy. `setDesktopSize` holds the container's name
lock from the decision to the end of the restart, and `manager.remove` checks the
container under that lock, so a removal or archive waits and is not undone. Without a choice the hash is
unchanged. Temporary desktops and the spec user never use a choice. Store:
`desktopSizeStore` (`internal/gateway/desktop_sizes.go`), file
`<BACKUP_DIR>/settings/desktop-sizes.json`, mode 0600, at most 4096 entries and
1 MiB; a damaged file is logged, ignored and never overwritten. Control API:
`serveDesktopSize` on `workspaces/<ws>/desktop-size`. `user/archive` removes the
entries; if that fails it answers 502 (with `homes`), and the departed-user
cleanup retries. Console tools: `internal/mcp/desktop_size.go`, not model tools.
Tests: `internal/gateway/user_size_test.go`, `internal/mcp/desktop_size_test.go`.
