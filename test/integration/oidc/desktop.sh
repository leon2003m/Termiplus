#!/usr/bin/env bash
# Browser sign-in test for desktop streams (deploy/docker-compose.desktop.yml)
# against a real IdP.
#
#   test/integration/oidc/desktop.sh
#   BUILD=0 ECHO_IMAGE=ghcr.io/leon2003m/termiplus-terminal:it test/integration/oidc/desktop.sh
#
# Starts isolated Keycloak, the real console/share oauth2-proxies and MCP,
# plus a gateway image fixture. Tests browser sign-in, CSRF, identity binding,
# origin separation and read-only expiring screen links. Native interactive
# Desktop/Browser protocols are covered by the separate image smoke test.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
HERE="$ROOT/test/integration/oidc"
P="tp-dskauth-it"
KC_IMAGE="quay.io/keycloak/keycloak:26.7.5@sha256:37dbaf6f0722c9ec246335f36e1ef8b2e6cb960f7c27e0d8c615121a3d475a85"
ECHO_IMAGE="${ECHO_IMAGE:-ghcr.io/leon2003m/termiplus-terminal:latest}"
MCP_IMAGE="termiplus-mcp:oidc-it"
ISSUER="http://keycloak:8080/realms/termiplus"
WORK="$(mktemp -d)"

cleanup() {
  docker rm -f "$P-kc" "$P-proxy" "$P-sproxy" "$P-gw" "$P-mcp" "$P-mcp2" "$P-rprobe" "$P-eproxy" "$P-esproxy" >/dev/null 2>&1 || true
  docker network rm "$P-net" "$P-desk" "$P-gwnet" "$P-ws" >/dev/null 2>&1 || true
}
trap 'cleanup; rm -rf "$WORK"' EXIT
cleanup

FAILED=0
pass() { printf 'PASS  %s\n' "$*"; }
fail() { printf 'FAIL  %s\n' "$*"; FAILED=1; }
check() { # name condition-result(0/1) detail
  if [ "$2" = 0 ]; then pass "$1"; else fail "$1: $3"; fi
}

if [ "${BUILD:-1}" = 1 ]; then
  docker build -q --target mcp -t "$MCP_IMAGE" "$ROOT" >/dev/null
fi

freeport() { python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])'; }
PORT="$(freeport)"
SPORT="$(freeport)"
PUBLIC="http://127.0.0.1:$PORT"   # console (desk-auth)
SPUBLIC="http://127.0.0.1:$SPORT" # desktops (desk-stream-auth), another origin

cfg="$(cd "$ROOT/deploy" && MCP_OIDC_ISSUER_URL="$ISSUER" DESKTOP_PUBLIC_URL="$PUBLIC" DESKTOP_STREAM_URL="$SPUBLIC" \
  TERMINAL_IMAGE=unused DOCKER_GID=0 \
  docker compose -p "$P" -f docker-compose.yml -f docker-compose.mcp.yml -f docker-compose.desktop.yml \
  config --format json)"
PROXY_IMAGE="$(python3 -c 'import json,sys; print(json.load(sys.stdin)["services"]["desk-auth"]["image"])' <<<"$cfg")"
proxy_args() { # service -> its command, with the cookie made non-Secure for plain HTTP
  python3 -c '
import json, sys
for a in json.load(sys.stdin)["services"][sys.argv[1]]["command"]:
    print("--cookie-secure=false" if a == "--cookie-secure=true" else a)
' "$1" <<<"$cfg"
}
mapfile -t PROXY_ARGS < <(proxy_args desk-auth)
mapfile -t SPROXY_ARGS < <(proxy_args desk-stream-auth)
ups() { printf '%s\n' "$@" | grep -- '^--upstream=' | sort | tr '\n' ' '; }
[ "$(ups "${PROXY_ARGS[@]}")" = "--upstream=http://mcp:8091/ui/ " ] || { echo "desk-auth upstreams changed; update this test"; exit 1; }
[ "$(ups "${SPROXY_ARGS[@]}")" = "--upstream=http://mcp:8093/share/ " ] ||
  { echo "desk-stream-auth upstreams changed; update this test"; exit 1; }

printf 'desk-secret-it' >"$WORK/client_secret"
openssl rand -hex 16 | tr -d '\n' >"$WORK/cookie_secret"
openssl rand -hex 16 | tr -d '\n' >"$WORK/scookie_secret"
chmod 644 "$WORK/client_secret" "$WORK/cookie_secret" "$WORK/scookie_secret"

