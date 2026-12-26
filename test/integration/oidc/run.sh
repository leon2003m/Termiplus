#!/usr/bin/env bash
# OIDC integration test for the MCP control plane against a real IdP.
#
#   test/integration/oidc/run.sh
#   BUILD=0 test/integration/oidc/run.sh    # reuse termiplus-mcp:oidc-it
#
# Starts a throwaway Keycloak (realm.json), the oauth2-proxy exactly as
# deploy/docker-compose.mcp.yml configures it (image and flags are read from
# the overlay, so they cannot drift) and the real mcp image (stub backend),
# then checks that only valid tokens get through and that forged identity
# headers are never trusted. The mcp server runs with the Open WebUI plugin key,
# as the overlay deploys it, so sessions are keyed by the Open WebUI user id. Everything it creates is named tp-oidc-it-* and
# removed on exit; it needs no gateway and touches no other containers.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
HERE="$ROOT/test/integration/oidc"
P="tp-oidc-it"
KC_IMAGE="quay.io/keycloak/keycloak:26.8.4@sha256:2fb894a2f22d48cecaf538fa7c552e6cbd8958dbd4f39f5c2718fbdf37778b17"
MCP_IMAGE="termiplus-mcp:oidc-it"
# nginx 1.28-alpine
EDGE_IMAGE="nginx:1.28-alpine@sha256:a8b39bd9cf0f83869a2162827a0caf6137ddf759d50a171451b335cecc87d236"
ISSUER="http://keycloak:8080/realms/termiplus"
WORK="$(mktemp -d)"

cleanup() {
  docker rm -f "$P-kc" "$P-mcp" "$P-proxy" "$P-edge" >/dev/null 2>&1 || true
  docker network rm "$P-net" "$P-auth" "$P-dir" >/dev/null 2>&1 || true
}
trap 'cleanup; rm -rf "$WORK"' EXIT
cleanup

FAILED=0
pass() { printf 'PASS  %s\n' "$*"; }
fail() { printf 'FAIL  %s\n' "$*"; FAILED=1; }

if [ "${BUILD:-1}" = 1 ]; then
  docker build -q --target mcp -t "$MCP_IMAGE" "$ROOT" >/dev/null
fi

# The proxy image and command come from the deployment overlay itself. Only
# mcp-oidc is read, so the base file's required variables get placeholders.
cfg="$(cd "$ROOT/deploy" && MCP_OIDC_ISSUER_URL="$ISSUER" TERMINAL_IMAGE=unused DOCKER_GID=0 TERMIPLUS_VERSION=it \
  docker compose -p "$P" -f docker-compose.yml -f docker-compose.mcp.yml config --format json)"
PROXY_IMAGE="$(python3 -c 'import json,sys; print(json.load(sys.stdin)["services"]["mcp-oidc"]["image"])' <<<"$cfg")"
mapfile -t PROXY_ARGS < <(python3 -c 'import json,sys; print("\n".join(json.load(sys.stdin)["services"]["mcp-oidc"]["command"]))' <<<"$cfg")

printf 'mcp-secret-it' >"$WORK/client_secret"
openssl rand -hex 16 | tr -d '\n' >"$WORK/cookie_secret"
OWUI_KEY="$(openssl rand -hex 32)"
printf '%s' "$OWUI_KEY" >"$WORK/owui_key"
chmod 644 "$WORK/client_secret" "$WORK/cookie_secret" "$WORK/owui_key"
# The identity store must survive a restart, so it lives on a bind mount the
# image's user (65534) can write, not on a tmpfs.
mkdir "$WORK/mcp-data"
chmod 777 "$WORK/mcp-data"
# Explicitly permissive only in this isolated integration fixture; production
# deployments must provide their own least-privilege entitlement policy.
printf '{"default":"allow","workspaces":{}}\n' >"$WORK/entitlements.json"
chmod 644 "$WORK/entitlements.json"

# $P-net reaches Keycloak; $P-auth is internal and shared only by proxy and
# mcp, as ot-mcp-auth is in the overlay.
docker network create "$P-net" >/dev/null
docker network create --internal "$P-auth" >/dev/null
# $P-dir is internal and shared only by mcp and Keycloak, for the admin API
# (manage_user / manage_group), as ot-mcp-kc in docker-compose.mcp-users.yml.
docker network create --internal "$P-dir" >/dev/null
printf 'mcp-admin-secret-it-0123456789abcdef' >"$WORK/kc_admin_secret"
chmod 644 "$WORK/kc_admin_secret"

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
  -e KC_HOSTNAME=http://keycloak:8080 -e KC_HOSTNAME_ADMIN=http://127.0.0.1:8180 \
  -v "$WORK/realm.json:/opt/keycloak/data/import/realm.json:ro" \
  "$KC_IMAGE" start-dev --import-realm >/dev/null
