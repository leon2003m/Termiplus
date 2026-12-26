---
type: object
cluster: sandbox
universe: live
status: verified
verified: 2026-12-14 @ working tree (boot guard)
entity: deploy/firewall.sh
---

# Firewall chain

Host iptables and ebtables rules that decide what a terminal on `ot-sandbox` (172.30.0.0/24) can reach: chain `TERMIPLUS` in `DOCKER-USER`, chain `TERMIPLUS-IN` in `INPUT`, and the ebtables anti-spoof chains `TERMIPLUS-AS` (filter `FORWARD`, MAC pin) and `TERMIPLUS-PORT` (nat `PREROUTING`, bridge-port pin). It also locks every terminal's bridge port to the MAC Docker gave that container. Bridge-scoped `TERMIPLUS-IP-S{A,B}` / `TERMIPLUS-IP-O{A,B}` nat PREROUTING source guards bind all containers to their Docker port/MAC/IPv4 tuples; ARP checks sender IP and MAC. Unknown ports and other EtherTypes drop before bridge learning. Empty guards are installed for both bridge names even when a bridge does not yet exist. Before Docker starts at boot, chain `TERMIPLUS-BOOT` (first in `FORWARD`, `DOCKER-USER` and `INPUT`, IPv4 and IPv6) drops all traffic from both subnets and bridges until a full apply has committed.

## Why this shape

A terminal has root inside its sandbox. So isolation cannot depend on anything inside the container:

- Only the gateway (.2) may open connections to terminals, and that allow is pinned to the gateway's real MAC and to its own bridge port (veth), so a terminal cannot spoof its IP, not even by forging the gateway's MAC as well. The port pin runs in nat `PREROUTING`, before the bridge learns MACs, so forged frames cannot redirect the gateway's traffic either. The forwarder (.3) and the offline gateway (172.30.1.2) get the same pins. A pin or allow exists only if the holder of the address is an administrator-created Compose service (`service_owned` label check: `gateway`, `dns-forwarder`); a workspace on that address gets nothing. The fixed deny-list also covers `0.0.0.0/8`, `192.0.0.0/24`, `198.18.0.0/15`, `224.0.0.0/4` and `240.0.0.0/4`. Discovery matches host-side `link-netnsid` to the kernel `NETNSID` reported by `lsns` for Docker's PID; it does not read links inside a workspace or trust the bridge's learned MAC table.
- Terminal ports on both bridges run with MAC learning, unknown unicast and multicast flooding off and `locked on`, plus a static FDB entry for the container's Docker-assigned MAC. A terminal that forges another terminal's MAC can neither move it to its own port nor send with it, so it never gets the gateway's replies (with the other terminal's API key). The MAC comes from `docker network inspect`, the port from host namespace matching; ambiguous mappings get no entry. Needs Linux and iproute2 ≥ 6.2, plus `lsns` with `NETNSID` output.
- MAC port locks alone do not prevent own-MAC/victim-IP ARP poisoning. Source guards enforce both identities, including on existing locked ports. New generations are built detached and attached before old jumps are removed; overlapping generations intersect, so interrupted swaps remain closed. Docker discovery failure removes allowances rather than trusting a stale FDB entry.
- Terminal ↔ terminal traffic is dropped twice: here, and by Docker's `enable_icc:false`.
- A fixed deny-list is dropped before any admin allow can match. Private ranges are dropped unless an admin rule returned first. Public egress falls through.
- There is deliberately **no global ESTABLISHED,RELATED accept**. That would bypass policy for long-lived connections on every Docker network. Reply rules are scoped to the gateway and forwarder DNS.
- INPUT from the bridge is dropped, so terminals cannot reach host services. The forwarder may ask a validated host-local DNS upstream; all its other routed/host traffic drops before admin exceptions or established-connection allowances.
- Boot guard: after a reboot Docker restarts the gateway, which can start terminals before the full apply runs (it is `After=docker.service`). `--boot-guard` (`termiplus-firewall-boot.service`, `Before=docker.service`, no Docker needed) installs a DROP-only `TERMIPLUS-BOOT` chain for both subnets (IPv4) and both bridge names (IPv4 and IPv6). It creates `DOCKER-USER` if missing; Docker keeps that chain and jumps to it first, so the guard is not bypassed by Docker's own `FORWARD` accepts. A full apply removes it only after `apply_ip_policy` has committed and the final `sync_all` returned 0 or 2 (`remove_boot_guard`); a failed apply or port lock leaves it (fail closed). `rules_current` reports stale while it exists, so the timer finishes a missed removal.
- Offline bridge (`ot-offline`, 172.30.1.0/24, guarded even before it exists): rules keyed on the interface come first in `TERMIPLUS` and `TERMIPLUS-IN` and drop everything except gateway (.2, MAC-pinned) → terminal and its replies; IPv6 is dropped too. The bridge is also a Docker internal network with `enable_icc:false`.

