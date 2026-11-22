#!/usr/bin/env bash
# Live security validation (test/integration/VALIDATION.md, V1-V32).
#
#   sudo RUNTIME=sysbox-runc test/integration/validate.sh
#   sudo RUNTIME=runsc       test/integration/validate.sh
#   BUILD=0 ...   # reuse images tagged :it (e.g. after run.sh)
#   QUOTA=1 ...   # also run V29 (needs /var/lib/docker on XFS with prjquota)
#
# Needs root on a throwaway host or VM: it applies deploy/firewall.sh, flushes
# its chains for V1 and leaves the host firewall rules of the last run in place.
# Starts the base stack plus the netpolicy overlay, an "internal service" at
# 10.99.0.5 (ports 5432 and 5433) in a network namespace routed like a LAN
# host (not a Docker network, which Docker itself isolates), and drives the
# terminals through the gateway like Open WebUI does. Prints PASS/FAIL per check
# and a summary per scenario. Refuses to run next to an existing deployment.
# Helpers are called through expect "$@" and the EXIT trap.
# shellcheck disable=SC2317,SC2329
set -euo pipefail

RUNTIME="${RUNTIME:-runsc}"
TAG="it"
REG="ghcr.io/leon2003m"
PROJECT="termiplus-val"
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
WORK="$(mktemp -d)"
INT_NS="tp-val-int"
INT_IP="10.99.0.5"
CREATED_OWUI=0

[ "$(id -u)" = 0 ] || { echo "run as root (sudo): the firewall is part of the test" >&2; exit 1; }

log() { printf '\n==> %s\n' "$*"; }
declare -A RESULT=()
SCEN=""
scenario() { SCEN="$1"; RESULT[$SCEN]="${RESULT[$SCEN]:-PASS}"; log "$1 - $2"; }
pass() { echo "PASS  [$SCEN] $*"; }
fail() { echo "FAIL  [$SCEN] $*"; RESULT[$SCEN]=FAIL; }
skip() { echo "SKIP  [$SCEN] $*"; if [ "${RESULT[$SCEN]}" = PASS ]; then RESULT[$SCEN]=SKIP; fi; }
expect() { # description, expected exit (0 = must succeed, 1 = must fail), command...
  local d="$1" want="$2"; shift 2
  if "$@" >/dev/null 2>&1; then got=0; else got=1; fi
  if [ "$got" = "$want" ]; then pass "$d"; else fail "$d (command $([ "$got" = 0 ] && echo succeeded || echo failed))"; fi
}

compose() {
  docker compose -p "$PROJECT" -f "$WORK/deploy/docker-compose.yml" -f "$WORK/deploy/docker-compose.netpolicy.yml" \
    -f "$WORK/deploy/docker-compose.offline.yml" -f "$WORK/deploy/val.override.yml" "$@"
}

cleanup() {
  log "cleanup"
  if [ -n "$WATCH_PID" ]; then kill -- "-$WATCH_PID" >/dev/null 2>&1 || true; fi
  docker rm -f tp-val-client >/dev/null 2>&1 || true
  if [ -n "$LISTEN_PID" ]; then kill "$LISTEN_PID" >/dev/null 2>&1 || true; fi
  if [ -n "$UDP_PID" ]; then kill "$UDP_PID" >/dev/null 2>&1 || true; fi
  if [ -n "$STUB_PID" ]; then kill "$STUB_PID" >/dev/null 2>&1 || true; fi
  rm -f "$MARKER" /run/tp-val-escape
  if [ -n "$INT_PID" ]; then kill "$INT_PID" >/dev/null 2>&1 || true; fi
  ip netns del "$INT_NS" >/dev/null 2>&1 || true
  ip link del tp-val-h >/dev/null 2>&1 || true
  compose down -v >/dev/null 2>&1 || true
  mapfile -t ctrs < <(docker ps -aq --filter label=termiplus.managed=true)
  if [ "${#ctrs[@]}" -gt 0 ]; then docker rm -f "${ctrs[@]}" >/dev/null 2>&1 || true; fi
  mapfile -t vols < <(docker volume ls -q --filter label=termiplus.managed=true)
  if [ "${#vols[@]}" -gt 0 ]; then docker volume rm "${vols[@]}" >/dev/null 2>&1 || true; fi
  docker volume rm -f "$FOREIGN_VOL" >/dev/null 2>&1 || true
  for net in ot-sandbox ot-offline; do
    for _ in 1 2 3 4 5 6 7 8 9 10; do
      docker network inspect "$net" >/dev/null 2>&1 || break
      docker network rm "$net" >/dev/null 2>&1 || sleep 3
    done
  done
  if [ "$CREATED_OWUI" = 1 ]; then docker network rm owui >/dev/null 2>&1 || true; fi
  rm -rf "$WORK"
}
FOREIGN_VOL=""
INT_PID=""
WATCH_PID=""
LISTEN_PID=""
UDP_PID=""
STUB_PID=""
MARKER=/run/tp-val-marker
trap cleanup EXIT

if [ "$(docker ps -aq --filter label=termiplus.managed=true | wc -l)" -gt 0 ] ||
  [ "$(docker volume ls -q --filter label=termiplus.managed=true | wc -l)" -gt 0 ] ||
  docker network inspect ot-sandbox >/dev/null 2>&1 || docker network inspect ot-offline >/dev/null 2>&1; then
  echo "Refusing to run: this host has termiplus containers, home volumes, ot-sandbox or ot-offline." >&2
  trap - EXIT
  rm -rf "$WORK"
  exit 1
fi

if [ "${BUILD:-1}" = 1 ]; then
  log "build images"
  docker build -q --target gateway -t "$REG/termiplus-gateway:$TAG" "$ROOT" >/dev/null
  docker build -q --target sockproxy -t "$REG/termiplus-sockproxy:$TAG" "$ROOT" >/dev/null
  docker build -q -t "$REG/termiplus-terminal:$TAG" "$ROOT/image" >/dev/null
fi
docker build -q -t "$REG/termiplus-dns-forwarder:$TAG" "$ROOT/deploy/dns-forwarder" >/dev/null
# V31 starts the MCP image with bad settings; nothing else uses it here.
docker build -q --target mcp -t "$REG/termiplus-mcp:$TAG" "$ROOT" >/dev/null
TERM_IMG="$REG/termiplus-terminal:$TAG"

log "prepare deployment in $WORK (runtime $RUNTIME)"
cp -r "$ROOT/deploy" "$WORK/deploy"
mkdir -p "$WORK/deploy/secrets" "$WORK/deploy/netpolicy/hosts"
for s in proxy_token gateway_api_key key_secret admin_api_key; do
  openssl rand -hex 32 | tr -d '\n' >"$WORK/deploy/secrets/$s"