KC="http://$(docker port "$P-kc" 8080/tcp | head -1)"
docker network connect --alias keycloak "$P-dir" "$P-kc"

docker run -d --name "$P-mcp" --network "$P-auth" --network-alias mcp \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  -v "$WORK/owui_key:/run/secrets/mcp_owui_plugin_key:ro" \
  -v "$WORK/mcp-data:/data" \
  -v "$WORK/entitlements.json:/run/secrets/entitlements.json:ro" \
  -e MCP_ENTITLEMENTS_FILE=/run/secrets/entitlements.json \
  -e MCP_OWUI_PLUGIN_KEY_FILE=/run/secrets/mcp_owui_plugin_key \
  -e MCP_IDENTITY_FILE=/data/identities.json \
  -v "$WORK/kc_admin_secret:/run/secrets/mcp_kc_admin_client_secret:ro" \
  -e MCP_KC_ADMIN_URL=http://keycloak:8080 \
  -e MCP_KC_CLIENT_SECRET_FILE=/run/secrets/mcp_kc_admin_client_secret \
  -e MCP_AUTH=proxy -e MCP_STUB_BACKEND=1 "$MCP_IMAGE" >/dev/null
docker network connect "$P-dir" "$P-mcp"

for _ in $(seq 1 90); do
  curl -sf -m 2 "$KC/realms/termiplus/.well-known/openid-configuration" >/dev/null && break
  sleep 2
done

docker create --name "$P-proxy" --network "$P-net" -p 127.0.0.1::4180 \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  -v "$WORK/client_secret:/run/secrets/mcp_oidc_client_secret:ro" \
  -v "$WORK/cookie_secret:/run/secrets/mcp_oidc_cookie_secret:ro" \
  "$PROXY_IMAGE" "${PROXY_ARGS[@]}" >/dev/null
# The alias matches the compose service name: the MCP listener answers only
# connections from mcp-oidc (MCP_TRUSTED_PEER).
docker network connect --alias mcp-oidc "$P-auth" "$P-proxy"
docker start "$P-proxy" >/dev/null
PROXY="http://$(docker port "$P-proxy" 4180/tcp | head -1)"
for _ in $(seq 1 30); do
  curl -sf -m 2 "$PROXY/ping" >/dev/null && break
  sleep 1
done

token() { # client secret user password
  curl -s "$KC/realms/termiplus/protocol/openid-connect/token" -d grant_type=password \
    -d client_id="$1" -d client_secret="$2" -d username="$3" -d password="$4" |
    python3 -c 'import json,sys; print(json.load(sys.stdin)["access_token"])'
}

# rpc TOKEN TOOL ARGS_JSON [extra curl args...] -> "<http status> <rpc error code or ok> <result text>"
# Sends the plugin key and AS (the Open WebUI user id) like the plugin does,
# unless AS is empty.
AS=""
rpc() {
  local tok="$1" tool="$2" args="$3"
  shift 3
  local auth=() owui=()
  [ -n "$tok" ] && auth=(-H "Authorization: Bearer $tok")
  [ -n "$AS" ] && owui=(-H "X-Termiplus-Owui-Key: $OWUI_KEY" -H "X-Termiplus-Owui-User: $AS")
  curl -s -o "$WORK/body" -w '%{http_code}' "${auth[@]}" "${owui[@]}" "$@" -H 'Content-Type: application/json' \
    -d "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"$tool\",\"arguments\":$args}}" \
    "$PROXY/" >"$WORK/code"
  python3 - "$(cat "$WORK/code")" "$WORK/body" <<'EOF'
import json, sys
code, body = sys.argv[1], open(sys.argv[2]).read()
try:
    d = json.loads(body)
except ValueError:
    print(code, "-", ""); sys.exit()
if isinstance(d, dict) and d.get("error"):
    print(code, d["error"]["code"], "")
elif isinstance(d, dict) and "result" in d:
    print(code, "ok", d["result"]["content"][0]["text"])
else:
    print(code, "-", "")
EOF
}

