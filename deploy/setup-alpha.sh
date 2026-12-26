#!/usr/bin/env bash
# One-time preparation for the alpha features (MCP control plane, desktops,
# management console) with the bundled Keycloak:
#
#   WEBUI_URL=https://chat.example.com \
#   KEYCLOAK_PUBLIC_URL=https://sso.example.com \
#   DESKTOP_PUBLIC_URL=https://desk.example.com \
#   TERMIPLUS_VERSION=1.3.1 \
#   deploy/setup-alpha.sh
#
# TERMIPLUS_VERSION (release tag of the images) is required. Compose needs it.
# The script keeps the value of an earlier run in deploy/.env, so you can omit
# it on a re-run.
#
# Secrets go to TERMIPLUS_SECRETS_DIR, an absolute path outside the source
# checkout (e.g. /opt/docker/termiplus/secrets; create it first with
# `sudo install -d -o "$USER" -m 0700 DIR`). Without it they go to
# deploy/secrets/, which only suits tests and quick trials.
#
# Creates every missing secret there (existing files are never overwritten; it
# stops when the key_secret of this deployment lies in another directory),
# renders realm-termiplus.json for Keycloak's first start, writes deploy/.env
# for docker compose and prints what to set in Open WebUI and in the plugin.
# Runs no containers and changes nothing outside deploy/ and the secrets
# directory.
set -euo pipefail

DEPLOY="$(cd "$(dirname "$0")" && pwd)"
# env_value KEY: the value of KEY in deploy/.env, without quotes.
env_value() {
  local v=""
  [ ! -f "$DEPLOY/.env" ] || v="$(sed -n "s/^$1=//p" "$DEPLOY/.env" | tail -n1)"
  v="${v#\"}"; v="${v%\"}"
  v="${v#\'}"; v="${v%\'}"
  printf '%s' "$v"
}
# Secrets directory: TERMIPLUS_SECRETS_DIR from the environment, else from
# deploy/.env (as compose reads it), else deploy/secrets.
OLD_SECRETS="$(env_value TERMIPLUS_SECRETS_DIR)"
# Compose strips inline comments and expands variables; this parser does
# not, so refuse anything but a plain path rather than guess.
case "$OLD_SECRETS" in
  *[[:space:]#\$]*)
    echo "$(basename "$0"): TERMIPLUS_SECRETS_DIR in deploy/.env must be a plain absolute path (no comments, spaces or variables)" >&2
    exit 1 ;;
esac
SECRETS="${TERMIPLUS_SECRETS_DIR:-$OLD_SECRETS}"
SECRETS_SET="$SECRETS"
SECRETS="${SECRETS:-$DEPLOY/secrets}"
case "$SECRETS" in
  /*) ;;
  *) echo "$(basename "$0"): TERMIPLUS_SECRETS_DIR must be an absolute path" >&2; exit 1 ;;
esac
# A new key_secret would not match the containers of an existing deployment, and
# the other new secrets would not match its database and clients. Stop when the
# key exists in the directory used before, or when that cannot be checked.
if [ ! -s "$SECRETS/key_secret" ]; then
  case "$OLD_SECRETS" in ''|/*) ;; *) OLD_SECRETS="$DEPLOY/$OLD_SECRETS" ;; esac # as compose reads it
  for d in "$OLD_SECRETS" "$DEPLOY/secrets"; do
    if [ -z "$d" ] || [ "$d" = "$SECRETS" ]; then continue; fi
    if [ -e "$d/key_secret" ] || { [ -d "$d" ] && [ ! -x "$d" ]; }; then
      echo "$(basename "$0"): $SECRETS has no key_secret, but this deployment keeps its secrets in $d (key_secret found, or directory not readable). Copy them first: cp -a $d/. $SECRETS/. Nothing was changed." >&2
      exit 1
    fi
  done
fi
: "${WEBUI_URL:?set WEBUI_URL (how browsers reach Open WebUI, https://...)}"
: "${KEYCLOAK_PUBLIC_URL:?set KEYCLOAK_PUBLIC_URL (https://... in front of Keycloak)}"
: "${DESKTOP_PUBLIC_URL:?set DESKTOP_PUBLIC_URL (https://... in front of desk-auth)}"
# Release tag of the images. Compose requires it, so keep it in deploy/.env:
# from the environment, else from the existing deploy/.env.
VERSION="${TERMIPLUS_VERSION:-$(env_value TERMIPLUS_VERSION)}"
case "$VERSION" in
  *[[:space:]#\$]*)
    echo "$(basename "$0"): TERMIPLUS_VERSION must be a plain release tag (no comments, spaces or variables)" >&2
    exit 1 ;;
esac
if [ -z "$VERSION" ] && { [ ! -e "$DEPLOY/.env" ] || grep -q '^# written by setup-alpha.sh' "$DEPLOY/.env"; }; then
  echo "$(basename "$0"): set TERMIPLUS_VERSION to a release tag, e.g. TERMIPLUS_VERSION=1.3.1 (compose needs it and this script writes deploy/.env)" >&2
  exit 1
fi
for u in "$WEBUI_URL" "$KEYCLOAK_PUBLIC_URL" "$DESKTOP_PUBLIC_URL"; do
  case "$u" in
    https://*) ;;
    *) echo "setup-alpha: $u must be an https:// URL (cookies are Secure)" >&2; exit 1 ;;
  esac
  case "$u" in */) echo "setup-alpha: $u must not end with /" >&2; exit 1 ;; esac
