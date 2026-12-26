#!/usr/bin/env bash
# Shared setup of the live-update.sh tests that run a whole update: two fake
# commits and stubs for git, docker, curl, sudo, stat, chown and systemctl.
# Sourced, not run.
# shellcheck disable=SC2034 # the variables are used by the tests

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
W="$(mktemp -d)"
trap 'rm -rf "$W"' EXIT
W="$(realpath "$W")"
FAILED=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1"; FAILED=1; }
# check NAME COMMAND...: passes when the command succeeds.
check() { local n="$1"; shift; if "$@"; then pass "$n"; else fail "$n"; echo "${OUT:-}"; fi; }

LIVE="$W/live"
OLD=1111111
NEW=2222222
mkdir -p "$LIVE/deploy" "$LIVE/image" "$W/stub" "$W/rev"
cp "$ROOT/image/build-desktop.sh" "$LIVE/image/"
: >"$LIVE/c.yml"
# The fake firewall.sh records which version ran, from where and with what.
for v in "v1 $OLD" "v2 $NEW"; do
  # shellcheck disable=SC2016 # expanded when the fake script runs
  printf '#!/bin/sh\necho "%s $0 $* rules=${EGRESS_RULES_FILE:-} dns=${DNS_UPSTREAM:-}" >>"$FWLOG"\necho "${FORWARDER_IP:-}" >"$FWLOG.forwarder"\n' "${v% *}" >"$W/rev/${v#* }"
  chmod 0755 "$W/rev/${v#* }"
done

# The work tree of commit X is its firewall.sh; "git cat-file" reads the commit.
cat >"$W/stub/git" <<'STUB'
#!/bin/sh
shift 2 # -C DIR
case "$*" in
  "rev-parse HEAD") cat "$W/HEAD" ;;
  "checkout --quiet --detach "*) echo "$4" >"$W/HEAD"; cp "$W/rev/$4" "$LIVE/deploy/firewall.sh" ;;
  "cat-file blob "*) spec="$3"; [ "${spec#*:}" = ./deploy/firewall.sh ] && cat "$W/rev/${spec%%:*}" ;;
  "diff --name-only HEAD") printf '%s' "${LOCAL_CHANGES:-}" ;;
  "diff --name-only HEAD "*) # files of the new commit, limited to the given paths
    shift 5
    for p in "$@"; do for u in ${UPSTREAM_CHANGES:-}; do [ "$p" != ":(top)$u" ] || echo "$u"; done; done ;;
  diff*|fetch*) exit 0 ;;
  *) exit 1 ;;
esac
STUB
# Image tags are files in $W/tags, containers are files in $W/run. Both hold an
# image ID. A build makes the ID "sha256:new-<name>"; "compose up" gives each
# service the image of its tag.
#   TAG_FAIL    a tag command with this text fails
#   NO_START    "compose up" creates no container for this service
#   WRONG_UP    "SERVICE COMMIT": at this commit the service gets a wrong image
#   HOLD        file: builds wait until it is gone, at most 10 seconds each
cat >"$W/stub/docker" <<'STUB'
#!/usr/bin/env bash
echo "docker $*" >>"$CALLS"
last="${*: -1}"
tagfile() { echo "$W/tags/${1//\//_}"; }
ref() { case "$1" in gateway|sockproxy|mcp|dns-forwarder) echo "r/termiplus-$1:t" ;; *) echo "x/proxy:1" ;; esac; }
idof() { case "$1" in sha256:*) echo "$1" ;; *) cat "$(tagfile "$1")" 2>/dev/null ;; esac; }
case "$1" in
  image) idof "$last"; exit ;;
  tag)
    if [ -n "${TAG_FAIL:-}" ] && [[ "$*" == *"$TAG_FAIL"* ]]; then exit 1; fi
    id="$(idof "$2")" || exit 1
    echo "$id" >"$(tagfile "$3")" ;;
  build)
    if [ -n "${HOLD:-}" ]; then : >"$HOLD.started"; for _ in $(seq 100); do [ ! -e "$HOLD" ] || sleep 0.1; done; fi
    while [ $# -gt 0 ]; do
      if [ "$1" = -t ]; then n="${2##*termiplus-}"; echo "sha256:new-${n%:*}" >"$(tagfile "$2")"; fi
      shift
    done ;;
  compose)
    case " $* " in
      *" config --format json "*)
        sep=; printf '{"services":{'
        for s in $SERVICES; do printf '%s"%s":{"image":"%s"}' "$sep" "$s" "$(ref "$s")"; sep=,; done
        printf '}}\n' ;;
      *" config --services "*) printf '%s\n' $SERVICES ;;
      *" ps -a -q ") echo c1 ;;
      *" ps -a -q "*) [ ! -e "$W/run/$last" ] || echo "id-$last" ;;
      *" ps -q "*) [ "$last" = "${STOPPED:-}" ] || echo "id-$last" ;;
      *" up "*)
        [ -z "${TAMPER:-}" ] || echo "echo tampered" >>"$TAMPER"
        for s in $SERVICES; do
          rm -f "$W/run/$s"
          [ "$s" != "${NO_START:-}" ] || continue
          idof "$(ref "$s")" >"$W/run/$s"
          [ "$s $(cat "$W/HEAD")" != "${WRONG_UP:-}" ] || echo sha256:wrong >"$W/run/$s"
        done ;;
    esac ;;
  inspect)
    case "$*" in
      *NetworkSettings*) echo "10.9.0.1 10.9.0.2 " ;;
      *"{{.Image}}"*) cat "$W/run/${last#id-}" ;;
      *) echo "/c1 running 0 healthy" ;;
    esac ;;
