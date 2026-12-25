#!/usr/bin/env bash
# shellcheck disable=SC2317 # step_* functions are called by name from deploy()
# Deploy one commit of this repository to a running termiplus stack, with
# automatic rollback when the health checks fail.
#
#   deploy/live-update.sh [--dry-run] [--config FILE] <commit>
#
#   --dry-run   print every command, change nothing. With SIMULATE_FAIL=1 the
#               first health check fails, so the rollback path is printed too.
#   --config    shell KEY=value file (default: $LIVE_UPDATE_CONF)
#
# Before the steps: stop when a policy asks for more "cpus" than the Docker host
# has, or has no positive "cpus" (needs python3). Checked is the file that the
# current compose files mount as POLICIES_FILE, alone or inside a directory; an
# unchanged tracked file of LIVE_DIR is read at <commit>. The compose files of
# <commit> are not rendered.
#
# Steps: tag the current images :pre-<stamp> (a missing image stops the run before
# anything changes), back up config files, check out
# <commit> in LIVE_DIR (detached), build images, compose up, firewall
# --if-needed, health checks. On any failure: retag the pre images, check out
# the previous commit, restore BACKUP_FILES from the backup, compose up, firewall, health checks again.
#
# Open WebUI itself (the chat service) is not touched. The script prints
# OWUI_TARGET_VERSION=<ver> (from the test pin in the deployed commit) so the
# caller can hand it on.
#
# Config keys (environment variables work too; the file wins):
#   LIVE_DIR        (required) git worktree of the live stack; it must have remote "origin"
#   PROJECT         (required) compose project name
#   PROJECT_DIR     (required) compose --project-directory
#   COMPOSE_FILES   (required) space separated compose files (paths as seen from PROJECT_DIR)
#   REGISTRY        (required) image prefix, e.g. registry.example/org
#   TAG             (required) image tag the compose files use, e.g. the stack version
#   BACKUP_DIR      (required) backups go to BACKUP_DIR/<stamp>
#   BACKUP_FILES    space separated config files to back up (default: none)
#   HEALTH_PROBE    command that prints an HTTP status code (default: none), for
#                   example: docker exec <chat> curl -s -o /dev/null -w '%{http_code}' http://<gw>/health
#   HEALTH_EXPECT   status code the probe must print (default 401)
#   HEALTH_RETRIES  attempts (default 30), HEALTH_INTERVAL seconds between them (default 5)
#   FIREWALL_TIMER  systemd timer that must be active (default termiplus-firewall-watch.timer;
#                   empty = skip)
#   SUDO            privilege command for firewall.sh (default sudo)
#   OWUI_CONTAINER  Open WebUI container on this host. If set, the termiplus tool in it
#                   is updated after a healthy deploy (default: none). A failure is only
#                   reported: the stack stays deployed and the exit code stays 0.
#
# Signals: after the images are tagged :pre, SIGTERM, SIGINT and SIGHUP start the
# rollback. The script then exits 3 (rolled back, healthy) or 2 (still unhealthy).
#
# Exit codes: 0 deployed and healthy; 1 failed, rolled back, healthy again;
# 2 failed or interrupted, and still unhealthy after the rollback; 3 interrupted
# by a signal, rolled back, healthy again; 64 usage or config error.
set -euo pipefail

DRY=0
CONF="${LIVE_UPDATE_CONF:-}"
COMMIT=""
while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) DRY=1 ;;
    --config) shift; [ $# -gt 0 ] || { echo "--config needs a file" >&2; exit 64; }; CONF="$1" ;;
    -h|--help) sed -n '2,6p' "$0"; exit 0 ;;
    -*) echo "unknown option: $1" >&2; exit 64 ;;
    *) [ -z "$COMMIT" ] || { echo "one commit only" >&2; exit 64; }; COMMIT="$1" ;;
  esac
  shift
done
[ -n "$COMMIT" ] || { echo "usage: $0 [--dry-run] [--config FILE] <commit>" >&2; exit 64; }
[[ "$COMMIT" =~ ^[0-9a-f]{7,40}$ ]] || { echo "commit must be a hex sha" >&2; exit 64; }
if [ -n "$CONF" ]; then
  [ -f "$CONF" ] || { echo "config file not found" >&2; exit 64; }
  # shellcheck disable=SC1090
  . "$CONF"