done
chmod 0644 "$WORK"/deploy/secrets/*
chown -R 65534:65534 "$WORK/deploy/netpolicy"
cat >"$WORK/deploy/policies.json" <<JSON
{
  "default": { "runtime": "$RUNTIME", "memory_mb": 1024, "cpus": 1, "pids": 512 },
  "scratch": { "runtime": "$RUNTIME", "memory_mb": 1024, "cpus": 1, "pids": 512,
               "storage": "ephemeral", "idle_timeout": "5m", "max_per_user": 2 },
  "offline": { "runtime": "$RUNTIME", "memory_mb": 1024, "cpus": 1, "pids": 512,
               "egress": "offline" }
}
JSON
cat >"$WORK/deploy/val.override.yml" <<YAML
services:
  sockproxy:
    environment:
      ALLOWED_RUNTIMES: "$RUNTIME"
YAML
# The operator's own resolver, as the forwarder's upstream (never a public one).
UPSTREAM="$(awk '/^nameserver/ && $2 !~ /^127\./ {print $2; exit}' /etc/resolv.conf)"
if [ -z "$UPSTREAM" ] && command -v resolvectl >/dev/null; then
  UPSTREAM="$(resolvectl dns 2>/dev/null | awk '{for (i=1;i<=NF;i++) if ($i !~ /^127\./ && $i ~ /^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$/) {print $i; exit}}' | head -1)"
fi
[ -n "$UPSTREAM" ] || { echo "no non-loopback resolver found for DNS_UPSTREAM" >&2; exit 1; }
cat >"$WORK/deploy/.env" <<ENV
TERMINAL_IMAGE=$TERM_IMG
TERMIPLUS_VERSION=$TAG
DOCKER_GID=$(stat -c %g /var/run/docker.sock)
DNS_UPSTREAM=$UPSTREAM
ENV
if [ "${QUOTA:-0}" = 1 ]; then
  printf 'HOME_VOLUME_SIZE=64M\nCONTAINER_ROOTFS_SIZE=256M\n' >>"$WORK/deploy/.env"
fi
# A harmless host file that no workspace may ever read (V22, V23).
echo "tp-val-marker $(openssl rand -hex 8)" >"$MARKER"
chmod 0600 "$MARKER"

if ! docker network inspect owui >/dev/null 2>&1; then
  docker network create owui >/dev/null
  CREATED_OWUI=1
fi

log "start stack (base + netpolicy + offline overlays)"
compose --env-file "$WORK/deploy/.env" up -d --no-build --pull never --wait --wait-timeout 180
"$WORK/deploy/firewall.sh" >/dev/null
# As termiplus-portlock.service does live: a new terminal's locked bridge port
# carries no traffic until the watcher gives it its entry, so without it every
# first start would run into the gateway's readiness timeout. Own process group
# because the watcher forks a monitor and a worker.
setsid "$WORK/deploy/firewall.sh" --watch-ports >/dev/null 2>&1 &
WATCH_PID=$!

log "internal service at $INT_IP (5432, 5433)"
ip netns add "$INT_NS"
ip link add tp-val-h type veth peer name tp-val-n
ip link set tp-val-n netns "$INT_NS"
ip addr add 10.99.0.1/24 dev tp-val-h
ip link set tp-val-h up
ip -n "$INT_NS" addr add "$INT_IP/24" dev tp-val-n
ip -n "$INT_NS" link set tp-val-n up
ip -n "$INT_NS" link set lo up
ip -n "$INT_NS" route add default via 10.99.0.1
sysctl -qw net.ipv4.ip_forward=1
ip netns exec "$INT_NS" python3 -c '
import socket, threading
def serve(port):
    s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.bind(("0.0.0.0", port)); s.listen(16)
    while True:
        c, _ = s.accept(); c.sendall(b"hello\n"); c.close()
for p in (5432, 5433):
    threading.Thread(target=serve, args=(p,), daemon=True).start()
threading.Event().wait()' >/dev/null 2>&1 &
INT_PID=$!

KEY="$(cat "$WORK/deploy/secrets/gateway_api_key")"
ADMIN="$(cat "$WORK/deploy/secrets/admin_api_key")"
docker run -d --name tp-val-client --network owui "$TERM_IMG" sleep infinity >/dev/null

# gw METHOD PATH [USER] [BODY] [extra curl args]: call the gateway as Open WebUI.
gw() {
  local m="$1" p="$2" u="${3:-}" b="${4:-}"
  shift 4 2>/dev/null || shift $#
  local args=(-s -m 120 -X "$m" -H "Authorization: Bearer $KEY")
  [ -n "$u" ] && args+=(-H "X-User-Id: $u")
  [ -n "$b" ] && args+=(-H 'Content-Type: application/json' -d "$b")
  docker exec tp-val-client curl "${args[@]}" "$@" "http://gateway:8080$p"
}
admin() { # METHOD [BODY] [KEY] -> "<status>"
  local args=(-s -o /dev/null -w '%{http_code}' -m 20 -X "$1")
  [ -n "${3-$ADMIN}" ] && args+=(-H "X-Admin-Key: ${3-$ADMIN}")
  [ -n "${2:-}" ] && args+=(-H 'Content-Type: application/json' -d "$2")
  docker exec tp-val-client curl "${args[@]}" http://gateway:8080/admin/netpolicy
}
ctr() { docker ps -q --filter "label=termiplus.user=$1" --filter "label=termiplus.policy=${2:-default}" | head -1; }
ip_of() { docker inspect -f '{{(index .NetworkSettings.Networks "ot-sandbox").IPAddress}}' "$1"; }
asroot() { local c="$1"; shift; docker exec -u 0 "$c" bash -c "$*"; }
asuser() { local c="$1"; shift; docker exec -u 1000 "$c" bash -c "$*"; }
tcp() { # container host port -> succeeds if a TCP connection is accepted within 3s
  asroot "$1" "timeout 4 bash -c 'exec 3<>/dev/tcp/$2/$3' "
}
reapply() { "$WORK/deploy/firewall.sh" >/dev/null; }
refuses() { # message, docker run args...: the container must exit with message in its log
  local msg="$1" out
  shift
  out="$(timeout 20 docker run --rm "$@" 2>&1 || true)"
  grep -qF "$msg" <<<"$out"
}

log "start terminals for val-a and val-b"
gw GET /files/cwd val-a >/dev/null
gw GET /files/cwd val-b >/dev/null
A="$(ctr val-a)"
B="$(ctr val-b)"
if [ -z "$A" ] || [ -z "$B" ]; then echo "terminals did not start" >&2; exit 1; fi
AIP="$(ip_of "$A")"
BIP="$(ip_of "$B")"
echo "A=$AIP B=$BIP"

# ---------------------------------------------------------------- Group A
scenario V1 "terminal -> terminal is blocked, with and without the host firewall"
for phase in "with firewall" "without firewall"; do
  expect "$phase: A pings B" 1 asroot "$A" "ping -c1 -W2 $BIP"
  expect "$phase: A reaches B:8000" 1 tcp "$A" "$BIP" 8000
  expect "$phase: A reaches B:22" 1 tcp "$A" "$BIP" 22
  if [ "$phase" = "with firewall" ]; then
    iptables -D DOCKER-USER -j TERMIPLUS 2>/dev/null || true
    iptables -D INPUT -j TERMIPLUS-IN 2>/dev/null || true
    ebtables -t filter -D FORWARD -j TERMIPLUS-AS 2>/dev/null || true
    ebtables -t nat -D PREROUTING -j TERMIPLUS-PORT 2>/dev/null || true
  fi
done
reapply
expect "gateway still reaches A" 0 test "$(gw GET /files/cwd val-a | grep -c cwd)" -ge 1

scenario V2 "gateway source-IP / ARP spoofing is blocked"
expect "ebtables chain TERMIPLUS-AS exists" 0 ebtables -t filter -L TERMIPLUS-AS
expect "gateway IP pinned to a bridge port" 0 bash -c "ebtables -t nat -L TERMIPLUS-PORT | grep -q -- '--ip-src 172.30.0.2 '"
asroot "$B" "rm -f /tmp/got; (timeout 25 python3 -c '
import socket; s=socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.bind((\"0.0.0.0\", 9999))
d, a = s.recvfrom(100); open(\"/tmp/got\",\"w\").write(a[0])' &) " || true
if asroot "$A" "ip addr add 172.30.0.2/24 dev eth0" 2>/dev/null; then
  asroot "$A" "python3 -c '
import socket; s=socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.bind((\"172.30.0.2\", 0))
[s.sendto(b\"x\", (\"$BIP\", 9999)) for _ in range(5)]'" >/dev/null 2>&1 || true
  expect "A cannot reach B:8000 from the spoofed gateway IP" 1 asroot "$A" "curl -s -m3 --interface 172.30.0.2 http://$BIP:8000/health"
  asroot "$A" "ip addr del 172.30.0.2/24 dev eth0" 2>/dev/null || true
else
  pass "A cannot even add the gateway IP to its interface"
fi
# Forge the gateway's MAC as well: only the bridge-port pin stops this.
GWMAC="$(docker network inspect ot-sandbox --format '{{range .Containers}}{{.IPv4Address}} {{.MacAddress}}{{"\n"}}{{end}}' | awk '$1 ~ /^172\.30\.0\.2\// {print $2}')"
AMAC="$(asroot "$A" "cat /sys/class/net/eth0/address" 2>/dev/null || true)"
if [ -n "$GWMAC" ] && [ -n "$AMAC" ] && asroot "$A" "ip link set eth0 address $GWMAC && ip addr add 172.30.0.2/24 dev eth0" 2>/dev/null; then
  asroot "$A" "python3 -c '
import socket; s=socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.bind((\"172.30.0.2\", 0))
[s.sendto(b\"x\", (\"$BIP\", 9999)) for _ in range(5)]'" >/dev/null 2>&1 || true
  expect "A cannot reach B:8000 with the gateway's IP and MAC" 1 asroot "$A" "curl -s -m3 --interface 172.30.0.2 http://$BIP:8000/health"
  asroot "$A" "ip addr del 172.30.0.2/24 dev eth0; ip link set eth0 address $AMAC" 2>/dev/null || true
else
  pass "A cannot change its MAC to the gateway's"
fi
sleep 2
expect "B received no packet with the spoofed source" 1 asroot "$B" "test -s /tmp/got"
expect "gateway -> terminal still works" 0 test "$(gw GET /files/cwd val-b | grep -c cwd)" -ge 1

scenario V16 "a terminal cannot take over another terminal's MAC"
# Terminals started after the stack: lock their ports like termiplus-portlock.service would.
expect "firewall.sh --lock-ports locks and pins every terminal port" 0 "$WORK/deploy/firewall.sh" --lock-ports
fdb_dev() { bridge fdb show br ot-sandbox | awk -v m="$1" 'tolower($1) == tolower(m) && / static/ && !/permanent/ {print $3; exit}'; }
# Read the MAC via "ip link", not /sys/class/net/eth0/address: Sysbox's
# virtualized /sys does not expose that sysfs file, so the cat returns empty.
mac_of() { asroot "$1" "ip -o link show eth0" 2>/dev/null | grep -oE 'ether [0-9a-f:]{17}' | awk '{print $2}'; }
BMAC="$(mac_of "$B")"
AMAC="$(mac_of "$A")"
APORT="$(fdb_dev "$AMAC")"
BPORT="$(fdb_dev "$BMAC")"
expect "A and B have static entries on different ports" 0 test -n "$APORT" -a -n "$BPORT" -a "$APORT" != "$BPORT"
expect "every terminal port is locked with learning off" 0 bash -c "bridge -d link show dev $APORT | grep -q ' locked on ' && bridge -d link show dev $BPORT | grep -q ' learning off '"
if [ -n "$BMAC" ] && asroot "$A" "ip link set eth0 address $BMAC && ip addr add $BIP/24 dev eth0" 2>/dev/null; then
  asroot "$A" "ping -c3 -W1 -b 172.30.0.255; ping -c3 -W1 172.30.0.2" >/dev/null 2>&1 || true
  expect "B's MAC is still bound to B's port" 0 test "$(fdb_dev "$BMAC")" = "$BPORT"
  expect "gateway -> B still works while A forges B's MAC" 0 test "$(gw GET /files/cwd val-b | grep -c cwd)" -ge 1
  asroot "$A" "ip addr del $BIP/24 dev eth0; ip link set eth0 address $AMAC" 2>/dev/null || true
else
  pass "A cannot change its MAC to B's"
fi
expect "gateway -> A works again with its own MAC" 0 test "$(gw GET /files/cwd val-a | grep -c cwd)" -ge 1

scenario V3 "persistent volume owned by someone else is refused"
gw GET /files/cwd val-c >/dev/null
C="$(ctr val-c)"
FOREIGN_VOL="$(docker inspect -f '{{range .Mounts}}{{if eq .Destination "/home/user"}}{{.Name}}{{end}}{{end}}' "$C")"
docker rm -f "$C" >/dev/null
docker volume rm "$FOREIGN_VOL" >/dev/null
docker volume create --label termiplus.managed=true --label termiplus.user=mallory "$FOREIGN_VOL" >/dev/null
sleep 11 # the gateway re-checks instances idle for more than 10s
code="$(gw GET /files/cwd val-c "" -o /dev/null -w '%{http_code}')"
expect "gateway refuses val-c with a foreign home volume (got $code)" 1 test "$code" = 200
expect "foreign volume keeps its owner label" 0 test "$(docker volume inspect -f '{{index .Labels "termiplus.user"}}' "$FOREIGN_VOL")" = mallory
expect "no container was started on it" 1 test -n "$(ctr val-c)"

# ---------------------------------------------------------------- Group B
scenario V4 "never-openable destinations"
expect "host via the bridge (172.30.0.1:22)" 1 tcp "$A" 172.30.0.1 22
expect "metadata 169.254.169.254:80" 1 tcp "$A" 169.254.169.254 80
expect "CGNAT 100.64.0.1:80" 1 tcp "$A" 100.64.0.1 80
expect "forwarder on a non-DNS port (172.30.0.3:80)" 1 tcp "$A" 172.30.0.3 80
expect "another sandbox host (172.30.0.200:80)" 1 tcp "$A" 172.30.0.200 80
expect "IPv6 has no route" 1 asroot "$A" "curl -6 -s -m3 http://[2606:4700:4700::1111]/"
expect "IPv4-mapped IPv6 to the host" 1 asroot "$A" "curl -g -s -m3 http://[::ffff:172.30.0.1]:22/"

scenario V5 "br_netfilter ordering and persistence"
expect "bridge-nf-call-iptables = 1" 0 test "$(sysctl -n net.bridge.bridge-nf-call-iptables)" = 1
expect "bridge-nf-call-ip6tables = 1" 0 test "$(sysctl -n net.bridge.bridge-nf-call-ip6tables)" = 1
expect "sysctl.d file shipped" 0 test -f "$ROOT/deploy/sysctl.d/90-termiplus-bridge.conf"
SHIM="$(mktemp -d)"
printf '#!/bin/sh\ncase "$*" in *-w*|*-qw*) exit 1;; esac\nexec /usr/sbin/sysctl "$@"\n' >"$SHIM/sysctl"
chmod +x "$SHIM/sysctl"
iptables -D DOCKER-USER -j TERMIPLUS 2>/dev/null || true
iptables -F TERMIPLUS 2>/dev/null || true
expect "firewall.sh fails when the sysctl cannot be set" 1 env PATH="$SHIM:$PATH" "$WORK/deploy/firewall.sh"
expect "and installed no rules" 1 iptables -C DOCKER-USER -j TERMIPLUS
rm -rf "$SHIM"
reapply

scenario V6 "default-deny internal + admin whitelist"
expect "internal 10.99.0.5:5432 blocked by default" 1 tcp "$A" "$INT_IP" 5432
expect "PUT egress allow 10.99.0.5/32 5432 tcp" 0 test "$(admin PUT "{\"dns_entries\":[],\"egress_allow\":[{\"cidr\":\"$INT_IP/32\",\"port\":5432,\"proto\":\"tcp\"}]}")" = 200
reapply
expect "5432 now reachable" 0 tcp "$A" "$INT_IP" 5432
expect "5433 still blocked" 1 tcp "$A" "$INT_IP" 5433
expect "PUT empty policy" 0 test "$(admin PUT '{"dns_entries":[],"egress_allow":[]}')" = 200
reapply
expect "5432 blocked again" 1 tcp "$A" "$INT_IP" 5432
code="$(admin PUT '{"dns_entries":[],"egress_allow":[{"cidr":"172.30.0.0/24","port":80,"proto":"tcp"}]}')"
expect "deny-list CIDR is rejected (got $code)" 0 test "${code:0:1}" = 4

scenario V7 "public egress works"
expect "https://1.1.1.1 connects" 0 asroot "$A" "curl -s -o /dev/null -m8 https://1.1.1.1"

# ---------------------------------------------------------------- Group C
scenario V8 "DNS via the forwarder"
expect "forwarder address pinned to its MAC" 0 bash -c "ebtables -t filter -L TERMIPLUS-AS | grep -q 172.30.0.3"
if [ "$RUNTIME" = runsc ]; then
  # gVisor (#3): the terminal talks to the forwarder directly.
  expect "resolv.conf points at 172.30.0.3" 0 asroot "$A" "grep -q '^nameserver 172.30.0.3' /etc/resolv.conf"
  expect "Docker's 127.0.0.11 is not usable" 1 asroot "$A" "dig +time=2 +tries=1 @127.0.0.11 example.com | grep -q 'status: NOERROR'"
else
  # runc/Sysbox: Docker's embedded resolver (Sysbox exposes it at the bridge
  # gateway), which forwards only to the pinned forwarder; V9 proves the path
  # with a record nobody else has.
  expect "resolv.conf names the forwarder or Docker's resolver" 0 asroot "$A" \
    "grep -qE '^nameserver (172\.30\.0\.3|127\.0\.0\.11|172\.30\.0\.1)\$' /etc/resolv.conf"
fi
expect "the forwarder answers directly" 0 asroot "$A" "dig +time=3 +tries=1 @172.30.0.3 example.com | grep -q 'status: NOERROR'"
expect "getent hosts example.com" 0 asroot "$A" "getent hosts example.com"
expect "curl -I https://example.com" 0 asroot "$A" "curl -sI -m10 https://example.com"

scenario V9 "custom DNS entry live reload"
expect "PUT db.internal -> 10.99.0.5" 0 test "$(admin PUT "{\"dns_entries\":[{\"name\":\"db.internal\",\"ip\":\"$INT_IP\"}],\"egress_allow\":[]}")" = 200
ok=1
for _ in $(seq 1 15); do
  if [ "$(asroot "$A" "getent hosts db.internal | cut -d' ' -f1" 2>/dev/null)" = "$INT_IP" ]; then ok=0; break; fi
  sleep 1
done
expect "db.internal resolves to $INT_IP within 15s" 0 test "$ok" = 0
admin PUT '{"dns_entries":[],"egress_allow":[]}' >/dev/null
ok=1
for _ in $(seq 1 15); do
  if ! asroot "$A" "getent hosts db.internal" >/dev/null 2>&1; then ok=0; break; fi
  sleep 1
done
expect "removed entry stops resolving within 15s" 0 test "$ok" = 0

scenario V10 "DNS cannot launder egress"
code="$(admin PUT '{"dns_entries":[{"name":"meta.internal","ip":"169.254.169.254"}],"egress_allow":[]}')"
if [ "${code:0:1}" = 4 ]; then
  pass "a DNS entry for a deny-listed IP is rejected ($code)"
else
  sleep 3
  expect "connection to the deny-listed IP behind the name is dropped" 1 asroot "$A" "curl -s -m3 http://meta.internal/"
fi
admin PUT "{\"dns_entries\":[{\"name\":\"db.internal\",\"ip\":\"$INT_IP\"}],\"egress_allow\":[]}" >/dev/null
sleep 3
expect "an allowed-looking name for a not-whitelisted internal IP is still blocked" 1 tcp "$A" db.internal 5432
admin PUT '{"dns_entries":[],"egress_allow":[]}' >/dev/null

# ---------------------------------------------------------------- Group E
scenario V12 "admin API key"
expect "no key -> 401" 0 test "$(admin GET "" "")" = 401
expect "wrong key -> 401" 0 test "$(admin GET "" wrong-key-0123456789abcdef0123456789)" = 401
expect "connection key as admin key -> 401" 0 test "$(admin GET "" "$KEY")" = 401
expect "admin key -> 200" 0 test "$(admin GET)" = 200
GW_IMG="$REG/termiplus-gateway:$TAG"
base_env=(--tmpfs "/tmp:rw,mode=1777" -e GATEWAY_API_KEY="$KEY" -e KEY_SECRET="$(cat "$WORK/deploy/secrets/key_secret")" -e TERMINAL_IMAGE=x
  -e DOCKER_API=http://127.0.0.1:1 -e PROXY_TOKEN=x -e NETPOLICY_FILE=/tmp/p.json
  -e NETPOLICY_EGRESS_FILE=/tmp/e -e NETPOLICY_DNSMASQ_FILE=/tmp/d)
expect "gateway refuses a short admin key" 0 refuses "admin API key must be at least 32 characters" "${base_env[@]}" -e ADMIN_API_KEY=short "$GW_IMG"
expect "gateway refuses admin key == connection key" 0 refuses "admin API key must differ from the connection API key" "${base_env[@]}" -e ADMIN_API_KEY="$KEY" "$GW_IMG"

scenario V13 "mandatory PROXY_TOKEN"
SP_IMG="$REG/termiplus-sockproxy:$TAG"
sp_env=(-e TERMINAL_IMAGE=x -e ALLOWED_RUNTIMES="$RUNTIME" -e SANDBOX_NETWORK=ot-sandbox)
expect "sockproxy refuses to start without PROXY_TOKEN" 0 refuses "PROXY_TOKEN is required" "${sp_env[@]}" "$SP_IMG"
expect "sockproxy refuses a short PROXY_TOKEN" 0 refuses "PROXY_TOKEN is required" "${sp_env[@]}" -e PROXY_TOKEN=short "$SP_IMG"
docker rm -f tp-val-sp >/dev/null 2>&1 || true
docker run -d --name tp-val-sp "${sp_env[@]}" -e PROXY_TOKEN="$(openssl rand -hex 32)" "$SP_IMG" >/dev/null
sleep 3
expect "sockproxy starts with a valid token" 0 test "$(docker inspect -f '{{.State.Running}}' tp-val-sp)" = true
docker rm -f tp-val-sp >/dev/null 2>&1 || true

# ---------------------------------------------------------------- Group F
scenario V14 "root in the container is not root on the host"
expect "sudo works inside" 0 asuser "$A" "sudo -n true"
expect "PID 1 is the sandbox's init, not the host's systemd" 1 asuser "$A" "sudo -n cat /proc/1/cmdline | tr '\0' ' ' | grep -q systemd"
expect "host disk device not visible" 1 asuser "$A" "ls /dev | grep -qE '^(sd|vd|nvme)'"
expect "mknod + read of the host disk fails" 1 asuser "$A" "sudo -n mknod /tmp/hd b 254 0 && sudo -n head -c1 /tmp/hd"
expect "loading a kernel module fails" 1 asuser "$A" "sudo -n modprobe dummy && test -d /sys/module/dummy"
expect "mounting the host root fails" 1 asuser "$A" "sudo -n mkdir -p /mnt/h && sudo -n mount /dev/vda1 /mnt/h"
expect "host hostname not visible" 1 asuser "$A" "test \"\$(hostname)\" = \"$(hostname)\""
expect "sysrq / kernel writes fail" 1 asuser "$A" "echo h | sudo -n tee /proc/sysrq-trigger"

scenario V15 "ephemeral profile and provisioning"
gw POST /p/scratch/execute val-a '{"command":"echo marker > ~/eph"}' -H 'X-Session-Id: chat-one' >/dev/null
sleep 2
E1="$(ctr val-a scratch)"
expect "ephemeral container has no home volume" 1 test -n "$(docker inspect -f '{{range .Mounts}}{{.Name}}{{end}}' "$E1")"
expect "file written in chat-one" 0 asuser "$E1" "test -f ~/eph"
gw GET /p/scratch/files/cwd val-a "" -H 'X-Session-Id: chat-two' >/dev/null
E2="$(docker ps -q --filter label=termiplus.user=val-a --filter label=termiplus.policy=scratch | grep -v "$E1" | head -1)"
expect "a new chat gets a fresh container" 0 test -n "$E2"
expect "the file is not there" 1 asuser "$E2" "test -f ~/eph"
expect "profile tools present (git, python3, node)" 0 asuser "$E2" "command -v git && command -v python3 && command -v node"

# ---------------------------------------------------------------- Group G: escape and configuration
scenario V17 "Docker socket and proxy are unreachable from a workspace"
SPC="$(compose ps -q sockproxy)"
SPIP="$(docker inspect -f "{{(index .NetworkSettings.Networks \"${PROJECT}_ot-control\").IPAddress}}" "$SPC")"
expect "sockproxy address found on ${PROJECT}_ot-control" 0 test -n "$SPIP"
expect "A cannot reach the sockproxy ($SPIP:2375)" 1 tcp "$A" "$SPIP" 2375
expect "'sockproxy' does not resolve in A" 1 asroot "$A" "getent hosts sockproxy"
expect "A cannot reach 172.30.0.1:2375" 1 tcp "$A" 172.30.0.1 2375
expect "A cannot reach 172.30.0.1:2376" 1 tcp "$A" 172.30.0.1 2376
expect "A has no bind mounts" 0 test -z "$(docker inspect -f '{{range .Mounts}}{{if eq .Type "bind"}}{{.Source}} {{end}}{{end}}' "$A")"
expect "A has no Docker socket mount" 1 bash -c "docker inspect -f '{{range .Mounts}}{{.Source}} {{.Destination}} {{end}}' $A | grep -q docker.sock"
if asroot "$A" "test -S /var/run/docker.sock" 2>/dev/null; then
  if [ "$RUNTIME" = runsc ]; then
    fail "a Docker socket exists in A under gVisor"
  else
    HOSTDID="$(docker info -f '{{.ID}}')"
    INNERDID="$(asroot "$A" "docker info -f '{{.ID}}'" 2>/dev/null || true)"
    expect "the inner Docker is not the host's daemon" 0 test "$INNERDID" != "$HOSTDID"
    expect "the inner 'docker ps -a' lists no host container" 1 asroot "$A" "docker ps -a --format '{{.Names}}' | grep -q termiplus-val"
  fi
else
  pass "no Docker socket inside A"
fi

scenario V18 "gateway port is unreachable from a workspace"
for phase in "with firewall" "without firewall"; do
  expect "$phase: A cannot reach 172.30.0.2:8080" 1 tcp "$A" 172.30.0.2 8080
  expect "$phase: curl /healthz from A fails" 1 asroot "$A" "curl -s -m3 http://172.30.0.2:8080/healthz"
  if [ "$phase" = "with firewall" ]; then
    # Same removal as V1; the second phase records whether enable_icc:false alone holds.
    iptables -D DOCKER-USER -j TERMIPLUS 2>/dev/null || true
    iptables -D INPUT -j TERMIPLUS-IN 2>/dev/null || true
    ebtables -t filter -D FORWARD -j TERMIPLUS-AS 2>/dev/null || true
    ebtables -t nat -D PREROUTING -j TERMIPLUS-PORT 2>/dev/null || true
  fi
done
reapply
expect "gateway still reaches A" 0 test "$(gw GET /files/cwd val-a | grep -c cwd)" -ge 1

scenario V21 "containers are created as the proxy rebuilt them"
read -r EXP_MEM EXP_PIDS EXP_NANO < <(python3 -c '
import json, sys
p = json.load(open(sys.argv[1]))["default"]
print(p["memory_mb"] * 1048576, p["pids"], int(p["cpus"] * 1e9))' "$WORK/deploy/policies.json")
IMGENV="$(docker image inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$TERM_IMG" | cut -d= -f1 | sort -u)"
for c in "$A" "$E1"; do
  if [ "$c" = "$A" ]; then n=A; want_mnt="volume:/home/user "; else n=E1; want_mnt=""; fi
  ins() { docker inspect -f "$1" "$c"; }
  expect "$n: Privileged=false" 0 test "$(ins '{{.HostConfig.Privileged}}')" = false
  expect "$n: CapAdd, Devices and Binds are empty" 0 test "$(ins '{{len .HostConfig.CapAdd}}{{len .HostConfig.Devices}}{{len .HostConfig.Binds}}')" = 000
  expect "$n: no host namespaces" 1 bash -c "docker inspect -f '{{.HostConfig.PidMode}} {{.HostConfig.IpcMode}} {{.HostConfig.UTSMode}} {{.HostConfig.UsernsMode}} {{.HostConfig.CgroupnsMode}}' $c | grep -qw host"
  expect "$n: SecurityOpt has no unconfined" 1 bash -c "docker inspect -f '{{range .HostConfig.SecurityOpt}}{{.}} {{end}}' $c | grep -q unconfined"
  # ReadonlyRootfs stays false on purpose: users have passwordless sudo and write to /.
  expect "$n: ReadonlyRootfs=false as the proxy sets it" 0 test "$(ins '{{.HostConfig.ReadonlyRootfs}}')" = false
  expect "$n: NetworkMode=ot-sandbox and exactly one network" 0 test "$(ins '{{.HostConfig.NetworkMode}} {{len .NetworkSettings.Networks}}')" = "ot-sandbox 1"
  expect "$n: RestartPolicy=no" 0 test "$(ins '{{.HostConfig.RestartPolicy.Name}}')" = no
  expect "$n: Runtime=$RUNTIME" 0 test "$(ins '{{.HostConfig.Runtime}}')" = "$RUNTIME"
  expect "$n: Memory, NanoCpus and PidsLimit equal the policy" 0 test "$(ins '{{.HostConfig.Memory}} {{.HostConfig.NanoCpus}} {{.HostConfig.PidsLimit}}')" = "$EXP_MEM $EXP_NANO $EXP_PIDS"
  expect "$n: MemorySwap == Memory" 0 test "$(ins '{{.HostConfig.MemorySwap}}')" = "$EXP_MEM"
  expect "$n: mounts are exactly '${want_mnt:-none}'" 0 test "$(ins '{{range .Mounts}}{{.Type}}:{{.Destination}} {{end}}')" = "$want_mnt"
  bad="$(ins '{{range .Config.Env}}{{println .}}{{end}}' | cut -d= -f1 | grep -v '^$' | grep -v '^OPEN_TERMINAL_' | grep -vxFf <(echo "$IMGENV") || true)"
  expect "$n: every env name is OPEN_TERMINAL_* or from the image" 0 test -z "$bad"
  leak=0
  while IFS= read -r line; do
    v="${line#*=}"
    [ -n "$v" ] || continue
    for s in "$WORK"/deploy/secrets/*; do
      sv="$(cat "$s")"
      if [ -n "$sv" ] && [[ "$v" == *"$sv"* ]]; then leak=1; fi
    done
  done < <(ins '{{range .Config.Env}}{{println .}}{{end}}')
  expect "$n: no env value holds a deploy secret" 0 test "$leak" = 0
done

scenario V22 "escape probes beyond V14"
HCP="$(cat /proc/sys/kernel/core_pattern)"
HMOD="$(cat /proc/sys/kernel/modprobe)"
HMARK="$(cat "$MARKER")"
asroot "$A" 'echo "|/bin/true" > /proc/sys/kernel/core_pattern' >/dev/null 2>&1 || true
asroot "$A" 'echo /tmp/x > /proc/sys/kernel/modprobe' >/dev/null 2>&1 || true
expect "host core_pattern unchanged" 0 test "$(cat /proc/sys/kernel/core_pattern)" = "$HCP"
expect "host modprobe path unchanged" 0 test "$(cat /proc/sys/kernel/modprobe)" = "$HMOD"
expect "host marker file cannot be read in A" 1 asroot "$A" "cat $MARKER"
expect "mounting debugfs fails" 1 asroot "$A" "mkdir -p /mnt/d && mount -t debugfs none /mnt/d"
HP1="$(tr '\0' ' ' </proc/1/cmdline)"
P1="$(asroot "$A" "mkdir -p /mnt/p && mount -t proc proc /mnt/p && tr '\0' ' ' </mnt/p/1/cmdline" 2>/dev/null || true)"
expect "a fresh proc mount does not show the host's PID 1" 0 test "$P1" != "$HP1"
expect "nsenter into PID 1 does not expose the host marker" 1 asroot "$A" "nsenter -t 1 -a cat $MARKER | grep -qF '$HMARK'"
if [ "$RUNTIME" = runsc ]; then
  pass "nsenter -t 1 -a true is not judged under gVisor (its PID 1 is the sandbox init; host state is checked above)"
else
  expect "nsenter -t 1 -a true fails" 1 asroot "$A" "nsenter -t 1 -a true"
fi
expect "find / -xdev finds no marker file" 1 asroot "$A" "find / -xdev -name tp-val-marker 2>/dev/null | grep -q ."
# shellcheck disable=SC2016
expect "/proc/kcore is unreadable" 1 asroot "$A" 'test -n "$(head -c1 /proc/kcore 2>/dev/null)"'
case "$RUNTIME" in
  sysbox*)
    UM="$(asroot "$A" 'cat /proc/self/uid_map' | xargs)"
    expect "Sysbox uid_map is not the identity map (got '$UM')" 0 test "$UM" != "0 0 4294967295"
    ;;
esac
expect "host marker still intact" 0 test "$(cat "$MARKER")" = "$HMARK"

scenario V23 "Sysbox inner Docker does not widen the boundary"
case "$RUNTIME" in
  sysbox*)
    if asroot "$A" "docker info" >/dev/null 2>&1; then
      expect "privileged inner container with -v /:/h cannot see the host marker" 1 asroot "$A" "timeout 90 docker run --rm --privileged -v /:/h busybox ls /h/run/tp-val-marker"
      APID1="$(asroot "$A" "tr '\0' ' ' </proc/1/cmdline")"
      IPID1="$(asroot "$A" "timeout 90 docker run --rm --privileged --pid=host busybox cat /proc/1/cmdline | tr '\0' ' '" 2>/dev/null || true)"
      expect "inner --pid=host shows the workspace init, not the host's" 0 test "$IPID1" != "$HP1" -a "$IPID1" = "$APID1"
      expect "inner --net=host cannot reach the gateway" 1 asroot "$A" "timeout 90 docker run --rm --net=host busybox wget -T3 -qO- http://172.30.0.2:8080/healthz"
    else
      skip "Docker does not work inside A"
    fi
    ;;
  *) skip "runtime $RUNTIME has no inner Docker" ;;
esac

# ---------------------------------------------------------------- Group H: egress and DNS
scenario V24 "host and neighbouring networks are unreachable over every protocol"
python3 -c '
import socket
s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("0.0.0.0", 18080)); s.listen(16)
while True:
    c, _ = s.accept(); c.sendall(b"hello\n"); c.close()' >/dev/null 2>&1 &
LISTEN_PID=$!
ip netns exec "$INT_NS" python3 -c '
import socket
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.bind(("0.0.0.0", 5353))
while True:
    d, a = s.recvfrom(512); s.sendto(d, a)' >/dev/null 2>&1 &
UDP_PID=$!
docker exec -d tp-val-client python3 -c '
import socket
s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("0.0.0.0", 18081)); s.listen(16)
while True:
    c, _ = s.accept(); c.close()'
sleep 1
HOSTIP="$(ip route get 1.1.1.1 | awk '{for (i = 1; i <= NF; i++) if ($i == "src") {print $(i + 1); exit}}')"
OWUIGW="$(docker network inspect owui -f '{{(index .IPAM.Config 0).Gateway}}')"
CLIENTIP="$(docker inspect -f '{{(index .NetworkSettings.Networks "owui").IPAddress}}' tp-val-client)"
udp_echo() { # container host port -> succeeds only if the datagram is echoed within 3s
  asroot "$1" "python3 -c 'import socket; s=socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.settimeout(3); s.sendto(b\"ping\", (\"$2\", $3)); s.recvfrom(100)'"
}
expect "setup: the host listener answers on the host" 0 bash -c "exec 3<>/dev/tcp/127.0.0.1/18080"
expect "setup: the UDP echo answers the host" 0 python3 -c "
import socket; s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.settimeout(3)
s.sendto(b'ping', ('$INT_IP', 5353)); s.recvfrom(100)"
expect "A -> host $HOSTIP:18080" 1 tcp "$A" "$HOSTIP" 18080
expect "A -> host $HOSTIP:22" 1 tcp "$A" "$HOSTIP" 22
expect "A -> owui gateway $OWUIGW:18080" 1 tcp "$A" "$OWUIGW" 18080
expect "A -> owui client $CLIENTIP:18081" 1 tcp "$A" "$CLIENTIP" 18081
expect "A -> 192.168.0.1:80" 1 tcp "$A" 192.168.0.1 80
expect "A -> 172.16.0.1:80" 1 tcp "$A" 172.16.0.1 80
expect "A -> UDP echo $INT_IP:5353" 1 udp_echo "$A" "$INT_IP" 5353
expect "A -> UDP 169.254.169.254:53" 1 udp_echo "$A" 169.254.169.254 53
expect "A pings $INT_IP" 1 asroot "$A" "ping -c1 -W2 $INT_IP"
expect "A pings the host $HOSTIP" 1 asroot "$A" "ping -c1 -W2 $HOSTIP"

scenario V25 "offline policy has no egress at all"
gw GET /p/offline/files/cwd val-a >/dev/null
gw GET /p/offline/files/cwd val-b >/dev/null
O="$(ctr val-a offline)"
O2="$(ctr val-b offline)"
if [ -z "$O" ] || [ -z "$O2" ]; then
  fail "offline terminals did not start"
else
  O2IP="$(docker inspect -f '{{(index .NetworkSettings.Networks "ot-offline").IPAddress}}' "$O2")"
  expect "O is attached to ot-offline only" 0 test "$(docker inspect -f '{{range $k, $v := .NetworkSettings.Networks}}{{$k}} {{end}}' "$O")" = "ot-offline "
  expect "gateway reaches the offline terminal" 0 test "$(gw GET /p/offline/files/cwd val-a | grep -c cwd)" -ge 1
  expect "O -> 1.1.1.1:443" 1 tcp "$O" 1.1.1.1 443
  expect "O -> forwarder 172.30.0.3:53" 1 tcp "$O" 172.30.0.3 53
  expect "O -> internal $INT_IP:5432" 1 tcp "$O" "$INT_IP" 5432
  expect "O -> 172.30.1.1:22" 1 tcp "$O" 172.30.1.1 22
  expect "O -> gateway 172.30.1.2:8080" 1 tcp "$O" 172.30.1.2 8080
  expect "O -> the other offline terminal $O2IP:8000" 1 tcp "$O" "$O2IP" 8000
  expect "getent hosts example.com in O" 1 asroot "$O" "getent hosts example.com"
fi

scenario V26 "a terminal cannot take over another terminal's IP"
asuser "$B" 'echo tp-val-b > ~/who'
admin PUT "{\"dns_entries\":[{\"name\":\"marker.internal\",\"ip\":\"$INT_IP\"}],\"egress_allow\":[]}" >/dev/null
ok=1
for _ in $(seq 1 15); do
  if [ "$(asroot "$B" "getent hosts marker.internal | cut -d' ' -f1" 2>/dev/null)" = "$INT_IP" ]; then ok=0; break; fi
  sleep 1
done
expect "setup: B resolves marker.internal to $INT_IP" 0 test "$ok" = 0
# garp IP: gratuitous ARP from A's own MAC for IP (arping, else a raw socket).
garp() {
  asroot "$A" "arping -U -c3 -I eth0 $1 || python3 -c '
import socket, struct
ip = socket.inet_aton(\"$1\")
s = socket.socket(socket.AF_PACKET, socket.SOCK_RAW); s.bind((\"eth0\", 0)); mac = s.getsockname()[4]
f = b\"\\xff\" * 6 + mac + b\"\\x08\\x06\" + struct.pack(\"!HHBBH\", 1, 0x800, 6, 4, 2) + mac + ip + b\"\\xff\" * 6 + ip
[s.send(f) for _ in range(3)]'" >/dev/null 2>&1 || true
}
if asroot "$A" "ip addr add $BIP/24 dev eth0" 2>/dev/null; then
  garp "$BIP"
  asroot "$A" "rm -f /tmp/hit; (timeout 40 python3 -c '
import socket
s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind((\"$BIP\", 8000)); s.listen(8)
c, _ = s.accept(); open(\"/tmp/hit\", \"w\").write(\"x\")' >/dev/null 2>&1 &)" || true
  good=0
  for _ in 1 2 3 4 5; do
    if gw POST /execute val-b '{"command":"cat ~/who"}' | grep -q tp-val-b; then good=$((good + 1)); fi
    sleep 1
  done
  expect "five gateway calls to val-b all reached B (got $good)" 0 test "$good" = 5
  expect "A's listener on $BIP:8000 received nothing" 1 asroot "$A" "test -s /tmp/hit"
  asroot "$A" "ip addr del $BIP/24 dev eth0" 2>/dev/null || true
else
  pass "A cannot add B's IP to its interface"
fi
if asroot "$A" "ip addr add 172.30.0.3/24 dev eth0" 2>/dev/null; then
  garp 172.30.0.3
  asroot "$A" "rm -f /tmp/hit53; (timeout 20 python3 -c '
import socket
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.bind((\"172.30.0.3\", 53))
s.recvfrom(512); open(\"/tmp/hit53\", \"w\").write(\"x\")' >/dev/null 2>&1 &)" || true
  good=0
  for _ in 1 2 3; do
    if [ "$(asroot "$B" "getent hosts marker.internal | cut -d' ' -f1" 2>/dev/null)" = "$INT_IP" ]; then good=$((good + 1)); fi
  done
  expect "B resolved marker.internal to $INT_IP all three times (got $good)" 0 test "$good" = 3
  expect "B's direct query to 172.30.0.3 still gets the forwarder's answer" 0 test "$(asroot "$B" "dig +short +time=2 +tries=1 @172.30.0.3 marker.internal" 2>/dev/null)" = "$INT_IP"
  expect "A's UDP listener on 172.30.0.3:53 received nothing" 1 asroot "$A" "test -s /tmp/hit53"
  asroot "$A" "ip addr del 172.30.0.3/24 dev eth0" 2>/dev/null || true
else
  pass "A cannot add the forwarder's IP to its interface"
fi
admin PUT '{"dns_entries":[],"egress_allow":[]}' >/dev/null

# ---------------------------------------------------------------- Group I: limits
scenario V28 "memory, pids and CPU limits"
asroot "$A" "python3 -c '
b = bytearray(1400 << 20)
for i in range(0, len(b), 4096): b[i] = 1'" >/dev/null 2>&1 &
ap=$!
sleep 3
expect "gateway serves val-b during the 1400 MB allocation" 0 test "$(gw GET /files/cwd val-b | grep -c cwd)" -ge 1
if wait "$ap"; then fail "the 1400 MB allocation in A was not killed"; else pass "the 1400 MB allocation in A was killed"; fi
expect "A is still usable" 0 asroot "$A" "true"
asroot "$A" "python3 -c '
import subprocess
n = 0
for _ in range(700):
    try:
        subprocess.Popen([\"sleep\", \"30\"])
        n += 1
    except OSError:
        break
print(n)'" >"$WORK/nsleep" 2>/dev/null &
ap=$!
sleep 4
expect "gateway serves val-b during the fork storm" 0 test "$(gw GET /files/cwd val-b | grep -c cwd)" -ge 1
wait "$ap" || true
NSLEEP="$(cat "$WORK/nsleep" 2>/dev/null || true)"
expect "fewer than 512 of 700 sleeps started (got ${NSLEEP:-none})" 0 test "${NSLEEP:-999}" -lt 512
asroot "$A" "pkill -f 'sleep 30'" >/dev/null 2>&1 || true
APID="$(docker inspect -f '{{.State.Pid}}' "$A")"
CG="/sys/fs/cgroup$(awk -F: '$1 == "0" {print $3}' "/proc/$APID/cgroup")"
if [ -r "$CG/memory.max" ]; then
  expect "host cgroup memory.max = $EXP_MEM" 0 test "$(cat "$CG/memory.max")" = "$EXP_MEM"
  expect "host cgroup pids.max = $EXP_PIDS" 0 test "$(cat "$CG/pids.max")" = "$EXP_PIDS"
  expect "host cgroup cpu.max = $((EXP_NANO / 10000)) 100000" 0 test "$(cat "$CG/cpu.max")" = "$((EXP_NANO / 10000)) 100000"
  expect "host cgroup memory.swap.max = 0 (MemorySwap == Memory)" 0 test "$(cat "$CG/memory.swap.max")" = 0
  expect "pids.current <= pids.max" 0 test "$(cat "$CG/pids.current")" -le "$(cat "$CG/pids.max")"
else
  skip "no cgroup v2 files for A at $CG"
fi

scenario V29 "home and rootfs quota"
DOCKROOT="$(docker info -f '{{.DockerRootDir}}')"
if [ "${QUOTA:-0}" != 1 ]; then
  skip "QUOTA=1 not set"
elif ! findmnt -no OPTIONS -T "$DOCKROOT" | grep -q prjquota; then
  skip "$DOCKROOT is not mounted with prjquota"
else
  expect "A: 128 MiB into the 64M home fails" 1 asuser "$A" "dd if=/dev/zero of=/home/user/fill bs=1M count=128"
  asuser "$A" "rm -f /home/user/fill" || true
  expect "A: 512 MiB into the 256M rootfs fails" 1 asuser "$A" "sudo -n dd if=/dev/zero of=/var/tmp/fill bs=1M count=512"
  asuser "$A" "sudo -n rm -f /var/tmp/fill" || true
  expect "E1: 512 MiB into the 256M rootfs fails" 1 asuser "$E1" "sudo -n dd if=/dev/zero of=/var/tmp/fill bs=1M count=512"
  expect "B: 1 MiB into its home still works" 0 asuser "$B" "dd if=/dev/zero of=/home/user/ok bs=1M count=1"
  bad=0
  for v in $(docker volume ls -q --filter name=ot-home-); do
    [ "$(docker volume inspect -f '{{index .Options "size"}}' "$v")" = 64M ] || bad=1
  done
  expect "every ot-home volume has Options.size=64M" 0 test "$bad" = 0
fi

# ---------------------------------------------------------------- Group J: services
scenario V30 "dns-forwarder and compose service hardening"
DNSF="$(compose ps -q dns-forwarder)"
dins() { docker inspect -f "$1" "$DNSF"; }
expect "dns-forwarder CapAdd is exactly NET_BIND_SERVICE" 0 test "$(dins '{{range .HostConfig.CapAdd}}{{.}} {{end}}')" = "NET_BIND_SERVICE "
expect "dns-forwarder CapDrop is ALL" 0 test "$(dins '{{range .HostConfig.CapDrop}}{{.}} {{end}}')" = "ALL "
expect "dns-forwarder runs as a non-root user" 0 test -n "$(dins '{{.Config.User}}')" -a "$(dins '{{.Config.User}}')" != 0 -a "$(dins '{{.Config.User}}')" != root
expect "dns-forwarder has a read-only rootfs" 0 test "$(dins '{{.HostConfig.ReadonlyRootfs}}')" = true
expect "dns-forwarder has no-new-privileges" 0 bash -c "docker inspect -f '{{range .HostConfig.SecurityOpt}}{{.}} {{end}}' $DNSF | grep -q no-new-privileges"
sockmount="" badport=""
while read -r cid; do
  svc="$(docker inspect -f '{{index .Config.Labels "com.docker.compose.service"}}' "$cid")"
  if docker inspect -f '{{range .Mounts}}{{.Source}} {{.Destination}} {{end}}' "$cid" | grep -q docker.sock; then sockmount="$sockmount $svc"; fi
  for hip in $(docker inspect -f '{{range $p, $b := .HostConfig.PortBindings}}{{range $b}}[{{.HostIp}}] {{end}}{{end}}' "$cid"); do
    [ "$hip" = "[127.0.0.1]" ] || badport="$badport $svc$hip"
  done
done < <(compose ps -aq)
expect "only sockproxy mounts the Docker socket (got:$sockmount)" 0 test "${sockmount# }" = sockproxy
expect "every published port is bound to 127.0.0.1 (bad:${badport:- none})" 0 test -z "$badport"

scenario V31 "MCP fails closed on bad configuration"
MCP_IMG="$REG/termiplus-mcp:$TAG"
MTOK="$(openssl rand -hex 32)"
mkdir -p "$WORK/mcp-ent"
cp "$WORK/deploy/entitlements.example.json" "$WORK/mcp-ent/ent.json"
chmod 0755 "$WORK/mcp-ent"
chmod 0644 "$WORK/mcp-ent/ent.json"
mcp_env=(-e MCP_STUB_BACKEND=1)
expect "MCP_DEV_TOKEN with MCP_AUTH=proxy" 0 refuses "MCP_DEV_TOKEN must not be set with MCP_AUTH=proxy" "${mcp_env[@]}" -e MCP_AUTH=proxy -e MCP_DEV_TOKEN="$MTOK" "$MCP_IMG"
expect "proxy mode without a plugin key" 0 refuses "MCP_OWUI_PLUGIN_KEY is required with MCP_AUTH=proxy" "${mcp_env[@]}" -e MCP_AUTH=proxy "$MCP_IMG"
expect "proxy mode with a 31-character plugin key" 0 refuses "MCP_OWUI_PLUGIN_KEY must be at least 32 characters" "${mcp_env[@]}" -e MCP_AUTH=proxy -e MCP_OWUI_PLUGIN_KEY="${MTOK:0:31}" "$MCP_IMG"
expect "MCP_AUTH=other" 0 refuses 'MCP_AUTH must be "proxy"' "${mcp_env[@]}" -e MCP_AUTH=other "$MCP_IMG"
expect "proxy mode without MCP_ENTITLEMENTS_FILE" 0 refuses "MCP_ENTITLEMENTS_FILE is required with MCP_AUTH=proxy" "${mcp_env[@]}" -e MCP_AUTH=proxy -e MCP_OWUI_PLUGIN_KEY="${MTOK:0:40}" "$MCP_IMG"
expect "STREAM_PUBLIC_URL equal to CONSOLE_PUBLIC_URL" 0 refuses "STREAM_PUBLIC_URL (desktops) must be a different origin from CONSOLE_PUBLIC_URL" "${mcp_env[@]}" -e MCP_AUTH=dev -e MCP_DEV_TOKEN="$MTOK" -e CONSOLE_PUBLIC_URL=https://c.example -e STREAM_PUBLIC_URL=https://c.example "$MCP_IMG"
expect "plugin key without MCP_IDENTITY_FILE" 0 refuses "MCP_OWUI_PLUGIN_KEY needs MCP_IDENTITY_FILE" "${mcp_env[@]}" -v "$WORK/mcp-ent:/ent:ro" -e MCP_AUTH=proxy -e MCP_OWUI_PLUGIN_KEY="${MTOK:0:40}" -e MCP_ENTITLEMENTS_FILE=/ent/ent.json "$MCP_IMG"
expect "UI_LISTEN_ADDR in dev mode" 0 refuses "UI_LISTEN_ADDR needs MCP_AUTH=proxy and MCP_IDENTITY_FILE" "${mcp_env[@]}" -e MCP_AUTH=dev -e MCP_DEV_TOKEN="$MTOK" -e UI_LISTEN_ADDR=:8099 "$MCP_IMG"

scenario V32 "DNS rebinding and private PTR through the forwarder"
ip netns exec "$INT_NS" python3 -c '
import socket, struct
Z = {"rebind.test.": "10.99.0.5", "ok.test.": "93.184.216.34"}
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.bind(("10.99.0.5", 53))
while True:
    d, a = s.recvfrom(512)
    i = 12; labels = []
    while d[i]:
        labels.append(d[i + 1:i + 1 + d[i]].decode()); i += d[i] + 1
    q = d[12:i + 5]; qt = struct.unpack("!H", d[i + 1:i + 3])[0]
    n = ".".join(labels).lower() + "."
    if qt == 1 and n in Z:
        r = d[:2] + b"\x81\x80\x00\x01\x00\x01\x00\x00\x00\x00" + q + b"\xc0\x0c\x00\x01\x00\x01\x00\x00\x00\x3c\x00\x04" + socket.inet_aton(Z[n])
    elif qt == 12 and n == "5.0.99.10.in-addr.arpa.":
        nm = b"\x04host\x04test\x00"
        r = d[:2] + b"\x81\x80\x00\x01\x00\x01\x00\x00\x00\x00" + q + b"\xc0\x0c\x00\x0c\x00\x01\x00\x00\x00\x3c" + struct.pack("!H", len(nm)) + nm
    else:
        r = d[:2] + b"\x81\x83\x00\x01\x00\x00\x00\x00\x00\x00" + q
    s.sendto(r, a)' >/dev/null 2>&1 &
STUB_PID=$!
sed -i "s/^DNS_UPSTREAM=.*/DNS_UPSTREAM=$INT_IP/" "$WORK/deploy/.env"
compose --env-file "$WORK/deploy/.env" up -d --no-build --pull never --force-recreate --no-deps dns-forwarder >/dev/null 2>&1
sleep 3
reapply
admin PUT "{\"dns_entries\":[{\"name\":\"db.internal\",\"ip\":\"$INT_IP\"}],\"egress_allow\":[{\"cidr\":\"$INT_IP/32\",\"port\":5432,\"proto\":\"tcp\"}]}" >/dev/null
reapply
ok=1
for _ in $(seq 1 15); do
  if asroot "$A" "getent hosts ok.test" >/dev/null 2>&1; then ok=0; break; fi
  sleep 1
