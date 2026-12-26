#!/usr/bin/env bash
# Checks deploy/install-firewall.sh: the order of the steps, the settings of the
# units, unsafe targets, and that a failed step leaves the boot guard active.
# Uses stubs for systemctl and the firewall. Needs no root and no docker.
# shellcheck disable=SC2317,SC2329 # helpers are called through check
set -uo pipefail
# shellcheck source=test/deploy/live_update_lib.sh
. "$(dirname "$0")/live_update_lib.sh"

SRC="$W/checkout/deploy"
STATE="$W/state"
UNITS="$W/etc/systemd/system"
T="$W/opt/termiplus/deploy"
mkdir -p "$SRC" "$STATE/netpolicy"
cp "$ROOT"/deploy/termiplus-* "$SRC/"
sed -e "s|^TARGET_DIR=.*|TARGET_DIR=$T|" -e "s|^UNIT_DIR=.*|UNIT_DIR=$UNITS|" "$ROOT/deploy/install-firewall.sh" >"$SRC/install-firewall.sh"
chmod +x "$SRC/install-firewall.sh"
# The checks of the real script, but no rules: a run only writes to the log.
cat >"$W/fake" <<'FAKE'
if [ "${1:-}" != --check-config ]; then
  echo "firewall $0 $*" >>"$CALLS"
  [ "${1:-}" != --boot-guard ] || [ "${FAIL:-}" != guard ] || exit 1
  exit 0
fi
FAKE
{ echo '#!/bin/sh'; cat "$W/fake" "$ROOT/deploy/firewall.sh"; } >"$SRC/firewall.sh"

