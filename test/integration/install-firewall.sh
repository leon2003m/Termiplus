#!/usr/bin/env bash
# Runs deploy/install-firewall.sh on a real host with systemd and Docker.
#
#   sudo test/integration/install-firewall.sh
#
# Only for a throwaway host or VM: it installs the units in /etc/systemd/system,
# changes the host firewall and restarts Docker. Refuses to run next to an existing
# installation, and removes only what it installed. A reboot is simulated: Docker
# stops, its rules and ours are deleted, then the units start in boot order.
# Helpers are called through check "$@" and the EXIT trap.
# shellcheck disable=SC2317,SC2329
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
BRIDGE=ot-sandbox
[ "$(id -u)" = 0 ] || { echo "run as root (sudo)" >&2; exit 1; }
if [ -e /opt/termiplus ] || compgen -G '/etc/systemd/system/termiplus-*' >/dev/null ||
  [ -n "$(docker ps -aq)" ] || docker network inspect "$BRIDGE" >/dev/null 2>&1; then
  echo "this host has termiplus or containers: refusing, nothing was changed" >&2
  exit 1
fi

FAILED=0
W="$(mktemp -d)"
cleanup() {
  systemctl disable --now termiplus-firewall-watch.timer termiplus-firewall.path termiplus-portlock.service \
    termiplus-firewall.service termiplus-firewall-boot.service >/dev/null 2>&1 || true
  rm -rf /etc/systemd/system/termiplus-* /opt/termiplus "$W"
  systemctl daemon-reload
  docker network rm "$BRIDGE" >/dev/null 2>&1 || true
  for chain in TERMIPLUS TERMIPLUS-IN TERMIPLUS-BOOT; do
    for hook in FORWARD DOCKER-USER INPUT; do
      while iptables -w 10 -D "$hook" -j "$chain" 2>/dev/null; do :; done
    done
    iptables -w 10 -F "$chain" 2>/dev/null || true
    iptables -w 10 -X "$chain" 2>/dev/null || true
  done
  systemctl restart docker
}
trap cleanup EXIT

check() { # NAME COMMAND...
  local n="$1"; shift
  if "$@"; then echo "ok   $n"; else
    echo "FAIL $n"; FAILED=1
    iptables -w 10 -S | grep -E 'TERMIPLUS|FORWARD|DOCKER-USER' | head -40 || true
    journalctl -n 20 --no-pager -u 'termiplus-*' || true
  fi
}
no() { ! "$@"; }
first_rule() { [ "$(iptables -w 10 -S "$1" | awk '$1 == "-A" {print; exit}')" = "-A $1 -j $2" ]; }
guarded() { iptables -w 10 -S TERMIPLUS-BOOT >/dev/null 2>&1; }
full_rules() { ! guarded && first_rule DOCKER-USER TERMIPLUS && first_rule INPUT TERMIPLUS-IN; }
within() { # SECONDS COMMAND...
  local end=$((SECONDS + $1)); shift
  until "$@"; do [ "$SECONDS" -lt "$end" ] || return 1; sleep 1; done
}

echo "== install, before the first start of the stack"
mkdir -p "$W/project"
printf 'DNS_UPSTREAM=192.0.2.53\nFORWARDER_IP=172.30.0.9\n' >"$W/project/.env"
check "the installer succeeds" "$ROOT/deploy/install-firewall.sh" --project-dir "$W/project"
check "the full rules are active, the guard is gone" full_rules
for u in termiplus-firewall-boot.service termiplus-firewall.service termiplus-portlock.service \
  termiplus-firewall-watch.timer termiplus-firewall.path; do
  check "$u is active" systemctl is-active --quiet "$u"
  check "$u is enabled" systemctl is-enabled --quiet "$u"
done
check "a second run succeeds" "$ROOT/deploy/install-firewall.sh" --project-dir "$W/project"
check "the full rules are still active" full_rules

echo "== traffic of a container on the sandbox bridge"
docker network create --subnet 172.30.0.0/24 --ip-range 172.30.0.128/25 \
  -o com.docker.network.bridge.name="$BRIDGE" "$BRIDGE" >/dev/null
systemctl restart termiplus-firewall.service
check "the full rules with a bridge" full_rules

echo "== Docker restart"
systemctl restart docker
check "the full rules come back" within 60 full_rules

echo "== deleted rules"
iptables -w 10 -D DOCKER-USER -j TERMIPLUS
check "the timer repairs a deleted hook" within 60 full_rules

echo "== simulated reboot"
systemctl stop termiplus-firewall-watch.timer termiplus-firewall.path termiplus-portlock.service
systemctl stop docker.socket docker.service
systemctl stop termiplus-firewall.service termiplus-firewall-boot.service
iptables -w 10 -F
iptables -w 10 -X
check "no rule is left before the start" no guarded
systemctl start termiplus-firewall-boot.service
check "the guard is first in FORWARD before Docker runs" first_rule FORWARD TERMIPLUS-BOOT
check "Docker does not run yet" no systemctl is-active --quiet docker.service
systemctl start docker.service
check "Docker starts the full rules, the guard goes" within 60 full_rules
systemctl start termiplus-portlock.service termiplus-firewall-watch.timer termiplus-firewall.path

echo "== Docker without its jump to DOCKER-USER"
systemctl stop termiplus-firewall-watch.timer
while iptables -w 10 -D FORWARD -j DOCKER-USER 2>/dev/null; do :; done
check "the full apply is refused" no systemctl restart termiplus-firewall.service
check "the guard blocks all workspace traffic" first_rule FORWARD TERMIPLUS-BOOT
systemctl restart docker
check "a correct Docker brings the full rules back" within 60 full_rules

[ "$FAILED" = 0 ] && echo "all checks passed"
exit "$FAILED"