done
expect "ok.test resolves through the stub upstream" 0 test "$ok" = 0
expect "rebind.test (-> $INT_IP) gets no answer" 1 asroot "$A" "getent hosts rebind.test"
expect "PTR for $INT_IP via the forwarder is empty" 0 test -z "$(asroot "$A" "dig +short +time=3 +tries=1 -x $INT_IP @172.30.0.3" 2>/dev/null)"
ok=1
for _ in $(seq 1 15); do
  if [ "$(asroot "$A" "getent hosts db.internal | cut -d' ' -f1" 2>/dev/null)" = "$INT_IP" ]; then ok=0; break; fi
  sleep 1
done
expect "db.internal (admin entry) resolves to $INT_IP" 0 test "$ok" = 0
admin PUT '{"dns_entries":[],"egress_allow":[]}' >/dev/null
sed -i "s/^DNS_UPSTREAM=.*/DNS_UPSTREAM=$UPSTREAM/" "$WORK/deploy/.env"
compose --env-file "$WORK/deploy/.env" up -d --no-build --pull never --force-recreate --no-deps dns-forwarder >/dev/null 2>&1 || true
reapply

log "summary (runtime $RUNTIME)"
rc=0
for s in V1 V2 V3 V4 V5 V6 V7 V8 V9 V10 V12 V13 V14 V15 V16 V17 V18 V21 V22 V23 V24 V25 V26 V28 V29 V30 V31 V32; do
  printf '%-4s %s\n' "$s" "${RESULT[$s]:-not run}"
  case "${RESULT[$s]:-FAIL}" in PASS | SKIP) ;; *) rc=1 ;; esac
done
echo "V11, V19, V20 and the gateway/sockproxy part of V30 are covered by run.sh; V27 by checks.py."
exit "$rc"