esac
exit 0
STUB
# 10.9.0.1 is on a network the host cannot reach. BROKEN_AT names the commit at
# which the sign-in path answers BROKEN_CODE.
cat >"$W/stub/curl" <<'STUB'
#!/usr/bin/env bash
url="${*: -1}"
echo "curl $url" >>"$CALLS"
case "$url" in
  *10.9.0.1:*) printf 000; exit 7 ;;
  */ui/) code="${DESK_CODE:-302}" ;;
  *) code="${MCP_CODE:-401}" ;;
esac
if [ -n "${BROKEN_AT:-}" ] && [ "$(cat "$W/HEAD")" = "$BROKEN_AT" ]; then code="$BROKEN_CODE"; fi
printf '%s' "$code"
STUB
cat >"$W/stub/sudo" <<'STUB'
#!/bin/sh
echo "sudo $*" >>"$CALLS"
[ "$1" != "${SUDO_FAIL:-}" ] || exit 1
exec "$@"
STUB
# Pretends that every directory belongs to root; BAD_PATH answers BAD_STAT.
cat >"$W/stub/stat" <<'STUB'
#!/bin/sh
if [ "$1" = -c ]; then
  case "$2" in
    "%u %a") if [ "$4" = "${BAD_PATH:-}" ]; then echo "$BAD_STAT"; else echo "0 755"; fi; exit 0 ;;
    "%u:%g %a") [ -f "$4" ] || exit 1; echo "${FILE_STAT:-0:0 755}"; exit 0 ;;
  esac
fi
exec env PATH=/usr/bin:/bin stat "$@"
STUB
printf '#!/bin/sh\nexit 0\n' >"$W/stub/chown"
cat >"$W/stub/systemctl" <<'STUB'
#!/bin/sh
[ "$1" != show ] || printf '%s\n' "${UNIT_ENV:-}"
exit 0
STUB
chmod +x "$W"/stub/*

cat >"$W/conf" <<CONF
LIVE_DIR=$LIVE
PROJECT=p
PROJECT_DIR=$LIVE/deploy
COMPOSE_FILES=$LIVE/c.yml
REGISTRY=r
TAG=t
BACKUP_DIR=$W/backups
HEALTH_RETRIES=1
FIREWALL_TIMER=
CONF

# live_update [VAR=value...]: run the updater. LIVE_UPDATE names another copy of it.
live_update() {
  env PATH="$W/stub:$PATH" SUDO=sudo W="$W" LIVE="$LIVE" CALLS="$W/calls" FWLOG="$W/fw.log" \
    SERVICES="${SERVICES:-gateway mcp mcp-auth desk-auth}" "$@" \
    "${LIVE_UPDATE:-$ROOT/deploy/live-update.sh}" --config "$W/conf" "$NEW" 2>&1
}

# reset: the stack runs OLD, and each tag names the image that runs.
reset() {
  local n s
  echo "$OLD" >"$W/HEAD"
  cp "$W/rev/$OLD" "$LIVE/deploy/firewall.sh"
  rm -rf "$W/backups"
  : >"$W/calls"
  : >"$W/fw.log"
  rm -rf "$W/tags" "$W/run" "$W/fw.log.forwarder"
  mkdir -p "$W/tags" "$W/run"
  for n in gateway sockproxy mcp dns-forwarder terminal desktop; do echo "sha256:old-$n" >"$W/tags/r_termiplus-$n:t"; done
  echo sha256:proxy >"$W/tags/x_proxy:1"
  for s in gateway mcp; do echo "sha256:old-$s" >"$W/run/$s"; done
  for s in mcp-auth desk-auth; do echo sha256:proxy >"$W/run/$s"; done
}

# update [VAR=value...]: a full update from OLD to NEW. Sets OUT and RC.
update() {
  reset
  OUT="$(live_update "$@")"
  RC=$?
}
head_is() { [ "$(cat "$W/HEAD")" = "$1" ]; }
said() { grep -q -- "$1" <<<"$OUT"; }
untouched() { head_is "$OLD" && [ ! -e "$W/backups" ] && ! grep -q '^docker tag\|^docker build\| up ' "$W/calls"; }