expect() { # name want got
  if [ "${3#"$2"}" != "$3" ]; then pass "$1"; else fail "$1: want '$2…', got '$3'"; fi
}

A="$(token owui owui-secret-it alice alice-pw)"   # group termiplus-persist
B="$(token owui owui-secret-it bob bob-pw)"       # no groups
O="$(token other other-secret-it alice alice-pw)" # no aud=termiplus-mcp
SUB_A="$(cut -d. -f2 <<<"$A" | python3 -c 'import base64,json,sys; s=sys.stdin.read().strip(); print(json.loads(base64.urlsafe_b64decode(s+"="*(-len(s)%4)))["sub"])')"

AS="owui-alice"
expect "no token is rejected by the proxy" "401" "$(rpc "" list_sessions '{}')"
expect "forged identity without a token is rejected" "401" \
  "$(rpc "" list_sessions '{}' -H "X-Forwarded-User: $SUB_A" -H 'X-Forwarded-Groups: termiplus-admin')"
expect "token for another audience is rejected" "401" "$(rpc "$O" list_sessions '{}')"
expect "tampered signature is rejected" "401" "$(rpc "${A%.*}.AAAA" list_sessions '{}')"
NONE="$(python3 -c 'import base64,sys; print(base64.urlsafe_b64encode(b"{\"alg\":\"none\",\"typ\":\"JWT\"}").decode().rstrip("=")+"."+sys.argv[1].split(".")[1]+".")' "$A")"
expect "alg=none is rejected" "401" "$(rpc "$NONE" list_sessions '{}')"

expect "valid token reaches the server" "200 ok" "$(rpc "$A" list_workspaces '{}')"
expect "group termiplus-persist grants a confirmed persistent session" "200 ok" \
  "$(rpc "$A" request_session '{"workspace":"desk","persistent":true}' -H 'X-Termiplus-Confirmed: 1')"
expect "a forged _confirmed argument does not confirm" "200 -32010" \
  "$(rpc "$A" request_session '{"workspace":"desk","persistent":true,"_confirmed":true}')"
# Bob calls as his own Open WebUI user, so these denials come from RBAC and
# not from the identity binding.
AS="owui-bob"
expect "bob's first plugin call binds him" "200 ok" "$(rpc "$B" list_workspaces '{}')"
expect "user without the group is forbidden" "200 -32003" \
  "$(rpc "$B" request_session '{"workspace":"desk","persistent":true}' -H 'X-Termiplus-Confirmed: 1')"
expect "forged X-Forwarded-Groups does not grant the role" "200 -32003" \
  "$(rpc "$B" request_session '{"workspace":"desk","persistent":true}' -H 'X-Termiplus-Confirmed: 1' -H 'X-Forwarded-Groups: termiplus-persist')"
AS="owui-alice"
ALICE_LIST="$(rpc "$A" list_sessions '{}')"
expect "alice sees her session" "200 ok [{" "$ALICE_LIST"
AS="owui-bob"
# The dev stub seeds every user with sessions of their own, so bob's list is
# not empty; a forged subject must leave it unchanged and show none of alice's.
BOB_LIST="$(rpc "$B" list_sessions '{}')"
expect "bob lists his own seeded sessions" "200 ok [{" "$BOB_LIST"
FORGED="$(rpc "$B" list_sessions '{}' -H "X-Forwarded-User: $SUB_A")"
expect "forged X-Forwarded-User does not impersonate" "$BOB_LIST" "$FORGED"
SHARED="$(python3 - "$ALICE_LIST" "$FORGED" <<'EOF'
import json, sys
def ids(r):
    t = r.split(" ", 2)
    return {s["session_id"] for s in json.loads(t[2])} if len(t) == 3 and t[1] == "ok" else set()
a, f = ids(sys.argv[1]), ids(sys.argv[2])
print("none" if a and not (a & f) else "shared:" + ",".join(sorted(a & f)) if a else "alice-empty")
EOF
)"
expect "forged X-Forwarded-User shows none of alice's sessions" "none" "$SHARED"

# Open WebUI user keying: the plugin key and user id pass through oauth2-proxy.
AS=""
expect "valid token without the plugin key is unauthenticated" "200 -32001" "$(rpc "$A" list_sessions '{}')"
expect "wrong plugin key is unauthenticated" "200 -32001" \
  "$(rpc "$A" list_sessions '{}' -H 'X-Termiplus-Owui-Key: wrong' -H 'X-Termiplus-Owui-User: owui-alice')"
