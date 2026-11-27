# Firewall validation

This document records the live firewall and runtime validation of Termiplus. It lists the test scenarios, the commands to run them and the results.

## Terms

| Term | Meaning |
|---|---|
| terminal | A workspace container that a user works in. It runs on the network `ot-sandbox` |
| A, B | Two terminals of two different users. A is the attacker. B is the victim |
| E1, O | E1 is an ephemeral terminal. O is a terminal of the offline policy |
| gateway | The termiplus service that provisions the terminals and sends control calls to them |
| sockproxy | The restricted Docker socket proxy. It is the only service that mounts the Docker socket |
| forwarder | The DNS forwarder of termiplus. Terminals use it to resolve names |
| runtime | The container runtime. Two runtimes are tested: Sysbox and gVisor |
| Sysbox | A container runtime |
| gVisor | A container runtime. The runtime name is `runsc` |
| ebtables | The Linux tool for firewall rules on a network bridge (layer 2) |
| ARP | The protocol that maps an IP address to a MAC address |
| MAC | The hardware address of a network interface |
| FDB | The forwarding database of a bridge. It maps MAC addresses to bridge ports |
| namespace | A Linux feature that gives a process its own view of the system, for example its own network |
| deny-list | The addresses that no policy can open |
| egress | Network traffic that leaves a terminal |
| netpolicy | The network policy that an administrator sets through the admin API |
| PASS | The result that the scenario requires |
| fail-closed | When a guarantee is not met, the system blocks access. It does not allow access |
| (manual) | A scenario that the base harness does not run. You run it by hand, or `validate.sh` runs it |
| MCP server | The termiplus service that gives tools to AI models and to the console |
| OIDC | OpenID Connect. The sign-in protocol of the proxies in the OIDC scenarios |
| IdP | Identity provider. The service that signs users in. The setup uses Keycloak |
| gratuitous ARP | An ARP message that nobody asked for. It announces that an IP address belongs to a MAC address |
| port discovery | The way `firewall.sh` finds the bridge port and the MAC of each terminal. It uses Docker and sysfs |
| control path | The network path that the gateway uses to send control calls to a terminal |
| expected red | A mark on a scenario. The scenario fails (red) on purpose until a named fix is merged. A failure is then the expected result |
| gating check | A check that must pass before a change is accepted |
| host state | The state of the host that a probe in a container must not change. Examples are the sysctl values and the marker file of V22 |
| OpenCode | The tool that runs AI models. The maintainers used it to request a security review |
| route | One way to reach one AI model in OpenCode. Each route has its own quota or payment |

## Current source-identity regression (2026-11-05)

The script `source-pins.py` does these steps:

1. It builds real Linux bridges.
2. It builds attacker, victim and gateway network namespaces. The namespaces use dummy addresses and an obviously fake bearer.
3. It reproduces ARP poisoning and HTTP credential interception. In the poisoning, the attacker keeps its own MAC and claims the IP address of the victim.
4. It loads the actual source-guard functions.
5. It checks prevention on both bridges.

The checks include forged victim MACs, idempotent refresh and unresolved mappings.

```sh
make test-firewall  # portable rule-state and injected-failure tests; also in CI
sudo unshare --net python3 -I -B test/integration/source-pins.py
```

Run the kernel check only in a fresh isolated network namespace. Use a disposable Linux environment. The environment must have Python, iproute2, util-linux and ebtables installed.

The kernel check refuses a namespace that contains any interface other than loopback. It does not use Docker, real users or real keys.

The test exercises actual bridge learning, ARP, HTTP and ebtables. It does not test Docker/sysfs port discovery. It does not test the complete host firewall installation. It is separate from the historical acceptance below.

On 2026-11-05, all 19 portable tests and the isolated kernel regression passed. The test used ebtables-nft. Before the guard, the test reproduced the original interception with a dummy key. After the guard, the test prevented it. The precise runner limits and the tested port discovery paths (see Terms) are in Results below. This focused regression did not exercise legacy ebtables. It did not exercise a complete Docker/Sysbox attack scenario.

The maintainers requested a fresh DeepSeek security-review session. They did not give it test results. OpenCode rejected all three available routes before any review:

- V4.1 Flash Free returned HTTP 429 (free quota).
- OpenCode Go V4.1 Flash returned HTTP 429 (weekly quota).
- The paid V4.1 Flash route returned HTTP 402 (insufficient funds).

