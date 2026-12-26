---
type: object
cluster: sandbox
universe: live
status: verified
verified: 2026-10-19 @ a35e601
entity: internal/sockproxy/validate.go
---

# Sockproxy rules

The complete policy the Docker socket proxy enforces. Anything not expressible here cannot be requested. In code: `sockproxy.Rules`, plus the endpoint switch in `proxy.go`.

## Why this shape

Whoever can create containers on Docker is root on the host. So the gateway gets no socket. It talks to a proxy that allows a handful of endpoints and **rebuilds** every create body from validated fields (it never forwards the client's JSON). A bug or compromise in the gateway is then bounded by these rules: an allowed image, runtime and network, limits under the caps, exactly one home mount that belongs to the same user, no privileges, and no host mounts.

## Shape

- Rules: `Image`, `ExtraImages`, `Runtimes` (`ALLOWED_RUNTIMES`, e.g. runsc and sysbox-runc; `cmd/sockproxy/main.go` `sandboxRuntime` refuses every other name unless `ALLOW_RUNC_INSECURE=1`), `Network`, `OfflineNetwork` (`OFFLINE_NETWORK`: the one other network allowed, for offline policies; Dns is refused there), `MaxMemory`, `MaxNanoCPUs`, `MaxPids`, `AllowedDNS` (exactly the forwarder, or no DNS at all), `HomeVolumeSize`, `RootfsSize`.
- Endpoints: `_ping` and `version`; list (managed containers only); create; volume create, inspect and delete (delete only with `AllowHomeRemove`); image inspect (allowed images, ID only); and per-container ops, including `GET` and `PUT /containers/<helper>/archive?path=/home/user` (below). Container references are resolved to a managed container with a terminal name first, then forwarded by full ID. Everything else: "endpoint not allowed".
- Create: the name must match a terminal, ephemeral or archive pattern. Ephemeral containers get no mounts. Others get exactly one writable volume at `/home/user` with the same user hash. Env and labels go through an allowlist. Before a non-ephemeral create is forwarded, the proxy inspects that home volume itself: it must exist, carry the managed label, use the `local` driver, have no driver option but `size`, and, for a terminal with `HomeVolumeSize` set, a quota no larger than it (the archive helper is exempt so an unbounded legacy home can still be exported). Otherwise Docker would create a missing volume on its own, unlabelled and without a quota. A mutex holds the check and the create together against a volume delete. Output: `Privileged:false`, `MemorySwap=Memory`, `RestartPolicy:no`, `AutoRemove` for ephemeral, capped json-file logs.
- Archive: `GET` and `PUT /containers/<helper>/archive` are allowed only on an archive helper and only with `path=/home/user` and no other query. `GET` is streamed back unchanged. A `PUT` body goes through `filterHomeTar` first, which passes only regular files, directories, symlinks and hard links with clean relative names, drops extended attributes and setuid/setgid bits, and ends the stream with a denial on the first refused entry or if the end marker is missing. Helpers are never started.
- Volume create: no driver options (`o=bind` would be a host mount); terminal volume names only.
- The proxy runs as uid 65534 with only the docker group (`deploy/docker-compose.yml:26`).

Citations: `internal/sockproxy/validate.go:17` (Rules), `:139` (ValidateCreate), `:219-246` (rebuilt body), `:268` (ValidateVolume), `:296` (strictDecode), `:319` (sanitizeLabels), `internal/sockproxy/proxy.go:98` (token), `:97-212` (handle, endpoint switch), `:213` (containerOp), `:294` (ownedName), `:375` (resolveOwned), `:412` (checkHome), `:229-233` (archive endpoint), `:282-287` (archive forward), `internal/sockproxy/archive.go:24` (filterHomeTar)

## Connected to

- **owns:** the only Docker socket mount
- **owned-by:** the `sockproxy` service; configured by env in `deploy/docker-compose.yml`
- **joins:** [Terminal container](../workspaces/terminal-container.md), [Home volume](../workspaces/home-volume.md), [Archive helper](../workspaces/archive-helper.md), [Policy](../workspaces/policy.md) (limits must fit), [DNS forwarder](dns-forwarder.md) (`ALLOWED_DNS`)
- **looks-like-but-is-not:** the [firewall](firewall-chain.md). The sockproxy controls *what is created*; the firewall controls *what it can reach*.

## If you change this

- **Hits:** the security boundary. Per [AGENTS.md](../../../AGENTS.md), any loosening needs a test, a Security impact section and maintainer approval. Also `internal/sockproxy/*_test.go` and the gateway's create body (`lifecycle.go:675`).
- **Does not hit:** MCP, the plugin

## Surfaces

| Surface | Role |
|---|---|
| gateway | the only client (`X-Proxy-Token`) |
| Docker daemon | behind it |

## See

- Source: `internal/sockproxy/`, `cmd/sockproxy/main.go`
- Tests: `internal/sockproxy/proxy_test.go` (end to end against a fake dockerd: deny-by-default, rebuilt bodies, owner resolution by ID, narrow reads), `security_test.go` (forced/refused create fields, `FuzzFilterHomeTar`), `fuzz_test.go` (`FuzzValidateCreate`: an accepted body keeps the forced hardening fields and only the user's own home mount; `FuzzValidateVolume`: no driver option but the size quota). `make fuzz` and the Forgejo CI `fuzz` job run them
- Process: [sockproxy-create](../../processes/sockproxy-create.md)
- Startup tests: `cmd/sockproxy/main_test.go` (fail-closed startup refusals, run in a child process)
