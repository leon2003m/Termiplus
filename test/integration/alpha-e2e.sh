#!/usr/bin/env bash
# End-to-end test of the alpha stack as deployed by docs/deploy-alpha.md, on a
# throwaway host or VM (needs root: it applies deploy/firewall.sh).
#
#   sudo RUNTIME=sysbox-runc test/integration/alpha-e2e.sh
#   sudo RUNTIME=runsc       test/integration/alpha-e2e.sh
#   BUILD=0 ...   # reuse images tagged :it
#
# Brings up base + netpolicy + mcp + desktop + keycloak overlays exactly as
# shipped (with secrets and realm from deploy/setup-alpha.sh), requires every
# service to run and be healthy, puts Caddy with an internal CA
# in front as the TLS reverse proxy (sso.test, desk.test console), creates test
# users in Keycloak, then plays Open WebUI (plugin calls with a real access
# token and the plugin key) and a browser (sign-in through Keycloak, console and
# the native desktop in a real sandbox).
# Refuses to run next to an existing deployment.
# The release workflow runs it (.github/workflows/alpha-e2e.yml) before anything
# is published.

# Helpers are called through check and the EXIT trap.
# shellcheck disable=SC2317
set -euo pipefail

RUNTIME="${RUNTIME:-runsc}"
TAG="it"
REG="ghcr.io/leon2003m"
PROJECT="termiplus-a2e"
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
WORK="$(mktemp -d)"
CADDY_IMAGE="caddy:2.10.2-alpine@sha256:4c6e91c6ed0e2fa03efd5b44747b625fec79bc9cd06ac5235a779726618e530d"
EDGE_PORT=18443
CREATED_OWUI=0
WATCH_PID=""

[ "$(id -u)" = 0 ] || { echo "run as root (sudo): the firewall is part of the test" >&2; exit 1; }

log() { printf '\n==> %s\n' "$*"; }
FAILED=0
pass() { echo "PASS  $*"; }
fail() { echo "FAIL  $*"; FAILED=1; }
check() { # name condition(0/1) detail
  if [ "$2" = 0 ]; then pass "$1"; else fail "$1: $3"; fi
}
is() { [ "$1" = "$2" ] && echo 0 || echo 1; }
has() { [[ "$1" == *"$2"* ]] && echo 0 || echo 1; }
lacks() { [[ "$1" == *"$2"* ]] && echo 1 || echo 0; }

compose() {
  docker compose -p "$PROJECT" --env-file "$WORK/deploy/.env" \
    -f "$WORK/deploy/docker-compose.yml" -f "$WORK/deploy/docker-compose.netpolicy.yml" \
    -f "$WORK/deploy/docker-compose.mcp.yml" \
    -f "$WORK/deploy/docker-compose.desktop.yml" -f "$WORK/deploy/docker-compose.keycloak.yml" \
    -f "$WORK/deploy/a2e.override.yml" "$@"
}

cleanup() {
  local rc=$?
  # Test-only secrets, gone with the host: the logs may go into the artifact.
  if [ "$rc" -ne 0 ] && [ -f "$WORK/deploy/a2e.override.yml" ]; then
    log "container state and logs"
    compose ps -a 2>&1 || true
    compose logs --no-color --tail 200 2>&1 || true
  fi
  log "cleanup"
  if [ -n "$WATCH_PID" ]; then kill -- "-$WATCH_PID" >/dev/null 2>&1 || true; fi
  docker rm -f tp-a2e-edge tp-a2e-client >/dev/null 2>&1 || true
  compose down -v >/dev/null 2>&1 || true
  mapfile -t ctrs < <(docker ps -aq --filter label=termiplus.managed=true)
  if [ "${#ctrs[@]}" -gt 0 ]; then docker rm -f "${ctrs[@]}" >/dev/null 2>&1 || true; fi
  mapfile -t vols < <(docker volume ls -q --filter label=termiplus.managed=true)
  if [ "${#vols[@]}" -gt 0 ]; then docker volume rm "${vols[@]}" >/dev/null 2>&1 || true; fi
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    docker network inspect ot-sandbox >/dev/null 2>&1 || break
    docker network rm ot-sandbox >/dev/null 2>&1 || sleep 3
  done
  if [ "$CREATED_OWUI" = 1 ]; then docker network rm owui >/dev/null 2>&1 || true; fi
  rm -rf "$WORK"
}
trap cleanup EXIT