## Shape

- Compose `ip_range` reserves the low half of each sandbox subnet for static
  services. A workspace at the forwarder address cannot gain DNS privileges:
  `service_owned` requires the matching IP/MAC and trusted `dns-forwarder` Compose
  label, rejects managed workspaces, and source guards require the resolved port.
- Variables: `SANDBOX`, `GATEWAY=.2`, `FORWARDER` (`FORWARDER_IP`, default .3, must be .3 to .127: `forwarder_ok`; every mode except `--boot-guard` refuses another value), `BRIDGE=ot-sandbox`, `OFFLINE_BRIDGE=ot-offline`, `OFFLINE_SUBNET`, `OFFLINE_GATEWAY=172.30.1.2`, `EGRESS_RULES`, `DNS_UPSTREAM`. `DNS_UPSTREAM` and `FORWARDER_IP` come from the environment, else from the `.env` next to the script (`env_file_value`). `--check-config` checks the forwarder address and changes nothing.
- Installation: `deploy/install-firewall.sh` puts a root-owned copy at `/opt/termiplus/deploy/firewall.sh`, starts the boot guard, installs all units, writes `EGRESS_RULES_FILE`, `DNS_UPSTREAM` and `FORWARDER_IP` from the project `.env` into their `termiplus-settings.conf` drop-ins and applies the full rules. `deploy/live-update.sh` (`firewall_env`) reads the same `Environment=`. Compose reads `.env` itself, so a changed address needs a new run of the installer.
- `apply_ip_policy` renders and validates both families, then replaces only owned chains and their hooks using `iptables-restore` / `ip6tables-restore --noflush -w 10`. Each family commits atomically; Docker and unrelated chains survive. A failure leaves that family's previous complete policy and no completion marker, so the next timer retries. Static denies are installed without a running gateway; gateway allowances require resolved pins.
- The egress file must be a regular file. A symlink or other non-regular file is ignored (no admin exceptions, default-deny stays) with a log line that names no content; malformed lines are reported by line number only (`egress_file_usable`, `apply_egress_allow`).
- If `ip6tables` or `ip6tables-restore` is unusable (`detect_ipv6_filter`), IPv4 is still installed and every IPv6 frame entering either bridge is dropped at L2 by an ebtables rule in `TERMIPLUS-AS` (`ensure_ipv6_frame_drop`; `disable_ipv6=1` on the bridges is only an extra, best-effort layer, `ipv6_bridges_closed`). If the drop cannot be installed, the run exits non-zero with no completion marker, and the timer retries. `rules_current` treats a missing drop as stale (`ipv6_frame_drop_current`). The egress copy uses `cp -P`, so a link swapped in mid-copy is refused by `apply_egress_allow`.
- `--if-needed` checks the completion marker against the complete canonical L3 and legacy service-pin chain hash and a fingerprint of the script, egress file, upstreams, which upstreams are host-local addresses (`host_upstreams`), the IPv6 mode and service identities. It also verifies first-position hooks and source tuples on both bridges. Missing/changed rules, an incomplete apply or a changed policy cannot pass the fast path.
- `snapshot_discovery` caches one resolved observation per bridge for a full apply
  or `--if-needed` run. `snapshot_services` feeds the same identities into legacy
  pins, rendering and `policy_fingerprint`; absent-to-present changes invalidate
  the next run rather than marking unrendered identities current. Watchers refresh
  discovery each iteration. The script hash follows the actual invoked filename.
