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
mkdir -p "$LIVE/deploy" "$W/stub" "$W/rev"
: >"$LIVE/c.yml"
# The fake firewall.sh records which version ran, from where and with what.
for v in "v1 $OLD" "v2 $NEW"; do
  # shellcheck disable=SC2016 # expanded when the fake script runs
  printf '#!/bin/sh\necho "%s $0 $* rules=${EGRESS_RULES_FILE:-} dns=${DNS_UPSTREAM:-}" >>"$FWLOG"\n' "${v% *}" >"$W/rev/${v#* }"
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
  diff*|fetch*) exit 0 ;;
  *) exit 1 ;;
esac
STUB
cat >"$W/stub/docker" <<'STUB'
#!/usr/bin/env bash
echo "docker $*" >>"$CALLS"
case "$1" in
  compose)
    case " $* " in
      *" config --format json "*) echo '{}' ;;
      *" config --services "*) printf '%s\n' $SERVICES ;;
      *" ps -a -q "*) echo c1 ;;
      *" ps -q "*) [ "${*: -1}" = "${STOPPED:-}" ] || echo "id-${*: -1}" ;;
      *" up "*) [ -z "${TAMPER:-}" ] || echo "echo tampered" >>"$TAMPER" ;;
    esac ;;
  inspect)
    case "$*" in
      *NetworkSettings*) echo "10.9.0.1 10.9.0.2 " ;;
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

# update [VAR=value...]: a full update from OLD to NEW. Sets OUT and RC.
update() {
  echo "$OLD" >"$W/HEAD"
  cp "$W/rev/$OLD" "$LIVE/deploy/firewall.sh"
  rm -rf "$W/backups"
  : >"$W/calls"
  : >"$W/fw.log"
  OUT="$(env PATH="$W/stub:$PATH" SUDO=sudo W="$W" LIVE="$LIVE" CALLS="$W/calls" FWLOG="$W/fw.log" \
    SERVICES="gateway mcp mcp-auth desk-auth" "$@" \
    "$ROOT/deploy/live-update.sh" --config "$W/conf" "$NEW" 2>&1)"
  RC=$?
}
head_is() { [ "$(cat "$W/HEAD")" = "$1" ]; }
said() { grep -q -- "$1" <<<"$OUT"; }
untouched() { head_is "$OLD" && [ ! -e "$W/backups" ] && ! grep -q '^docker tag\|^docker build\| up ' "$W/calls"; }
