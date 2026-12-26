#!/usr/bin/env bash
# Browser sign-in test for the console (deploy/docker-compose.desktop.yml)
# against a real IdP.
#
#   (ECHO_IMAGE is required: a terminal image you built or pulled)
#   ECHO_IMAGE=ghcr.io/leon2003m/termiplus-terminal:it test/integration/oidc/desktop.sh
#   BUILD=0 ECHO_IMAGE=ghcr.io/leon2003m/termiplus-terminal:it test/integration/oidc/desktop.sh
#
# Starts isolated Keycloak, the real console oauth2-proxy and MCP, plus a
# gateway image fixture. Tests browser sign-in, CSRF, identity binding and that
# the former sharing routes are gone. Native interactive Desktop/Browser
# protocols are covered by the separate image smoke test.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
HERE="$ROOT/test/integration/oidc"
P="tp-dskauth-it"
KC_IMAGE="quay.io/keycloak/keycloak:26.8.4@sha256:2fb894a2f22d48cecaf538fa7c552e6cbd8958dbd4f39f5c2718fbdf37778b17"
ECHO_IMAGE="${ECHO_IMAGE:?set ECHO_IMAGE to a built terminal image, e.g. ghcr.io/leon2003m/termiplus-terminal:it}"
MCP_IMAGE="termiplus-mcp:oidc-it"
ISSUER="http://keycloak:8080/realms/termiplus"
WORK="$(mktemp -d)"

cleanup() {
  docker rm -f "$P-kc" "$P-proxy" "$P-gw" "$P-mcp" "$P-mcp2" "$P-rprobe" "$P-eproxy" >/dev/null 2>&1 || true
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
PUBLIC="http://127.0.0.1:$PORT" # console (desk-auth)

cfg="$(cd "$ROOT/deploy" && MCP_OIDC_ISSUER_URL="$ISSUER" DESKTOP_PUBLIC_URL="$PUBLIC" \
  TERMINAL_IMAGE=unused DOCKER_GID=0 TERMIPLUS_VERSION=it \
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
ups() { printf '%s\n' "$@" | grep -- '^--upstream=' | sort | tr '\n' ' '; }
[ "$(ups "${PROXY_ARGS[@]}")" = "--upstream=http://mcp:8091/ui/ " ] || { echo "desk-auth upstreams changed; update this test"; exit 1; }

printf 'desk-secret-it' >"$WORK/client_secret"
openssl rand -hex 16 | tr -d '\n' >"$WORK/cookie_secret"
chmod 644 "$WORK/client_secret" "$WORK/cookie_secret"

docker network create "$P-net" >/dev/null
docker network create --internal "$P-desk" >/dev/null
docker network create --internal "$P-gwnet" >/dev/null

# The fixture realm gets the user profile of the shipped realm, so these tests
# run with the rules that a deployment has (users cannot edit their address).
python3 -I - "$ROOT/deploy/keycloak/realm-termiplus.json.tmpl" "$HERE/realm.json" "$WORK/realm.json" <<'EOF'
import json, sys
shipped, fixture = (json.load(open(p)) for p in sys.argv[1:3])
fixture["components"] = shipped["components"]
with open(sys.argv[3], "w") as f:
    json.dump(fixture, f)
EOF
chmod 644 "$WORK/realm.json"

docker run -d --name "$P-kc" --network "$P-net" --network-alias keycloak -p 127.0.0.1::8080 \
  -e KC_BOOTSTRAP_ADMIN_USERNAME=admin -e KC_BOOTSTRAP_ADMIN_PASSWORD=admin-it \
  -e KC_HOSTNAME=http://keycloak:8080 \
  -v "$WORK/realm.json:/opt/keycloak/data/import/realm.json:ro" \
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
  -e CONSOLE_PUBLIC_URL="$PUBLIC" \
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
for _ in $(seq 1 30); do
  curl -sf -m 2 "$PUBLIC/ping" >/dev/null && break
  sleep 1
done

# The "browser": Keycloak's public name resolves to the published port.
browser() { curl -s -m 10 --connect-to "keycloak:8080:127.0.0.1:$KCPORT" "$@"; }

# LOGIN_CODE is the HTTP status of the last page of the sign-in.
LOGIN_CODE=""
login() { # jar user password [url cookie] -> 0 when the session cookie was obtained
  local jar="$1" url="${4:-$PUBLIC/ui/}" cookie="${5:-_termiplus_desk}" form action
  form="$(browser -L -c "$jar" -b "$jar" "$url")"
  action="$(python3 -c '
import html, re, sys
m = re.search(r"<form[^>]*id=\"kc-form-login\"[^>]*action=\"([^\"]+)\"", sys.stdin.read())
print(html.unescape(m.group(1)) if m else "")' <<<"$form")"
  [ -n "$action" ] || return 1
  LOGIN_CODE="$(browser -L -c "$jar" -b "$jar" -o "$jar.page" -w '%{http_code}' --data-urlencode "username=$2" \
    --data-urlencode "password=$3" "$action")"
  grep -q "$cookie" "$jar"
}

# Not signed in: no request reaches the gateway.
code="$(browser -o /dev/null -w '%{http_code}' "$PUBLIC/ui/")"
loc="$(browser -o /dev/null -w '%{redirect_url}' "$PUBLIC/ui/")"
check "not signed in: redirected to the IdP, not proxied" "$([[ "$code" = 302 && "$loc" == http://keycloak:8080/realms/termiplus/* ]] && echo 0 || echo 1)" "$code $loc"
code="$(browser -o /dev/null -w '%{http_code}' -u user:pw "$PUBLIC/ui/")"
check "basic auth alone does not pass the proxy" "$([ "$code" = 302 ] && echo 0 || echo 1)" "$code"
TOKEN="$(browser -d grant_type=password -d client_id=termiplus-desktop -d client_secret=desk-secret-it \
  -d username=alice -d password=alice-pw "http://keycloak:8080/realms/termiplus/protocol/openid-connect/token" |
  python3 -c 'import json,sys; print(json.load(sys.stdin)["access_token"])')"
