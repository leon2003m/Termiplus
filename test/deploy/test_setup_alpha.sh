#!/usr/bin/env bash
# Checks that deploy/setup-alpha.sh keeps TERMIPLUS_VERSION in deploy/.env.
# Needs no docker. Works on a copy of deploy/.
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
run() {
  env -u TERMIPLUS_SECRETS_DIR -u TERMIPLUS_VERSION \
    WEBUI_URL=https://chat.test KEYCLOAK_PUBLIC_URL=https://sso.test DESKTOP_PUBLIC_URL=https://desk.test \
    "$@" "$W/deploy/setup-alpha.sh" 2>&1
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

exit "$FAILED"
