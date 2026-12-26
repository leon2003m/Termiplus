#!/usr/bin/env bash
# Checks that deploy/live-update.sh deploys and restores the right images: it
# compares the image IDs of the services, keeps the images that ran before,
# builds the desktop with the local package lock, and runs once at a time.
# shellcheck disable=SC2317,SC2329 # helpers are called through check
set -uo pipefail
# shellcheck source=test/deploy/live_update_lib.sh
. "$(dirname "$0")/live_update_lib.sh"

runs() { [ "$(cat "$W/run/$1" 2>/dev/null)" = "$2" ]; }
tag_is() { [ "$(cat "$W/tags/r_termiplus-$1:t")" = "$2" ]; }

update
check "good update ($RC)" [ "$RC" = 0 ]
check "good update: the gateway runs the new image" runs gateway sha256:new-gateway

# --- the image that runs is restored, not the one that the tag names
reset
echo sha256:moved >"$W/tags/r_termiplus-gateway:t"
OUT="$(live_update BROKEN_AT="$NEW" BROKEN_CODE=500)"; RC=$?
check "moved tag: rolled back ($RC)" [ "$RC" = 1 ]
check "moved tag: the image that ran before is back" runs gateway sha256:old-gateway
check "moved tag: the tag names it again" tag_is gateway sha256:old-gateway
check "images without a service are restored from their tag" tag_is desktop sha256:old-desktop

reset
echo sha256:old-dns-forwarder >"$W/run/dns-forwarder"
echo sha256:moved >"$W/tags/r_termiplus-dns-forwarder:t"
OUT="$(live_update SERVICES="gateway dns-forwarder")"; RC=$?
check "moved tag of an image that is not rebuilt: deployed ($RC)" [ "$RC" = 0 ]
check "moved tag of an image that is not rebuilt: it keeps running" runs dns-forwarder sha256:old-dns-forwarder

# --- wrong or missing services after the update and after the rollback
update WRONG_UP="mcp $NEW"
check "wrong image after the update: rolled back ($RC)" [ "$RC" = 1 ]
check "wrong image after the update: named" said "service mcp runs image 'sha256:wrong', expected 'sha256:new-mcp'"
update BROKEN_AT="$NEW" BROKEN_CODE=500 WRONG_UP="gateway $OLD"
check "wrong image after the rollback: not healthy ($RC)" [ "$RC" = 2 ]
check "wrong image after the rollback: named" said "service gateway runs image 'sha256:wrong', expected 'sha256:old-gateway'"
update NO_START=mcp
check "missing service: not healthy ($RC)" [ "$RC" = 2 ]
check "missing service: named" said "service mcp has no container"

# --- two images for one tag cannot be restored
reset
echo sha256:other >"$W/run/mcp-copy"
cp "$W/stub/docker" "$W/docker.keep"
# shellcheck disable=SC2016 # literal text of the stub
sed -i 's/gateway|sockproxy|mcp|dns-forwarder) echo "r\/termiplus-$1:t"/gateway|sockproxy|mcp) echo "r\/termiplus-$1:t" ;; mcp-copy) echo "r\/termiplus-mcp:t"/' "$W/stub/docker"
OUT="$(live_update SERVICES="gateway mcp mcp-copy")"; RC=$?
cp "$W/docker.keep" "$W/stub/docker"
check "two images for one tag: refused ($RC)" [ "$RC" = 64 ]
check "two images for one tag: the reason is logged" said "two different termiplus-mcp images"
check "two images for one tag: nothing changed" untouched

# --- the desktop is built with the local package lock
IN="$LIVE/deploy/workspace-packages.in"
LOCK="$LIVE/deploy/workspace-packages.lock"
desktop_build() { grep '^docker build .*-t r/termiplus-desktop:t' "$W/calls"; }
update
check "no local lock: the shipped lock is used" said "using shipped lock"
check "no local lock: no build context" [ "$(desktop_build | grep -c workspace-lock=)" = 0 ]
echo "polars==1.9.0" >"$IN"
printf 'polars==1.9.0 \\\n    --hash=sha256:00\n' >"$LOCK"
touch -d '1 hour ago' "$IN"
update DRY_RUN=1
check "local lock: deployed ($RC)" [ "$RC" = 0 ]
check "local lock: the desktop build gets it" grep -q -- '--build-context workspace-lock=' <<<"$(desktop_build)"
check "local lock: based on the new terminal image" grep -q 'BASE=r/termiplus-terminal:t' <<<"$(desktop_build)"
touch -d '2 hours ago' "$LOCK"
update
check "stale lock: not deployed ($RC)" [ "$RC" = 1 ]
check "stale lock: the reason is logged" said "run make lock-python"
check "stale lock: the old image is still in use" runs gateway sha256:old-gateway
rm -f "$LOCK"
update
check "missing lock: not deployed ($RC)" [ "$RC" = 1 ]
check "missing lock: the reason is logged" said "run make lock-python"
rm -f "$IN"

# --- one update at a time
mkdir -p "$W/work/deploy"
cp "$ROOT/deploy/live-update.sh" "$W/work/deploy/" # a scheduled run uses its own checkout
reset
: >"$W/hold"
live_update HOLD="$W/hold" >"$W/first.log" &
first=$!
for _ in $(seq 100); do [ ! -e "$W/hold.started" ] || break; sleep 0.1; done
check "overlap: the first update is in its build" [ -e "$W/hold.started" ]
cp "$W/calls" "$W/calls.before"
for copy in "$ROOT/deploy/live-update.sh" "$W/work/deploy/live-update.sh"; do
  OUT="$(LIVE_UPDATE="$copy" live_update)"; RC=$?
  check "overlap: a second update is refused ($RC)" [ "$RC" = 64 ]
  check "overlap: the reason is logged" said "another update of $LIVE runs"
done
check "overlap: the second update did not touch docker" cmp -s "$W/calls" "$W/calls.before"
rm -f "$W/hold"
wait "$first"; RC=$?
OUT="$(cat "$W/first.log")"
check "overlap: the first update ends well ($RC)" [ "$RC" = 0 ]
OUT="$(live_update)"; RC=$?
check "after the first update the next one runs ($RC)" [ "$RC" = 0 ]

# Same second, different runs: no shared backup directory and no shared tags.
printf '#!/bin/sh\necho 20300101-000000\n' >"$W/stub/date"
chmod +x "$W/stub/date"
reset
live_update >/dev/null
live_update >/dev/null
check "same second: two backup directories" [ "$(find "$W/backups" -mindepth 1 -maxdepth 1 -name '20300101-000000-*' | wc -l)" = 2 ]
check "same second: two :pre tags" [ "$(find "$W/tags" -name 'r_termiplus-gateway:pre-20300101-000000-*' | wc -l)" = 2 ]

exit "$FAILED"