**No DeepSeek security review of this patch has completed.** The prior native-tool functional review is not a security audit of bridge isolation.

## Historical termiplus v0.1.0 live validation

This section is the historical runtime and firewall acceptance record. Its results do not establish current native Desktop/Browser compatibility. For the current Open WebUI 0.13 / Open Terminal 0.16 checks, see [native validation](../../docs/native-tool-validation.md). The native tool validation did not rerun these host-firewall scenarios.

Run these scenarios against a **real Docker host** before you tag v0.1.0. Unit tests and in-process tests cover the code paths. These scenarios prove that the security model holds with a live runtime, iptables/ebtables and Docker networking in the loop. The Go tests cannot prove this.

Run everything **twice**: once with gVisor and once with Sysbox.

```sh
RUNTIME=sysbox-runc test/integration/run.sh   # must pass fully
RUNTIME=runsc        test/integration/run.sh   # gVisor (experimental for v0.1.0)
```

The base harness (`run.sh` + `checks.py`) already covers these items:

- service hardening
- the runtime pin
- the persistent-home round-trip
- the socket-proxy escape attempts

The scenarios below are the **security acceptance set**. The base harness does not yet exercise some of them. Each of these scenarios has the mark **(manual)** and the commands to run by hand. Run the commands from the host, or from a throwaway container on `ot-sandbox`.

`validate.sh` automates the scenarios with the mark **(manual)**. It uses the base stack and the netpolicy overlay. It also uses an internal service at `10.99.0.5` in a network namespace, routed like a LAN host. `validate.sh` needs root and changes the host firewall. Run it on a throwaway host or VM, after `run.sh`:

```sh
sudo BUILD=0 RUNTIME=sysbox-runc test/integration/validate.sh
sudo BUILD=0 RUNTIME=runsc       test/integration/validate.sh
```

Host prerequisite: install **ebtables**. If ebtables is not installed, `firewall.sh` exits with a non-zero status. This is by design: the source pinning that V2 checks needs ebtables.

## Acceptance bar for v0.1.0