# FAIL names the systemctl command that fails.
cat >"$W/stub/systemctl" <<'STUB'
#!/bin/sh
echo "systemctl $*" >>"$CALLS"
[ "$*" != "${FAIL:-}" ]
STUB
# shellcheck disable=SC2016 # expanded when the stub runs
printf '#!/bin/sh\necho "${TEST_UID:-0}"\n' >"$W/stub/id"
for c in iptables ebtables bridge lsns flock; do printf '#!/bin/sh\nexit 1\n' >"$W/stub/$c"; done
chmod +x "$W"/stub/*

fresh() { rm -rf "${W:?}/opt" "${W:?}/etc"; mkdir -p "$W/opt" "$UNITS"; }
# install [VAR=value...]
install_fw() {
  : >"$W/calls"
  OUT="$(env PATH="$W/stub:$PATH" CALLS="$W/calls" W="$W" "$@" "$SRC/install-firewall.sh" --project-dir "$STATE" 2>&1)"
  RC=$?
}
line() { grep -nFx -- "$1" "$W/calls" | head -n 1 | cut -d : -f 1; }
# before A B: both lines are in the log, A first.
before() { [ -n "$(line "$1")" ] && [ -n "$(line "$2")" ] && [ "$(line "$1")" -lt "$(line "$2")" ]; }
GUARD="firewall $T/firewall.sh --boot-guard"
APPLY="systemctl restart termiplus-firewall.service"

printf 'DNS_UPSTREAM="10.0.0.53, 10.0.0.54"\nFORWARDER_IP=172.30.0.9\n' >"$STATE/.env"
fresh
install_fw
check "fresh host: installed ($RC)" [ "$RC" = 0 ]
check "the script is a copy, mode 0755" [ "$(env PATH=/usr/bin:/bin stat -c %a "$T/firewall.sh")" = 755 ]
check "the script is the one of the checkout" cmp -s "$SRC/firewall.sh" "$T/firewall.sh"
check "the boot guard starts first" [ "$(head -n 1 "$W/calls")" = "$GUARD" ]
check "units are read before the guard unit starts" before "systemctl daemon-reload" "systemctl enable --now termiplus-firewall-boot.service"
check "the guard unit starts before the full apply" before "systemctl enable --now termiplus-firewall-boot.service" "$APPLY"
check "the watchers restart after the full apply" before "$APPLY" "systemctl restart termiplus-portlock.service termiplus-firewall-watch.timer termiplus-firewall.path"
for u in "$ROOT"/deploy/termiplus-*; do
  check "unit $(basename "$u") is installed" cmp -s "$u" "$UNITS/$(basename "$u")"
done
for u in termiplus-firewall termiplus-firewall-reload termiplus-firewall-watch termiplus-portlock; do
  c="$UNITS/$u.service.d/termiplus-settings.conf"
  check "$u: rules file" grep -qFx "Environment=\"EGRESS_RULES_FILE=$STATE/netpolicy/egress.rules\"" "$c"
  check "$u: upstream" grep -qFx 'Environment="DNS_UPSTREAM=10.0.0.53,10.0.0.54"' "$c"
  check "$u: forwarder" grep -qFx 'Environment="FORWARDER_IP=172.30.0.9"' "$c"
done
check "the path unit watches the rules file" [ "$(grep '^PathChanged' "$UNITS/termiplus-firewall.path.d/termiplus-settings.conf" | tr '\n' ,)" = "PathChanged=,PathChanged=$STATE/netpolicy/egress.rules," ]
check "no temporary file is left" [ -z "$(find "$W/opt" "$W/etc" -name '.termiplus.*')" ]

# A second run gives the same files, and new settings replace the old ones.
sums() { find "$W/opt" "$W/etc" -type f -exec sha256sum {} + | sort; }
one="$(sums)"
install_fw
check "second run: installed ($RC)" [ "$RC" = 0 ]
check "second run: same files" [ "$(sums)" = "$one" ]
check "second run: the guard starts before the full apply" before "$GUARD" "$APPLY"
rm "$STATE/.env"
install_fw
check "no .env: installed with defaults ($RC)" [ "$RC" = 0 ]
check "no .env: default forwarder" grep -qFx 'Environment="FORWARDER_IP=172.30.0.3"' "$UNITS/termiplus-firewall.service.d/termiplus-settings.conf"
check "no .env: empty upstream" grep -qFx 'Environment="DNS_UPSTREAM="' "$UNITS/termiplus-firewall.service.d/termiplus-settings.conf"

# A failed step: the guard was started before, and no later step runs.
fresh
install_fw FAIL=guard
check "failed guard: error ($RC)" [ "$RC" = 1 ]
check "failed guard: no unit is started" [ "$(grep -c '^systemctl' "$W/calls")" = 0 ]
check "failed guard: says so" said "boot guard is not active"
for step in "daemon-reload" "enable --now termiplus-firewall-boot.service" "restart termiplus-firewall.service"; do
  fresh
  install_fw FAIL="$step"
  check "failed $step: error" [ "$RC" != 0 ]
  check "failed $step: the guard was started first" [ "$(head -n 1 "$W/calls")" = "$GUARD" ]
  check "failed $step: it is the last step" [ "$(tail -n 1 "$W/calls")" = "systemctl $step" ]
  check "failed $step: says that the guard is active" said "The boot guard is active"
done

# refused NAME PATTERN [VAR=value...]: stopped before any change.
refused() {
  local n="$1" p="$2"
  shift 2
  one="$(sums)"
  install_fw "$@"
  check "$n: refused ($RC)" [ "$RC" = 1 ]
  check "$n: the reason is shown" said "$p"
  check "$n: nothing changed" [ ! -s "$W/calls" ]
  check "$n: no file changed" [ "$(sums)" = "$one" ]
}
fresh
refused "not root" "as root" TEST_UID=1000
mkdir -p "$T"
refused "target directory of a user" "must be owned by root" BAD_PATH="$T" BAD_STAT="1000 755"
refused "group writable parent" "must be owned by root" BAD_PATH="$W/opt" BAD_STAT="0 775"
refused "sticky world writable parent" "must be owned by root" BAD_PATH="$W/opt" BAD_STAT="0 1777"
refused "unit directory of a user" "must be owned by root" BAD_PATH="$UNITS" BAD_STAT="1000 755"
mkdir "$UNITS/termiplus-firewall.service.d"
refused "drop-in directory of a user" "must be owned by root" BAD_PATH="$UNITS/termiplus-firewall.service.d" BAD_STAT="1000 755"
for l in "ExecStart=/home/x/firewall.sh" "EnvironmentFile=/srv/x"; do
  echo "$l" >"$UNITS/termiplus-firewall.service.d/override.conf"
  refused "drop-in with ${l%%=*}" "sets ExecStart or EnvironmentFile"
done
fresh
refused "missing target, parent of a user" "must be owned by root" BAD_PATH="$W/opt" BAD_STAT="1000 755"
mkdir "$W/elsewhere"
ln -s "$W/elsewhere" "$W/opt/termiplus"
refused "symlink in the target path" "without symlinks"
fresh
for v in 172.30.0.2 172.30.0.1 172.30.0.128 10.0.0.3 'x;reboot'; do
  echo "FORWARDER_IP=$v" >"$STATE/.env"
  refused "forwarder $v" "FORWARDER_IP must be a static address"
done
echo 'DNS_UPSTREAM=10.0.0.1%n' >"$STATE/.env"
refused "bad upstream" "DNS_UPSTREAM in .* must be"
rm "$STATE/.env"

exit "$FAILED"
