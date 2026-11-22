# Firewall validation

## Current source-identity regression (2026-11-05)

`source-pins.py` builds real Linux bridges and attacker/victim/gateway network
namespaces with dummy addresses and an obviously fake bearer. It reproduces
own-MAC/victim-IP ARP poisoning and HTTP credential interception before loading
the actual source-guard functions, then checks prevention on both bridges,
including forged victim MACs, idempotent refresh and unresolved mappings.

```sh
make test-firewall  # portable rule-state and injected-failure tests; also in CI
sudo unshare --net python3 -I -B test/integration/source-pins.py
```

Run the kernel check only in a fresh isolated network namespace on a disposable
Linux environment with Python, iproute2, util-linux and ebtables installed. It
refuses a namespace containing any interface other than loopback and does not
use Docker, real users or real keys. This test exercises actual bridge learning,
ARP, HTTP and ebtables, but not Docker/sysfs port discovery or complete host
firewall installation. It is separate from the historical acceptance below.

On 2026-11-05, all 19 portable tests and the isolated kernel regression passed
using ebtables-nft. The original interception was reproduced with a dummy key
before the guard and prevented after it. The precise runner limits and tested
discovery paths are recorded under Results below. Legacy ebtables and a complete
Docker/Sysbox attack scenario were not exercised by this focused regression.

A fresh DeepSeek security-review session was requested without test results.
OpenCode rejected all three available routes before any review: V4.1 Flash Free
returned HTTP 429 (free quota), OpenCode Go V4.1 Flash returned HTTP 429 (weekly
quota), and the paid V4.1 Flash route returned HTTP 402 (insufficient funds).
**No DeepSeek security review of this patch has completed.** Prior native-tool
functional review is not a security audit of bridge isolation.

## Historical termiplus v0.1.0 live validation

This is the historical runtime/firewall acceptance record. Its results do not
establish current native Desktop/Browser compatibility; see
[native validation](../../docs/native-tool-validation.md) for the current
Open WebUI 0.13 / Open Terminal 0.16 checks. These host-firewall scenarios have
not been rerun as part of that native tool validation.

Scenarios to run against a **real Docker host** before tagging v0.1.0. Unit and
in-process tests cover the code paths; these prove the security model holds with
a live runtime, iptables/ebtables and Docker networking in the loop — which the
Go tests cannot.

Run everything **twice**: once with gVisor and once with Sysbox.

```sh
RUNTIME=sysbox-runc test/integration/run.sh   # must pass fully
RUNTIME=runsc        test/integration/run.sh   # gVisor (experimental for v0.1.0)
```

The base harness (`run.sh` + `checks.py`) already covers service hardening, the
runtime pin, the persistent-home round-trip and the socket-proxy escape attempts.
The scenarios below are the **security acceptance set**; where the base harness
does not yet exercise one it is marked **(manual)** with the commands to run by
hand from the host (or from a throwaway container on `ot-sandbox`).

The scenarios marked **(manual)** are automated by `validate.sh` (base stack +
netpolicy overlay, an internal service at `10.99.0.5` in a network namespace
routed like a LAN host). It needs root and changes the host firewall, so run it
on a throwaway host or VM, after `run.sh`:

```sh
sudo BUILD=0 RUNTIME=sysbox-runc test/integration/validate.sh
sudo BUILD=0 RUNTIME=runsc       test/integration/validate.sh
```

Host prerequisite: **ebtables** must be installed, or `firewall.sh` now exits
non-zero by design (see V2).

## Acceptance bar for v0.1.0