done

# Offline terminals run on an internal Docker network. Before Docker Engine
# 26.0 its embedded DNS still forwarded outside names to the host resolvers,
# which leaks data. Refuse older engines (also an unreadable or unparsable
# version). No override.
docker_version="$(docker version --format '{{.Server.Version}}' 2>/dev/null || true)"
docker_major="$(printf '%s\n' "$docker_version" | sed -n 's/^\([0-9][0-9]*\)\.[0-9][0-9]*.*/\1/p')"
if [ -z "$docker_major" ] || [ "$docker_major" -lt 26 ]; then
  echo "$(basename "$0"): Docker Engine 26.0 or newer is required (found: ${docker_version:-none}); older engines forward DNS from internal networks" >&2
  exit 1
fi

# Docker refuses a container with more CPUs than the host has. Check the
# policies file that docker-compose.yml mounts, before anything changes.
ncpu="$(docker info --format '{{.NCPU}}' 2>/dev/null || true)"
case "$ncpu" in
  ''|0|*[!0-9]*) echo "$(basename "$0"): cannot read the CPU count of the Docker host (docker info)" >&2; exit 1 ;;
esac
python3 -I - "$ncpu" "$DEPLOY/policies.json" <<'PY'
import json, sys
ncpu, path = int(sys.argv[1]), sys.argv[2]
try:
    with open(path) as f:
        policies = json.load(f).items()
    for n, p in policies:
        c = p.get("cpus")
        if isinstance(c, bool) or not isinstance(c, (int, float)) or not 0 < c < float("inf"):
            sys.exit(f'setup-alpha.sh: "cpus" of policy "{n}" in {path} must be a positive number. Nothing was changed.')
    name, cpus = max(((n, p["cpus"]) for n, p in policies), key=lambda x: x[1])
    over = cpus > ncpu
except (OSError, ValueError, TypeError, AttributeError) as e:
    sys.exit(f"setup-alpha.sh: cannot read {path}: {e}")
if over:
    sys.exit(f'setup-alpha.sh: "cpus" of policy "{name}" in {path} is {cpus}, but the Docker host has {ncpu} CPUs. '
             'Lower "cpus" in that file and run again. Nothing was changed.')
PY

umask 077
mkdir -p "$SECRETS"
# The files below are readable for the containers' non-root users (bind
# mounts do not consult the directory); the directory keeps everyone else on
# the host out, also when it was created earlier with a looser umask.
chmod 0700 "$SECRETS"

