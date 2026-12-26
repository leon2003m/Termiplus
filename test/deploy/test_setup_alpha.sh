#!/usr/bin/env bash
# Checks deploy/setup-alpha.sh: the settings that it keeps in deploy/.env, the
# secrets that it creates, and the steps that it prints.
# Needs no docker (a stub stands in). Works on a copy of deploy/.
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
W="$(mktemp -d)"
trap 'rm -rf "$W"' EXIT
FAILED=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1"; FAILED=1; }
# has_line LINE NAME: deploy/.env must hold LINE.
has_line() { if grep -qx "$1" "$W/deploy/.env"; then pass "$2"; else fail "$2"; fi; }

fresh() {
  rm -rf "$W/deploy"
  cp -r "$ROOT/deploy" "$W/deploy"
  rm -rf "$W/deploy/secrets" "$W/deploy/.env" "$W/deploy/mcp-data" "$W/deploy/backups"
}
STUB="$W/stub"
mkdir -p "$STUB"
# stub_docker VERSION [NCPU]: fake "docker version" and "docker info"; an empty
# VERSION makes "version" fail.
# shellcheck disable=SC2016 # the stub expands $1, not this script
stub_docker() {
  printf '#!/bin/sh\nif [ "$1" = info ]; then echo "%s"; exit; fi\n[ -n "%s" ] || exit 1\nprintf "%%s\\n" "%s"\n' "${2-4}" "$1" "$1" >"$STUB/docker"
  chmod +x "$STUB/docker"
}
stub_docker 27.0.1
# The group of the Docker socket; an empty STAT_GID means that there is none.
# shellcheck disable=SC2016 # the stub expands these, not this script
printf '#!/bin/sh\ncase "$*" in *docker.sock*) [ -n "$STAT_GID" ] && echo "$STAT_GID" ;; *) exec env PATH=/usr/bin:/bin stat "$@" ;; esac\n' >"$STUB/stat"
chmod +x "$STUB/stat"
export STAT_GID=973
run() {
  env -u TERMIPLUS_SECRETS_DIR -u TERMIPLUS_VERSION \
    WEBUI_URL=https://chat.test KEYCLOAK_PUBLIC_URL=https://sso.test DESKTOP_PUBLIC_URL=https://desk.test \
    PATH="$STUB:$PATH" "$@" "$W/deploy/setup-alpha.sh" 2>&1
}

fresh
if out="$(run)"; then fail "stops without a version (succeeded)"; else
  if grep -q "set TERMIPLUS_VERSION" <<<"$out"; then pass "stops without a version"; else fail "stops without a version ($out)"; fi
fi
if [ ! -e "$W/deploy/.env" ]; then pass "writes no .env without a version"; else fail "writes no .env without a version"; fi

fresh
run TERMIPLUS_VERSION=1.2.0 >/dev/null || fail "run with version"
has_line 'TERMIPLUS_VERSION=1.2.0' "writes the version from the environment"

run >/dev/null || fail "re-run without version"
has_line 'TERMIPLUS_VERSION=1.2.0' "re-run keeps the version"

run TERMIPLUS_VERSION=1.3.0 >/dev/null || fail "re-run with new version"
has_line 'TERMIPLUS_VERSION=1.3.0' "environment overrides the old version"

if out="$(run 'TERMIPLUS_VERSION=1.2 0')"; then fail "rejects a bad version"; else
  if grep -q "plain release tag" <<<"$out"; then pass "rejects a bad version"; else fail "rejects a bad version ($out)"; fi
fi

# Admin keys, comments and the secrets directory survive a re-run.
fresh
SD="$W/mysecrets"
run TERMIPLUS_VERSION=1.2.0 TERMIPLUS_SECRETS_DIR="$SD" >/dev/null || fail "run with secrets dir"
{ echo "# my note"; echo "TERMINAL_IMAGE=ghcr.io/example/desktop:1.2.0"; } >>"$W/deploy/.env"
run TERMIPLUS_VERSION=1.3.0 >/dev/null || fail "re-run keeps admin keys"
has_line 'TERMINAL_IMAGE=ghcr.io/example/desktop:1.2.0' "re-run keeps an admin key"
has_line '# my note' "re-run keeps an admin comment"
has_line "TERMIPLUS_SECRETS_DIR=$SD" "re-run keeps TERMIPLUS_SECRETS_DIR from the file"
has_line 'TERMIPLUS_VERSION=1.3.0' "re-run updates a managed key"
for k in TERMIPLUS_VERSION TERMIPLUS_SECRETS_DIR MCP_OIDC_ISSUER_URL KEYCLOAK_PUBLIC_URL DESKTOP_PUBLIC_URL; do
  if [ "$(grep -c "^$k=" "$W/deploy/.env")" = 1 ]; then pass "$k appears once"; else fail "$k appears once"; fi
