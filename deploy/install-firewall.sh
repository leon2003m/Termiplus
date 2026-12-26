#!/usr/bin/env bash
# Install the host firewall of termiplus: a root-owned copy of firewall.sh, the
# systemd units and their settings. Then start the boot guard and apply the rules.
#
#   sudo deploy/install-firewall.sh [--project-dir DIR]
#
#   --project-dir   the compose project directory: it holds .env and netpolicy/
#                   (default: the directory of this script)
#
# Run it before the first "docker compose up". Run it again after a change of
# DNS_UPSTREAM or FORWARDER_IP in .env, and after an update of the units. This is
# safe: workspaces lose their network for some seconds at most.
#
# Order: check everything, install the script, start the boot guard (it drops all
# workspace traffic), install the units, apply the full rules. Only a complete
# apply removes the guard. If a step fails, the guard stays and workspaces have no
# network. Correct the error and run this script again.
#
# Root runs the installed copy, so only root may be able to write to its
# directory. The checkout can belong to a normal user, but root runs this script
# and installs firewall.sh from it: check out a commit that you trust first.
set -euo pipefail
umask 022

TARGET_DIR=/opt/termiplus/deploy
UNIT_DIR=/etc/systemd/system
FIREWALL="$TARGET_DIR/firewall.sh"
# Units that run firewall.sh with the settings of .env.
SERVICES=(termiplus-firewall.service termiplus-firewall-reload.service
  termiplus-firewall-watch.service termiplus-portlock.service)
UNITS=("${SERVICES[@]}" termiplus-firewall-boot.service termiplus-firewall-watch.timer termiplus-firewall.path)

die() { echo "install-firewall: ERROR: $*" >&2; exit 1; }
log() { echo "install-firewall: $*"; }

SRC="$(cd "$(dirname "$0")" && pwd -P)"
PROJECT_DIR="$SRC"
while [ $# -gt 0 ]; do
  case "$1" in
    --project-dir) shift; [ $# -gt 0 ] || die "--project-dir needs a directory"; PROJECT_DIR="$1" ;;
    -h|--help) sed -n '2,8p' "$0"; exit 0 ;;
    *) die "unknown argument: $1" ;;
  esac
  shift
done