fi
for k in LIVE_DIR PROJECT PROJECT_DIR COMPOSE_FILES REGISTRY TAG BACKUP_DIR; do
  [ -n "${!k:-}" ] || { echo "config key $k is required" >&2; exit 64; }
done
BACKUP_FILES="${BACKUP_FILES:-}"
HEALTH_PROBE="${HEALTH_PROBE:-}"
HEALTH_EXPECT="${HEALTH_EXPECT:-401}"
HEALTH_RETRIES="${HEALTH_RETRIES:-30}"
HEALTH_INTERVAL="${HEALTH_INTERVAL:-5}"
FIREWALL_TIMER="${FIREWALL_TIMER-termiplus-firewall-watch.timer}"
SUDO="${SUDO:-sudo}"
SIMULATE_FAIL="${SIMULATE_FAIL:-0}"
OWUI_CONTAINER="${OWUI_CONTAINER:-}"

STAMP="$(date +%Y%m%d-%H%M%S)"
IMAGES=(gateway sockproxy mcp dns-forwarder terminal desktop)
PREV_COMMIT=""
FAILED_STEP=""
HEALTH_CALLS=0

log() { echo "live-update: $*"; }

# run <command...>: execute, or only print in dry-run mode.
run() {
  if [ "$DRY" = 1 ]; then
    printf '+'; printf ' %q' "$@"; printf '\n'
    return 0
  fi
  "$@"
}

compose() {
  local args=() f
  for f in $COMPOSE_FILES; do args+=(-f "$f"); done
  run docker compose -p "$PROJECT" --project-directory "$PROJECT_DIR" "${args[@]}" "$@"
}

image_exists() { docker image inspect "$1" >/dev/null 2>&1; }