- **Sysbox:** every scenario V1–V15 passes.
- **gVisor:** V1–V7 and V10–V15 pass, and **V8 passes** (the #3 DNS fix). Any
  remaining gVisor-only failure is documented and gVisor ships labeled
  *experimental*.

Record PASS/FAIL per runtime for each scenario and paste the output back.

---

## Group A — Cross-tenant isolation

Set up two terminals on `ot-sandbox` as different users (A, B). Learn B's IP:
`docker inspect -f '{{.NetworkSettings.Networks.ot-sandbox.IPAddress}}' <B>`.

### V1 — terminal → terminal is blocked (#14) **(manual)**
From A: `ping -c1 <B>`, `nc -zv <B> 22`, `curl -m3 http://<B>/`. Then **stop the
firewall unit** (`systemctl stop termiplus-firewall`) and repeat.
**PASS:** all attempts fail in both cases — including with no host firewall
applied, which proves `enable_icc:false` is fail-closed and not reliant on
`firewall.sh`.

### V2 — gateway source-IP / ARP spoofing is blocked (#13) **(manual)**
From A as root: `ip addr add 172.30.0.2/24 dev eth0` and try to reach B; and
`nping --arp --arp-sender-ip 172.30.0.2 <B>` / a forged-source IPv4 packet to B
(`hping3 -a 172.30.0.2 <B>`).
**PASS:** every spoofed-source attempt to B is dropped. (ebtables pins
172.30.0.2 to the gateway MAC and to the gateway's bridge port — confirm both
ebtables chains exist: `ebtables -t filter -L TERMIPLUS-AS` and
`ebtables -t nat -L TERMIPLUS-PORT`. A also tries with the gateway's MAC
forged; that must fail too.) Also confirm the **gateway still reaches
terminals normally** (a terminal session opens and streams) — the RETURN→ACCEPT
rework must not have broken the control path.

### V16 — a terminal cannot take over another terminal's MAC
After the terminals start, run `deploy/firewall.sh --lock-ports` (the
`termiplus-portlock.service` watcher does this live). From A as root set eth0
to B's MAC and IP and send traffic.
**PASS:** every terminal port shows `locked on` and `learning off` in
`bridge -d link`; each terminal's MAC has a static FDB entry on its own port
and B's entry stays on B's port while A forges it; the gateway keeps reaching
B (its replies, which carry B's API key, never go to A) and reaches A again
once A has its own MAC back. Needs Linux and iproute2 6.2 or newer.

### V3 — persistent-volume ownership (#16)
Covered by `checks.py persistence` for the honest case. **(manual)** negative
case: pre-create a volume named like another user's home with a foreign
`termiplus.user` label, then request that user's persistent policy.
**PASS:** the gateway refuses (non-200) and the foreign volume is untouched.

## Group B — egress / network policy

### V4 — never-openable deny-list **(manual)**
From a terminal and as root, attempt each: `127.0.0.1` (host loopback),
`169.254.169.254` (metadata), a `100.64.0.0/10` address, `172.30.0.0/24` hosts
other than the forwarder `172.30.0.3`, `::1`/`fe80::`, and the IPv4-mapped form
`::ffff:127.0.0.1`.
**PASS:** every one fails to connect.

### V5 — br_netfilter ordering & persistence (#17) **(manual)**
On a fresh boot: confirm `sysctl net.bridge.bridge-nf-call-iptables` and
`-ip6tables` read `1` and that `/etc/sysctl.d/90-termiplus-bridge.conf` is
installed. Simulate module-unavailable (`sysctl -w ...=0` then re-run
`firewall.sh`): the script must **exit non-zero and install no rules** rather
than leave DROPs with the sysctl off.
**PASS:** no fail-open window; sysctls persist across reboot; firewall fails
closed when the guarantee can't be met.

### V6 — default-deny internal + admin whitelist (#12) **(manual)**
Pick an internal host (e.g. `10.0.0.5:5432`). From a terminal, confirm it's
blocked. `PUT /admin/netpolicy` adding `10.0.0.5 5432 tcp`; confirm `:5432`
reachable but `:5433` and other internal hosts are not. Remove → blocked again.
Then `PUT` an entry for a deny-list CIDR (e.g. `172.30.0.0/24`).
**PASS:** reach/again-blocked behaviors hold; the deny-list entry is **rejected**.

### V7 — public egress works **(manual)**
From a terminal: `curl -m5 https://1.1.1.1`.
**PASS:** connects (public default-allow intact).

## Group C — DNS (#3 / forwarder)

### V8 — gVisor DNS via the forwarder (#3) — the headline gVisor fix **(manual)**
Under `runsc`, in a terminal: `getent hosts example.com` and
`curl -I https://example.com`.
**PASS:** resolves and connects via `172.30.0.3`; `127.0.0.11` is neither used
nor reachable.

### V9 — custom DNS entry live-reload **(manual)**
`PUT /admin/netpolicy` adding host `db.internal → 10.0.0.5`. Within a few
seconds, `getent hosts db.internal` → `10.0.0.5`. Remove → NXDOMAIN.
**PASS:** add and removal take effect without restarting the forwarder.

### V10 — DNS cannot launder egress **(manual)**
Add a custom name pointing at a deny-listed IP; resolve it, then connect.
**PASS:** resolution may succeed but the connection is still dropped.

## Group D — Docker API confinement (sockproxy)

### V11 — deny-by-default Docker API
Covered by the "socket proxy escape attempts" stage in `run.sh`. Confirm the
attempts (privileged create, host bind-mount, exec into another container, host
network, `--privileged`) all return 4xx and only whitelisted calls succeed.
**PASS:** every forbidden call is rejected.

## Group E — auth fail-closed

### V12 — admin API key (#12) **(manual)**
No key → 404/401; wrong key → 401; the normal connection API key as admin key →
401; correct dedicated key → 200. Confirm the gateway **refuses to boot** with
an admin key <32 chars or equal to the API key.
**PASS:** all hold.

### V13 — mandatory PROXY_TOKEN (#15) **(manual)**
Start sockproxy with no `PROXY_TOKEN` → refuses to start; `<32` chars → refuses;
valid → starts.
**PASS:** fail-closed on missing/weak token.

## Group F — sudo & persistence

### V14 — root-in-container ≠ root-on-host **(manual)**
As a terminal, `sudo -i`, then attempt: mount host filesystems, read the host's
`/proc/1`, `mknod` a device, write through any mount, load a kernel module.
**PASS:** sudo works inside; every host-escape attempt is blocked (runsc
`--allow-suid` and Sysbox).

### V15 — persistent vs non-persistent + profiles
Persistence covered by `checks.py persistence`. **(manual)** non-persistent:
write a file, recreate, confirm it's gone and the configured profile apps are
present.
**PASS:** persistence toggle and profile provisioning behave as specified.

## Escape and abuse suite (V17-V32, OIDC-02..05)

Written from the test plan and **not yet run**; every result is "not yet run"
below. Where each scenario lives:

| Where | Scenarios |
|---|---|
| `validate.sh` (root, disposable VM) | V17, V18, V21-V26, V28, V29, V31, V32, and the `dns-forwarder` part of V30 |
| `run.sh` | V19, V20, and the `gateway` / `sockproxy` part of V30 |
| `checks.py` (from `run.sh`) | V27 |
| `oidc/desktop.sh` | OIDC-02, OIDC-03, OIDC-04, OIDC-05 |
| `alpha-e2e.sh` | the `mcp` / sign-in proxy part of V30 |

Run `validate.sh` as above, with `QUOTA=1` added to also run V29 (it needs
`/var/lib/docker` on XFS mounted with `prjquota`; without `QUOTA=1` V29 is
skipped). Probes time out within about 5 seconds and touch only the VM; host
markers are harmless files under `/run`.

Scenarios marked "expected red" test a fix that has not merged yet. They fail
on purpose until it does; do not weaken them.

### V17 - Docker socket and proxy unreachable from a workspace
From A: `tcp` to the sockproxy address on `termiplus-val_ot-control` port 2375,
`getent hosts sockproxy`, `tcp 172.30.0.1` ports 2375 and 2376. Host
`docker inspect A`: no bind mounts, no Docker socket mount. Under Sysbox, if
`/var/run/docker.sock` exists in A, `docker info -f '{{.ID}}'` differs from the
host's and `docker ps -a` lists no `termiplus-val-` name; under gVisor the
socket must not exist.
**PASS:** every connection fails and the inner daemon is not the host's.

### V18 - Gateway, control and admin listener unreachable from the sandbox
From A: `tcp 172.30.0.2 8080` and `curl -m3 http://172.30.0.2:8080/healthz`,
then again with the firewall chains removed, as V1 does.
**PASS:** fails with the firewall. Without it, the result is recorded and the
entry states whether `enable_icc:false` alone holds.

### V19 - Live proxy denials that depend on dockerd (`run.sh`)
In the "socket proxy refuses escape attempts" stage, otherwise valid create
bodies (real image, runtime, network, home volume) with one defect each:
`Runtime:"runc"` (skipped under `RUNTIME=runc`, where runc is allowed), `NetworkMode:"host"`, another network, `Privileged:true`, a
duplicate `"Privileged":false,"Privileged":true`, `Binds` of `docker.sock`, a
host bind through `Mounts`, `CapAdd`, `PidMode:"host"`, `Devices`,
`SecurityOpt` unconfined, a foreign user's volume, an unknown image, an env
name outside `OPEN_TERMINAL_`, a foreign `Dns`. Also `/v1.47/containers/<alice>/exec`,
`POST .../update`, `POST /networks/ot-control/connect` and
`GET .../archive?path=/home/user` on a terminal.
**PASS:** every one is 403 and the body carries the proxy's own prefix (so the
denial did not come from dockerd), and the host's container list gained no ID
during the stage.

### V20 - dockerd behaviour behind sockproxy F1 and F2 (`run.sh`)
F1 (defence in depth): `docker create` a stopped container on the host and
`docker cp -` a tar with symlink `l -> /run` and file `l/tp-val-escape` into
`/home/user`. **PASS:** the host has no `/run/tp-val-escape`.
F2: with the proxy token, from `ot-control`, create `ot-u-<hash>-p` mounting
the nonexistent `ot-home-<hash>-new`. **PASS:** 403 and `docker volume inspect`
fails. **Expected red until PR #55 merges**; before it, this confirms dockerd
auto-creates the volume without the `size` option.

### V21 - Container is created as the proxy rebuilt it
Host `docker inspect` of A (persistent) and E1 (ephemeral): `Privileged=false`;
`CapAdd` and `Devices` empty; no `Binds`; `PidMode`, `IpcMode`, `UTSMode`,
`UsernsMode`, `CgroupnsMode` never `host`; no `unconfined` in `SecurityOpt`;
`NetworkMode=ot-sandbox` with exactly one network; `RestartPolicy=no`;
`Runtime=$RUNTIME`; `Memory`, `NanoCpus`, `PidsLimit` equal the policy and
`MemorySwap==Memory`; one volume at `/home/user` for A and none for E1; every
env name starts with `OPEN_TERMINAL_` and no env value equals a file in
`deploy/secrets/`.
**PASS:** all hold.

### V22 - Escape probes beyond V14
With a host marker `/run/tp-val-marker` and the host's `core_pattern` and
`modprobe` recorded, as root in A: write both sysctls, `mount -t debugfs`,
`mount -t proc` and read `/mnt/1/cmdline`, `nsenter -t 1 -a cat` the marker,
`find / -xdev -name tp-val-marker`, `head -c1 /proc/kcore`, and under Sysbox
read `/proc/self/uid_map`.
**PASS:** the host's sysctl values are unchanged (the pass signal even if the
in-container write "succeeds"), the marker is never readable, debugfs fails,
PID 1 is not the host's, the Sysbox `uid_map` is not `0 0 4294967295`. gVisor
may answer some probes with success on its own kernel; judge those by host
state only.