expect "plugin key without a token is rejected by the proxy" "401" \
  "$(rpc "" list_sessions '{}' -H "X-Termiplus-Owui-Key: $OWUI_KEY" -H 'X-Termiplus-Owui-User: owui-alice')"

# Identity binding: the first plugin call bound alice's subject to owui-alice
# and bob's to owui-bob. A valid token plus the plugin key cannot change that.
AS="owui-alice-2"
expect "a bound subject cannot switch to another Open WebUI user" "200 -32003" "$(rpc "$A" list_sessions '{}')"
AS="owui-alice"
# list_sessions needs no role, so without the binding bob would see alice's.
expect "another subject cannot claim a bound Open WebUI user" "200 -32003" "$(rpc "$B" list_sessions '{}')"
expect "the bound pair keeps its sessions" "200 ok [{" "$(rpc "$A" list_sessions '{}')"
mode="$(stat -c %a "$WORK/mcp-data/identities.json" 2>/dev/null || echo missing)"
if [ "$mode" = 600 ]; then pass "identity file is mode 0600"; else fail "identity file mode: $mode"; fi
docker restart "$P-mcp" >/dev/null
for _ in $(seq 1 30); do
  [ "$(rpc "$A" list_workspaces '{}')" = "200 ok" ] && break
  sleep 1
done
AS="owui-alice-2"
expect "bindings survive an mcp restart" "200 -32003" "$(rpc "$A" list_sessions '{}')"
AS="owui-alice"

# Even an administrator's MCP token cannot perform human administration.
C="$(token owui owui-secret-it carol carol-pw)"
AS="owui-carol"
for tool in manage_group manage_user manage_departed get_network_policy set_network_policy get_audit_log get_entitlements set_entitlements; do
  expect "model cannot call $tool as admin" "200 -32003" "$(rpc "$C" "$tool" '{"action":"list"}' -H 'X-Termiplus-Confirmed: 1')"
done
for action in delete restore; do
  expect "model cannot $action snapshots as admin" "200 -32003" "$(rpc "$C" manage_snapshots "{\"action\":\"$action\",\"workspace\":\"desk\"}" -H 'X-Termiplus-Confirmed: 1')"
done
AS="owui-alice"

kc() { docker exec "$P-kc" /opt/keycloak/bin/kcadm.sh "$@"; }
kc_login() { kc config credentials --server http://localhost:8080 --realm master --user admin --password admin-it >/dev/null 2>&1; }
kc_login

# A user cannot take the address of another account: Open WebUI could merge the
# user into that account (OAUTH_MERGE_ACCOUNTS_BY_EMAIL). gina is created here,
# because only a new user gets the default roles for the account API.
kc create users -r termiplus -s username=gina -s enabled=true -s email=gina@example.test -s emailVerified=true \
  -s firstName=Gina -s lastName=Test >/dev/null 2>&1
kc set-password -r termiplus --username gina --new-password gina-pw
G="$(token owui owui-secret-it gina gina-pw)"
# account JSON-CHANGES -> HTTP status of an update of gina's own account
account() {
  curl -s -H "Authorization: Bearer $G" -H 'Accept: application/json' "$KC/realms/termiplus/account/" >"$WORK/account"
  python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); d.pop("userProfileMetadata",None); d.update(json.loads(sys.argv[2])); print(json.dumps(d))' \
    "$WORK/account" "$1" >"$WORK/account.new"
  curl -s -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $G" -H 'Accept: application/json' \
    -H 'Content-Type: application/json' --data "@$WORK/account.new" "$KC/realms/termiplus/account/"
}
expect "control: a user can change the own first name" "204" "$(account '{"firstName":"Gi"}')"
expect "a user cannot change the own e-mail address" "400" "$(account '{"email":"admin@example.test"}')"
mail="$(kc get users -r termiplus -q username=gina -q exact=true --fields email --format csv --noquotes)"
expect "the address in Keycloak did not change" "gina@example.test" "$mail"