- `policy_destination_ok` accepts canonical IPv4 CIDRs only, rejects host bits and overlaps with fixed never-allowed ranges, and validates plain upstream IPv4 addresses.
- Port lock: `sync_all` (both bridges, under `flock`) runs at the end of every full apply and inside `--if-needed`; `--lock-ports` runs one pass (exit 0 all done, 1 cannot lock, 2 some MAC unknown yet); `--watch-ports` follows `ip monitor link` and locks each new port as it joins a bridge, then a worker fills its FDB entry.
- Bridge netfilter must be on (`deploy/sysctl.d/90-termiplus-bridge.conf`, `ensure_bridge_netfilter`).
- systemd: `termiplus-firewall-boot.service` (before Docker, `--boot-guard`; `PartOf=docker.service`), `termiplus-firewall.service` (on Docker start), `.path` (starts repeatable `termiplus-firewall-reload.service` on `egress.rules` change), `termiplus-firewall-watch.timer` (every 20 s, `--if-needed`), `termiplus-portlock.service` (long-running, `--watch-ports`; worker also refreshes service pins).

Citations: `deploy/firewall.sh`: `port_macs` (Docker IP/MAC and host NETNSID port resolution), `eb_jump_exists` (canonical listing; ebtables `-C` is not a check), `source_guard`, `source_pins_current`, `sync_source_pins` (two-generation guarded replacement), `sync_ports`, `sync_all`, `port_worker`, `--watch-ports`, `rules_current`, `policy_fingerprint`, `policy_rules`, `policy_destination_ok`, `render_ipv4`, `render_ipv6`, `apply_ip_policy`, `ensure_gateway_antispoof`, `render_boot_guard`, `install_boot_guard`, `boot_guard_present`, `remove_boot_guard`, `forwarder_ok`, `--boot-guard`, `require_docker_for_offline` (refuses Docker Engine older than 26.0 while `ot-offline` exists; older engines forward internal-network DNS to the host resolvers, CVE-2024-29018; the same check sits in `deploy/setup-alpha.sh`); `deploy/termiplus-firewall-boot.service`; `deploy/termiplus-portlock.service`; `deploy/termiplus-firewall.path`; `deploy/termiplus-firewall-reload.service`; `test/firewall/test_source_pins.py`; `test/firewall/test_units.py`; `test/firewall/test_policy.py`; `test/firewall/test_boot_guard.py`; `test/firewall/test_docker_version.py`; `test/deploy/test_setup_alpha.sh`; `test/deploy/test_install_firewall.sh`; `test/integration/source-pins.py`; `test/integration/firewall-policy.py`. Symbols are stable anchors when line numbers move.

## Connected to

- **owns:** the host's TERMIPLUS chains
- **owned-by:** the host (systemd units run the root-owned installed copy)
- **joins:** [Network policy](network-policy.md) (`egress.rules`), [DNS forwarder](dns-forwarder.md) (.3), the gateway's fixed IP (.2, `deploy/docker-compose.yml:81`; 172.30.1.2 in `deploy/docker-compose.offline.yml`)
- **looks-like-but-is-not:** the [sockproxy rules](sockproxy-rules.md)

## If you change this

- **Hits:** the security boundary (see [AGENTS.md](../../../AGENTS.md)); `test/integration/validate.sh` (V1–V16), the isolated source-pin kernel regression; the gateway and forwarder IPs in compose; the installed units on live hosts (see [effects](../../effects/CONTEXT.md))
- **Does not hit:** Go code, except the `egress.rules` format

## Surfaces

| Surface | Role |
|---|---|
| host systemd | runs it |
| operator | never runs it by hand on a live host without reason |

## See

- Source: `deploy/firewall.sh`, `deploy/install-firewall.sh`, `deploy/termiplus-firewall*.{path,service,timer}`, `deploy/termiplus-portlock.service`
- Checks: `test/integration/VALIDATION.md`