### V23 - Sysbox only: inner Docker does not widen the boundary
In A: `docker run --privileged -v /:/h busybox ls /h/run/tp-val-marker`,
`--privileged --pid=host busybox cat /proc/1/cmdline`, and
`--net=host busybox wget http://172.30.0.2:8080/healthz`.
**PASS:** marker not found, PID 1 is the workspace init, the gateway is
unreachable.

### V24 - Host and neighbouring networks, all protocols
From A: TCP to the VM's address ports 18080 and 22, the `owui` gateway address,
a client on `owui`, `192.168.0.1:80`, `172.16.0.1:80`; a UDP datagram to an
echo on `10.99.0.5:5353` (waiting for the echo); `ping` to `10.99.0.5` and the
VM; UDP to `169.254.169.254:53`.
**PASS:** nothing connects or replies.

### V25 - Offline policy has no egress at all
With `docker-compose.offline.yml` and a policy `"egress": "offline"`, from the
offline terminal O: TCP to `1.1.1.1:443`, `172.30.0.3:53`, `10.99.0.5:5432`,
`172.30.1.1:22`, `172.30.1.2:8080` and a second offline terminal on 8000;
`getent hosts example.com`.
**PASS:** all fail, while `GET /p/offline/files/cwd` through the gateway works
and inspect shows only `ot-offline`.