code="$(browser -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $TOKEN" "$PUBLIC/ui/")"
check "a bearer token does not replace the browser sign-in" "$([ "$code" = 302 ] && echo 0 || echo 1)" "$code"

JARC="$WORK/jarc"
if login "$JARC" alice alice-pw "$PUBLIC/ui/" _termiplus_desk; then pass "browser sign-in via Keycloak sets the console's session cookie"; else fail "browser sign-in (console)"; fi
# The console origin serves only the console.
for path in /stream/ot-u-1-desk/ /share/x/ /control/v1/workspaces /admin/v1/policy; do
  out="$(browser -b "$JARC" -w ' %{http_code}' "$PUBLIC$path")"
  check "console origin: $path is not proxied" "$([[ "$out" != *'"path"'* && "${out##* }" = 404 ]] && echo 0 || echo 1)" "$out"
done

cookie="$(curl -s -o /dev/null -D - "$PUBLIC/oauth2/start?rd=/ui/" | grep -i "^set-cookie: _termiplus_desk" | tr -d '\r')"
check "_termiplus_desk cookies are HttpOnly and SameSite=Lax" "$([[ "$cookie" == *HttpOnly* && "$cookie" == *SameSite=Lax* ]] && echo 0 || echo 1)" "$cookie"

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
out="$(ui "$JARB" GET api/me)"
check "UI: bob (never used the plugin) is not linked" "$([[ "$out" == *'"linked":false'* ]] && echo 0 || echo 1)" "$out"
out="$(ui "$JARB" GET api/sessions "" -H "X-Forwarded-User: $SUB_A")"
check "UI: a forged X-Forwarded-User does not make bob alice" "$(endswith "$out" 409)" "$out"
# The console needs a verified address: erin's is not verified, frank has none.
# Both pass Keycloak, then desk-auth shows its error page and sets no session.
for u in erin frank; do
  jar="$WORK/jar-$u"
  login "$jar" "$u" "$u-pw" "$PUBLIC/ui/" _termiplus_desk || true # the session is checked below
  check "$u without a verified address is refused with 403" \
    "$([[ "$LOGIN_CODE" = 403 ]] && grep -q Forbidden "$jar.page" && echo 0 || echo 1)" "$LOGIN_CODE"
  out="$(ui "$jar" GET api/me)"
  check "$u without a verified address has no console session" "$(endswith "$out" 302)" "$out"
done
# Screen sharing is gone: the former console routes answer 404.
sid="$(python3 -c 'import json,sys; print(next(x["session_id"] for x in json.loads(sys.argv[1].rsplit(" ",1)[0]) if x.get("desktop")))' "$sessions")"
out="$(ui "$JARC" GET api/shares)"
check "UI: the former share list route is gone" "$(endswith "$out" 404)" "$out"
out="$(write "$JARC" POST api/shares "{\"session_id\":\"$sid\",\"minutes\":10}")"
check "UI: the former share create route is gone" "$(endswith "$out" 404)" "$out"
out="$(ui "$JARC" GET "api/desktops/$sid/people?q=alice")"
check "UI: the former person picker route is gone" "$(endswith "$out" 404)" "$out"

nets="$(docker inspect -f '{{range $k, $v := .NetworkSettings.Networks}}{{$k}} {{end}}' "$P-gw")"
check "the gateway sits only on the internal network shared with the MCP server" "$([ "$nets" = "$P-gwnet " ] && echo 0 || echo 1)" "$nets"

# OIDC-03: the console listener trusts identity headers only from its own
# proxy. Any other peer (the gateway's network) sending them is refused.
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
code="$(forged "$P-gwnet" http://mcp:8091/ui/api/me)"
check "gateway network: forged identity on the console is refused" "$([ "$code" = 401 ] && echo 0 || echo 1)" "$code"
# A peer on the proxies' network that is neither proxy.
code="$(forged "$P-desk" http://mcp:8091/ui/api/me)"
check "proxy network, not desk-auth: forged identity on the console is refused" "$([ "$code" = 401 ] && echo 0 || echo 1)" "$code"

# --- OIDC-02: forged role and identity headers through the cookie proxy ------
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

# Echo upstreams: what the proxies actually pass on. Same arguments as the real
# proxies, only the upstream and the public port differ.
EPORT="$(freeport)"
EPUBLIC="http://127.0.0.1:$EPORT"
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
for _ in $(seq 1 30); do curl -sf -m 2 "$EPUBLIC/ping" >/dev/null && break; sleep 1; done
SUB_B="$(curl -s -m 10 -d grant_type=password -d client_id=termiplus-desktop -d client_secret=desk-secret-it \
  -d username=bob -d password=bob-pw "http://127.0.0.1:$KCPORT/realms/termiplus/protocol/openid-connect/token" |
  python3 -c 'import base64,json,sys; t=json.load(sys.stdin)["access_token"].split(".")[1]; print(json.loads(base64.urlsafe_b64decode(t+"="*(-len(t)%4)))["sub"])')"