docker network create "$P-net" >/dev/null
docker network create --internal "$P-desk" >/dev/null
docker network create --internal "$P-gwnet" >/dev/null

docker run -d --name "$P-kc" --network "$P-net" --network-alias keycloak -p 127.0.0.1::8080 \
  -e KC_BOOTSTRAP_ADMIN_USERNAME=admin -e KC_BOOTSTRAP_ADMIN_PASSWORD=admin-it \
  -e KC_HOSTNAME=http://keycloak:8080 \
  -v "$HERE/realm.json:/opt/keycloak/data/import/realm.json:ro" \
  "$KC_IMAGE" start-dev --import-realm >/dev/null
KCPORT="$(docker port "$P-kc" 8080/tcp | head -1 | cut -d: -f2)"

docker run -d --name "$P-gw" --network "$P-gwnet" --network-alias gateway \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  -v "$HERE/echo.py:/echo.py:ro" --entrypoint /opt/open-terminal/bin/python3 \
  "$ECHO_IMAGE" -I /echo.py >/dev/null

for _ in $(seq 1 90); do
  curl -sf -m 2 "http://127.0.0.1:$KCPORT/realms/termiplus/.well-known/openid-configuration" >/dev/null && break
  sleep 2
done

# The MCP server with the UI, the stub backend and alice's subject linked to
# the Open WebUI user "owui-alice" (as a plugin call would have recorded).
SUB_A="$(curl -s -m 10 -d grant_type=password -d client_id=termiplus-desktop -d client_secret=desk-secret-it \
  -d username=alice -d password=alice-pw "http://127.0.0.1:$KCPORT/realms/termiplus/protocol/openid-connect/token" |
  python3 -c 'import base64,json,sys; t=json.load(sys.stdin)["access_token"].split(".")[1]; print(json.loads(base64.urlsafe_b64decode(t+"="*(-len(t)%4)))["sub"])')"
mkdir "$WORK/data"
printf '{"subjects":{"%s":"owui-alice"}}\n' "$SUB_A" >"$WORK/data/identities.json"
printf '{"default":"allow","workspaces":{}}\n' >"$WORK/data/entitlements.json"
chmod 777 "$WORK/data"
chmod 644 "$WORK/data/identities.json" "$WORK/data/entitlements.json"
docker run -d --name "$P-mcp" --network "$P-desk" --network-alias mcp \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true -v "$WORK/data:/data" \
  -e MCP_AUTH=proxy -e MCP_STUB_BACKEND=1 -e MCP_IDENTITY_FILE=/data/identities.json -e UI_LISTEN_ADDR=:8091 \
  -e MCP_ENTITLEMENTS_FILE=/data/entitlements.json -e MCP_OWUI_PLUGIN_KEY=plugin-key-it-0123456789abcdef0123456789 \
  -e STREAM_LISTEN_ADDR=:8093 -e CONSOLE_PUBLIC_URL="$PUBLIC" -e STREAM_PUBLIC_URL="$SPUBLIC" \
  -e CONTROL_API_KEY=control-key-it-0123456789abcdef0123456789 \
  "$MCP_IMAGE" >/dev/null
docker network connect "$P-gwnet" "$P-mcp"

docker create --name "$P-proxy" --network "$P-net" -p "127.0.0.1:$PORT:4180" \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  -v "$WORK/client_secret:/run/secrets/desk_oidc_client_secret:ro" \
  -v "$WORK/cookie_secret:/run/secrets/desk_oidc_cookie_secret:ro" \
  "$PROXY_IMAGE" "${PROXY_ARGS[@]}" >/dev/null
docker network connect --alias desk-auth "$P-desk" "$P-proxy"
docker start "$P-proxy" >/dev/null
docker create --name "$P-sproxy" --network "$P-net" -p "127.0.0.1:$SPORT:4180" \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  -v "$WORK/client_secret:/run/secrets/desk_oidc_client_secret:ro" \
  -v "$WORK/scookie_secret:/run/secrets/dstream_oidc_cookie_secret:ro" \
  "$PROXY_IMAGE" "${SPROXY_ARGS[@]}" >/dev/null
docker network connect --alias desk-stream-auth "$P-desk" "$P-sproxy"
docker start "$P-sproxy" >/dev/null
for base in "$PUBLIC" "$SPUBLIC"; do
  for _ in $(seq 1 30); do
    curl -sf -m 2 "$base/ping" >/dev/null && break
    sleep 1
  done
done

# The "browser": Keycloak's public name resolves to the published port.
browser() { curl -s -m 10 --connect-to "keycloak:8080:127.0.0.1:$KCPORT" "$@"; }

