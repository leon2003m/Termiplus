#!/usr/bin/env bash
# Checks FIREWALL_INSTALL of deploy/live-update.sh: root runs an installed copy
# of the deployed firewall.sh, never a file that a normal user can replace.
# shellcheck disable=SC2317,SC2329 # helpers are called through check
set -uo pipefail
# shellcheck source=test/deploy/live_update_lib.sh
. "$(dirname "$0")/live_update_lib.sh"

mkdir -p "$W/opt/deploy"
T="$W/opt/deploy/firewall.sh"
ran() { grep -q -- "$1" "$W/fw.log"; }
installed_is() { cmp -s "$W/rev/$1" "$T"; }

update
check "unset: deployed ($RC)" [ "$RC" = 0 ]
check "unset: the checkout's script runs, as before" ran "^v2 $LIVE/deploy/firewall.sh --if-needed rules= dns="
check "unset: nothing is installed" [ ! -e "$T" ]
check "unset: a warning names the key" said "WARNING: FIREWALL_INSTALL is not set"

update FIREWALL_INSTALL="$T"
check "set: deployed ($RC)" [ "$RC" = 0 ]
check "set: the deployed version is installed" installed_is "$NEW"
check "set: no warning" [ "$(grep -c "FIREWALL_INSTALL is not set" <<<"$OUT")" = 0 ]
check "set: mode 0755" [ "$(PATH=/usr/bin:/bin stat -c %a "$T")" = 755 ]
check "set: owner is set to root" grep -q '^sudo chown 0:0 ' "$W/calls"
check "set: atomic rename in the same directory" grep -q "^sudo mv -fT -- $W/opt/deploy/.firewall\\..* $T\$" "$W/calls"
check "set: the installed copy runs" ran "^v2 $T --if-needed"
check "set: the checkout's script does not run" [ "$(grep -c "$LIVE/deploy" "$W/fw.log")" = 0 ]
check "set: sha256 is printed" said "firewall.sh sha256 $(sha256sum <"$T" | cut -d ' ' -f 1)"

update FIREWALL_INSTALL="$T"
check "same content: not written again" [ "$(grep -c '^sudo mv' "$W/calls")" = 0 ]
check "same content: still prints the sha256" said "firewall.sh sha256"

update FIREWALL_INSTALL="$T" FILE_STAT="1000:1000 755"
check "wrong owner of the copy: written again" grep -q '^sudo mv' "$W/calls"

# The work tree is changed after the checkout: the commit's script is installed.
rm -f "$T"
update FIREWALL_INSTALL="$T" TAMPER="$LIVE/deploy/firewall.sh"
check "changed work tree: the commit's script is installed" installed_is "$NEW"

# A failed update installs the previous version again.
update FIREWALL_INSTALL="$T" BROKEN_AT="$NEW" BROKEN_CODE=500
check "rollback ($RC)" [ "$RC" = 1 ]
check "rollback: previous version installed" installed_is "$OLD"
check "rollback: the new copy ran first, then the old one" [ "$(cut -d ' ' -f 1,2 "$W/fw.log" | tr '\n' ,)" = "v2 $T,v1 $T," ]

# The values of the units are passed on; config keys win.
update FIREWALL_INSTALL="$T" UNIT_ENV='EGRESS_RULES_FILE=/srv/s/netpolicy/egress.rules "DNS_UPSTREAM=10.0.0.53, 10.0.0.54" OTHER=1'
check "unit environment is passed" ran "rules=/srv/s/netpolicy/egress.rules dns=10.0.0.53, 10.0.0.54\$"
check "only the known keys are passed" [ "$(grep -c 'OTHER=1' "$W/calls")" = 0 ]
update FIREWALL_INSTALL="$T" UNIT_ENV='EGRESS_RULES_FILE=/srv/s/egress.rules DNS_UPSTREAM=10.0.0.53' DNS_UPSTREAM=10.0.0.99
check "config key wins over the unit" ran "rules=/srv/s/egress.rules dns=10.0.0.99\$"

# The forwarder address of the units reaches the installed copy.
forwarder_is() { [ "$(cat "$W/fw.log.forwarder")" = "$1" ]; }
update FIREWALL_INSTALL="$T" UNIT_ENV='EGRESS_RULES_FILE=/srv/s/egress.rules DNS_UPSTREAM= FORWARDER_IP=172.30.0.9'
check "forwarder address of the units is passed" forwarder_is 172.30.0.9
update FIREWALL_INSTALL="$T" UNIT_ENV='DNS_UPSTREAM='
check "no forwarder address: the script uses its default" forwarder_is ""

# The real script refuses an unusable address, and the update is rolled back. The
# stubs keep the script away from this host if it does not refuse.
cp "$W/rev/$NEW" "$W/rev.keep"
cp "$ROOT/deploy/firewall.sh" "$W/rev/$NEW"
for tool in modprobe sysctl; do printf '#!/bin/sh\nexit 1\n' >"$W/stub/$tool"; chmod +x "$W/stub/$tool"; done
for ip in 172.30.0.2 172.30.0.200 10.0.0.3; do
  update FIREWALL_INSTALL="$T" UNIT_ENV="FORWARDER_IP=$ip"
  check "forwarder $ip: rolled back ($RC)" [ "$RC" = 1 ]
  check "forwarder $ip: the reason is logged" said "FORWARDER_IP must be a static address"
done
cp "$W/rev.keep" "$W/rev/$NEW"

# A failed install leaves the old copy and no temporary file.
for step in mktemp cp chown chmod mv; do
  printf 'keep\n' >"$T"
  update FIREWALL_INSTALL="$T" SUDO_FAIL="$step"
  check "failed $step: not reported as success ($RC)" [ "$RC" = 2 ]
  check "failed $step: old copy kept" [ "$(cat "$T")" = keep ]
  check "failed $step: no temporary file left" [ "$(find "$W/opt/deploy" -name '.firewall.*' | wc -l)" = 0 ]
  check "failed $step: no script ran" [ ! -s "$W/fw.log" ]
done

# Unsafe targets are refused before any change.
# refused NAME [VAR=value...]
refused() {
  local n="$1"
  shift
  rm -f "$T"
  update "$@"
  check "$n: refused ($RC)" [ "$RC" = 64 ]
  check "$n: nothing changed" untouched
  check "$n: nothing installed" [ ! -e "$T" ]
}
refused "directory of a user" FIREWALL_INSTALL="$T" BAD_PATH="$W/opt/deploy" BAD_STAT="1000 755"
refused "group writable directory" FIREWALL_INSTALL="$T" BAD_PATH="$W/opt/deploy" BAD_STAT="0 775"
refused "world writable directory" FIREWALL_INSTALL="$T" BAD_PATH="$W/opt/deploy" BAD_STAT="0 757"
refused "sticky world writable directory" FIREWALL_INSTALL="$T" BAD_PATH="$W/opt/deploy" BAD_STAT="0 1777"
refused "parent of a user" FIREWALL_INSTALL="$T" BAD_PATH="$W/opt" BAD_STAT="1000 755"
refused "relative path" FIREWALL_INSTALL=deploy/firewall.sh
refused "missing directory" FIREWALL_INSTALL="$W/none/firewall.sh"
ln -s "$W/opt/deploy" "$W/link"
refused "symlinked directory" FIREWALL_INSTALL="$W/link/firewall.sh"
refused "a directory as target" FIREWALL_INSTALL="$W/opt/deploy"

exit "$FAILED"