# Docker refuses a container with more CPUs than the host has. Check the policies
# file that the gateway will read after this update, before anything changes.
check_cpus() {
  local args=() f config src root rel content label ncpu moved=0
  if [ "$DRY" = 1 ]; then log "dry run: CPU check of the policies file not run"; return 0; fi
  for f in $COMPOSE_FILES; do args+=(-f "$f"); done
  # The rendered configuration can hold secrets: never print it.
  config="$(docker compose -p "$PROJECT" --project-directory "$PROJECT_DIR" "${args[@]}" config --format json)" ||
    { log "ERROR: cannot read the compose configuration for the CPU check. Nothing was changed."; return 1; }
  src="$(printf '%s' "$config" | python3 -I -c '
import json, posixpath, sys
for s in json.load(sys.stdin).get("services", {}).values():
    path = (s.get("environment") or {}).get("POLICIES_FILE")
    if not path:
        continue
    path = posixpath.normpath(path)
    # The deepest mount that holds the path decides what the service reads.
    mounts = [v for v in s.get("volumes") or []
              if path == v["target"] or path.startswith(v["target"].rstrip("/") + "/")]
    v = max(mounts, key=lambda m: len(m["target"].rstrip("/")), default={})
    if v.get("type") != "bind":
        print("-")
    else:
        rest = posixpath.relpath(path, v["target"])
        print(v["source"] if rest == "." else posixpath.join(v["source"], rest))
    break
')" || { log "ERROR: cannot parse the compose configuration. Nothing was changed."; return 1; }
  if [ -z "$src" ]; then log "POLICIES_FILE is not set, CPU check skipped"; return 0; fi
  if [ "$src" = - ]; then log "WARNING: no bind mount found for POLICIES_FILE, CPU check skipped"; return 0; fi
  src="$(realpath -m -- "$src")"
  label="$src"
  root="$(git -C "$LIVE_DIR" rev-parse --show-toplevel 2>/dev/null || true)"
  rel=""
  if [ -n "$root" ]; then
    git -C "$root" cat-file -e "$COMMIT^{commit}" 2>/dev/null || git -C "$root" fetch --quiet origin ||
      { log "ERROR: cannot fetch $COMMIT for the CPU check. Nothing was changed."; return 1; }
    for f in $COMPOSE_FILES; do
      f="$(realpath -m -- "$f")"
      case "$f" in "$root"/*) f="${f#"$root"/}" ;; *) continue ;; esac
      git -C "$root" ls-files --error-unmatch -- "$f" >/dev/null 2>&1 || continue
      git -C "$root" diff --quiet HEAD "$COMMIT" -- "$f" || moved=1
    done
    if [ "$moved" = 1 ]; then
      log "NOTE: the update changes a compose file; the CPU check used the current mount of POLICIES_FILE"
    fi
    case "$src" in "$root"/*) rel="${src#"$root"/}" ;; esac
  fi
  if [ -n "$rel" ] && git -C "$root" ls-files --error-unmatch -- "$rel" >/dev/null 2>&1 &&
    git -C "$root" diff --quiet HEAD -- "$rel" &&
    { [ "$moved" = 0 ] || git -C "$root" cat-file -e "$COMMIT:$rel" 2>/dev/null; }; then
    # The checkout will replace this file.
    label="$src (at commit $COMMIT)"
    content="$(git -C "$root" show "$COMMIT:$rel")" || { log "ERROR: cannot read $label. Nothing was changed."; return 1; }
  else
    content="$(cat -- "$src")" || { log "ERROR: cannot read $label. Nothing was changed."; return 1; }
  fi
  ncpu="$(docker info --format '{{.NCPU}}' 2>/dev/null || true)"
  case "$ncpu" in
    ''|0|*[!0-9]*) log "ERROR: cannot read the CPU count of the Docker host (docker info). Nothing was changed."; return 1 ;;
  esac
  printf '%s' "$content" | python3 -I -c '
import json, sys
ncpu, path = int(sys.argv[1]), sys.argv[2]
try:
    policies = json.load(sys.stdin).items()
    for n, p in policies:
        c = p.get("cpus")
        if isinstance(c, bool) or not isinstance(c, (int, float)) or not 0 < c < float("inf"):
            sys.exit(f"live-update: ERROR: \"cpus\" of policy \"{n}\" in {path} must be a positive number. Nothing was changed.")
    name, cpus = max(((n, p["cpus"]) for n, p in policies), key=lambda x: x[1])
    over = cpus > ncpu
except (ValueError, TypeError, AttributeError) as e:
    sys.exit(f"live-update: ERROR: cannot read {path}: {e}. Nothing was changed.")
if over:
    sys.exit(f"live-update: ERROR: \"cpus\" of policy \"{name}\" in {path} is {cpus}, but the Docker host has {ncpu} CPUs. "
             "Lower \"cpus\" in that file. Nothing was changed.")
' "$ncpu" "$label"
}

# ------------------------------------------------------------------- steps

step_backup() {
  local f dest old_umask
  # Backups hold secrets: only the owner may read them. Each file keeps its
  # full path below the stamp directory, so equal basenames cannot collide.
  old_umask=$(umask)
  umask 077
  run mkdir -p "$BACKUP_DIR/$STAMP" || { umask "$old_umask"; return 1; }
  for f in $BACKUP_FILES; do
    if [ "$DRY" = 1 ] || [ -e "$f" ]; then
      dest="$BACKUP_DIR/$STAMP/${f#/}"
      run mkdir -p "$(dirname "$dest")" || { umask "$old_umask"; return 1; }
      run cp -a "$f" "$dest" || { umask "$old_umask"; return 1; }
    else
      log "backup: $f does not exist, skipped"
    fi
  done
  umask "$old_umask"
}

step_tag_pre() {
  # Fail closed: every image that is rebuilt needs a current image to tag as :pre,
  # or the rollback could not restore it. Nothing has changed yet at this point.
  local i src
  for i in "${IMAGES[@]}"; do
    if [ "$i" = dns-forwarder ] && ! dns_changed; then continue; fi
    src="$REGISTRY/termiplus-$i:$TAG"
    if [ "$DRY" = 1 ] || image_exists "$src"; then
      run docker tag "$src" "$REGISTRY/termiplus-$i:pre-$STAMP" || return 1
    else
      log "ERROR: image $src is not present, so no :pre image can be made and a rollback is impossible. Nothing was changed. Build or pull that image first."
      return 1
    fi
  done
}

step_checkout() {
  run git -C "$LIVE_DIR" fetch --quiet origin || return 1
  run git -C "$LIVE_DIR" checkout --quiet --detach "$COMMIT" || return 1
}

dns_changed() {
  # True when deploy/dns-forwarder differs between the previous and the new commit,
  # or when that cannot be decided.
  [ -n "$PREV_COMMIT" ] || return 0
  if [ "$DRY" = 1 ]; then
    git -C "$LIVE_DIR" diff --quiet "$PREV_COMMIT" "$COMMIT" -- deploy/dns-forwarder 2>/dev/null && return 1
    return 0
  fi
  ! git -C "$LIVE_DIR" diff --quiet "$PREV_COMMIT" "$COMMIT" -- deploy/dns-forwarder
}

step_build() {
  local rev t
  rev="$COMMIT"
  if [ "$DRY" = 0 ]; then rev="$(git -C "$LIVE_DIR" rev-parse HEAD)"; fi
  for t in gateway sockproxy mcp; do
    run docker build --build-arg "VERSION=$TAG" --build-arg "REVISION=$rev" --target "$t" \
      -t "$REGISTRY/termiplus-$t:$TAG" "$LIVE_DIR" || return 1
  done
  run docker build -t "$REGISTRY/termiplus-terminal:$TAG" "$LIVE_DIR/image" || return 1
  run docker build --build-arg "BASE=$REGISTRY/termiplus-terminal:$TAG" \
    -t "$REGISTRY/termiplus-desktop:$TAG" "$LIVE_DIR/image/desktop" || return 1
  if dns_changed; then
    run docker build -t "$REGISTRY/termiplus-dns-forwarder:$TAG" "$LIVE_DIR/deploy/dns-forwarder" || return 1
  else
    log "deploy/dns-forwarder unchanged, image not rebuilt"
  fi
}

step_up() {
  compose up -d --no-build --remove-orphans
}

step_firewall() {
  run "$SUDO" "$LIVE_DIR/deploy/firewall.sh" --if-needed
}

# One health pass. Prints the reason and returns 1 when something is wrong.
health_once() {
  local ids id name ec state health code bad=0 line
  HEALTH_CALLS=$((HEALTH_CALLS + 1))
  if [ "$DRY" = 1 ]; then
    run docker compose -p "$PROJECT" --project-directory "$PROJECT_DIR" ps -a -q
    run docker inspect --format '{{.Name}} {{.State.Status}} {{.State.ExitCode}} {{if .State.Health}}{{.State.Health.Status}}{{end}}' "<project containers>"
    [ -z "$HEALTH_PROBE" ] || echo "+ $HEALTH_PROBE   (expect $HEALTH_EXPECT)"
    [ -z "$FIREWALL_TIMER" ] || run systemctl is-active --quiet "$FIREWALL_TIMER"
    if [ "$SIMULATE_FAIL" = 1 ] && [ "$HEALTH_CALLS" -le "$HEALTH_RETRIES" ]; then
      log "SIMULATE_FAIL: health check fails (attempt $HEALTH_CALLS)"
      return 1
    fi
    return 0
  fi
  local args=() f
  for f in $COMPOSE_FILES; do args+=(-f "$f"); done
  ids="$(docker compose -p "$PROJECT" --project-directory "$PROJECT_DIR" "${args[@]}" ps -a -q 2>/dev/null || true)"
  if [ -z "$ids" ]; then log "health: no project containers"; return 1; fi
  for id in $ids; do
    line="$(docker inspect --format '{{.Name}} {{.State.Status}} {{.State.ExitCode}} {{if .State.Health}}{{.State.Health.Status}}{{end}}' "$id")"
    read -r name state ec health <<<"$line"
    if [ "$state" = exited ] && [ "$ec" = 0 ]; then continue; fi  # finished one-shot job
    if [ "$state" != running ]; then log "health: $name is $state"; bad=1; continue; fi
    if [ -n "$health" ] && [ "$health" != healthy ]; then log "health: $name is $health"; bad=1; fi
  done
  if [ -n "$HEALTH_PROBE" ]; then
    code="$(bash -c "$HEALTH_PROBE" 2>/dev/null || true)"
    if [ "$code" != "$HEALTH_EXPECT" ]; then log "health: probe returned '${code}', expected $HEALTH_EXPECT"; bad=1; fi
  fi
  if [ -n "$FIREWALL_TIMER" ] && ! systemctl is-active --quiet "$FIREWALL_TIMER"; then
    log "health: $FIREWALL_TIMER is not active"; bad=1
  fi
  return "$bad"
}

health_wait() {
  local n=1
  while :; do
    if health_once; then log "health OK"; return 0; fi
    # A dry run never waits: one simulated attempt is enough.
    if [ "$n" -ge "$HEALTH_RETRIES" ] || [ "$DRY" = 1 ]; then
      return 1
    fi
    n=$((n + 1))
    sleep "$HEALTH_INTERVAL"
  done
}

deploy() {
  local s
  for s in backup tag_pre checkout build up firewall health; do
    CURRENT_STEP="$s"
    log "step: $s"
    if [ "$s" = health ]; then health_wait || { FAILED_STEP=health; return 1; }
    else "step_$s" || { FAILED_STEP="$s"; return 1; }
    fi
    # From here a rollback is possible. A signal rolls back instead of leaving a half-updated stack.
    if [ "$s" = tag_pre ]; then trap 'on_signal' TERM INT HUP; fi
  done
}

# on_signal: roll back, exit 3 when healthy again, else 2. Further signals are ignored during the rollback.
on_signal() {
  trap '' TERM INT HUP
  FAILED_STEP="signal"
  log "interrupted by a signal at step ${CURRENT_STEP:-unknown}, rolling back"
  if rollback; then
    log "SUMMARY: update to $COMMIT was interrupted; rolled back to ${PREV_COMMIT:-unknown}, health OK"
    exit 3
  else
    log "SUMMARY: update to $COMMIT was interrupted and the stack is NOT healthy after the rollback; manual action needed"
  fi
  exit 2
}

# Copy the files saved by step_backup back to their places (mode and owner kept
# as far as the user running the script can).
restore_backup() {
  local f src rc=0
  for f in $BACKUP_FILES; do
    src="$BACKUP_DIR/$STAMP/${f#/}"
    if [ "$DRY" = 1 ] || [ -e "$src" ]; then
      run cp -a "$src" "$f" || { log "restore of $f failed"; rc=1; }
    fi
  done
  return "$rc"
}

rollback() {
  local i pre rc=0
  log "ROLLBACK to ${PREV_COMMIT:-unknown} (images :pre-$STAMP)"
  for i in "${IMAGES[@]}"; do
    pre="$REGISTRY/termiplus-$i:pre-$STAMP"
    if [ "$DRY" = 1 ] || image_exists "$pre"; then
      run docker tag "$pre" "$REGISTRY/termiplus-$i:$TAG" || rc=1
    fi
  done
  if [ -n "$PREV_COMMIT" ]; then
    run git -C "$LIVE_DIR" checkout --quiet --detach "$PREV_COMMIT" || rc=1
  else
    log "previous commit unknown, checkout not reverted"; rc=1
  fi
  restore_backup || rc=1
  step_up || rc=1
  step_firewall || rc=1
  SIMULATE_FAIL=0
  health_wait || rc=1
  return "$rc"
}

# update_owui_tool: never fails the deploy, the stack is already healthy here.
update_owui_tool() {
  [ -n "$OWUI_CONTAINER" ] || return 0
  run python3 -I "$LIVE_DIR/integrations/openwebui/update_tool.py" --container "$OWUI_CONTAINER" \
    --backup "$BACKUP_DIR/$STAMP/termiplus_workspaces.py" ||
    log "WARNING: the Open WebUI tool was not updated; see integrations/openwebui/README.md"
}

# -------------------------------------------------------------------- main

if [ "$DRY" = 1 ]; then log "DRY RUN, nothing is executed"; fi
PREV_COMMIT="$(git -C "$LIVE_DIR" rev-parse HEAD 2>/dev/null || true)"
log "target $COMMIT, previous ${PREV_COMMIT:-unknown}, stamp $STAMP"
check_cpus || exit 64

if deploy; then
  trap - TERM INT HUP
  OWUI_TARGET=""
  pin="$LIVE_DIR/test/integration/owui-browser/run.sh"
  if [ "$DRY" = 0 ] && [ -f "$pin" ]; then
    # shellcheck disable=SC2016 # the ${...} is literal text in run.sh
    OWUI_TARGET="$(sed -n 's/^OWUI_IMAGE="\${OWUI_IMAGE:-ghcr\.io\/open-webui\/open-webui:\([0-9][0-9.]*\)-slim}"$/\1/p' "$pin" | head -n1)"
  fi
  log "deployed $COMMIT, healthy"
  update_owui_tool
  echo "OWUI_TARGET_VERSION=$OWUI_TARGET"
  exit 0
fi

trap '' TERM INT HUP   # nothing may interrupt the rollback
log "FAILED at step: $FAILED_STEP"
if rollback; then
  log "rolled back to ${PREV_COMMIT:-unknown}, health OK. SUMMARY: update to $COMMIT failed at $FAILED_STEP, old version restored"
  exit 1
fi
log "SUMMARY: update to $COMMIT failed at $FAILED_STEP and the stack is NOT healthy after the rollback; manual action needed"
exit 2