login() { # jar user password [url cookie] -> 0 when the session cookie was obtained
  local jar="$1" url="${4:-$SPUBLIC/share/invalid/}" cookie="${5:-_termiplus_dstream}" form action
  form="$(browser -L -c "$jar" -b "$jar" "$url")"
  action="$(python3 -c '
import html, re, sys
m = re.search(r"<form[^>]*id=\"kc-form-login\"[^>]*action=\"([^\"]+)\"", sys.stdin.read())
print(html.unescape(m.group(1)) if m else "")' <<<"$form")"
  [ -n "$action" ] || return 1
  browser -L -c "$jar" -b "$jar" -o /dev/null --data-urlencode "username=$2" \
    --data-urlencode "password=$3" "$action"
  grep -q "$cookie" "$jar"
}

# Not signed in: no request reaches the gateway.
code="$(browser -o /dev/null -w '%{http_code}' "$SPUBLIC/share/invalid/")"
loc="$(browser -o /dev/null -w '%{redirect_url}' "$SPUBLIC/share/invalid/")"
check "not signed in: redirected to the IdP, not proxied" "$([[ "$code" = 302 && "$loc" == http://keycloak:8080/realms/termiplus/* ]] && echo 0 || echo 1)" "$code $loc"
code="$(browser -o /dev/null -w '%{http_code}' -u user:pw "$SPUBLIC/share/invalid/")"
check "basic auth alone does not pass the proxy" "$([ "$code" = 302 ] && echo 0 || echo 1)" "$code"
TOKEN="$(browser -d grant_type=password -d client_id=termiplus-desktop -d client_secret=desk-secret-it \
  -d username=alice -d password=alice-pw "http://keycloak:8080/realms/termiplus/protocol/openid-connect/token" |
  python3 -c 'import json,sys; print(json.load(sys.stdin)["access_token"])')"
code="$(browser -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $TOKEN" "$SPUBLIC/share/invalid/")"
check "a bearer token does not replace the browser sign-in" "$([ "$code" = 302 ] && echo 0 || echo 1)" "$code"