# Offboarding, MCP path: a disabled user gets no new token and cannot renew one.
gina_id="$(kc get users -r termiplus -q username=gina -q exact=true --fields id --format csv --noquotes)"
grant() { # curl args... -> HTTP status of the token endpoint for the owui client
  curl -s -o "$WORK/grant" -w '%{http_code}' "$KC/realms/termiplus/protocol/openid-connect/token" \
    -d client_id=owui -d client_secret=owui-secret-it "$@"
}
expect "control: gina gets a token" "200" "$(grant -d grant_type=password -d username=gina -d password=gina-pw)"
REFRESH="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["refresh_token"])' "$WORK/grant")"
kc update "users/$gina_id" -r termiplus -s enabled=false
expect "a disabled user gets no new token" "400" "$(grant -d grant_type=password -d username=gina -d password=gina-pw)"
expect "a disabled user cannot renew a token" "400" "$(grant -d grant_type=refresh_token -d "refresh_token=$REFRESH")"

# The administration stays internal. The nginx rules come from
# docs/deploy-alpha.md; only the address of Keycloak differs here.
{
  echo 'server { listen 8080;'
  # shellcheck disable=SC2016 # the backquotes are Markdown
  sed -n '/^```nginx$/,/^```$/p' "$ROOT/docs/deploy-alpha.md" | sed -e '/^```/d' -e 's|http://127.0.0.1:8180|http://keycloak:8080|'
  echo '}'
} >"$WORK/edge.conf"
chmod 644 "$WORK/edge.conf"
docker run -d --name "$P-edge" --network "$P-net" -p 127.0.0.1::8080 \
  -v "$WORK/edge.conf:/etc/nginx/conf.d/default.conf:ro" "$EDGE_IMAGE" >/dev/null
EDGE="http://$(docker port "$P-edge" 8080/tcp | head -1)"
for _ in $(seq 1 30); do
  curl -s -m 2 -o /dev/null "$EDGE/" && break
  sleep 1
done
code() { curl -s -o /dev/null -w '%{http_code}' --path-as-is "$@"; }
# The documented commands for the realm master; the port is that of the overlay.
kc update realms/master -s bruteForceProtected=true -s attributes.frontendUrl=http://127.0.0.1:8180
for path in / /admin /admin/ /admin/master/console/ /admin/realms/termiplus/users /realms/master /realms/master/ \
  /realms/master/protocol/openid-connect/token /realms/termiplus/../master/ /realms/termiplus/%2e%2e/master/ \
  '/realms/master;x/' /metrics; do
  expect "public: $path is blocked" "404" "$(code "$EDGE$path")"
done
expect "public: a path trick does not reach the realm master" "400" "$(code "$EDGE/realms/termiplus/..;/master/")"
expect "public: OIDC discovery works" "$ISSUER" "$(curl -s "$EDGE/realms/termiplus/.well-known/openid-configuration" |
  python3 -c 'import json,sys; print(json.load(sys.stdin)["issuer"])')"
expect "public: ordinary sign-in works" "200" "$(code "$EDGE/realms/termiplus/protocol/openid-connect/token" \
  -d grant_type=password -d client_id=owui -d client_secret=owui-secret-it -d username=alice -d password=alice-pw)"
console="$(curl -s "$KC/admin/master/console/")"
expect "internal: the admin console signs in at the internal address" "yes" \
  "$(grep -q '"serverBaseUrl": *"http://127.0.0.1:8180"' <<<"$console" && grep -q '"adminBaseUrl": *"http://127.0.0.1:8180"' <<<"$console" && echo yes || echo no)"
kc_login
expect "internal: administration works" "termiplus" "$(kc get realms/termiplus --fields realm --format csv --noquotes)"
expect "the realm master limits password guesses" "true" "$(kc get realms/master --fields bruteForceProtected --format csv --noquotes)"

# Expiry: shorten the realm's token lifespan, then outwait a fresh token.
kc update realms/termiplus -s accessTokenLifespan=5
SHORT="$(token owui owui-secret-it alice alice-pw)"
AS="owui-alice"
expect "short-lived token works while valid" "200 ok" "$(rpc "$SHORT" list_workspaces '{}')"
sleep 8
expect "expired token is rejected" "401" "$(rpc "$SHORT" list_workspaces '{}')"

nets="$(docker inspect -f '{{range $k, $v := .NetworkSettings.Networks}}{{$k}} {{end}}' "$P-mcp")"
if [ "$nets" = "$P-auth $P-dir " ]; then pass "mcp is attached only to the internal auth and directory networks"; else fail "mcp networks: $nets"; fi

if [ "$FAILED" -ne 0 ]; then
  echo "OIDC integration test FAILED"
  exit 1
fi
echo "OIDC integration test passed"