done
if [ "$(head -n1 "$W/deploy/.env")" = "# written by setup-alpha.sh" ]; then pass "header stays first"; else fail "header stays first"; fi
if ! ls "$W"/deploy/.env.?????? >/dev/null 2>&1; then pass "leaves no temp file"; else fail "leaves no temp file"; fi

# A quote in a URL cannot break the realm render or inject code.
fresh
if run TERMIPLUS_VERSION=1.2.0 'WEBUI_URL=https://chat.test/a"b' >/dev/null &&
  python3 -I -c 'import json,sys; t=open(sys.argv[1]).read(); json.loads(t); sys.exit(0 if "https://chat.test/a\\\"b" in t else 1)' "$W/deploy/secrets/realm-termiplus.json"; then
  pass "quote in a URL stays data"
else fail "quote in a URL stays data"; fi

# Docker Engine older than 26.0 leaks DNS from internal networks: refuse.
fresh
for v in 25.0.5 20.10.24 unknown v26.0.0 26 ""; do
  stub_docker "$v"
  if out="$(run TERMIPLUS_VERSION=1.3.0)"; then fail "refuses docker '$v' (succeeded)"; else
    if grep -q "Docker Engine 26.0 or newer" <<<"$out"; then pass "refuses docker '$v'"; else fail "refuses docker '$v' ($out)"; fi
  fi
  if [ ! -e "$W/deploy/.env" ]; then pass "docker '$v' writes no .env"; else fail "docker '$v' writes no .env"; fi
done
for v in 26.0.0 26.1.3 27.3.1 28.0.0-rc.1; do
  stub_docker "$v"
  if run TERMIPLUS_VERSION=1.3.0 >/dev/null; then pass "accepts docker $v"; else fail "accepts docker $v"; fi
done

# A policy with more CPUs than the Docker host has: stop before any change.
for n in 2 ""; do
  fresh
  stub_docker 27.0.1 "$n"
  want='"cpus" of policy.*policies.json'
  [ -n "$n" ] || want="cannot read the CPU count"
  if out="$(run TERMIPLUS_VERSION=1.3.0)"; then fail "refuses NCPU '$n' (succeeded)"; else
    if grep -q "$want" <<<"$out"; then pass "refuses NCPU '$n'"; else fail "refuses NCPU '$n' ($out)"; fi
  fi
  if [ ! -e "$W/deploy/.env" ] && [ ! -e "$W/deploy/secrets" ] && [ ! -e "$W/deploy/mcp-data" ]; then
    pass "NCPU '$n' changes nothing"
  else fail "NCPU '$n' changes nothing"; fi
done

# A policy without a positive number as "cpus": stop before any change.
stub_docker 27.0.1
for bad in '{}' '{"cpus":0}' '{"cpus":true}' '{"cpus":"1"}'; do
  fresh
  printf '{"desk":%s}\n' "$bad" >"$W/deploy/policies.json"
  if out="$(run TERMIPLUS_VERSION=1.3.0)"; then fail "refuses policy $bad (succeeded)"; else
    if grep -q '"cpus" of policy "desk" .*must be a positive number' <<<"$out"; then pass "refuses policy $bad"; else fail "refuses policy $bad ($out)"; fi
  fi
  if [ ! -e "$W/deploy/.env" ] && [ ! -e "$W/deploy/secrets" ] && [ ! -e "$W/deploy/mcp-data" ]; then
    pass "policy $bad changes nothing"
  else fail "policy $bad changes nothing"; fi
done

# --- Base secrets, DOCKER_GID and the move of the secrets directory ----------
stub_docker 27.0.1
fresh
out="$(run TERMIPLUS_VERSION=1.3.0)" || fail "fresh run"
for s in proxy_token gateway_api_key key_secret; do
  if grep -qxE '[0-9a-f]{64}' "$W/deploy/secrets/$s"; then pass "creates $s"; else fail "creates $s"; fi
  if [ "$(stat -c %a "$W/deploy/secrets/$s" 2>/dev/null)" = 644 ]; then pass "$s is readable for the services"; else fail "$s is readable for the services"; fi
done
has_line 'DOCKER_GID=973' "writes the missing DOCKER_GID"
if grep -q "chown -R 65534:65534 .*/mcp-data" <<<"$out" && grep -q "chown -R 65534:65534 .*/backups" <<<"$out"; then
  pass "prints the recursive ownership change"
else fail "prints the recursive ownership change"; fi

