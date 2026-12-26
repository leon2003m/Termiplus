#!/usr/bin/env bash
# Checks the backup and restore steps of deploy/live-update.sh: private
# permissions, no collision of files with the same name, and no rollback and no
# partial backup when a step fails before the stack changes. Needs no docker.
# shellcheck disable=SC2034,SC2317,SC2329 # variables and stubs are used by the loaded functions
set -uo pipefail
# shellcheck source=test/deploy/live_update_lib.sh
. "$(dirname "$0")/live_update_lib.sh"

mkdir -p "$W/a" "$W/b"
echo one >"$W/a/.env"
echo two >"$W/b/.env"
FILES="$W/a/.env $W/b/.env"

# Load only the two functions under test, in a subshell.
fn() { awk -v n="$1" '$0 ~ "^"n"\\(\\) \\{" {p=1} p {print} p && /^}/ {exit}' "$ROOT/deploy/live-update.sh"; }
if (
  eval "$(fn step_backup)"
  eval "$(fn restore_backup)"
  DRY=0
  run() { "$@"; }
  log() { :; }
  BACKUP_FILES="$FILES"
  BACKUP_DIR="$W/backups"
  STAMP="test"
  FAILED=0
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
  # A directory: exactly the saved content comes back, in the same directory.
  mkdir -p "$W/d/sub"
  echo old >"$W/d/file"
  echo old >"$W/d/sub/file"
  BACKUP_FILES="$W/d"
  STAMP="dir"
  step_backup || fail "directory backup runs"
  echo new >"$W/d/file"
  echo new >"$W/d/added"
  rm -r "$W/d/sub"
  inode="$(env PATH=/usr/bin:/bin stat -c %i "$W/d")"
  restore_backup || fail "directory restore runs"
  if diff -r "$BACKUP_DIR/dir$W/d" "$W/d" && [ "$(cat "$W/d/sub/file")" = old ] && [ "$(env PATH=/usr/bin:/bin stat -c %i "$W/d")" = "$inode" ]; then
    pass "a directory is restored exactly, in place"
  else fail "a directory is restored exactly, in place"; fi
  exit "$FAILED"
); then :; else FAILED=1; fi

# cp that writes half of the second file and then fails, like a full disk.
cat >"$W/stub/cp" <<'STUB'
#!/bin/sh
for last in "$@"; do :; done
case "$last" in
  "$W"/backups/*/b/.env*) if [ -n "${CP_FAIL:-}" ]; then printf t >"$last"; exit 1; fi ;;
esac
exec env PATH=/usr/bin:/bin cp "$@"
STUB
chmod +x "$W/stub/cp"

originals() { [ "$(cat "$W/a/.env")" = one ] && [ "$(cat "$W/b/.env")" = two ]; }
# stopped NAME: the update ended before the stack changed, without a rollback.
stopped() {
  check "$1: refused, not rolled back ($RC)" [ "$RC" = 64 ]
  check "$1: the original files are untouched" originals
  check "$1: the commit is untouched" head_is "$OLD"
  check "$1: no build, no compose up" [ "$(grep -c '^docker build\| up ' "$W/calls")" = 0 ]
  check "$1: no firewall run" [ ! -s "$W/fw.log" ]
  check "$1: the images keep their tags" [ "$(cat "$W/tags/r_termiplus-gateway:t")" = sha256:old-gateway ]
  check "$1: says that nothing changed" said "running stack was not changed"
}

update BACKUP_FILES="$FILES" CP_FAIL=1
stopped "failed backup"
check "failed backup: no partial file is left" [ -z "$(find "$W/backups" -path '*/b/.env*')" ]

update BACKUP_FILES="$FILES" TAG_FAIL="termiplus-mcp:pre-"
stopped "failed :pre tag"

update BACKUP_FILES="$FILES"
check "good backup: deployed ($RC)" [ "$RC" = 0 ]
check "good backup: complete under its final name" [ "$(cat "$W"/backups/*"$W/b/.env")" = two ]
check "good backup: no temporary file" [ -z "$(find "$W/backups" -name '*.part')" ]

update LOCAL_CHANGES="deploy/policies.json" UPSTREAM_CHANGES="README.md deploy/policies.json"
check "conflicting local change: refused ($RC)" [ "$RC" = 64 ]
check "conflicting local change: names the file" said "local changes in .*deploy/policies.json"
check "conflicting local change: nothing changed" untouched

update LOCAL_CHANGES="deploy/policies.json" UPSTREAM_CHANGES="README.md"
check "local change in another file: deployed ($RC)" [ "$RC" = 0 ]

exit "$FAILED"