# secret NAME BYTES: create $SECRETS/NAME with random hex, unless present.
secret() {
  local f="$SECRETS/$1"
  if [ -s "$f" ]; then
    echo "keep     secrets/$1"
  else
    openssl rand -hex "$2" | tr -d '\n' >"$f"
    echo "created  secrets/$1"
  fi
}
# The secrets of the base stack. Only a new file gets its mode here: an
# existing one can be 0640 with group 65534 (README.md, quick start).
for s in proxy_token gateway_api_key key_secret; do
  new=1
  [ ! -s "$SECRETS/$s" ] || new=
  secret "$s" 32
  [ -z "$new" ] || chmod 0644 "$SECRETS/$s"
done
secret control_api_key 32
secret mcp_owui_plugin_key 32
secret mcp_oidc_client_secret 32
secret mcp_oidc_cookie_secret 16
secret mcp_kc_admin_client_secret 32
secret desk_oidc_client_secret 32
secret desk_oidc_cookie_secret 16
secret owui_oidc_client_secret 32
secret owui_oauth_session_key 32
secret keycloak_db_password 32
secret keycloak_admin_password 24

# The services read these as non-root users.
chmod 0644 "$SECRETS"/control_api_key "$SECRETS"/mcp_* "$SECRETS"/desk_* "$SECRETS"/keycloak_db_password

if [ -s "$SECRETS/keycloak.env" ]; then
  echo "keep     secrets/keycloak.env"
else
  {
    echo "KC_BOOTSTRAP_ADMIN_USERNAME=admin"
    echo "KC_BOOTSTRAP_ADMIN_PASSWORD=$(cat "$SECRETS/keycloak_admin_password")"
    echo "KC_DB_PASSWORD=$(cat "$SECRETS/keycloak_db_password")"
  } >"$SECRETS/keycloak.env"
  echo "created  secrets/keycloak.env"
fi

# The realm import only runs while the realm does not exist yet, so later
# renders do not touch a running Keycloak.
# Values reach Python through the environment and argv, never through the
# program text, so a quote in a value cannot change the code. They are
# JSON-escaped before they go into the template.
WEBUI_URL="$WEBUI_URL" DESKTOP_PUBLIC_URL="$DESKTOP_PUBLIC_URL" RENDER_SECRETS_DIR="$SECRETS" \
python3 -I - "$DEPLOY/keycloak/realm-termiplus.json.tmpl" "$SECRETS/realm-termiplus.json" <<'PY'
import json, os, sys
src, dst = sys.argv[1], sys.argv[2]
secrets = os.environ["RENDER_SECRETS_DIR"]
def secret(name):
    with open(os.path.join(secrets, name)) as f:
        return f.read()
values = {
    "__WEBUI_URL__": os.environ["WEBUI_URL"],
    "__DESKTOP_PUBLIC_URL__": os.environ["DESKTOP_PUBLIC_URL"],
    "__OWUI_CLIENT_SECRET__": secret("owui_oidc_client_secret"),
    "__MCP_CLIENT_SECRET__": secret("mcp_oidc_client_secret"),
    "__MCP_ADMIN_CLIENT_SECRET__": secret("mcp_kc_admin_client_secret"),
    "__DESK_CLIENT_SECRET__": secret("desk_oidc_client_secret"),
}
with open(src) as f:
    text = f.read()
for k, v in values.items():
    text = text.replace(k, json.dumps(v)[1:-1])
json.loads(text)  # must still be valid JSON
with open(dst, "w") as f:
    f.write(text)
PY
chmod 0644 "$SECRETS/realm-termiplus.json" # read by Keycloak (uid 1000)
echo "rendered secrets/realm-termiplus.json"

if [ ! -d "$DEPLOY/mcp-data" ]; then
  mkdir -p "$DEPLOY/mcp-data"
  echo "created  mcp-data/ - make it writable for the MCP server:"
  echo "           sudo chown -R 65534:65534 $DEPLOY/mcp-data"
fi
# Home snapshots and departed-user archives (BACKUP_DIR of the gateway). Owner
# only: the archives hold users' files.
if [ ! -d "$DEPLOY/backups" ]; then
  mkdir -p "$DEPLOY/backups"
  chmod 0700 "$DEPLOY/backups"
  echo "created  backups/ - make it writable for the gateway:"
  echo "           sudo chown -R 65534:65534 $DEPLOY/backups"
