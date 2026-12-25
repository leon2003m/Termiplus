#!/usr/bin/env bash
# Checks that deploy/live-update.sh asks the sign-in proxies and does not report
# success when they answer wrongly. Uses stubs for docker and curl.
# shellcheck disable=SC2034,SC2317,SC2329 # variables and stubs are used by the loaded function
set -uo pipefail
# shellcheck source=test/deploy/live_update_lib.sh
. "$(dirname "$0")/live_update_lib.sh"

update
check "healthy sign-in path: deployed ($RC)" [ "$RC" = 0 ]
check "mcp-auth is asked at its container address" grep -qx 'curl http://10.9.0.2:4180/' "$W/calls"
check "desk-auth is asked at its container address" grep -qx 'curl http://10.9.0.2:4180/ui/' "$W/calls"

for code in 401 403; do
  update DESK_CODE="$code"
  check "desk-auth $code is accepted" [ "$RC" = 0 ]
done

# A break that the update brings: rolled back.
for code in 200 502; do
  update BROKEN_AT="$NEW" BROKEN_CODE="$code"
  check "answer $code after the update: rolled back ($RC)" [ "$RC" = 1 ]
  check "answer $code: mcp-auth is named" said "mcp-auth answered '$code' without sign-in, expected 401"
  check "answer $code: previous commit is back" head_is "$OLD"
done

update DESK_CODE=200
check "desk-auth 200: still unhealthy after the rollback ($RC)" [ "$RC" = 2 ]
check "desk-auth 200 is named" said "desk-auth answered '200'"
update DESK_CODE=500
check "desk-auth 500 fails" [ "$RC" = 2 ]
update MCP_CODE=302
check "mcp-auth 302 fails" [ "$RC" = 2 ]
update MCP_CODE=000
check "no answer fails" said "mcp-auth answered '000'"
update STOPPED=mcp-auth
check "mcp-auth without a container fails" said "mcp-auth has no running container"
check "mcp-auth without a container: not deployed" [ "$RC" = 2 ]

update SERVICES="gateway mcp" MCP_CODE=500 DESK_CODE=500
check "without the services nothing is asked ($RC)" [ "$RC" = 0 ]
check "without the services no curl" [ "$(grep -c '^curl' "$W/calls")" = 0 ]

update AUTH_PROBE=0 MCP_CODE=500 DESK_CODE=500
check "AUTH_PROBE=0 skips the check ($RC)" [ "$RC" = 0 ]
check "AUTH_PROBE=0: no curl" [ "$(grep -c '^curl' "$W/calls")" = 0 ]

update AUTH_PROBE=yes
check "a bad AUTH_PROBE value is refused" [ "$RC" = 64 ]

# Without curl the update stops before any change.
eval "$(awk '/^check_auth_tools\(\) \{/ {p=1} p {print} p && /^}/ {exit}' "$ROOT/deploy/live-update.sh")"
log() { echo "$*"; }
command() { return 1; }
docker() { echo "$SERVICES"; }
DRY=0 AUTH_PROBE=1 COMPOSE_FILES=c.yml PROJECT=p PROJECT_DIR=.
SERVICES=mcp-auth
OUT="$(check_auth_tools)"; RC=$?
check "no curl with mcp-auth: refused" [ "$RC" = 1 ]
check "no curl: the reason is logged" said "curl is needed"
SERVICES=gateway
check "no curl without sign-in proxies: allowed" check_auth_tools

exit "$FAILED"
