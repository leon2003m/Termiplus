#!/usr/bin/env bash
# Checks the backup and restore steps of deploy/live-update.sh: private
# permissions, and no collision of files with the same name. Needs no docker.
# shellcheck disable=SC2034,SC2317,SC2329 # variables and stubs are used by the loaded functions
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
W="$(mktemp -d)"
trap 'rm -rf "$W"' EXIT
FAILED=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1"; FAILED=1; }

# Load only the two functions under test.
fn() { awk -v n="$1" '$0 ~ "^"n"\\(\\) \\{" {p=1} p {print} p && /^}/ {exit}' "$ROOT/deploy/live-update.sh"; }
eval "$(fn step_backup)"
eval "$(fn restore_backup)"
DRY=0
run() { "$@"; }
log() { :; }

mkdir -p "$W/a" "$W/b"
echo one >"$W/a/.env"
echo two >"$W/b/.env"
BACKUP_FILES="$W/a/.env $W/b/.env"
BACKUP_DIR="$W/backups"
STAMP="test"
umask 022

step_backup || fail "backup runs"
if [ "$(stat -c %a "$BACKUP_DIR/$STAMP")" = 700 ]; then pass "backup directory is private"; else fail "backup directory is private"; fi
if [ "$(umask)" = 0022 ]; then pass "umask is restored"; else fail "umask is restored"; fi
echo changed >"$W/a/.env"
echo changed >"$W/b/.env"
restore_backup || fail "restore runs"
if [ "$(cat "$W/a/.env")" = one ] && [ "$(cat "$W/b/.env")" = two ]; then
  pass "same file names do not collide"
else fail "same file names do not collide"; fi

exit "$FAILED"