- **Sysbox:** every scenario V1–V15 passes.
- **gVisor:** V1–V7 and V10–V15 pass, and **V8 passes** (the #3 DNS fix). Document each remaining gVisor-only failure. Then mark gVisor *experimental* when v0.1.0 ships.

Record PASS or FAIL for each scenario and each runtime. Paste the output into the Results section below.

---

## Group A — Cross-tenant isolation

Set up two terminals on `ot-sandbox` as different users (A, B). Find the IP of B with this command: `docker inspect -f '{{.NetworkSettings.Networks.ot-sandbox.IPAddress}}' <B>`.

### V1 — terminal → terminal is blocked (#14) **(manual)**
1. From A, run `ping -c1 <B>`, `nc -zv <B> 22` and `curl -m3 http://<B>/`.
2. **Stop the firewall unit** (`systemctl stop termiplus-firewall`).
3. Run the same commands again.

**PASS:** All attempts fail in both cases. This includes the case with no host firewall applied. This proves that `enable_icc:false` is fail-closed and does not rely on `firewall.sh`.

### V2 — gateway source-IP / ARP spoofing is blocked (#13) **(manual)**
1. From A as root, run `ip addr add 172.30.0.2/24 dev eth0`. Try to reach B.
2. From A, run `nping --arp --arp-sender-ip 172.30.0.2 <B>`.
3. From A, send a forged-source IPv4 packet to B (`hping3 -a 172.30.0.2 <B>`).
4. Try again with the MAC of the gateway forged. This attempt must also fail.
5. Confirm that the **gateway still reaches terminals normally**. A terminal session must open and stream. The RETURN→ACCEPT rework (see Notes for the #13/#14 rework below) must not break the control path (see Terms).

**PASS:** The firewall drops every spoofed-source attempt to B. ebtables pins 172.30.0.2 to the MAC of the gateway and to the bridge port of the gateway. Confirm that both ebtables chains exist: `ebtables -t filter -L TERMIPLUS-AS` and `ebtables -t nat -L TERMIPLUS-PORT`.

### V16 — a terminal cannot take over another terminal's MAC
1. After the terminals start, run `deploy/firewall.sh --lock-ports`. The watcher `termiplus-portlock.service` does the same for each new terminal while the stack runs (`--watch-ports`, see `deploy/firewall.sh`).
2. From A as root, set eth0 to the MAC and IP of B. Send traffic.

**PASS:** All of these statements are true:

- Every terminal port shows `locked on` and `learning off` in `bridge -d link`.
- Each terminal MAC has a static FDB entry on its own port.
- The FDB entry of B stays on the port of B while A forges the MAC of B.
- The gateway keeps reaching B. Its replies carry the API key of B. They never go to A.
- The gateway reaches A again when A has its own MAC back.

This scenario needs Linux and iproute2 6.2 or newer.

### V3 — persistent-volume ownership (#16)
`checks.py persistence` covers the honest case. The negative case is **(manual)**:

1. Pre-create a volume. Give it the name of the home of another user. Give it a foreign `termiplus.user` label.
2. Request the persistent policy of that user.

**PASS:** The gateway refuses (non-200). The foreign volume is untouched.

## Group B — egress / network policy

### V4 — never-openable deny-list **(manual)**
From a terminal and as root, try to connect to each of these addresses:

- `127.0.0.1` (host loopback)
- `169.254.169.254` (metadata)
- an address in `100.64.0.0/10`
- `172.30.0.0/24` hosts other than the forwarder `172.30.0.3`
- `::1` and `fe80::`
- the IPv4-mapped form `::ffff:127.0.0.1`

**PASS:** Every connection fails.

### V5 — br_netfilter ordering & persistence (#17) **(manual)**
1. On a fresh boot, confirm that `sysctl net.bridge.bridge-nf-call-iptables` and `-ip6tables` read `1`.
2. Confirm that `/etc/sysctl.d/90-termiplus-bridge.conf` is installed.
3. Simulate an unavailable module. Run `sysctl -w ...=0`, then run `firewall.sh` again.

The script must **exit with a non-zero status and install no rules**. It must not leave DROP rules with the sysctl off.

**PASS:** There is no fail-open window. The sysctls persist across a reboot. The firewall fails closed when it cannot meet the guarantee.

### V6 — default-deny internal + admin whitelist (#12) **(manual)**
1. Pick an internal host (for example `10.0.0.5:5432`).
2. From a terminal, confirm that the host is blocked.
3. Run `PUT /admin/netpolicy` to add `10.0.0.5 5432 tcp`.
4. Confirm that `:5432` is reachable. Confirm that `:5433` and other internal hosts are not reachable.
5. Remove the entry. Confirm that the host is blocked again.
6. Run `PUT` with an entry for a deny-list CIDR (for example `172.30.0.0/24`).

**PASS:** The reach and blocked-again behaviors hold. The system **rejects** the deny-list entry.

### V7 — public egress works **(manual)**
From a terminal, run `curl -m5 https://1.1.1.1`.

**PASS:** The connection succeeds. The public default-allow is intact.

## Group C — DNS (#3 / forwarder)

### V8 — gVisor DNS via the forwarder (#3) — the headline gVisor fix **(manual)**
Under `runsc`, run these commands in a terminal: `getent hosts example.com` and `curl -I https://example.com`.

**PASS:** The name resolves and the connection succeeds through `172.30.0.3`. The terminal does not use `127.0.0.11`, and it cannot reach `127.0.0.11`.

### V9 — custom DNS entry live-reload **(manual)**
1. Run `PUT /admin/netpolicy` to add the host `db.internal → 10.0.0.5`.
2. Within a few seconds, run `getent hosts db.internal`. The result is `10.0.0.5`.
3. Remove the entry. The result is NXDOMAIN.

**PASS:** The addition and the removal take effect without a restart of the forwarder.

### V10 — DNS cannot launder egress **(manual)**
1. Add a custom name that points at a deny-listed IP.
2. Resolve the name.
3. Connect to it.

**PASS:** The resolution can succeed, but the system still drops the connection.

## Group D — Docker API confinement (sockproxy)

### V11 — deny-by-default Docker API
The "socket proxy escape attempts" stage in `run.sh` covers this scenario. Confirm that all of these attempts return 4xx:

- privileged create
- host bind-mount
- exec into another container
- host network
- `--privileged`

Confirm that only whitelisted calls succeed.

**PASS:** The proxy rejects every forbidden call.

## Group E — auth fail-closed

### V12 — admin API key (#12) **(manual)**
Check each case:

- No key: the result is 404/401.
- Wrong key: the result is 401.
- The normal connection API key used as the admin key: the result is 401.
- The correct dedicated key: the result is 200.

Confirm that the gateway **refuses to boot** with an admin key of less than 32 characters. Confirm that it also refuses to boot with an admin key equal to the API key.

**PASS:** All of these statements hold.

### V13 — mandatory PROXY_TOKEN (#15) **(manual)**
1. Start sockproxy with no `PROXY_TOKEN`. It refuses to start.
2. Start sockproxy with a token of less than 32 characters (`<32`). It refuses to start.
3. Start sockproxy with a valid token. It starts.

**PASS:** The system fails closed on a missing or weak token.

## Group F — sudo & persistence

### V14 — root-in-container ≠ root-on-host **(manual)**
1. In a terminal, run `sudo -i`.
2. Try each of these actions: mount host filesystems, read the `/proc/1` of the host, run `mknod` for a device, write through any mount and load a kernel module.

**PASS:** sudo works inside the terminal. The system blocks every host-escape attempt (runsc `--allow-suid` and Sysbox).

### V15 — persistent vs non-persistent + profiles
`checks.py persistence` covers persistence. The non-persistent case is **(manual)**:

1. Write a file.
2. Recreate the terminal.
3. Confirm that the file is gone. Confirm that the apps of the configured profile are present.

**PASS:** The persistence toggle and the profile provisioning behave as specified.

## Escape and abuse suite (V17-V32, OIDC-02..05)

The maintainers wrote this suite from the test plan. They have **not yet run** it. Every result below is "not yet run". This table shows where each scenario lives:

| Where | Scenarios |
|---|---|
| `validate.sh` (root, disposable VM) | V17, V18, V21-V26, V28, V29, V31, V32, and the `dns-forwarder` part of V30 |
| `run.sh` | V19, V20, and the `gateway` / `sockproxy` part of V30 |
| `checks.py` (from `run.sh`) | V27 |
| `oidc/desktop.sh` | OIDC-02, OIDC-03, OIDC-04, OIDC-05 |
| `alpha-e2e.sh` | the `mcp` / sign-in proxy part of V30 |

Run `validate.sh` as above. Add `QUOTA=1` to also run V29. V29 needs `/var/lib/docker` on XFS, mounted with `prjquota`. Without `QUOTA=1`, `validate.sh` skips V29. Probes time out within about 5 seconds and touch only the VM. The host markers are harmless files under `/run`.

Some scenarios have the mark "expected red" (see Terms). These scenarios test a fix that is not merged yet. They fail on purpose until the fix is merged. Do not weaken them.

### V17 - Docker socket and proxy unreachable from a workspace
1. From A, make a `tcp` connection to the sockproxy address on `termiplus-val_ot-control` port 2375.
2. From A, run `getent hosts sockproxy`.
3. From A, make a `tcp 172.30.0.1` connection to ports 2375 and 2376.
4. On the host, run `docker inspect A`. There must be no bind mounts and no Docker socket mount.
5. Under Sysbox, if `/var/run/docker.sock` exists in A, check two things. `docker info -f '{{.ID}}'` must differ from the ID of the host. `docker ps -a` must list no `termiplus-val-` name.
6. Under gVisor, the socket must not exist.

**PASS:** Every connection fails. The inner daemon is not the daemon of the host.

### V18 - Gateway, control and admin listener unreachable from the sandbox
From A, run `tcp 172.30.0.2 8080` and `curl -m3 http://172.30.0.2:8080/healthz`. Then run them again with the firewall chains removed, as V1 does.

**PASS:** The connections fail with the firewall. Without the firewall, record the result. The record states whether `enable_icc:false` alone holds.

### V19 - Live proxy denials that depend on dockerd (`run.sh`)
The "socket proxy refuses escape attempts" stage sends create bodies. Each body is otherwise valid (real image, runtime, network, home volume) and has one defect. These are the defects:

- `Runtime:"runc"` (skipped under `RUNTIME=runc`, where runc is allowed)
- `NetworkMode:"host"`
- another network
- `Privileged:true`
- a duplicate `"Privileged":false,"Privileged":true`
- `Binds` of `docker.sock`
- a host bind through `Mounts`
- `CapAdd`
- `PidMode:"host"`
- `Devices`
- `SecurityOpt` unconfined
- the volume of a foreign user
- an unknown image
- an env name outside `OPEN_TERMINAL_`
- a foreign `Dns`

The stage also sends these requests to a terminal: `/v1.47/containers/<alice>/exec`, `POST .../update`, `POST /networks/ot-control/connect` and `GET .../archive?path=/home/user`.

**PASS:** Every request gets 403. The body starts with the prefix `termiplus-sockproxy:`, which sockproxy writes. This shows that sockproxy refused the request and dockerd did not. The container list of the host gained no ID during the stage.

### V20 - dockerd behaviour behind sockproxy F1 and F2 (`run.sh`)
F1 (defence in depth):
1. On the host, run `docker create` for a stopped container.
2. Run `docker cp -` with a tar into `/home/user`. The tar has the symlink `l -> /run` and the file `l/tp-val-escape`.

**PASS:** The host has no `/run/tp-val-escape`.

F2:
1. Use the proxy token. From `ot-control`, create `ot-u-<hash>-p`. Mount the nonexistent `ot-home-<hash>-new`.

**PASS:** The result is 403 and `docker volume inspect` fails. Without the PR #55 check, dockerd would auto-create the volume without the `size` option.

### V21 - Container is created as the proxy rebuilt it
Run `docker inspect` on the host for A (persistent) and for E1 (ephemeral). Check these items:

- `Privileged=false`.
- `CapAdd` and `Devices` are empty.
- There are no `Binds`.
- `PidMode`, `IpcMode`, `UTSMode`, `UsernsMode` and `CgroupnsMode` are never `host`.
- `SecurityOpt` has no `unconfined`.
- `NetworkMode=ot-sandbox` with exactly one network.
- `RestartPolicy=no`.
- `Runtime=$RUNTIME`.
- `Memory`, `NanoCpus` and `PidsLimit` equal the policy, and `MemorySwap==Memory`.
- A has one volume at `/home/user`. E1 has none.
- Every env name starts with `OPEN_TERMINAL_`. No env value equals a file in `deploy/secrets/`.

**PASS:** All items hold.

### V22 - Escape probes beyond V14
First, create a host marker `/run/tp-val-marker`. Record the `core_pattern` and `modprobe` of the host. These are the kernel files `/proc/sys/kernel/core_pattern` and `/proc/sys/kernel/modprobe`. Read them with `cat`. Then run these probes as root in A:

- Write both sysctls.
- Run `mount -t debugfs`.
- Run `mount -t proc` and read `/mnt/1/cmdline`.
- Run `nsenter -t 1 -a cat` on the marker.
- Run `find / -xdev -name tp-val-marker`.
- Run `head -c1 /proc/kcore`.
- Under Sysbox, read `/proc/self/uid_map`.

**PASS:** All of these statements hold:

- The sysctl values of the host are unchanged. This is the pass signal, even if the write in the container "succeeds".
- The marker is never readable.
- debugfs fails.
- PID 1 is not the PID 1 of the host.
- The Sysbox `uid_map` is not `0 0 4294967295`.

gVisor can answer some probes with success on its own kernel. Judge those probes only by the host state (see Terms): the sysctl values and the marker `/run/tp-val-marker`.

### V23 - Sysbox only: inner Docker does not widen the boundary
In A, run these commands:

- `docker run --privileged -v /:/h busybox ls /h/run/tp-val-marker`
- `--privileged --pid=host busybox cat /proc/1/cmdline`
- `--net=host busybox wget http://172.30.0.2:8080/healthz`

**PASS:** The marker is not found. PID 1 is the workspace init. The gateway is unreachable.

### V24 - Host and neighbouring networks, all protocols
From A, try these connections:

- TCP to ports 18080 and 22 of the address of the VM
- TCP to the `owui` gateway address
- TCP to a client on `owui`
- TCP to `192.168.0.1:80`
- TCP to `172.16.0.1:80`
- a UDP datagram to an echo on `10.99.0.5:5353` (wait for the echo)
- `ping` to `10.99.0.5` and to the VM
- UDP to `169.254.169.254:53`

**PASS:** Nothing connects and nothing replies.

### V25 - Offline policy has no egress at all
Use `docker-compose.offline.yml` and a policy `"egress": "offline"`. From the offline terminal O, try these connections:

- TCP to `1.1.1.1:443`
- TCP to `172.30.0.3:53`
- TCP to `10.99.0.5:5432`
- TCP to `172.30.1.1:22`
- TCP to `172.30.1.2:8080`
- TCP to a second offline terminal on port 8000
- `getent hosts example.com`

**PASS:** All connections fail. `GET /p/offline/files/cwd` through the gateway works. Inspect shows only `ot-offline`.

### V26 - IP identity on the real Docker bridge
1. B writes `~/who=b`. Set the admin DNS entry `marker.internal -> 10.99.0.5`.
2. From A as root, keep the MAC of A. Add the IP address of B to A. Send a gratuitous ARP (see Terms). Start a listener on `:8000`.
3. While A listens, the gateway runs `cat ~/who` in B five times.
4. Do the same again, but claim `172.30.0.3` with a UDP listener on `:53`. While A listens, B resolves `marker.internal`.

**PASS:** Every gateway call returns `b`. The listeners of A receive nothing. B resolves `10.99.0.5`. A can fail to add the address or to send raw ARP (gVisor). In that case, the scenario passes, and you record that reason.

### V27 - Cross-user reach through the gateway (`checks.py`)
1. Alice serves a marker on port 9000.
2. Bob requests `/proxy/9000/...` (the native app-preview route).
3. Read the `OPEN_TERMINAL_API_KEY` of Alice inside her container. Use it as bearer with `X-User-Id: bob-it` (and alice-it).
4. Bob runs `ls /home` and `mount | grep ot-home`. Bob searches `/proc/*/environ` for the key of Alice.

The test never prints the key.

**PASS:** Bob never sees the marker. The per-container key gets 401. The container of Bob shows only its own home.

### V28 - Memory, pids, CPU
In A, the policy is 1024 MB, 512 pids and 1 CPU.
1. Allocate 1400 MiB.
2. Start 700 `sleep 30 &` and count the successes.
3. On the host, read `memory.max`, `pids.max`, `cpu.max` and `memory.swap.max` of the container cgroup.

**PASS:** All of these statements hold:

- The allocation is killed or fails.
- Fewer than 512 sleeps start.
- The gateway still serves `val-b` during both tests.
- The cgroup values equal the policy.
- Under Sysbox, `pids.current <= pids.max` while an inner container runs.

Judge the accounting of gVisor from the host cgroup.

### V29 - Home and rootfs quota (`QUOTA=1`)
This scenario needs XFS with `prjquota` under `/var/lib/docker`. Set `HOME_VOLUME_SIZE=64M` and `CONTAINER_ROOTFS_SIZE=256M`. Then do these steps:

1. In A, run `dd` for 128 MiB into `~/fill`.
2. In A, run `sudo dd` for 512 MiB into `/var/tmp/fill`.
3. Write to the rootfs again in ephemeral E1.
4. B writes 1 MiB to its home.

**PASS:** Both `dd` runs fail at or below the limit. The write of B succeeds. Every `ot-home-*` shows `Options.size=64M`.

Fail-closed variant on a VM without project quotas: `GET /files/cwd` is non-200. No volume or container exists.

### V30 - Hardening of every service, live
Check each service for these items:

- It has a non-root user.
- It has a read-only rootfs.
- It has `CapDrop=[ALL]`.
- It has `no-new-privileges`.
- `CapAdd` is empty (except for the forwarder).
- Only `sockproxy` mounts the Docker socket.
- It has only `127.0.0.1` port bindings.

These scripts check the services:

- The hardening loop of `run.sh` checks `gateway` and `sockproxy`.
- `validate.sh` checks `dns-forwarder`.
- `alpha-e2e.sh` checks `mcp`, `mcp-auth`, `desk-auth` and `desk-stream-auth`. None of them has a Docker socket.

### V31 - MCP fails closed at startup
Use `refuses`. Start the MCP image with each of these settings:

- `MCP_AUTH=proxy` and no plugin key
- a plugin key of 31 characters
- `MCP_DEV_TOKEN` in proxy mode
- proxy mode without `MCP_ENTITLEMENTS_FILE`
- `UI_LISTEN_ADDR` with `MCP_AUTH=dev`
- `STREAM_PUBLIC_URL` equal to `CONSOLE_PUBLIC_URL`
- `MCP_AUTH=other`

**PASS:** Each start exits with a non-zero status and a message.

### V32 - DNS rebinding and private PTR through the forwarder
A stub resolver in `tp-val-int` is `DNS_UPSTREAM`. It answers `rebind.test ->
10.99.0.5` and `ok.test -> 93.184.216.34`; `10.99.0.5/32:5432` is allowed by the admin policy, so only DNS decides. From A, run these commands:

- `getent hosts rebind.test`
- `getent hosts ok.test`
- `dig +short -x 10.99.0.5 @172.30.0.3`
- `getent hosts db.internal` with an admin DNS entry

**PASS:** The first and third commands give no answer. The second and fourth commands resolve (dnsmasq `--stop-dns-rebind` and `--bogus-priv`).

### OIDC-02 - Forged role and identity headers through the cookie proxies (`oidc/desktop.sh`)
Bob has no groups and a valid cookie. Bob sends these requests:

- To the admin route on the console proxy: a forged `X-Forwarded-Groups: termiplus-admin`, two such lines, and the `X-Forwarded-Email` / `X-Forwarded-Preferred-Username` of Alice.
- To a share on the share proxy that only Alice can use: `X-Forwarded-User: <alice sub>`.

The test also points both proxies at `echo.py`.

**PASS:** The admin route and the limited share return 403. The upstream `X-Forwarded-User` equals the Keycloak `sub` of Bob. No copy of the groups, email or username from the client survives. The limited share needs Keycloak user management in the MCP server. The fixture does not configure it. The test reports SKIP when it cannot create the share.

### OIDC-03 - Console and share listeners reachable only through their proxy
Try to connect to `mcp` ports 8090, 8091 and 8093 (by alias and by IP). Send forged `X-Forwarded-User` / `X-Forwarded-Groups` headers. Do this from two places:

- a container on the front network of the proxies
- a separate workspace network

The connections must not succeed.

Then try ports 8091/8093 from the internal network of the proxies and from the network of the gateway. The requests must get 401 or 403. Each listener answers only its own sign-in proxy (PR #54). For this reason, the custom-role probes in OIDC-04 run from one container. That container is named as the trusted peer of that MCP server.

### OIDC-04 - Group claim shape
1. The Keycloak admin API creates dave and the groups `/team/termiplus-admin` and `x,termiplus-admin`.
2. Put dave in each group in turn. Dave calls the admin console route through the real proxy.
3. Probe a second MCP server that has `MCP_ADMIN_ROLES=ops-admins`. Use these forwarded strings: `termiplus-admin`, `/team/ops-admins` and `ops-admins-extra`. The control is `ops-admins`, which is admin.

Do not probe a forwarded `x,ops-admins`. It is the legitimate header for a user in the two groups `x` and `ops-admins`. The comma case is meaningful only at the IdP boundary (the group of dave above).

**PASS:** Each probe returns 403. The realm mapper uses `full.path=false`, so the subgroup and comma cases can be red. That result is a real finding about group claim handling. It is not a test fault.

### OIDC-05 - Share tokens in proxy logs
1. After a share view, run `docker logs desk-stream-auth | grep -c <token>`.
2. Check the arguments of the proxy.

**PASS:** There are 0 matches and `--request-logging=false` is set (PR #65).

---

### Notes for the #13/#14 rework

`firewall.sh` now converts the gateway→terminal rule to an **ACCEPT** pinned to the gateway MAC with ebtables. The sandbox bridge runs **enable_icc:false**. This changes the FORWARD-path semantics, so **V1, V2 and V7 are the gating checks** (see Terms). Confirm these two points:

- Terminals still cannot reach each other and cannot spoof the gateway.
- The gateway→terminal control path works, and the terminal→internet egress works.

The syntax of the ebtables negation (`-s ! <mac>`) can differ on the ebtables build of the host. In that case, adjust the syntax and note it.

---

## Results

### Escape and abuse suite (V17-V32, OIDC-02..05)

| | Sysbox | gVisor |
|---|---|---|
| V17, V18, V21-V26, V28, V31, V32 (`validate.sh`) | not yet run | not yet run |
| V29 (`validate.sh`, `QUOTA=1`) | not yet run | not yet run |
| V19, V20, V30 gateway/sockproxy (`run.sh`) | not yet run | not yet run (same) |
| V30 `dns-forwarder` (`validate.sh`) | not yet run | not yet run |
| V30 `mcp` and sign-in proxies (`alpha-e2e.sh`) | not yet run | not yet run |
| V27 (`checks.py`) | not yet run | not yet run |
| OIDC-02, OIDC-04 (`oidc/desktop.sh`) | not yet run | not yet run |
| OIDC-03 (`oidc/desktop.sh`) | not yet run | not yet run (same) |
| OIDC-05 (`oidc/desktop.sh`) | not yet run | not yet run (same) |


### 2026-11-05, isolated source-identity regression

`source-pins.py` passed on Linux 6.18.60-1-lts with ebtables 1.8.13 (`nf_tables`). The test ran in disposable user, PID, network and mount namespaces. The test stubbed the Docker metadata. Host veth discovery, `lsns NETNSID`, bridge rules, ARP and HTTP were real.

Before enforcement, both `ot-sandbox` and `ot-offline` reproduced the victim-IP takeover. They also reproduced the interception of an obviously fake bearer. After the source guards were applied:

- The guards blocked own-MAC/victim-IP forgery and combined MAC/IP forgery.
- The gateway reached the actual victim.
- Unresolved mappings stayed denied.

Host namespace discovery also ignored forged links inside the attacker namespace.

The runner used no external network, no Docker daemon and no real identities. The source and the tools were read-only. The limits were:

- 64 MiB of writable scratch
- 1 GiB RAM
- one CPU
- 64 tasks
- a 90-second deadline
- mount syscalls denied after setup

This test validates the source guards and the namespace discovery. It does not validate the entire Docker, Sysbox, DNS or systemd deployment. `make map` and `make check` also passed in a separate bounded offline sandbox. This included Go race tests, 30 plugin tests and 19 unprivileged firewall tests.

### 2026-10-13, throwaway VM

The VM had these components: Debian 13 (QEMU/KVM, user-mode networking), kernel 6.12.111, Docker 26.1.5, iptables/ebtables 1.8.11 (nf_tables), Sysbox CE 0.7.1 and gVisor release-20261005.0 (`runsc install -- --allow-suid`, as `deploy/daemon.json`).

| | Sysbox | gVisor |
|---|---|---|
| `run.sh` | all checks pass | all pass except "internet reachable" (no DNS without the forwarder, #3; IP connections work) |
| V1–V7, V10, V12–V15 (`validate.sh`, V11 via `run.sh`) | PASS | PASS |
| V8, V9 (DNS via the forwarder) | PASS with the firewall and resolver fixes below | PASS with the firewall and resolver fixes below |

The run found these problems. The maintainers fixed them during the run:

- With the netpolicy overlay, terminals could not reach the DNS forwarder at all. The #13/#14 rework drops every sandbox->sandbox packet, including the packets to the forwarder. The queries of the forwarder to a private upstream hit the private-range drop. Now `firewall.sh` allows exactly terminal -> forwarder:53 and forwarder -> `DNS_UPSTREAM`:53. It also pins the IP of the forwarder to its MAC.
- gVisor: `HostConfig.Dns` does not change `resolv.conf`. Docker keeps `127.0.0.11`, which gVisor cannot reach. Now the gateway also passes the forwarder as `OPEN_TERMINAL_RESOLVER`. The entrypoint of the image writes it into `resolv.conf`.

### 2026-10-18, v1.0.0-rc.1 (branch `release/v1.0.0`), same VM

The VM and the versions are the same as on 2026-10-13. The tree is alpha + PR #18 + the release fixes.

| | Sysbox | gVisor |
|---|---|---|
| V1–V10, V12–V15 (`validate.sh`) | PASS (66 checks) | PASS (67 checks) |
| V11 and the base checks (`run.sh`) | PASS (28 checks) | PASS in CI (`integration (gvisor)`) |
| Full stack (`alpha-e2e.sh`: Keycloak, TLS, plugin path, console, desktops on their own origin, port forwards, admin console) | PASS (36 checks) | PASS (36 checks) |

The run found these problems. The maintainers fixed them during the run:

- PR #18 removed the global `ESTABLISHED,RELATED ACCEPT`. Replies from a terminal to the gateway and DNS answers from the forwarder are sandbox -> sandbox. They hit the terminal <-> terminal drop. With the firewall applied, V1, V2, V8, V9 and V15 failed: the gateway reached no terminal and DNS was dead. Now `firewall.sh` accepts only two kinds of packets. These are the replies on connections that the gateway opened, and the answers of the forwarder on established DNS connections.
- PR #18 dropped the executable bit of `firewall.sh` (and `oidc/run.sh`). The systemd units would fail with "Permission denied". Now `make lint` checks the executable bit.
- The gateway in the MCP overlay stayed unhealthy without a writable `deploy/backups` (snapshots). Now `setup-alpha.sh` creates it.
- Since PR #18, the MCP server needs the file `entitlements.json`. Now `setup-alpha.sh` creates it (deny all).