if [ "$(docker ps -aq --filter label=termiplus.managed=true | wc -l)" -gt 0 ] ||
  [ "$(docker volume ls -q --filter label=termiplus.managed=true | wc -l)" -gt 0 ] ||
  docker network inspect ot-sandbox >/dev/null 2>&1; then
  echo "Refusing to run: this host has termiplus containers, home volumes or ot-sandbox." >&2
  trap - EXIT
  rm -rf "$WORK"
  exit 1
fi

if [ "${BUILD:-1}" = 1 ]; then
  log "build images"
  for t in gateway sockproxy mcp; do
    docker build -q --target "$t" -t "$REG/termiplus-$t:$TAG" "$ROOT" >/dev/null
  done
  docker build -q -t "$REG/termiplus-terminal:$TAG" "$ROOT/image" >/dev/null
  docker build -q --build-arg BASE="$REG/termiplus-terminal:$TAG" -t "$REG/termiplus-desktop:$TAG" "$ROOT/image/desktop" >/dev/null
  docker build -q -t "$REG/termiplus-dns-forwarder:$TAG" "$ROOT/deploy/dns-forwarder" >/dev/null
fi

log "prepare deployment (runtime $RUNTIME)"
cp -r "$ROOT/deploy" "$WORK/deploy"
rm -rf "$WORK/deploy/secrets" "$WORK/deploy/.env" "$WORK/deploy/mcp-data" "$WORK/deploy/backups" "$WORK/deploy/netpolicy"
mkdir -p "$WORK/deploy/secrets"
for s in proxy_token gateway_api_key key_secret admin_api_key; do
  openssl rand -hex 32 | tr -d '\n' >"$WORK/deploy/secrets/$s"