JAR="$WORK/jar"
if login "$JAR" alice alice-pw; then pass "browser sign-in via Keycloak sets the desktops' session cookie"; else fail "browser sign-in (desktops)"; fi
JARC="$WORK/jarc"
if login "$JARC" alice alice-pw "$PUBLIC/ui/" _termiplus_desk; then pass "browser sign-in via Keycloak sets the console's session cookie"; else fail "browser sign-in (console)"; fi
# Each origin serves only its own part.
for path in /stream/ot-u-1-desk/ /share/x/; do
  out="$(browser -b "$JARC" -w ' %{http_code}' "$PUBLIC$path")"
  check "console origin: $path is not proxied" "$([[ "$out" != *'"path"'* && "${out##* }" = 404 ]] && echo 0 || echo 1)" "$out"
done
out="$(browser -b "$JAR" -w ' %{http_code}' "$SPUBLIC/share/invalid/sw.js" -H 'Service-Worker: script')"
check "share origin: service workers are refused" "$([[ "$out" == *" 403" ]] && echo 0 || echo 1)" "$out"
for path in /stream/ot-u-1-desk/ /control/v1/workspaces /p/default/openapi.json /admin/v1/policy /healthz / /ui/ /ui/api/sessions; do
  out="$(browser -b "$JAR" -w ' %{http_code}' "$SPUBLIC$path")"
  check "share origin: $path is not proxied" "$([[ "$out" != *'\"path\"'* && "$out" == *" 404" ]] && echo 0 || echo 1)" "$out"
done

for c in "$PUBLIC/oauth2/start?rd=/ui/ _termiplus_desk" "$SPUBLIC/oauth2/start?rd=/share/invalid/ _termiplus_dstream"; do
  cookie="$(curl -s -o /dev/null -D - "${c% *}" | grep -i "^set-cookie: ${c#* }" | tr -d '\r')"
  check "${c#* } cookies are HttpOnly and SameSite=Lax" "$([[ "$cookie" == *HttpOnly* && "$cookie" == *SameSite=Lax* ]] && echo 0 || echo 1)" "$cookie"
done

# Management UI.
ui() { # jar method path [body] [extra curl args...] -> "<status> <body>"
  local jar="$1" method="$2" p="$3" body="${4:-}"
  shift 4 2>/dev/null || shift 3
  local data=()
  [ -n "$body" ] && data=(--data "$body")
  browser -b "$jar" -X "$method" -w ' %{http_code}' "${data[@]}" "$@" "$PUBLIC/ui/$p"
}
write() { ui "$1" "$2" "$3" "${4:-}" -H 'X-Termiplus-UI: 1' -H "Origin: ${ORIGIN:-$PUBLIC}" -H 'Content-Type: application/json'; }
endswith() { [[ "$1" == *" $2" ]] && echo 0 || echo 1; }

out="$(ui "$JARC" GET "")"
check "signed in: the UI page loads" "$([[ "$out" == *app.js* && "$out" == *" 200" ]] && echo 0 || echo 1)" "$out"
out="$(ui "$JARC" GET api/me)"
check "UI: alice is linked and has her groups" "$([[ "$out" == *'"linked":true'* && "$out" == *termiplus-persist* ]] && echo 0 || echo 1)" "$out"
out="$(write "$JARC" POST api/sessions '{"workspace":"default"}')"
check "UI: alice starts a session" "$(endswith "$out" 200)" "$out"
out="$(write "$JARC" POST api/sessions '{"workspace":"desk","persistent":true}')"
check "UI: the persist group allows a persistent session" "$(endswith "$out" 200)" "$out"
out="$(ui "$JARC" POST api/sessions '{"workspace":"default"}' -H 'Content-Type: application/json' -H "Origin: $PUBLIC")"
check "UI: a write without the UI header is refused" "$(endswith "$out" 403)" "$out"
out="$(ORIGIN=https://evil.example write "$JARC" POST api/sessions '{"workspace":"default"}')"
check "UI: a cross-site write is refused" "$(endswith "$out" 403)" "$out"
sessions="$(ui "$JARC" GET api/sessions)"
check "UI: alice lists her two sessions" "$([ "$(grep -o session_id <<<"$sessions" | wc -l)" = 2 ] && echo 0 || echo 1)" "$sessions"
out="$(ui "$JARC" GET api/admin/entitlements)"
check "UI: admin pages need the admin group" "$(endswith "$out" 403)" "$out"
out="$(browser -w ' %{http_code}' "$PUBLIC/ui/api/sessions")"
check "UI: not signed in, the API is not reachable" "$(endswith "$out" 302)" "$out"

JARB="$WORK/jarb"
if login "$JARB" bob bob-pw "$PUBLIC/ui/" _termiplus_desk; then pass "bob signs in"; else fail "bob sign-in"; fi
JARBS="$WORK/jarbs"
login "$JARBS" bob bob-pw || fail "bob sign-in (desktops)"
out="$(ui "$JARB" GET api/me)"
check "UI: bob (never used the plugin) is not linked" "$([[ "$out" == *'"linked":false'* ]] && echo 0 || echo 1)" "$out"
out="$(ui "$JARB" GET api/sessions "" -H "X-Forwarded-User: $SUB_A")"
check "UI: a forged X-Forwarded-User does not make bob alice" "$(endswith "$out" 409)" "$out"
# Owner creates a named share through the human console. The token does not
# grant input or override its recipient identity.
sid="$(python3 -c 'import json,sys; print(next(x["session_id"] for x in json.loads(sys.argv[1].rsplit(" ",1)[0]) if x.get("desktop")))' "$sessions")"
shared="$(write "$JARC" POST api/shares "{\"session_id\":\"$sid\",\"minutes\":10}")"
share_url="$(python3 -c 'import json,sys; print(json.loads(sys.argv[1].rsplit(" ",1)[0])["url"])' "$shared")"
share_id="$(python3 -c 'import json,sys; print(json.loads(sys.argv[1].rsplit(" ",1)[0])["share_id"])' "$shared")"
out="$(browser -b "$JAR" -w ' %{http_code}' "$share_url")"
check "signed-in recipient sees the image-only viewer" "$([[ "$out" == *"view only"* && "$out" == *" 200" ]] && echo 0 || echo 1)" "$out"
code="$(browser -b "$JAR" -o /dev/null -w '%{http_code}' "${share_url}screen.png")"
check "native screenshot is relayed as PNG" "$([ "$code" = 200 ] && echo 0 || echo 1)" "$code"
for suffix in clipboard desktop/action websockify; do
  code="$(browser -b "$JAR" -o /dev/null -w '%{http_code}' "${share_url}$suffix")"
  check "share cannot access $suffix" "$([ "$code" = 404 ] && echo 0 || echo 1)" "$code"
done
code="$(browser -b "$JAR" -X POST -o /dev/null -w '%{http_code}' "${share_url}screen.png")"
check "share cannot send input" "$([ "$code" = 403 ] && echo 0 || echo 1)" "$code"
ws="$(browser -b "$JAR" -i -o - -H 'Connection: Upgrade' -H 'Upgrade: websocket' -H 'Sec-WebSocket-Version: 13' -H 'Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==' "$share_url" | head -1 | tr -d '\r' || true)"
check "share cannot open a WebSocket" "$([[ "$ws" == *" 403 "* ]] && echo 0 || echo 1)" "$ws"
write "$JARC" DELETE "api/shares/$share_id" >/dev/null
code="$(browser -b "$JAR" -o /dev/null -w '%{http_code}' "${share_url}screen.png")"
check "revocation prevents subsequent images" "$([ "$code" = 404 ] && echo 0 || echo 1)" "$code"

nets="$(docker inspect -f '{{range $k, $v := .NetworkSettings.Networks}}{{$k}} {{end}}' "$P-gw")"
check "the gateway sits only on the internal network shared with the MCP server" "$([ "$nets" = "$P-gwnet " ] && echo 0 || echo 1)" "$nets"

# OIDC-03: the console and share listeners trust identity headers only from
# their own proxy. Any other peer (the gateway's network, the other proxy's
# network) sending them is refused.
forged() { # network url -> HTTP status of a request with forged identity headers
  docker run --rm --network "$1" --read-only --cap-drop ALL --security-opt no-new-privileges:true \
    --entrypoint /opt/open-terminal/bin/python3 "$ECHO_IMAGE" -I -c '
import sys, urllib.request, urllib.error
r = urllib.request.Request(sys.argv[1], headers={"X-Forwarded-User": sys.argv[2], "X-Forwarded-Groups": "termiplus-admin"})
try:
    print(urllib.request.urlopen(r, timeout=5).status)
except urllib.error.HTTPError as e:
    print(e.code)
except Exception as e:
    print("error", type(e).__name__)
' "$2" "$SUB_A" 2>&1 | tail -1
}
for url in http://mcp:8091/ui/api/me http://mcp:8093/share/x/; do
  code="$(forged "$P-gwnet" "$url")"
  check "gateway network: forged identity on $url is refused" "$([ "$code" = 401 ] && echo 0 || echo 1)" "$code"
done
# A peer on the proxies' network that is neither proxy.
code="$(forged "$P-desk" http://mcp:8091/ui/api/me)"
check "proxy network, not desk-auth: forged identity on the console is refused" "$([ "$code" = 401 ] && echo 0 || echo 1)" "$code"
code="$(forged "$P-desk" http://mcp:8093/share/x/)"
check "proxy network, not desk-stream-auth: forged identity on the shares is refused" "$([ "$code" = 401 ] && echo 0 || echo 1)" "$code"

# --- OIDC-02: forged role and identity headers through the cookie proxies ----
# bob has no groups. Whatever role or identity headers he sends, the proxy must
# overwrite them with what the IdP said about him.
FORGED_EMAIL="alice@example.test"
out="$(ui "$JARB" GET api/admin/entitlements "" -H "X-Forwarded-Groups: termiplus-admin")"
check "OIDC-02: bob's forged X-Forwarded-Groups does not open the admin route" "$(endswith "$out" 403)" "$out"
out="$(ui "$JARB" GET api/admin/entitlements "" -H "X-Forwarded-Groups: nobody" -H "X-Forwarded-Groups: termiplus-admin")"
check "OIDC-02: two X-Forwarded-Groups lines do not open the admin route" "$(endswith "$out" 403)" "$out"
out="$(ui "$JARB" GET api/admin/entitlements "" -H "X-Forwarded-Groups: termiplus-admin,termiplus-persist" -H "X-Forwarded-Preferred-Username: alice" -H "X-Forwarded-Email: $FORGED_EMAIL")"
check "OIDC-02: forged groups plus alice's name and email do not open the admin route" "$(endswith "$out" 403)" "$out"
out="$(ui "$JARB" GET api/sessions "" -H "X-Forwarded-Email: $FORGED_EMAIL" -H "X-Forwarded-Preferred-Username: alice")"
check "OIDC-02: forged alice email and username do not make bob alice (still unlinked)" "$(endswith "$out" 409)" "$out"

# The share is limited to alice by name; this needs Keycloak user management in
# the MCP server (MCP_KC_ADMIN_URL), which this fixture does not configure. If
# the share cannot be created the check is reported as skipped, not passed.
limited="$(write "$JARC" POST api/shares "{\"session_id\":\"$sid\",\"minutes\":10,\"for_user\":\"alice\"}")"
if [[ "$limited" == *" 200" ]]; then
  limited_url="$(python3 -c 'import json,sys; print(json.loads(sys.argv[1].rsplit(" ",1)[0])["url"])' "$limited")"
  code="$(browser -b "$JARBS" -o /dev/null -w '%{http_code}' -H "X-Forwarded-User: $SUB_A" "${limited_url}screen.png")"
  check "OIDC-02: bob with alice's subject in X-Forwarded-User cannot view a share limited to alice" "$([ "$code" = 403 ] && echo 0 || echo 1)" "$code"
  code="$(browser -b "$JAR" -o /dev/null -w '%{http_code}' "${limited_url}screen.png")"
  check "OIDC-02: control, alice views her own limited share" "$([ "$code" = 200 ] && echo 0 || echo 1)" "$code"
else
  echo "SKIP  OIDC-02: share limited to alice (needs MCP_KC_ADMIN_URL): ${limited:0:120}"
fi

# Echo upstreams: what the proxies actually pass on. Same arguments as the real
# proxies, only the upstream and the public port differ.
EPORT="$(freeport)"
ESPORT="$(freeport)"
EPUBLIC="http://127.0.0.1:$EPORT"
ESPUBLIC="http://127.0.0.1:$ESPORT"
echo_proxy() { # name service public-port new-redirect-base secret-file secret-name
  local name="$1" svc="$2" port="$3" base="$4" secret="$5" target="$6" args=() a
  while IFS= read -r a; do
    case "$a" in
      --upstream=*) a="--upstream=http://gateway:8080/" ;;
      --redirect-url=*) a="--redirect-url=$base/oauth2/callback" ;;
    esac
    args+=("$a")
  done < <(proxy_args "$svc")
  docker create --name "$name" --network "$P-net" -p "127.0.0.1:$port:4180" \
    --read-only --cap-drop ALL --security-opt no-new-privileges:true \
    -v "$WORK/client_secret:/run/secrets/desk_oidc_client_secret:ro" \
    -v "$WORK/$secret:/run/secrets/$target:ro" \
    "$PROXY_IMAGE" "${args[@]}" >/dev/null
  docker network connect "$P-gwnet" "$name"
  docker start "$name" >/dev/null
}
echo_proxy "$P-eproxy" desk-auth "$EPORT" "$EPUBLIC" cookie_secret desk_oidc_cookie_secret
echo_proxy "$P-esproxy" desk-stream-auth "$ESPORT" "$ESPUBLIC" scookie_secret dstream_oidc_cookie_secret
for base in "$EPUBLIC" "$ESPUBLIC"; do
  for _ in $(seq 1 30); do curl -sf -m 2 "$base/ping" >/dev/null && break; sleep 1; done
