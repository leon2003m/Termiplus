#!/usr/bin/env bash
# Checks that deploy/live-update.sh stops before any change when a policy asks
# for more CPUs than the Docker host has. Uses stubs for docker and git.
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
W="$(mktemp -d)"
trap 'rm -rf "$W"' EXIT
W="$(realpath "$W")"
FAILED=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1"; FAILED=1; }

LIVE="$W/live"
mkdir -p "$LIVE/deploy" "$W/stub"
policies() { printf '{"default":{"cpus":1},"desk":{"cpus":%s}}\n' "$1" >"$2"; }
policies 2 "$LIVE/deploy/policies.json" # running version
: >"$LIVE/deploy/docker-compose.yml"
policies 4 "$W/at-commit.json"          # the same file at the new commit

# The docker stub answers "compose config" and "info"; the git stub answers the
# read-only questions. Both record every other call.
cat >"$W/stub/docker" <<'STUB'
#!/bin/sh
case " $* " in
  *" config --format json "*)
    printf '{"services":{"gateway":{"environment":{"POLICIES_FILE":"%s"},"volumes":[{"type":"%s","source":"%s","target":"%s"}]}}}\n' \
      "${PFILE-/etc/t/p.json}" "${MTYPE:-bind}" "$POLICIES_SOURCE" "${MTARGET:-/etc/t/p.json}" ;;
  " info "*) echo "$NCPU" ;;
  *) echo "docker $*" >>"$CALLS" ;;
esac
STUB
cat >"$W/stub/git" <<'STUB'
#!/bin/sh
shift 2 # -C DIR
case "$*" in
  "rev-parse --show-toplevel") echo "$LIVE" ;;
  "rev-parse HEAD") echo 1111111 ;;
  ls-files*|cat-file*) exit 0 ;;
  "diff --quiet HEAD 2222222 -- "*) exit "${COMPOSE_CHANGED:-0}" ;;
  diff*) exit "$DIRTY" ;;
  show*) cat "$AT_COMMIT" ;;
  *) echo "git $*" >>"$CALLS" ;;
esac
STUB
chmod +x "$W/stub/docker" "$W/stub/git"
cat >"$W/conf" <<CONF
LIVE_DIR=$LIVE
PROJECT=p
PROJECT_DIR=$LIVE/deploy
COMPOSE_FILES=$LIVE/deploy/docker-compose.yml
REGISTRY=r
TAG=t
BACKUP_DIR=$W/backups
CONF

# run NCPU POLICIES_SOURCE DIRTY: a full update.
run() {
  : >"$W/calls"
  rm -rf "$W/backups"
  env PATH="$W/stub:$PATH" NCPU="$1" POLICIES_SOURCE="$2" DIRTY="$3" LIVE="$LIVE" AT_COMMIT="$W/at-commit.json" \
    CALLS="$W/calls" HEALTH_RETRIES=1 SUDO=true FIREWALL_TIMER= \
    "$ROOT/deploy/live-update.sh" --config "$W/conf" 2222222 2>&1
}
# refused NAME PATTERN NCPU SOURCE DIRTY
refused() {
  local out rc
  out="$(run "$3" "$4" "$5")"; rc=$?
  if [ "$rc" = 64 ] && grep -q "$2" <<<"$out"; then pass "$1"; else fail "$1 ($rc: $out)"; fi
  if [ ! -s "$W/calls" ] && [ ! -e "$W/backups" ]; then pass "$1: changes nothing"; else fail "$1: changes nothing"; fi
}

F="$LIVE/deploy/policies.json"
refused "new commit asks for too much" '"cpus" of policy "desk" in .*policies.json (at commit 2222222) is 4' 2 "$F" 0
refused "unreadable CPU count" "cannot read the CPU count" "" "$F" 0
policies 8 "$W/own.json"
refused "own policies file" '"cpus" of policy "desk" in .*own.json is 8' 4 "$W/own.json" 0
policies 6 "$F"
refused "locally changed file" '"cpus" of policy "desk" in .*policies.json is 6' 4 "$F" 1
out="$(run 4 "$F" 0)"
if grep -q "step: backup" <<<"$out"; then pass "enough CPUs: the update starts"; else fail "enough CPUs: the update starts ($out)"; fi

for bad in '{}' '{"cpus":0}' '{"cpus":true}' '{"cpus":"1"}'; do
  printf '{"desk":%s}\n' "$bad" >"$W/bad.json"
  refused "policy $bad" '"cpus" of policy "desk" in .*bad.json must be a positive number' 4 "$W/bad.json" 0
done

# starts NAME PATTERN SOURCE: the update starts and logs PATTERN.
starts() {
  local out
  out="$(run 4 "$3" 0)"
  if grep -q "$2" <<<"$out" && grep -q "step: backup" <<<"$out"; then pass "$1"; else fail "$1 ($out)"; fi
}
policies 8 "$W/own.json"
mkdir -p "$W/dir" && cp "$W/own.json" "$W/dir/p.json"
MTARGET=/etc/t refused "file inside a mounted directory" '"cpus" of policy "desk" in .*dir/p.json is 8' 4 "$W/dir" 0
MTARGET=/elsewhere starts "no mount for POLICIES_FILE" "WARNING: no bind mount found" "$W/own.json"
MTYPE=volume starts "POLICIES_FILE in a named volume" "WARNING: no bind mount found" vol
PFILE='' starts "POLICIES_FILE unset" "POLICIES_FILE is not set" "$W/own.json"
policies 2 "$F"
COMPOSE_CHANGED=1 starts "changed compose file" "CPU check used the current mount" "$F"
out="$(run 4 "$F" 0)"
if grep -q "current mount" <<<"$out"; then fail "unchanged compose file: no note ($out)"; else pass "unchanged compose file: no note"; fi

exit "$FAILED"