done
chmod 0644 "$WORK"/deploy/secrets/*
cat >"$WORK/deploy/policies.json" <<JSON
{
  "default": { "runtime": "$RUNTIME", "memory_mb": 1024, "cpus": 1, "pids": 512 },
  "desk":    { "runtime": "$RUNTIME", "memory_mb": 2048, "cpus": 2, "pids": 2048,
               "home": "default", "desktop": true }
}
JSON
WEBUI_URL=https://chat.test KEYCLOAK_PUBLIC_URL=https://sso.test DESKTOP_PUBLIC_URL=https://desk.test TERMIPLUS_VERSION=$TAG \
  "$WORK/deploy/setup-alpha.sh" >/dev/null
check "setup-alpha.sh starts closed (entitlements deny all)" \
  "$(has "$(cat "$WORK/deploy/mcp-data/entitlements.json")" '"default": "deny"')" "$(cat "$WORK/deploy/mcp-data/entitlements.json" 2>&1)"
# Test-only: every workspace open, so the scenarios below need no admin step
# first; the admin console part narrows it again.
printf '{"default":"allow","workspaces":{}}\n' >"$WORK/deploy/mcp-data/entitlements.json"
mkdir -p "$WORK/deploy/netpolicy"
chown -R 65534:65534 "$WORK/deploy/mcp-data" "$WORK/deploy/backups" "$WORK/deploy/netpolicy"
cat >>"$WORK/deploy/.env" <<ENV
TERMINAL_IMAGE=$REG/termiplus-desktop:$TAG
DOCKER_GID=$(stat -c %g /var/run/docker.sock)
DNS_UPSTREAM=192.0.2.53
ENV
# DNS_UPSTREAM is a documentation address (RFC 5737) that nothing answers: the
# forwarder must start and be wired in, no test resolves a name through it, and
# no public resolver is involved.
# Test-only: the oauth2-proxies trust Caddy's internal CA, and the sandbox
# runtime is pinned.
cat >"$WORK/deploy/a2e.override.yml" <<YAML
services:
  sockproxy:
    environment:
      ALLOWED_RUNTIMES: "$RUNTIME"
  mcp-oidc:
    environment: { SSL_CERT_FILE: /etc/a2e/root.crt }
    volumes: ["$WORK/edge-root.crt:/etc/a2e/root.crt:ro"]
  desk-auth:
    environment: { SSL_CERT_FILE: /etc/a2e/root.crt }
    volumes: ["$WORK/edge-root.crt:/etc/a2e/root.crt:ro"]
YAML

if ! docker network inspect owui >/dev/null 2>&1; then
  docker network create owui >/dev/null
  CREATED_OWUI=1
fi

log "start Keycloak and the TLS edge"
compose up -d --no-build --pull missing --wait --wait-timeout 300 keycloak
cat >"$WORK/Caddyfile" <<'CADDY'
sso.test {
  tls internal
  reverse_proxy keycloak:8080
}
desk.test {
  tls internal
  reverse_proxy desk-auth:4180
}
CADDY
docker run -d --name tp-a2e-edge --network owui --network-alias sso.test --network-alias desk.test \
  -p "127.0.0.1:$EDGE_PORT:443" -v "$WORK/Caddyfile:/etc/caddy/Caddyfile:ro" "$CADDY_IMAGE" >/dev/null
for _ in $(seq 1 30); do
  docker cp tp-a2e-edge:/data/caddy/pki/authorities/local/root.crt "$WORK/edge-root.crt" 2>/dev/null && break
  sleep 1
done
chmod 0644 "$WORK/edge-root.crt"

# The "browser": all names resolve to the published edge, Caddy's CA is trusted.
browser() {
  curl -s -m 20 --cacert "$WORK/edge-root.crt" \
    --connect-to "sso.test:443:127.0.0.1:$EDGE_PORT" --connect-to "desk.test:443:127.0.0.1:$EDGE_PORT" "$@"
}
for _ in $(seq 1 60); do
  browser -f https://sso.test/realms/termiplus/.well-known/openid-configuration >/dev/null && break
  sleep 2
done
issuer="$(browser https://sso.test/realms/termiplus/.well-known/openid-configuration | python3 -c 'import json,sys; print(json.load(sys.stdin)["issuer"])')"
check "Keycloak behind TLS publishes the public issuer" "$(is "$issuer" https://sso.test/realms/termiplus)" "$issuer"

log "test users"
kc() { docker exec "$PROJECT-keycloak-1" /opt/keycloak/bin/kcadm.sh "$@"; }
kc config credentials --server http://localhost:8080 --realm master --user admin \
  --password "$(cat "$WORK/deploy/secrets/keycloak_admin_password")" >/dev/null 2>&1
mkuser() { # name group...
  local u="$1"; shift
  kc create users -r termiplus -s "username=$u" -s enabled=true -s "email=$u@example.test" -s emailVerified=true \
    -s firstName="$u" -s lastName=Test >/dev/null
  kc set-password -r termiplus --username "$u" --new-password "$u-pw-a2e"
  local id
  id="$(kc get users -r termiplus -q "username=$u" --fields id --format csv --noquotes)"
  local g gid
  for g in "$@"; do
    gid="$(kc get groups -r termiplus -q "search=$g" --fields id --format csv --noquotes | head -1)"
    kc update "users/$id/groups/$gid" -r termiplus -s realm=termiplus -s "userId=$id" -s "groupId=$gid" -n >/dev/null
  done
}
mkuser alice termiplus-persist
mkuser bob
mkuser root termiplus-admin
# Test-only: the "Open WebUI" side gets its tokens by password grant.
OWUI_CID="$(kc get clients -r termiplus -q clientId=owui --fields id --format csv --noquotes)"
kc update "clients/$OWUI_CID" -r termiplus -s directAccessGrantsEnabled=true

# Every compose service is long-running: it must be running, healthy if it has
# a healthcheck, and its restart count must not grow between two calls.
declare -A RESTARTS=()
services_ok() { # when
  local svc services id state health restarts bad
  services="$(compose config --services)"
  [ -n "$services" ] || { fail "no services in the compose config"; return; }
  for svc in $services; do
    id="$(compose ps -a -q "$svc")"
    if [ -z "$id" ]; then fail "$1: $svc has no container"; continue; fi
    # The first healthcheck may still be pending.
    for _ in $(seq 1 60); do
      read -r state health restarts <<<"$(docker inspect -f \
        '{{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}} {{.RestartCount}}' "$id")"
      [ "$health" = starting ] || break
      sleep 2
    done
    bad=""
    [ "$state" = running ] || bad="state $state"
    case "$health" in healthy | none) ;; *) bad="$bad health $health" ;; esac
    if [ -n "${RESTARTS[$svc]:-}" ] && [ "$restarts" != "${RESTARTS[$svc]}" ]; then
      bad="$bad restarts ${RESTARTS[$svc]} -> $restarts"
    fi
    RESTARTS[$svc]="$restarts"
    if [ -z "$bad" ]; then pass "$1: $svc (health: $health)"; else fail "$1: $svc: $bad"; fi
  done
}

log "start the full stack"
if ! compose up -d --no-build --pull missing --wait --wait-timeout 300; then
  fail "compose up --wait"
  services_ok "after up"
  exit 1
fi
"$WORK/deploy/firewall.sh" >/dev/null
# As termiplus-portlock.service does live: a new terminal's locked bridge port
# carries no traffic until the watcher gives it its entry. Own process group
# because the watcher forks a monitor and a worker.
setsid "$WORK/deploy/firewall.sh" --watch-ports >/dev/null 2>&1 &
WATCH_PID=$!

log "every service runs and is healthy"
services_ok "after up"

# V30 (VALIDATION.md): the control-plane services and their sign-in proxies are
# hardened like gateway/sockproxy in run.sh. None of them may hold the socket.
log "service hardening (mcp and the sign-in proxies)"
for svc in mcp mcp-auth mcp-oidc desk-auth; do
  id="$(compose ps -q "$svc")"
  [ -n "$id" ] || { fail "$svc is not running"; continue; }
  user="$(docker inspect -f '{{.Config.User}}' "$id")"
  ro="$(docker inspect -f '{{.HostConfig.ReadonlyRootfs}}' "$id")"
  caps="$(docker inspect -f '{{.HostConfig.CapDrop}}' "$id")"
  capadd="$(docker inspect -f '{{len .HostConfig.CapAdd}}' "$id")"
  secopt="$(docker inspect -f '{{.HostConfig.SecurityOpt}}' "$id")"
  priv="$(docker inspect -f '{{.HostConfig.Privileged}}' "$id")"
  sockmnt="$(docker inspect -f '{{range .Mounts}}{{.Source}} {{end}}' "$id" | grep -c 'docker.sock' || true)"
  binds="$(docker inspect -f '{{range $p, $b := .HostConfig.PortBindings}}{{range $b}}{{.HostIp}} {{end}}{{end}}' "$id")"
  echo "$svc: user=$user readonly=$ro capdrop=$caps capadd=$capadd secopt=$secopt privileged=$priv docker.sock=$sockmnt ports=[$binds]"
  case "$user" in "" | 0 | 0:* | root | root:*) fail "$svc runs as root" ;; esac
  [ "$ro" = true ] || fail "$svc has a writable rootfs"
  [[ "$caps" == *ALL* ]] || fail "$svc does not drop all capabilities"
  [ "$capadd" = 0 ] || fail "$svc adds capabilities"
  [ "$priv" = false ] || fail "$svc is privileged"
  [[ "$secopt" == *no-new-privileges* ]] || fail "$svc lacks no-new-privileges"
  [ "$sockmnt" = 0 ] || fail "$svc mounts the Docker socket"
  for ip in $binds; do
    [ "$ip" = 127.0.0.1 ] || fail "$svc publishes a port on $ip, not 127.0.0.1"
  done
done

token() { # user -> access token of the owui client, as Open WebUI would hold it
  browser -d grant_type=password -d client_id=owui -d "client_secret=$(cat "$WORK/deploy/secrets/owui_oidc_client_secret")" \
    -d "username=$1" -d "password=$1-pw-a2e" -d scope=openid https://sso.test/realms/termiplus/protocol/openid-connect/token |
    python3 -c 'import json,sys; print(json.load(sys.stdin)["access_token"])'
}
docker run -d --name tp-a2e-client --network owui "$REG/termiplus-terminal:$TAG" sleep infinity >/dev/null
PLUGIN_KEY="$(cat "$WORK/deploy/secrets/mcp_owui_plugin_key")"
mcp() { # token owui-user tool args-json [confirm] -> tool result text or "ERROR <code>"
  # "confirm" sends the human yes as the plugin does, as a header.
  local body="{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"$3\",\"arguments\":$4}}"
  local confirm=()
  [ "${5:-}" = confirm ] && confirm=(-H "X-Termiplus-Confirmed: 1")
  docker exec tp-a2e-client curl -s -m 180 "${confirm[@]}" -H "Authorization: Bearer $1" -H "X-Termiplus-Owui-Key: $PLUGIN_KEY" \
    -H "X-Termiplus-Owui-User: $2" -H 'Content-Type: application/json' -d "$body" http://mcp-auth:4180/ |
    python3 -c '
import json, sys
d = json.loads(sys.stdin.read() or "{}")
if d.get("error"): print("ERROR", d["error"]["code"])
else: print(d.get("result", {}).get("content", [{}])[0].get("text", ""))'
}

log "no token, no access"
code="$(docker exec tp-a2e-client curl -s -m 10 -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}' http://mcp-auth:4180/ || true)"
check "mcp-auth answers 401 without a token" "$(is "$code" 401)" "$code"

log "Open WebUI plugin path (mcp-auth front and mcp-oidc with a real token)"
TA="$(token alice)"
TB="$(token bob)"
out="$(mcp "$TA" owui-alice list_workspaces '{}')"
check "alice lists the desk workspace (desktop)" "$(has "$out" '"name":"desk"')" "$out"
out="$(mcp "$TA" owui-alice request_session '{"workspace":"desk","persistent":true}')"
check "persistent desk needs confirmation" "$(is "$out" "ERROR -32010")" "$out"
out="$(mcp "$TB" owui-bob request_session '{"workspace":"desk","persistent":true}' confirm)"
check "bob (no persist group) is forbidden" "$(is "$out" "ERROR -32003")" "$out"
out="$(mcp "$TA" owui-alice request_session '{"workspace":"desk","persistent":true}' confirm)"
check "alice gets a native desktop session" "$(has "$out" '"desktop":true')" "$out"
SID="$(python3 -c 'import json,sys; print(json.loads(sys.argv[1])["session_id"])' "$out" 2>/dev/null || true)"
rt="$(docker inspect -f '{{.HostConfig.Runtime}}' "$SID" 2>/dev/null || true)"
check "the desktop runs under $RUNTIME" "$(is "$rt" "$RUNTIME")" "$rt"
dns="$(docker inspect -f '{{.HostConfig.Dns}}' "$SID" 2>/dev/null || true)"
check "the desktop uses only the DNS forwarder" "$(is "$dns" '[172.30.0.3]')" "$dns"
out="$(docker exec tp-a2e-client curl -s -m 10 -H "Authorization: Bearer $TA" -H 'X-Termiplus-Owui-User: owui-alice' \
  -H 'Content-Type: application/json' -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_sessions","arguments":{}}}' \
  http://mcp-auth:4180/)"
check "without the plugin key the call is unauthenticated" "$(has "$out" '-32001')" "$out"

log "browser path (desk-auth console)"
login() { # jar user [start-url]
  local form action
  form="$(browser -L -c "$1" -b "$1" "${3:-https://desk.test/ui/}")"
  action="$(python3 -c '
import html, re, sys
m = re.search(r"<form[^>]*id=\"kc-form-login\"[^>]*action=\"([^\"]+)\"", sys.stdin.read())
print(html.unescape(m.group(1)) if m else "")' <<<"$form")"
  [ -n "$action" ] || return 1
  browser -L -c "$1" -b "$1" -o /dev/null --data-urlencode "username=$2" --data-urlencode "password=$2-pw-a2e" "$action"
  grep -q '_termiplus_desk' "$1"
}
JA="$WORK/jar-alice"
if login "$JA" alice; then pass "alice signs in through Keycloak (TLS, PKCE)"; else fail "alice browser sign-in"; fi
out="$(browser -b "$JA" https://desk.test/ui/api/me)"
check "console: alice is linked to owui-alice" "$(has "$out" '"linked":true')" "$out"
out="$(browser -b "$JA" https://desk.test/ui/api/sessions)"
check "console: lists alice's desktop" "$(has "$out" "$SID")" "$out"
log "native desktop and app preview through the terminal connection"
GWKEY="$(cat "$WORK/deploy/secrets/gateway_api_key")"
native() {
  docker exec tp-a2e-client curl -s -m 120 -H "Authorization: Bearer $GWKEY" \
    -H "X-User-Id: $1" -H 'X-Session-Id: saved-chat' "http://gateway:8080/p/desk/$2" "${@:3}"
}
code="$(native owui-alice desktop/manage -H 'Content-Type: application/json' -d '{"method":"screenshot"}' \
  -o /tmp/native-desktop.png -w '%{http_code}')"
check "native Desktop screenshot works in the sandbox" "$(is "$code" 200)" "$code"
out="$(native owui-alice files/cwd)"
check "the same native connection exposes files" "$(has "$out" cwd)" "$out"
# The app must descend from Open Terminal so /ports discovers it.
out="$(native owui-alice 'execute?wait=0' -H 'Content-Type: application/json' -d '{"command":"python3 -m http.server 3017 --bind 127.0.0.1"}')"
check "native execute starts a local app" "$(has "$out" id)" "$out"
code="$(native owui-alice proxy/3017/ -o /dev/null -w '%{http_code}')"
check "native app preview replaces port forwarding" "$(is "$code" 200)" "$code"

log "screen sharing is gone"
for route in "GET shares" "POST shares" "GET desktops/$SID/people?q=alice"; do
  code="$(browser -b "$JA" -X "${route%% *}" -H 'X-Termiplus-UI: 1' -H 'Origin: https://desk.test' -H 'Content-Type: application/json' \
    -d '{}' -o /dev/null -w '%{http_code}' "https://desk.test/ui/api/${route#* }")"
  check "former console route ${route#* } is absent" "$(is "$code" 404)" "$code"
done
code="$(browser -b "$JA" -o /dev/null -w '%{http_code}' "https://desk.test/stream/$SID/")"
check "legacy owner stream route is absent" "$(is "$code" 404)" "$code"

log "admin console"
mcp "$(token root)" owui-root list_sessions '{}' >/dev/null
JR="$WORK/jar-root"
login "$JR" root || fail "root browser sign-in"
code="$(browser -b "$JR" -o /dev/null -w '%{http_code}' -X PUT -H 'X-Termiplus-UI: 1' -H 'Origin: https://desk.test' \
  -H 'Content-Type: application/json' -d '{"default":"allow","workspaces":{"desk":["termiplus-admin"]}}' \
  https://desk.test/ui/api/admin/entitlements)"
check "admin saves entitlements in the console" "$(is "$code" 200)" "$code"
out="$(mcp "$TA" owui-alice list_workspaces '{}')"
check "alice no longer sees desk" "$(lacks "$out" '"desk"')" "$out"
check "entitlements persisted in mcp-data" "$(test -s "$WORK/deploy/mcp-data/entitlements.json" && echo 0 || echo 1)" "missing"

log "Open WebUI terminal path to the same home"
out="$(docker exec tp-a2e-client curl -s -m 120 -H "Authorization: Bearer $(cat "$WORK/deploy/secrets/gateway_api_key")" \
  -H 'X-User-Id: owui-alice' http://gateway:8080/files/cwd)"
check "Open WebUI's terminal for owui-alice works" "$(has "$out" cwd)" "$out"
homes="$(docker volume ls -q --filter label=termiplus.user=owui-alice | wc -l)"
check "terminal and desktop share one home volume" "$(is "$homes" 1)" "$homes volumes"

log "every service still runs and is healthy"
services_ok "at the end"

if [ "$FAILED" -ne 0 ]; then
  log "alpha end-to-end test FAILED (runtime $RUNTIME)"
  exit 1
fi
log "alpha end-to-end test passed (runtime $RUNTIME)"