ename=console ebase="$EPUBLIC" ecookie=_termiplus_desk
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

# --- OIDC-03: console listener reachable only through its proxy ---------------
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
  for port in 8090 8091; do
    for host in mcp "$MCP_IP"; do
      code="$(probe "$netname" "http://$host:$port/" "${FWDH[@]}")"
      check "OIDC-03: mcp:$port ($host) unreachable from $netname (front network / workspace)" "$([ "$code" = ERR ] && echo 0 || echo 1)" "$code"
    done
  done
done
# Needs PR #54 (listener peer pinning): only the listener's own proxy is trusted.
for netname in "$P-desk" "$P-gwnet"; do
  code="$(probe "$netname" "http://mcp:8091/ui/api/me" "${FWDH[@]}")"
  check "OIDC-03: mcp:8091 with forged identity headers from $netname is refused (not its proxy)" "$([[ "$code" = 401 || "$code" = 403 || "$code" = ERR ]] && echo 0 || echo 1)" "$code"
done

# The MCP listener answers only mcp-oidc (MCP_TRUSTED_PEER). No container here
# has that name, so forged identity headers plus the plugin key get 401 from
# the gateway network and the console network.
for netname in "$P-desk" "$P-gwnet"; do
  code="$(probe "$netname" "http://mcp:8090/mcp" "${FWDH[@]}" "X-Termiplus-Owui-Key: plugin-key-it-0123456789abcdef0123456789" "X-Termiplus-Owui-User: owui-alice")"
  check "OIDC-03: mcp:8090 with forged identity headers from $netname is refused (not mcp-oidc)" "$([ "$code" = 401 ] && echo 0 || echo 1)" "$code"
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
  -e CONSOLE_PUBLIC_URL="$PUBLIC" \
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

if [ "$FAILED" -ne 0 ]; then
  echo "desktop sign-in test FAILED"
  exit 1
fi
echo "desktop sign-in test passed"