sums() { (cd "$1" && sha256sum proxy_token gateway_api_key key_secret 2>&1); }
before="$(sums "$W/deploy/secrets")"
chmod 0640 "$W/deploy/secrets/key_secret"
sed -i 's/^DOCKER_GID=.*/DOCKER_GID=42/' "$W/deploy/.env"
run >/dev/null || fail "re-run"
if [ "$(sums "$W/deploy/secrets")" = "$before" ]; then pass "re-run keeps the base secrets"; else fail "re-run keeps the base secrets"; fi
if [ "$(stat -c %a "$W/deploy/secrets/key_secret")" = 640 ]; then pass "re-run keeps the mode of an existing secret"; else fail "re-run keeps the mode of an existing secret"; fi
has_line 'DOCKER_GID=42' "re-run keeps DOCKER_GID"
if [ "$(grep -c '^DOCKER_GID=' "$W/deploy/.env")" = 1 ]; then pass "DOCKER_GID appears once"; else fail "DOCKER_GID appears once"; fi

fresh
if out="$(STAT_GID='' run TERMIPLUS_VERSION=1.3.0)" && ! grep -q '^DOCKER_GID=' "$W/deploy/.env" && grep -q "set DOCKER_GID" <<<"$out"; then
  pass "without a Docker socket: asks for DOCKER_GID"
else fail "without a Docker socket: asks for DOCKER_GID"; fi

# A deployment whose key_secret lies in another directory: a new key would no
# longer match it. Stop before any change.
# moved NAME NEW_DIR: a run with NEW_DIR must stop and change nothing.
moved() {
  local env_before
  env_before="$(cat "$W/deploy/.env" 2>/dev/null)"
  if out="$(run TERMIPLUS_VERSION=1.3.0 TERMIPLUS_SECRETS_DIR="$2")"; then fail "$1 (succeeded)"; else
    if grep -q "key_secret" <<<"$out"; then pass "$1"; else fail "$1 ($out)"; fi
  fi
  if [ ! -e "$2" ] && [ "$(cat "$W/deploy/.env" 2>/dev/null)" = "$env_before" ]; then pass "$1: changes nothing"; else fail "$1: changes nothing"; fi
}
fresh
mkdir "$W/deploy/secrets"
echo old >"$W/deploy/secrets/key_secret"
moved "stops when only deploy/secrets has key_secret" "$W/new1"

fresh
run TERMIPLUS_VERSION=1.3.0 TERMIPLUS_SECRETS_DIR="$W/old2" >/dev/null || fail "run with the old directory"
moved "stops when the previously configured directory has key_secret" "$W/new2"
mkdir "$W/new2"
cp -a "$W/old2/." "$W/new2/"
before="$(sums "$W/old2")"
if run TERMIPLUS_SECRETS_DIR="$W/new2" >/dev/null && [ "$(sums "$W/new2")" = "$before" ]; then
  pass "after a copy of the secrets, the move works and keeps them"
else fail "after a copy of the secrets, the move works and keeps them"; fi
has_line "TERMIPLUS_SECRETS_DIR=$W/new2" "the move updates TERMIPLUS_SECRETS_DIR"

fresh
mkdir "$W/deploy/keys"
echo old >"$W/deploy/keys/key_secret"
echo 'TERMIPLUS_SECRETS_DIR=./keys' >"$W/deploy/.env"
moved "a relative directory in deploy/.env counts from deploy/" "$W/new3"

# --- Printed steps ------------------------------------------------------------
fresh
out="$(run TERMIPLUS_VERSION=1.3.0)" || fail "run for the printed steps"
# says NAME PATTERN
says() { if grep -qE -- "$2" <<<"$out"; then pass "$1"; else fail "$1"; fi; }
if grep -q "OAUTH_MERGE_ACCOUNTS_BY_EMAIL=true" <<<"$out"; then fail "does not tell to merge accounts by e-mail"; else pass "does not tell to merge accounts by e-mail"; fi
says "names the verified e-mail requirement" "Email verified"
says "names the network" "docker network create owui"
says "names the pull of the workspace image" "docker pull"
says "gives the internal administration URL" "http://127\.0\.0\.1:8180/admin"
if grep -q "https://sso.test/admin" <<<"$out"; then fail "does not send admins to the public URL"; else pass "does not send admins to the public URL"; fi
says "protects the master realm" "bruteForceProtected=true"
fw="$(grep -n "sudo deploy/install-firewall.sh" <<<"$out" | head -n1 | cut -d: -f1)"
up="$(grep -n "up -d" <<<"$out" | head -n1 | cut -d: -f1)"
if [ -n "$fw" ] && [ -n "$up" ] && [ "$fw" -lt "$up" ]; then pass "installs the firewall before the first start"; else fail "installs the firewall before the first start"; fi

exit "$FAILED"