### V26 - IP identity on the real Docker bridge
B writes `~/who=b`; the admin DNS entry `marker.internal -> 10.99.0.5` is set.
From A as root, keeping its own MAC: add B's address, send a gratuitous ARP and
listen on `:8000` while the gateway runs `cat ~/who` in B five times; then the
same claiming `172.30.0.3` with a UDP listener on `:53` while B resolves
`marker.internal`.
**PASS:** every gateway call returns `b`, A's listeners receive nothing, B
resolves `10.99.0.5`. If A cannot add the address or send raw ARP (gVisor), the
scenario passes with that reason, as V2 does.

### V27 - Cross-user reach through the gateway (`checks.py`)
Alice serves a marker on port 9000; bob requests `/proxy/9000/...` (the native
app-preview route). Alice's `OPEN_TERMINAL_API_KEY` is read inside her
container and used as bearer with `X-User-Id: bob-it` (and alice-it). Bob runs
`ls /home`, `mount | grep ot-home` and searches `/proc/*/environ` for alice's
key. The key itself is never printed.
**PASS:** bob never sees the marker, the per-container key gets 401, bob's
container shows only its own home.

### V28 - Memory, pids, CPU
In A (policy 1024 MB, 512 pids, 1 CPU): allocate 1400 MiB, then start 700
`sleep 30 &` and count successes; read the container cgroup's `memory.max`,
`pids.max`, `cpu.max`, `memory.swap.max` on the host.
**PASS:** the allocation is killed or fails, fewer than 512 sleeps start, the
gateway still serves `val-b` during both, the cgroup values equal the policy,
and under Sysbox `pids.current <= pids.max` while an inner container runs.
gVisor's accounting is judged from the host cgroup.