done
SUB_B="$(curl -s -m 10 -d grant_type=password -d client_id=termiplus-desktop -d client_secret=desk-secret-it \
  -d username=bob -d password=bob-pw "http://127.0.0.1:$KCPORT/realms/termiplus/protocol/openid-connect/token" |
  python3 -c 'import base64,json,sys; t=json.load(sys.stdin)["access_token"].split(".")[1]; print(json.loads(base64.urlsafe_b64decode(t+"="*(-len(t)%4)))["sub"])')"
for pair in "$EPUBLIC _termiplus_desk console" "$ESPUBLIC _termiplus_dstream share"; do
  read -r ebase ecookie ename <<<"$pair"
  ejar="$WORK/ejar-$ename"
  if login "$ejar" bob bob-pw "$ebase/anything" "$ecookie"; then
    seen="$(browser -b "$ejar" -H "X-Forwarded-User: $SUB_A" -H "X-Forwarded-Groups: termiplus-admin" \
      -H "X-Forwarded-Email: $FORGED_EMAIL" -H "X-Forwarded-Preferred-Username: alice" "$ebase/anything")"
    got="$(python3 -c '
import json, sys
h = json.load(sys.stdin)["headers"]
print(h.get("x-forwarded-user", ""), "|", h.get("x-forwarded-groups", ""), "|", h.get("x-forwarded-email", ""), "|", h.get("x-forwarded-preferred-username", ""))' <<<"$seen" 2>/dev/null || echo "unparsable")"
    check "OIDC-02: $ename proxy passes bob's own subject, not the forged one, upstream" \
      "$([[ "$got" == "$SUB_B | "* && "$got" != *"$SUB_A"* ]] && echo 0 || echo 1)" "$got"
    check "OIDC-02: $ename proxy drops the forged groups, email and username" \
      "$([[ "$got" != *termiplus-admin* && "$got" != *"$FORGED_EMAIL"* && "$got" != *" | alice" ]] && echo 0 || echo 1)" "$got"
  else
    fail "OIDC-02: bob sign-in on the $ename echo proxy"
  fi
