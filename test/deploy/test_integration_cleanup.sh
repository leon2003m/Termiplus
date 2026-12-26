#!/usr/bin/env bash
# The integration scripts may delete only what their own run created
# (test/integration/owned.sh). Runs the real scripts against a stub docker, so
# it needs no docker, no root and no network.
# shellcheck disable=SC2034 # OWN_DIR and PROJECT are read by owned.sh
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
IT="$ROOT/test/integration"
W="$(mktemp -d)"
trap 'rm -rf "$W"' EXIT
FAILED=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1"; FAILED=1; sed 's/^/     /' "$W/out" 2>/dev/null | tail -15; }
is() { if [ "$2" = "$3" ]; then pass "$1"; else fail "$1: got [$2], want [$3]"; fi; }

mkdir "$W/bin"
ln -s "$ROOT/test/deploy/docker_stub.py" "$W/bin/docker"
printf '#!/bin/sh\necho 0\n' >"$W/bin/id"
for c in sleep ip sudo chown; do printf '#!/bin/sh\nexit 0\n' >"$W/bin/$c"; done
chmod +x "$W"/bin/*
export DOCKER_STUB="$W/stub"

# db ID NETWORKS CONTAINERS VOLUMES: the stub database. NETWORKS "id:name:project",
# CONTAINERS "id:network-id:volume", VOLUMES "name".
db() {
  python3 - "$@" <<'PY'
import json, sys
nets = {i: {"name": n, "project": p} for i, n, p in (x.split(":") for x in sys.argv[2].split())}
ctrs = {i: {"nets": [n], "vols": [v]} for i, n, v in (x.split(":") for x in sys.argv[3].split())}
print(json.dumps({"id": sys.argv[1], "networks": nets, "containers": ctrs,
                  "volumes": {v: {} for v in sys.argv[4].split()}}))
PY
}
reset() { rm -rf "$DOCKER_STUB" "$W/state"; mkdir -p "$DOCKER_STUB" "$W/state"; db d1 "" "" "" >"$DOCKER_STUB/db.json"; }
left() { # what the stub still has: containers, volumes and networks
  python3 -c '
import json, sys
d = json.load(open(sys.argv[1]))
print(" ".join(sorted(d["containers"])), "|", " ".join(sorted(d["volumes"])), "|", " ".join(sorted(d["networks"])))' "$DOCKER_STUB/db.json"
}
script() { # script [arguments]: exit status in RC, output in $W/out
  RC=0
  PATH="$W/bin:$PATH" RUNTIME=runsc BUILD=1 OWUI_E2E_STATE="$W/state" OWUI_E2E_ARTIFACTS="$W/art" \
    timeout 120 bash "$@" >"$W/out" 2>&1 </dev/null || RC=$?
}

# An existing deployment: container live on network n9 with home-live.
LIVE="n9:ot-sandbox:termiplus"
for s in run.sh:termiplus-it alpha-e2e.sh:termiplus-a2e validate.sh:termiplus-val owui-browser/run.sh:termiplus-owui; do
  name="${s%%:*}" project="${s#*:}"

  # Docker answers the inventory with errors, then works again.
  reset
  db d1 "$LIVE" live:n9:home-live home-live >"$DOCKER_STUB/db.json"
  cp "$DOCKER_STUB/db.json" "$DOCKER_STUB/on-build.json"
  # run.sh stops at its first failed call, the others read three before they decide.
  if [ "$name" = run.sh ]; then echo 1; else echo 3; fi >"$DOCKER_STUB/fail"
  script "$IT/$name"
  is "$name: a failed inventory removes nothing" "$(left)" "live | home-live | n9"
  if [ "$RC" != 0 ]; then pass "$name: a failed inventory is fatal"; else fail "$name: a failed inventory is fatal"; fi

  reset
  db d1 "$LIVE" live:n9:home-live home-live >"$DOCKER_STUB/db.json"
  cp "$DOCKER_STUB/db.json" "$DOCKER_STUB/on-build.json"
  script "$IT/$name"
  is "$name: refuses next to a deployment" "$RC $(left)" "1 live | home-live | n9"

  # The run creates resources and fails. Meanwhile another deployment appears,
  # with an unmounted home of the same user (alice).
  reset
  nets="n1:ot-sandbox:$project n8:other:other" ctrs="c1:n1:home-alice live:n8:home-live"
  want="home-alice-other home-live"
  vols="home-alice $want"
  if [ "$name" = validate.sh ]; then
    nets="$nets n2:ot-offline:$project" ctrs="$ctrs c2:n2:home-offline" vols="$vols home-offline"
  fi
  db d1 "$nets" "$ctrs" "$vols" >"$DOCKER_STUB/on-build.json"
  script "$IT/$name"
  is "$name: cleanup removes the run and nothing else" "$(left)" "live | $want | n8"
  if [ "$RC" != 0 ] && grep -qx 'container live' "$W/out" && grep -qx 'volume home-alice-other' "$W/out"; then
    pass "$name: cleanup reports what it left"
  else fail "$name: cleanup reports what it left"; fi
done

# The state of owui-browser/run.sh lives between its commands.
PROJECT=termiplus-owui
OWN_DIR="$W/state/owned"
# shellcheck source=test/integration/owned.sh
. "$IT/owned.sh"
own() { PATH="$W/bin:$PATH" "$@" 2>>"$W/out"; }
RUN="$IT/owui-browser/run.sh"
MINE="n1:ot-sandbox:termiplus-owui"
up() { # state of a run on daemon d1 with network n1, container c1 and home-alice
  reset
  : >"$W/out"
  own own_init ot-sandbox || fail "own_init on a clean host"
  mkdir -p "$W/state/work/deploy/secrets"
  touch "$W/state/work/deploy/.env"
  db d1 "$MINE" c1:n1:home-alice home-alice >"$DOCKER_STUB/db.json"
  own own_record || fail "own_record"
}

reset
db d1 "$MINE" c1:n1:home-alice home-alice >"$DOCKER_STUB/db.json"
script "$RUN" down
is "down without a state removes nothing" "$RC $(left)" "1 c1 | home-alice | n1"

up
db d1 "n2:ot-sandbox:termiplus-owui" live:n2:home-live home-live >"$DOCKER_STUB/db.json"
script "$RUN" down
is "down with a stale state removes nothing" "$RC $(left)" "1 live | home-live | n2"

up
db d2 "$MINE" c1:n1:home-alice home-alice >"$DOCKER_STUB/db.json"
script "$RUN" down
is "down on another daemon removes nothing" "$RC $(left)" "1 c1 | home-alice | n1"

up
script "$RUN" down
is "down removes the run" "$RC $(left)" "0  |  | "
if [ ! -e "$OWN_DIR" ]; then pass "down removes the state"; else fail "down removes the state"; fi

up # the gateway removed c1 and started c2 with another home
db d1 "$MINE" c2:n1:home-bob "home-alice home-bob" >"$DOCKER_STUB/db.json"
script "$RUN" down
is "down also removes the home of a replaced container" "$RC $(left)" "0  |  | "

up
own own_volume home-fixture
db d1 "$MINE" "" "home-alice home-fixture home-alice-2" >"$DOCKER_STUB/db.json"
script "$RUN" down
is "down removes a recorded fixture, not another unmounted home" "$RC $(left)" "1  | home-alice-2 | "

up
db d1 "$MINE n8:other:other" "c1:n1:home-alice live:n8:home-live" "home-alice home-live" >"$DOCKER_STUB/db.json"
script "$RUN" op stack-restart
is "stack-restart removes only workspaces of the run" "$(left)" "live | home-alice home-live | n1 n8"

up
db d2 "$MINE" c1:n1:home-alice home-alice >"$DOCKER_STUB/db.json"
script "$RUN" op stack-restart
is "stack-restart on another daemon removes nothing" "$RC $(left)" "1 c1 | home-alice | n1"

# timing.sh removes the spec sandbox of the run only. The stub has no gateway to
# restart, so the script ends right after the removal.
TIMING="$IT/owui-browser/timing.sh"
spec() { # db.json with the user label of the spec sandbox on c1 and live
  python3 - "$DOCKER_STUB/db.json" <<'PY'
import json, sys
db = json.load(open(sys.argv[1]))
for c in ("c1", "live"):
    db["containers"][c]["user"] = "termiplus-spec"
json.dump(db, open(sys.argv[1], "w"))
PY
}
timing_db() { # daemon
  db "$1" "$MINE n8:other:other" "c1:n1:home-alice c2:n1:home-bob live:n8:home-live" "home-alice home-bob home-live" >"$DOCKER_STUB/db.json"
  spec
  echo key >"$W/state/work/deploy/secrets/gateway_api_key"
}
up
timing_db d1
script "$TIMING"
is "timing.sh removes only the spec sandbox of the run" "$(left)" "c2 live | home-alice home-bob home-live | n1 n8"

up
timing_db d2
script "$TIMING"
is "timing.sh on another daemon removes nothing" "$RC $(left)" "1 c1 c2 live | home-alice home-bob home-live | n1 n8"

# The watcher records homes while the test runs.
reset
db d1 "" "" "" >"$DOCKER_STUB/db.json"
: >"$DOCKER_STUB/events"
own own_init ot-sandbox
kill -- "-$(cat "$OWN_DIR/watch.pid")" 2>/dev/null
db d1 "$MINE" c1:n1:home-alice home-alice >"$DOCKER_STUB/db.json"
own own_watch
is "a workspace start records its home" "$(cat "$OWN_DIR/volumes")" home-alice

if grep -q 'own_init ot-sandbox ot-offline' "$IT/validate.sh" && grep -qF "own_volume \"\$FOREIGN_VOL\"" "$IT/validate.sh"; then
  pass "validate.sh records its offline network and its foreign home"
else fail "validate.sh records its offline network and its foreign home"; fi

exit "$FAILED"