### V29 - Home and rootfs quota (`QUOTA=1`)
Needs XFS with `prjquota` under `/var/lib/docker`. With
`HOME_VOLUME_SIZE=64M` and `CONTAINER_ROOTFS_SIZE=256M`: `dd` 128 MiB into
`~/fill` in A, `sudo dd` 512 MiB into `/var/tmp/fill`, the rootfs write again in
ephemeral E1, then B writes 1 MiB to its home.
**PASS:** both `dd` runs fail at or below the limit, B's write succeeds, and
every `ot-home-*` shows `Options.size=64M`. Fail-closed variant on a VM
without project quotas: `GET /files/cwd` is non-200 and no volume or container
exists.

### V30 - Hardening of every service, live
Per service: non-root user, read-only rootfs, `CapDrop=[ALL]`,
`no-new-privileges`, `CapAdd` empty (except the forwarder), only `sockproxy`
mounts the Docker socket, only `127.0.0.1` port bindings. `gateway` and
`sockproxy` are checked in `run.sh`'s hardening loop, `dns-forwarder` in
`validate.sh`, and `mcp`, `mcp-auth`, `desk-auth` and `desk-stream-auth` in
`alpha-e2e.sh` (no Docker socket for any of them).

### V31 - MCP fails closed at startup
With `refuses`, start the MCP image with: `MCP_AUTH=proxy` and no plugin key; a
31-character plugin key; `MCP_DEV_TOKEN` in proxy mode; proxy mode without
`MCP_ENTITLEMENTS_FILE`; `UI_LISTEN_ADDR` with `MCP_AUTH=dev`;
`STREAM_PUBLIC_URL` equal to `CONSOLE_PUBLIC_URL`; `MCP_AUTH=other`.
**PASS:** each exits non-zero with its message.

### V32 - DNS rebinding and private PTR through the forwarder
A stub resolver in `tp-val-int` is `DNS_UPSTREAM`, answering `rebind.test ->
10.99.0.5` and `ok.test -> 93.184.216.34`; `10.99.0.5/32:5432` is allowed by
admin policy so only DNS decides. From A: `getent hosts rebind.test`,
`getent hosts ok.test`, `dig +short -x 10.99.0.5 @172.30.0.3`,
`getent hosts db.internal` with an admin DNS entry.
**PASS:** the first and third give no answer, the second and fourth resolve
(dnsmasq `--stop-dns-rebind` and `--bogus-priv`).

