---
type: object
cluster: sandbox
universe: live
status: verified
verified: 2026-10-19 @ a35e601
entity: internal/netpolicy/netpolicy.go
---

# Network policy

The admin-set DNS entries and internal egress allowances for terminals. In code: `netpolicy.Policy` (`dns_entries`, `egress_allow`). It is **not** a terminal [Policy](../workspaces/policy.md).

## Why this shape

The default is fixed in code: public egress allowed, internal destinations denied. Admins need narrow exceptions ("this one internal Git server on 443") without editing the firewall. The rule is enforced in Go, not in the shell script: a fixed deny-list (loopback, link-local including the metadata address, CGNAT, special-use ranges such as multicast and reserved, the sandbox and offline subnets) can never be opened, whatever the admin enters. The firewall re-checks it anyway.

## Shape

- `DNSEntry` (hostname → address) and `EgressRule` (CIDR, port, proto).
- `Validate` → `Validated`, which renders `DnsmasqHosts()` for the forwarder and `EgressRules()` (lines of `CIDR PORT PROTO`) for the firewall.
- `Store.Put` validates, then writes policy, hosts and egress files atomically. A rejected policy changes nothing on disk.
- Files (netpolicy overlay): `NETPOLICY_FILE`, `NETPOLICY_DNSMASQ_FILE`, `NETPOLICY_EGRESS_FILE` under `deploy/netpolicy/`.

Citations: `internal/netpolicy/netpolicy.go:1-11` (rule), `:43` (Policy), `:50-67` (denyList), `:72` (Validate), `internal/netpolicy/render.go:18`, `:41`, `internal/netpolicy/store.go:86` (Put), `:147` (writeFilesAtomic), `internal/gateway/admin.go:65` (putNetPolicy), `deploy/docker-compose.netpolicy.yml:55-59`

## Atomic write tests

`internal/netpolicy/rollback_test.go` tests `writeFilesAtomic`. The cases are: success (mode 0644, no temp files), three staging failures (no target changes), rollback after a failed second or third rename, removal of new files, incomplete rollback, and a failed `Store.Put` (files and `s.current` stay the same). The test seam is `var rename = os.Rename` in `store.go`. Do not use it in production code.

## Connected to

- **owns:** `deploy/netpolicy/{policy.json,egress.rules,hosts/managed}`
- **owned-by:** the gateway (`/admin/netpolicy`, admin key)
- **joins:** [Firewall chain](firewall-chain.md) (reads `egress.rules`), [DNS forwarder](dns-forwarder.md) (reads the hosts dir), [MCP tools](../control-plane/mcp-tools.md) (`get_network_policy`, `set_network_policy`)
- **looks-like-but-is-not:** a terminal Policy, and [Entitlements](../identity/entitlements.md)

## If you change this

- **Hits:** the deny-list is a security boundary (see [AGENTS.md](../../../AGENTS.md)); the `egress.rules` format is parsed again by `deploy/firewall.sh:70`; `test/integration/validate.sh`
- **Does not hit:** sockproxy, container naming

## Surfaces

| Surface | Role |
|---|---|
| admin via MCP or console | writes |
| gateway | validates and renders |
| firewall.sh, dnsmasq | read the rendered files |

## See

- Source: `internal/netpolicy/`
- Tests: `internal/netpolicy/security_test.go` (injection rows, rendered-line grammar, deny-list DNS targets), `fuzz_test.go` (`FuzzValidate`: accepted entries stay out of the deny-list and render as one record per line; run by `make fuzz` and the Forgejo CI `fuzz` job)
- Process: [netpolicy-apply](../../processes/netpolicy-apply.md)