# only_root DIR: DIR and all its parents belong to root, are not group or world
# writable, and hold no symlink. The same rule as in live-update.sh.
only_root() {
  local d="$1" owner mode
  [ "$(realpath -e -- "$d" 2>/dev/null)" = "$d" ] || die "$d must be a plain directory path without symlinks"
  while :; do
    read -r owner mode <<<"$(stat -c '%u %a' -- "$d" 2>/dev/null)"
    if [ "$owner" != 0 ] || [ -z "$mode" ] || (( 8#$mode & 8#022 )); then
      die "$d must be owned by root and not group or world writable"
    fi
    [ "$d" != / ] || return 0
    d="$(dirname -- "$d")"
  done
}

# env_value KEY: the value in .env, read in the same way as firewall.sh does.
env_value() {
  [ ! -f "$PROJECT_DIR/.env" ] || sed -n "s/^$1=//p" "$PROJECT_DIR/.env" | tail -n 1 | tr -d "\"' "
}

# put FILE MODE: standard input becomes FILE, by rename: a unit or a running
# watcher never sees a half written file.
put() {
  local tmp
  tmp="$(mktemp "$(dirname -- "$1")/.termiplus.XXXXXX")" || return 1
  if ! { cat >"$tmp" && chown 0:0 "$tmp" && chmod "$2" "$tmp" && mv -fT -- "$tmp" "$1"; }; then
    rm -f -- "$tmp"
    return 1
  fi
}

# ------------------------------------------------ checks, nothing changes yet

[ "$(id -u)" = 0 ] || die "run this script as root: sudo deploy/install-firewall.sh"
for c in systemctl docker iptables ebtables bridge lsns flock; do
  command -v "$c" >/dev/null 2>&1 || die "$c is missing on this host"
done
[ "$SRC" != "$TARGET_DIR" ] || die "the checkout must not be in ${TARGET_DIR%/deploy}: move it, then run this script from there"
PROJECT_DIR="$(realpath -e -- "$PROJECT_DIR")" || die "the project directory does not exist"
# The path goes into systemd units.
[[ "$PROJECT_DIR" =~ ^[A-Za-z0-9/._-]+$ ]] || die "the path of the project directory may contain only letters, digits and / . _ -"
if [ -e "$PROJECT_DIR/.env" ] && [ ! -f "$PROJECT_DIR/.env" ]; then die "$PROJECT_DIR/.env is not a regular file"; fi

DNS_UPSTREAM="$(env_value DNS_UPSTREAM)"
[[ "$DNS_UPSTREAM" =~ ^[0-9.,]*$ ]] || die "DNS_UPSTREAM in $PROJECT_DIR/.env must be IPv4 addresses, separated by commas"
FORWARDER_IP="$(env_value FORWARDER_IP)"
FORWARDER_IP="${FORWARDER_IP:-172.30.0.3}"
for f in firewall.sh "${UNITS[@]}"; do [ -s "$SRC/$f" ] || die "$SRC/$f is missing"; done
FORWARDER_IP="$FORWARDER_IP" sh "$SRC/firewall.sh" --check-config >/dev/null || die "FORWARDER_IP in $PROJECT_DIR/.env is not usable"

only_root "$UNIT_DIR"
d="$TARGET_DIR"
while [ ! -e "$d" ] && [ ! -L "$d" ]; do d="$(dirname -- "$d")"; done
only_root "$d"
[ ! -d "$FIREWALL" ] || die "$FIREWALL is a directory"
for u in "${UNITS[@]}"; do
  if [ -e "$UNIT_DIR/$u.d" ] || [ -L "$UNIT_DIR/$u.d" ]; then only_root "$UNIT_DIR/$u.d"; fi
  # Such a drop-in of the operator would win over the settings below.
  for f in "$UNIT_DIR/$u.d"/*.conf; do
    if [ -e "$f" ] && grep -qE '^[[:space:]]*(ExecStart|EnvironmentFile)[[:space:]]*=' "$f"; then
      die "$f sets ExecStart or EnvironmentFile. Remove these lines, then run this script again"
    fi
  done
done

# ------------------------------------------------------------------- install

STATE="The boot guard is not active. Do not start workspaces."
trap 'echo "install-firewall: FAILED. $STATE Correct the error and run this script again." >&2' EXIT

mkdir -p "$TARGET_DIR"
only_root "$TARGET_DIR"
put "$FIREWALL" 0755 <"$SRC/firewall.sh" || die "cannot install $FIREWALL"
log "installed $FIREWALL, sha256 $(sha256sum <"$FIREWALL" | cut -d ' ' -f 1)"

# From here to the end of the full apply, the guard or complete rules are active.
"$FIREWALL" --boot-guard || die "cannot start the boot guard"
STATE="The boot guard is active: workspaces have no network until the full rules are applied."

for u in "${UNITS[@]}"; do put "$UNIT_DIR/$u" 0644 <"$SRC/$u" || die "cannot install $u"; done
# "termiplus-" sorts after "override.conf" (systemctl edit), so these values win.
for u in "${SERVICES[@]}"; do
  mkdir -p "$UNIT_DIR/$u.d"
  put "$UNIT_DIR/$u.d/termiplus-settings.conf" 0644 <<CONF || die "cannot install the settings of $u"
# Written by deploy/install-firewall.sh from $PROJECT_DIR/.env. Do not edit:
# change .env and run the script again.
[Service]
Environment="EGRESS_RULES_FILE=$PROJECT_DIR/netpolicy/egress.rules"
Environment="DNS_UPSTREAM=$DNS_UPSTREAM"
Environment="FORWARDER_IP=$FORWARDER_IP"
CONF
done
mkdir -p "$UNIT_DIR/termiplus-firewall.path.d"
put "$UNIT_DIR/termiplus-firewall.path.d/termiplus-settings.conf" 0644 <<CONF || die "cannot install the settings of the path unit"
# Written by deploy/install-firewall.sh.
[Path]
PathChanged=
PathChanged=$PROJECT_DIR/netpolicy/egress.rules
CONF

systemctl daemon-reload
# The boot guard unit must be active before the full apply: started later, it would
# install the guard again. A Docker restart then restarts it too (PartOf=).
systemctl enable --now termiplus-firewall-boot.service
systemctl enable termiplus-firewall.service termiplus-portlock.service \
  termiplus-firewall-watch.timer termiplus-firewall.path
systemctl restart termiplus-firewall.service ||
  die "the full rules could not be applied: journalctl -u termiplus-firewall.service"
STATE="The rules are applied, but not all units run."
systemctl restart termiplus-portlock.service termiplus-firewall-watch.timer termiplus-firewall.path

trap - EXIT
log "the firewall is active. deploy/live-update.sh: set FIREWALL_INSTALL=$FIREWALL in its config."