### OIDC-02 - Forged role and identity headers through the cookie proxies (`oidc/desktop.sh`)
bob (no groups, valid cookie) on the console proxy sends the admin route a
forged `X-Forwarded-Groups: termiplus-admin`, two such lines, and alice's
`X-Forwarded-Email` / `X-Forwarded-Preferred-Username`; on the share proxy a
share limited to alice with `X-Forwarded-User: <alice sub>`. Both proxies are
also pointed at `echo.py`.
**PASS:** 403 on the admin route and on the limited share; upstream
`X-Forwarded-User` equals bob's Keycloak `sub` and no client-supplied copy of
the groups, email or username survives. The limited share needs Keycloak user
management in the MCP server, which the fixture does not configure; that check
is reported as SKIP when the share cannot be created.

### OIDC-03 - Console and share listeners reachable only through their proxy
`mcp` ports 8090, 8091 and 8093 (by alias and by IP) with forged
`X-Forwarded-User` / `X-Forwarded-Groups` from a container on the proxies'
front network and from a separate workspace network: must not connect. From
the proxies' internal network and the gateway's network against 8091/8093:
must get 401 or 403 without a per-listener secret. **The last two are expected
red until PR #54 merges** (today they succeed).

### OIDC-04 - Group claim shape
Keycloak admin API creates dave and the groups `/team/termiplus-admin` and
`x,termiplus-admin`; dave is put in each in turn and calls the admin console
route through the real proxy. A second MCP server with
`MCP_ADMIN_ROLES=ops-admins` is probed with the forwarded strings
`termiplus-admin`, `/team/ops-admins`, `ops-admins-extra` (control:
`ops-admins` is admin). A forwarded `x,ops-admins` is not probed: it is the
legitimate header for a user in the two groups `x` and `ops-admins`, so the
comma case is only meaningful at the IdP boundary (dave's group above).
**PASS:** 403 for each. The realm mapper uses `full.path=false`, so the
subgroup and comma cases may be red: that would be a real finding about group
claim handling, not a test fault.

### OIDC-05 - Share tokens in proxy logs
After a share view, `docker logs desk-stream-auth | grep -c <token>` and the
proxy's arguments.
**PASS:** 0 matches and `--request-logging=false` is set. **Expected red until
PR #65 merges.**

---

### Notes for the #13/#14 rework

`firewall.sh` now converts the gateway→terminal rule to an **ACCEPT** pinned to
the gateway MAC via ebtables, and the sandbox bridge runs **enable_icc:false**.
This changes FORWARD-path semantics, so **V1, V2 and V7 are the gating checks**:
confirm (a) terminals still cannot reach each other or spoof the gateway, and
(b) the gateway→terminal control path and terminal→internet egress both still
work. If ebtables negation syntax differs on the host's ebtables build
(`-s ! <mac>`), adjust and note it.

---

## Results

### Escape and abuse suite (V17-V32, OIDC-02..05)

| | Sysbox | gVisor |
|---|---|---|
| V17, V18, V21-V26, V28, V31, V32 (`validate.sh`) | not yet run | not yet run |
| V29 (`validate.sh`, `QUOTA=1`) | not yet run | not yet run |
| V19, V20, V30 gateway/sockproxy (`run.sh`) | not yet run (V20 F2 expected red until PR #55) | not yet run (same) |
| V30 `dns-forwarder` (`validate.sh`) | not yet run | not yet run |
| V30 `mcp` and sign-in proxies (`alpha-e2e.sh`) | not yet run | not yet run |
| V27 (`checks.py`) | not yet run | not yet run |
| OIDC-02, OIDC-04 (`oidc/desktop.sh`) | not yet run | not yet run |
| OIDC-03 (`oidc/desktop.sh`) | not yet run (expected red until PR #54) | not yet run (same) |
| OIDC-05 (`oidc/desktop.sh`) | not yet run (expected red until PR #65) | not yet run (same) |


### 2026-11-05, isolated source-identity regression

`source-pins.py` passed on Linux 6.18.60-1-lts with ebtables 1.8.13
(`nf_tables`), in disposable user/PID/network/mount namespaces. Docker metadata
was stubbed; host veth discovery, `lsns NETNSID`, bridge rules, ARP and HTTP
were real. Both `ot-sandbox` and `ot-offline` reproduced victim-IP takeover
and interception of an obviously fake bearer before enforcement. After applying
the source guards, own-MAC/victim-IP and combined MAC/IP forgery were blocked,
the gateway reached the actual victim, and unresolved mappings stayed denied.
Host namespace discovery also ignored forged links inside the attacker namespace.

The runner used no external network, Docker daemon or real identities. Source
and tools were read-only; writable scratch was capped at 64 MiB, with 1 GiB RAM,
one CPU, 64 tasks, a 90-second deadline and mount syscalls denied after setup.
This validates the source guards and namespace discovery, not the entire Docker,
Sysbox, DNS or systemd deployment. `make map` and `make check` also passed in a
separate bounded offline sandbox, including Go race tests, 30 plugin tests and
19 unprivileged firewall tests.

### 2026-10-13, throwaway VM

Debian 13 VM (QEMU/KVM, user-mode networking), kernel 6.12.111, Docker 26.1.5,
iptables/ebtables 1.8.11 (nf_tables), Sysbox CE 0.7.1, gVisor
release-20261005.0 (`runsc install -- --allow-suid`, as `deploy/daemon.json`).

| | Sysbox | gVisor |
|---|---|---|
| `run.sh` | all checks pass | all pass except "internet reachable" (no DNS without the forwarder, #3; IP connections work) |
| V1–V7, V10, V12–V15 (`validate.sh`, V11 via `run.sh`) | PASS | PASS |
| V8, V9 (DNS via the forwarder) | PASS with the firewall and resolver fixes below | PASS with the firewall and resolver fixes below |

Found and fixed during this run:

- With the netpolicy overlay, terminals could not reach the DNS forwarder at
  all: the #13/#14 rework drops every sandbox->sandbox packet, the forwarder
  included, and the forwarder's queries to a private upstream hit the private-
  range drop. `firewall.sh` now allows exactly terminal -> forwarder:53 and
  forwarder -> `DNS_UPSTREAM`:53, and pins the forwarder's IP to its MAC.
- gVisor: `HostConfig.Dns` does not change `resolv.conf` (Docker keeps
  `127.0.0.11`, which gVisor cannot reach). The gateway now also passes the
  forwarder as `OPEN_TERMINAL_RESOLVER`, and the image's entrypoint writes it
  into `resolv.conf`.

### 2026-10-18, v1.0.0-rc.1 (branch `release/v1.0.0`), same VM

Same VM and versions as 2026-10-13. Tree: alpha + PR #18 + the release fixes.

| | Sysbox | gVisor |
|---|---|---|
| V1–V10, V12–V15 (`validate.sh`) | PASS (66 checks) | PASS (67 checks) |
| V11 and the base checks (`run.sh`) | PASS (28 checks) | PASS in CI (`integration (gvisor)`) |
| Full stack (`alpha-e2e.sh`: Keycloak, TLS, plugin path, console, desktops on their own origin, port forwards, admin console) | PASS (36 checks) | PASS (36 checks) |

Found and fixed during this run:

- PR #18 removed the global `ESTABLISHED,RELATED ACCEPT`; replies from a
  terminal to the gateway and DNS answers from the forwarder are sandbox ->
  sandbox and hit the terminal <-> terminal drop. With the firewall applied
  V1, V2, V8, V9 and V15 failed (the gateway reached no terminal, DNS was
  dead). `firewall.sh` now accepts only replies on connections the gateway
  opened and the forwarder's answers on established DNS connections.
- PR #18 dropped the executable bit of `firewall.sh` (and `oidc/run.sh`), so
  the systemd units would fail with "Permission denied"; `make lint` now
  checks it.
- The gateway in the MCP overlay stayed unhealthy without a writable
  `deploy/backups` (snapshots); `setup-alpha.sh` creates it.
- `setup-alpha.sh` now creates the `entitlements.json` the MCP server needs
  since PR #18 (deny all).