fi
# The MCP server refuses to start without an entitlements file (MCP_AUTH=proxy).
# Start closed: no workspace for anyone until an admin grants them in the
# console (Admin -> Entitlements).
if [ ! -e "$DEPLOY/mcp-data/entitlements.json" ]; then
  if printf '{\n  "default": "deny",\n  "workspaces": {}\n}\n' >"$DEPLOY/mcp-data/entitlements.json" 2>/dev/null; then
    echo "created  mcp-data/entitlements.json (deny all; grant workspaces in the console)"
  else
    echo "cannot write mcp-data/entitlements.json; create it from deploy/entitlements.example.json"
  fi
fi

ISSUER="$KEYCLOAK_PUBLIC_URL/realms/termiplus"
ENVFILE="$DEPLOY/.env"
if [ -e "$ENVFILE" ] && ! grep -q '^# written by setup-alpha.sh' "$ENVFILE"; then
  echo "deploy/.env exists and was not written by this script; add these yourself:"
  ENVFILE=/dev/stdout
fi
# Compose needs the group of the Docker socket. An existing value stays.
GID=""
if [ -z "$(env_value DOCKER_GID)" ]; then
  GID="$(stat -L -c %g /var/run/docker.sock 2>/dev/null || true)"
  [ -n "$GID" ] || echo "no /var/run/docker.sock here: set DOCKER_GID in deploy/.env to the group id of the Docker socket"
fi
# Keys this run writes. A key the script does not write this time (version or
# secrets directory unset) is not managed, so an existing line survives.
MANAGED=" MCP_OIDC_ISSUER_URL KEYCLOAK_PUBLIC_URL DESKTOP_PUBLIC_URL"
[ -z "$VERSION" ] || MANAGED="$MANAGED TERMIPLUS_VERSION"
[ -z "$SECRETS_SET" ] || MANAGED="$MANAGED TERMIPLUS_SECRETS_DIR"
[ -z "$GID" ] || MANAGED="$MANAGED DOCKER_GID"
MANAGED="$MANAGED "
write_env() {
  echo "# written by setup-alpha.sh"
  echo "# all settings with their defaults: .env.example"
  echo "MCP_OIDC_ISSUER_URL=$ISSUER"
  echo "KEYCLOAK_PUBLIC_URL=$KEYCLOAK_PUBLIC_URL"
  echo "DESKTOP_PUBLIC_URL=$DESKTOP_PUBLIC_URL"
  [ -z "$VERSION" ] || echo "TERMIPLUS_VERSION=$VERSION"
  [ -z "$SECRETS_SET" ] || echo "TERMIPLUS_SECRETS_DIR=$SECRETS"
  [ -z "$GID" ] || echo "DOCKER_GID=$GID"
  # Keep what an admin added: every line except the header and managed keys.
  if [ -f "$DEPLOY/.env" ] && [ "$ENVFILE" != /dev/stdout ]; then
    awk -v managed="$MANAGED" '
      $0 == "# written by setup-alpha.sh" { next }
      $0 == "# all settings with their defaults: .env.example" { next }
      /^[A-Za-z_][A-Za-z0-9_]*=/ {
        key = $0; sub(/=.*/, "", key)
        if (index(managed, " " key " ")) next
      }
      { print }
    ' "$DEPLOY/.env"
  fi
}
if [ "$ENVFILE" = /dev/stdout ]; then
  write_env
else
  # Temp file in deploy/, then rename: a failure leaves the old file intact.
  ENVTMP="$(mktemp "$DEPLOY/.env.XXXXXX")"
  trap 'rm -f "$ENVTMP"' EXIT
  write_env >"$ENVTMP"
  mv -f "$ENVTMP" "$ENVFILE"
  trap - EXIT
fi
[ "$ENVFILE" = /dev/stdout ] || echo "wrote    deploy/.env"

KC_ADMIN_URL="http://127.0.0.1:$(p="$(env_value KEYCLOAK_PORT)"; echo "${p:-8180}")"
cat <<EOF