done

# --- OIDC-03: console and share listeners reachable only through their proxy --
# probe NETWORK URL [header...] -> HTTP status, or ERR when nothing answered.
probe() {
  local net="$1" url="$2"; shift 2
  docker run --rm --network "$net" --entrypoint /opt/open-terminal/bin/python3 "$ECHO_IMAGE" -I -c '
import sys, urllib.request, urllib.error
req = urllib.request.Request(sys.argv[1], headers=dict(h.split(": ", 1) for h in sys.argv[2:]))
try:
    print(urllib.request.urlopen(req, timeout=4).status)
except urllib.error.HTTPError as e:
    print(e.code)
except Exception:
    print("ERR")' "$url" "$@" 2>/dev/null || echo ERR
}
FWDH=("X-Forwarded-User: x" "X-Forwarded-Groups: termiplus-admin")
docker network create "$P-ws" >/dev/null 2>&1 || true
MCP_IP="$(docker inspect -f "{{(index .NetworkSettings.Networks \"$P-desk\").IPAddress}}" "$P-mcp")"
for netname in "$P-net" "$P-ws"; do
  for port in 8090 8091 8093; do
    for host in mcp "$MCP_IP"; do
      code="$(probe "$netname" "http://$host:$port/" "${FWDH[@]}")"
      check "OIDC-03: mcp:$port ($host) unreachable from $netname (front network / workspace)" "$([ "$code" = ERR ] && echo 0 || echo 1)" "$code"
    done
  done
done
# Needs PR #54 (listener peer pinning): only the listener's own proxy is trusted.
for netname in "$P-desk" "$P-gwnet"; do
  for port in 8091 8093; do
    path=ui/api/me; [ "$port" = 8093 ] && path=share/x/
    code="$(probe "$netname" "http://mcp:$port/$path" "${FWDH[@]}")"
    check "OIDC-03: mcp:$port with forged identity headers from $netname is refused (not its proxy)" "$([[ "$code" = 401 || "$code" = 403 || "$code" = ERR ]] && echo 0 || echo 1)" "$code"
  done
done

# --- OIDC-04: group claim shape ----------------------------------------------
# The realm's group mapper uses full.path=false, so a subgroup is forwarded by
# its bare name; a group whose name contains a comma becomes two groups once
# oauth2-proxy joins them. Both must not grant the admin role. A failure here is
# a finding, not a test bug.
kc_token="$(browser -d grant_type=password -d client_id=admin-cli -d username=admin -d password=admin-it \
  http://keycloak:8080/realms/master/protocol/openid-connect/token | python3 -c 'import json,sys; print(json.load(sys.stdin)["access_token"])')"
kca() { # method path [json] -> body
  local method="$1" p="$2" body="${3:-}" data=()
  [ -n "$body" ] && data=(--data "$body")
  browser -X "$method" -H "Authorization: Bearer $kc_token" -H 'Content-Type: application/json' "${data[@]}" "http://keycloak:8080/admin/realms/termiplus/$p"
}
jid() { python3 -c 'import json,sys; print(next((x["id"] for x in json.load(sys.stdin) if x["name"] == sys.argv[1]), ""))' "$1"; }
kca POST groups '{"name":"team"}' >/dev/null
team_id="$(kca GET "groups?search=team" | jid team)"
kca POST "groups/$team_id/children" '{"name":"termiplus-admin"}' >/dev/null
sub_id="$(kca GET "groups/$team_id/children" | jid termiplus-admin)"
kca POST groups '{"name":"x,termiplus-admin"}' >/dev/null
comma_id="$(kca GET "groups?search=x,termiplus-admin" | jid "x,termiplus-admin")"
kca POST users '{"username":"dave","enabled":true,"email":"dave@example.test","emailVerified":true,"firstName":"Dave","lastName":"D","credentials":[{"type":"password","value":"dave-pw","temporary":false}]}' >/dev/null
dave_id="$(kca GET "users?username=dave&exact=true" | python3 -c 'import json,sys; print(json.load(sys.stdin)[0]["id"])')"
for entry in "$sub_id subgroup /team/termiplus-admin" "$comma_id comma x,termiplus-admin"; do
  read -r gid kind name <<<"$entry"
  label="$kind $name"
  kca PUT "users/$dave_id/groups/$gid" >/dev/null
  djar="$WORK/djar-$kind"
  if login "$djar" dave dave-pw "$PUBLIC/ui/" _termiplus_desk; then
    out="$(ui "$djar" GET api/admin/entitlements)"
    check "OIDC-04: dave in group $label does not get the admin role" "$(endswith "$out" 403)" "$out"
  else
    fail "OIDC-04: dave sign-in ($label)"
  fi
  kca DELETE "users/$dave_id/groups/$gid" >/dev/null
done

# Custom role map: a second MCP server with MCP_ADMIN_ROLES=ops-admins. Only
# the exact group name ops-admins may map to admin. A forwarded "x,ops-admins"
# is a legitimate list of two groups (x and ops-admins), so it is not probed
# here; a single group whose name contains a comma is checked at the real IdP
# boundary above (the "comma" case of dave).
docker run -d --name "$P-mcp2" --network "$P-desk" --network-alias mcp2 \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true -v "$WORK/data:/data:ro" \
  -e MCP_AUTH=proxy -e MCP_STUB_BACKEND=1 -e MCP_IDENTITY_FILE=/data/identities.json -e UI_LISTEN_ADDR=:8091 \
  -e MCP_ENTITLEMENTS_FILE=/data/entitlements.json -e MCP_OWUI_PLUGIN_KEY=plugin-key-it-0123456789abcdef0123456789 \
  -e STREAM_LISTEN_ADDR=:8093 -e CONSOLE_PUBLIC_URL="$PUBLIC" -e STREAM_PUBLIC_URL="$SPUBLIC" \
  -e CONTROL_API_KEY=control-key-it-0123456789abcdef0123456789 -e MCP_ADMIN_ROLES=ops-admins \
  -e UI_TRUSTED_PEER=rolecheck "$MCP_IMAGE" >/dev/null
# The console listener answers only its trusted peer (UI_TRUSTED_PEER), so the
# role probes come from one long-lived container under that name. A fresh
# container per probe could get another address than the cached one.
docker run -d --name "$P-rprobe" --network "$P-desk" --network-alias rolecheck \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  --entrypoint /opt/open-terminal/bin/python3 "$ECHO_IMAGE" -I -c 'import time; time.sleep(3600)' >/dev/null
role_get() { # path groups -> HTTP status, or ERR when nothing answered
  docker exec "$P-rprobe" /opt/open-terminal/bin/python3 -I -c '
import sys, urllib.request, urllib.error
h = {"X-Forwarded-User": "dave", "X-Termiplus-UI": "1"}
if sys.argv[2]:
    h["X-Forwarded-Groups"] = sys.argv[2]
try:
    print(urllib.request.urlopen(urllib.request.Request(sys.argv[1], headers=h), timeout=4).status)
except urllib.error.HTTPError as e:
    print(e.code)
except Exception:
    print("ERR")' "http://mcp2:8091/ui/api/$1" "$2" 2>/dev/null || echo ERR
}
for _ in $(seq 1 30); do
  [ "$(role_get me "")" != ERR ] && break
  sleep 1
done
role_probe() { role_get admin/entitlements "$1"; }
check "OIDC-04: custom role map, control: ops-admins is admin" "$([ "$(role_probe ops-admins)" = 200 ] && echo 0 || echo 1)" "$(role_probe ops-admins)"
for g in "termiplus-admin" "/team/ops-admins" "ops-admins-extra"; do
  code="$(role_probe "$g")"
  check "OIDC-04: custom role map, forwarded groups '$g' is not admin" "$([ "$code" = 403 ] && echo 0 || echo 1)" "$code"
done

# --- OIDC-05: share tokens in proxy logs --------------------------------------
# The token is a path segment of the share URL; desk-stream-auth must not log
# request lines (PR #65).
token="$(sed -E 's#^.*/share/([^/]+)/?$#\1#' <<<"$share_url")"
n="$(docker logs "$P-sproxy" 2>&1 | grep -c -F -- "$token" || true)"
check "OIDC-05: the share token is in none of desk-stream-auth's log lines" "$([ "$n" = 0 ] && echo 0 || echo 1)" "$n line(s)"
sargs="$(docker inspect -f '{{join .Args " "}}' "$P-sproxy")"
check "OIDC-05: desk-stream-auth runs with --request-logging=false" "$([[ " $sargs " == *" --request-logging=false "* ]] && echo 0 || echo 1)" "no such argument"

if [ "$FAILED" -ne 0 ]; then
  echo "desktop sign-in test FAILED"
  exit 1
fi
echo "desktop sign-in test passed"