Next steps (details: docs/deploy-alpha.md)
==========
1. TLS reverse proxy: $KEYCLOAK_PUBLIC_URL -> ${KC_ADMIN_URL#http://} (Keycloak),
   $DESKTOP_PUBLIC_URL -> 127.0.0.1:4181 (desk-auth, console).
   Publish only /realms/termiplus/ and /resources/ of Keycloak. Answer 404 for
   the rest, also for /admin and /realms/master.
   Open WebUI and the oauth2-proxies (mcp-oidc, desk-auth) must reach $ISSUER under that same URL.
2. Create the Docker network that Open WebUI shares, if it does not exist yet
   (another name: OWUI_NETWORK in deploy/.env):
     docker network create owui
3. Set TERMINAL_IMAGE in deploy/.env to the complete desktop image. Then pull
   that image. "docker compose pull" does not pull it:
     docker pull <the value of TERMINAL_IMAGE>
4. Install the host firewall before the first start:
     sudo deploy/install-firewall.sh
5. Start, in deploy/ (the mcp-users overlay enables human administration of
   group membership):
     docker compose -f docker-compose.yml -f docker-compose.mcp.yml \\
       -f docker-compose.desktop.yml -f docker-compose.keycloak.yml \\
       -f docker-compose.mcp-users.yml up -d
     sudo systemctl restart termiplus-firewall.service
6. Protect the administration of Keycloak. The first command asks for the
   password in $SECRETS/keycloak_admin_password.
   The second one limits password guesses in the master realm and moves its
   sign-in to the internal URL. Without it, the admin console cannot sign you
   in, because step 1 blocks /realms/master:
     docker exec -it termiplus-keycloak-1 /opt/keycloak/bin/kcadm.sh config credentials \\
       --server http://localhost:8080 --realm master --user admin
     docker exec termiplus-keycloak-1 /opt/keycloak/bin/kcadm.sh update realms/master \\
       -s bruteForceProtected=true -s attributes.frontendUrl=$KC_ADMIN_URL
7. Keycloak admin console: $KC_ADMIN_URL/admin on this host (from another
   machine through an SSH tunnel to the same port), user admin. In the realm
   "termiplus", create users and put them into termiplus-persist /
   termiplus-admin as needed. Every user needs an e-mail address with
   "Email verified" switched on. Check the address first. Without it, the
   console refuses the sign-in with "403 Forbidden".
8. Open WebUI environment (then restart it).
   offline_access keeps the termiplus tool working while Open WebUI's own
   login lasts; without it the token Open WebUI forwards ends with Keycloak's
   browser session (30 min idle) and the tool asks users to sign in again:
     OAUTH_CLIENT_ID=owui
     OAUTH_CLIENT_SECRET=<$SECRETS/owui_oidc_client_secret>
     OPENID_PROVIDER_URL=$ISSUER/.well-known/openid-configuration
     OAUTH_PROVIDER_NAME=Keycloak
     OAUTH_SCOPES=openid email profile offline_access
     ENABLE_OAUTH_SIGNUP=true
     OAUTH_SESSION_TOKEN_ENCRYPTION_KEY=<$SECRETS/owui_oauth_session_key>
     OAUTH_CODE_CHALLENGE_METHOD=S256
     AIOHTTP_CLIENT_TIMEOUT_TOOL_SERVER_DATA=60
   OAUTH_CODE_CHALLENGE_METHOD=S256 is required: the owui client demands PKCE
   S256, and without it sign-in fails with "Missing parameter:
   code_challenge_method". The timeout is in seconds: Open WebUI's default of
   10 can expire while a workspace starts cold.
   Does Open WebUI already have local accounts? Do not merge them by e-mail
   without the checks in docs/deploy-alpha.md, "Move existing accounts to
   single sign-on". A merge gives the account to whoever has its address.
9. Open WebUI tool (integrations/openwebui/termiplus_workspaces.py), valves:
     mcp_url    = http://mcp-auth:4180/
     plugin_key = <$SECRETS/mcp_owui_plugin_key>
     ui_url     = $DESKTOP_PUBLIC_URL/ui/
EOF
