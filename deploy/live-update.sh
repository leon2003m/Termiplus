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
# Only one update runs per LIVE_DIR: a second one stops with exit 64.
#
# Steps: back up config files, tag the images that the services run now
# :pre-<stamp> (a missing image stops the run), check out <commit> in LIVE_DIR
# (detached), build images, compose up, firewall --if-needed, health checks. A
# failed backup or tag step stops the run: the stack was not touched, so there is
# no rollback. On any later failure: retag the pre images, check out
# the previous commit, restore BACKUP_FILES from the backup, compose up, firewall, health checks again.
#
# The health checks also want a container of every service of the compose
# configuration, and compare the image IDs of the termiplus services with the
# images of this build (after a rollback: with the images that ran before).
#
# The health checks also ask the sign-in proxies from the Docker host, at their
# containers' own addresses (no published port, needs curl): without a token
# mcp-auth must answer 401, and without a cookie desk-auth must answer 302, 401
# or 403. Only services that the compose configuration has are asked.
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
#   AUTH_PROBE      1 (default) asks mcp-auth and desk-auth as described above;
#                   0 = skip, for hosts that cannot reach container addresses
#                   (rootless Docker, Docker Desktop)
#   FIREWALL_INSTALL  path of the installed copy of firewall.sh. Set it to
#                   /opt/termiplus/deploy/firewall.sh, the path that
#                   deploy/install-firewall.sh uses (default: none, a warning, and root
#                   runs LIVE_DIR/deploy/firewall.sh). The script of the deployed commit
#                   is installed there as root:root 0755 when it differs, its sha256
#                   is printed, and that copy runs. The rollback installs the
#                   previous commit's script. Its directory and all parents must be
#                   owned by root and not group or world writable, without symlinks.
#                   SUDO then also runs mktemp, cp, chown, chmod, mv, rm and env.
#   EGRESS_RULES_FILE, DNS_UPSTREAM, FORWARDER_IP
#                   only with FIREWALL_INSTALL: passed to the installed copy.
#                   Unset: the Environment= of termiplus-firewall.service, so this
#                   run uses the same values as the units; unset there too: the
#                   script's own defaults (files next to the installed copy).
#   OWUI_CONTAINER  Open WebUI container on this host. If set, the termiplus tool in it
#                   is updated after a healthy deploy (default: none). A failure is only
#                   reported: the stack stays deployed and the exit code stays 0.
#
# Signals: after the images are tagged :pre, SIGTERM, SIGINT and SIGHUP start the
# rollback. The script then exits 3 (rolled back, healthy) or 2 (still unhealthy).
#
# Exit codes: 0 deployed and healthy; 1 failed, rolled back, healthy again;
# 2 failed or interrupted, and still unhealthy after the rollback; 3 interrupted
# by a signal, rolled back, healthy again; 64 refused (usage, config, another
# update runs, a failed check, backup or :pre tag): the stack was not changed.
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
AUTH_PROBE="${AUTH_PROBE:-1}"
case "$AUTH_PROBE" in 0|1) ;; *) echo "AUTH_PROBE must be 0 or 1" >&2; exit 64 ;; esac
FIREWALL_INSTALL="${FIREWALL_INSTALL:-}"
FIREWALL_REV=""
FIREWALL_ENV=()

# The PID keeps two runs in the same second apart.
STAMP="$(date +%Y%m%d-%H%M%S)-$$"
IMAGES=(gateway sockproxy mcp dns-forwarder terminal desktop)
# Image IDs by short image name: PRE_ID ran before the update, WANT_ID must run now.
declare -A PRE_ID=() WANT_ID=()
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
image_id() { docker image inspect --format '{{.Id}}' "$1" 2>/dev/null || true; }

# compose_read: a compose command that only reads. Not for dry runs.
compose_read() {
  local args=() f
  for f in $COMPOSE_FILES; do args+=(-f "$f"); done
  docker compose -p "$PROJECT" --project-directory "$PROJECT_DIR" "${args[@]}" "$@"
}

# One line "service name" for each service that the compose configuration wants to
# run. The name is the short name of a termiplus image (see IMAGES), else "-".
service_list() {
  # The rendered configuration can hold secrets: never print it.
  compose_read config --format json 2>/dev/null | python3 -I -c '
import json, sys
prefix, names = sys.argv[1] + "/termiplus-", sys.argv[2:]
for name, s in (json.load(sys.stdin).get("services") or {}).items():
    if s.get("scale") == 0 or (s.get("deploy") or {}).get("replicas") == 0:
        continue
    path, slash, last = (s.get("image") or "").split("@")[0].rpartition("/")
    repo = path + slash + last.split(":")[0]
    short = repo[len(prefix):] if repo.startswith(prefix) else ""
    print(name, short if short in names else "-")
' "$REGISTRY" "${IMAGES[@]}"
}

# Read the image ID that each termiplus service runs. A tag can have moved since
# the last deploy, so the tag does not tell what a rollback must restore.
read_deployed() {
  local list svc name ids c id
  if [ "$DRY" = 1 ]; then log "dry run: the images of the running services are not read"; return 0; fi
  list="$(service_list)" || { log "ERROR: cannot read the compose services. Nothing was changed."; return 1; }
  while read -r svc name <&3; do
    if [ -z "$svc" ] || [ "$name" = - ]; then continue; fi
    ids="$(compose_read ps -a -q "$svc")" || { log "ERROR: cannot list the containers of $svc. Nothing was changed."; return 1; }
    for c in $ids; do
      id="$(docker inspect --format '{{.Image}}' "$c" || true)"
      if [ -z "$id" ]; then log "ERROR: cannot read the image of $svc. Nothing was changed."; return 1; fi
      if [ "${PRE_ID[$name]:-$id}" != "$id" ]; then
        log "ERROR: the services run two different termiplus-$name images, so a rollback could not restore both. Nothing was changed. Run docker compose up for this stack first."
        return 1
      fi
      PRE_ID[$name]="$id"
    done
  done 3<<<"$list"
}

# Every service has a container, and the termiplus services run the images in
# WANT_ID. $1: output of service_list.
check_services() {
  local svc name ids c id want bad=0
  while read -r svc name <&3; do
    [ -n "$svc" ] || continue
    ids="$(compose_read ps -a -q "$svc" 2>/dev/null || true)"
    if [ -z "$ids" ]; then log "health: service $svc has no container"; bad=1; continue; fi
    [ "$name" != - ] || continue
    want="${WANT_ID[$name]:-$(image_id "$REGISTRY/termiplus-$name:$TAG")}"
    for c in $ids; do
      id="$(docker inspect --format '{{.Image}}' "$c" 2>/dev/null || true)"
      if [ -z "$id" ] || [ "$id" != "$want" ]; then
        log "health: service $svc runs image '${id}', expected '${want}'"; bad=1
      fi
    done
  done 3<<<"$1"
  return "$bad"
}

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

# Stop before any change when the sign-in check could not run.
check_auth_tools() {
  local services args=() f
  [ "$DRY" = 0 ] && [ "$AUTH_PROBE" = 1 ] || return 0
  command -v curl >/dev/null 2>&1 && return 0
  for f in $COMPOSE_FILES; do args+=(-f "$f"); done
  services="$(docker compose -p "$PROJECT" --project-directory "$PROJECT_DIR" "${args[@]}" config --services 2>/dev/null)" ||
    { log "ERROR: cannot list the compose services. Nothing was changed."; return 1; }
  grep -qxE 'mcp-auth|desk-auth' <<<"$services" || return 0
  log "ERROR: curl is needed to check the sign-in proxies (or set AUTH_PROBE=0). Nothing was changed."
  return 1
}

# Root runs the installed copy, so nobody else may be able to replace it: its
# directory and every parent belong to root and are not group or world writable.
firewall_target_ok() {
  local dir d owner mode
  case "$FIREWALL_INSTALL" in
    /*/) log "ERROR: FIREWALL_INSTALL must name a file"; return 1 ;;
    /*) ;;
    *) log "ERROR: FIREWALL_INSTALL must be an absolute path"; return 1 ;;
  esac
  dir="$(dirname -- "$FIREWALL_INSTALL")"
  if [ "$(realpath -e -- "$dir" 2>/dev/null)" != "$dir" ]; then
    log "ERROR: the directory of FIREWALL_INSTALL must exist and be a plain path without symlinks: $dir"; return 1
  fi
  if [ -d "$FIREWALL_INSTALL" ]; then log "ERROR: FIREWALL_INSTALL is a directory"; return 1; fi
  d="$dir"
  while :; do
    read -r owner mode <<<"$(stat -c '%u %a' -- "$d" 2>/dev/null)"
    if [ "$owner" != 0 ] || [ -z "$mode" ] || (( 8#$mode & 8#022 )); then
      log "ERROR: $d must be owned by root and not group or world writable (FIREWALL_INSTALL)"; return 1
    fi
    [ "$d" != / ] || return 0
    d="$(dirname -- "$d")"
  done
}

# The values the installed copy needs to read the same files as the units do.
# Without them it looks next to itself, like a unit without a drop-in.
firewall_env() {
  local unit words w k
  FIREWALL_ENV=()
  unit="$(systemctl show --property=Environment --value termiplus-firewall.service 2>/dev/null || true)"
  words="$(printf '%s' "$unit" | python3 -I -c 'import shlex, sys; print("\n".join(shlex.split(sys.stdin.read())))')" ||
    { log "ERROR: cannot read the environment of termiplus-firewall.service"; return 1; }
  for k in EGRESS_RULES_FILE DNS_UPSTREAM FORWARDER_IP; do
    if [ -n "${!k:-}" ]; then FIREWALL_ENV+=("$k=${!k}"); continue; fi
    while IFS= read -r w; do
      case "$w" in "$k="?*) FIREWALL_ENV+=("$w") ;; esac
    done <<<"$words"
  done
}

# Put the firewall.sh of commit FIREWALL_REV at FIREWALL_INSTALL.
install_firewall() {
  local staged tmp dir
  if [ "$DRY" = 1 ]; then
    run "$SUDO" install "firewall.sh of ${FIREWALL_REV:-unknown}" "$FIREWALL_INSTALL"
    return 0
  fi
  firewall_target_ok || return 1
  [ -n "$FIREWALL_REV" ] || { log "ERROR: no commit to take firewall.sh from"; return 1; }
  staged="$(mktemp)" || return 1
  # From the commit, not from the work tree.
  if ! git -C "$LIVE_DIR" cat-file blob "$FIREWALL_REV:./deploy/firewall.sh" >"$staged" || [ ! -s "$staged" ]; then
    log "ERROR: cannot read deploy/firewall.sh of $FIREWALL_REV"; rm -f "$staged"; return 1
  fi
  if [ -L "$FIREWALL_INSTALL" ] || ! cmp -s "$staged" "$FIREWALL_INSTALL" ||
    [ "$(stat -c '%u:%g %a' -- "$FIREWALL_INSTALL" 2>/dev/null)" != "0:0 755" ]; then
    # A temporary file in the same directory, then rename: the units and a
    # running watcher never see a half written script.
    dir="$(dirname -- "$FIREWALL_INSTALL")"
    tmp="$("$SUDO" mktemp "$dir/.firewall.XXXXXX")" || { rm -f "$staged"; return 1; }
    if ! { "$SUDO" cp -- "$staged" "$tmp" && "$SUDO" chown 0:0 "$tmp" && "$SUDO" chmod 0755 "$tmp" &&
      "$SUDO" mv -fT -- "$tmp" "$FIREWALL_INSTALL"; }; then
      log "ERROR: cannot install $FIREWALL_INSTALL"; "$SUDO" rm -f -- "$tmp"; rm -f "$staged"; return 1
    fi
    log "installed firewall.sh of $FIREWALL_REV to $FIREWALL_INSTALL"
  fi
  rm -f "$staged"
  log "firewall.sh sha256 $(sha256sum <"$FIREWALL_INSTALL" | cut -d ' ' -f 1) ($FIREWALL_INSTALL)"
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
      # Under its final name a backup is always complete.
      if ! { run cp -a "$f" "$dest.part" && run mv -T "$dest.part" "$dest"; }; then
        log "ERROR: cannot back up $f. The stack was not changed."
        run rm -rf "$dest.part"
        umask "$old_umask"
        return 1
      fi
    else
      log "backup: $f does not exist, skipped"
    fi
  done
  umask "$old_umask"
}

step_tag_pre() {
  # Fail closed: every image that is rebuilt needs an image to tag as :pre, or the
  # rollback could not restore it. Tagged is the image that the service runs; the
  # current tag only when no service runs the image (terminal and desktop).
  local i src
  for i in "${IMAGES[@]}"; do
    src="${PRE_ID[$i]:-}"
    if [ -z "$src" ]; then
      if [ "$i" = dns-forwarder ] && ! dns_changed; then continue; fi
      src="$REGISTRY/termiplus-$i:$TAG"
    fi
    if [ "$DRY" = 1 ] || image_exists "$src"; then
      run docker tag "$src" "$REGISTRY/termiplus-$i:pre-$STAMP" ||
        { log "ERROR: cannot tag image $src. The stack was not changed."; return 1; }
      [ "$DRY" = 1 ] || PRE_ID[$i]="${PRE_ID[$i]:-$(image_id "$src")}"
    else
      log "ERROR: image $src (termiplus-$i) is not present, so no :pre image can be made and a rollback is impossible. The stack was not changed. Build or pull that image first."
      return 1
    fi
  done
}

# check_local_changes: a local change in a file that the update changes too makes
# the checkout fail after the backup, on every run. Stop before that.
check_local_changes() {
  local f changed conflicts paths=()
  [ "$DRY" = 0 ] || return 0
  git -C "$LIVE_DIR" fetch --quiet origin || { log "ERROR: cannot fetch from origin. Nothing was changed."; return 1; }
  changed="$(git -C "$LIVE_DIR" diff --name-only HEAD)" ||
    { log "ERROR: cannot read the local changes in $LIVE_DIR. Nothing was changed."; return 1; }
  [ -n "$changed" ] || return 0
  while IFS= read -r f; do paths+=(":(top)$f"); done <<<"$changed"
  conflicts="$(git -C "$LIVE_DIR" diff --name-only HEAD "$COMMIT" -- "${paths[@]}")" ||
    { log "ERROR: cannot compare $LIVE_DIR with $COMMIT. Nothing was changed."; return 1; }
  [ -n "$conflicts" ] || return 0
  log "ERROR: these files have local changes in $LIVE_DIR, and $COMMIT changes them too: ${conflicts//$'\n'/, }. Nothing was changed. Save your version, restore the file with git checkout, run the update again, and then merge your changes."
  return 1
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
  # The builder of the repository: it selects deploy/workspace-packages.lock and
  # refuses a stale or missing one. Its own DRY_RUN would build nothing.
  run env -u DRY_RUN "$LIVE_DIR/image/build-desktop.sh" "$REGISTRY/termiplus-desktop:$TAG" \
    "$REGISTRY/termiplus-terminal:$TAG" || return 1
  if dns_changed; then
    run docker build -t "$REGISTRY/termiplus-dns-forwarder:$TAG" "$LIVE_DIR/deploy/dns-forwarder" || return 1
  else
    log "deploy/dns-forwarder unchanged, image not rebuilt"
    # Keep the image that runs, also when the tag has moved.
    if [ -n "${PRE_ID[dns-forwarder]:-}" ]; then
      run docker tag "$REGISTRY/termiplus-dns-forwarder:pre-$STAMP" "$REGISTRY/termiplus-dns-forwarder:$TAG" || return 1
    fi
  fi
  [ "$DRY" = 1 ] || for t in "${IMAGES[@]}"; do WANT_ID[$t]="$(image_id "$REGISTRY/termiplus-$t:$TAG")"; done
}

step_up() {
  compose up -d --no-build --remove-orphans
}

step_firewall() {
  if [ -z "$FIREWALL_INSTALL" ]; then
    run "$SUDO" "$LIVE_DIR/deploy/firewall.sh" --if-needed
    return
  fi
  install_firewall || return 1
  firewall_env || return 1
  if [ "${#FIREWALL_ENV[@]}" -gt 0 ]; then
    run "$SUDO" env "${FIREWALL_ENV[@]}" "$FIREWALL_INSTALL" --if-needed
  else
    run "$SUDO" "$FIREWALL_INSTALL" --if-needed
  fi
}

# probe_proxy <service> <path> <regex of good status codes>: ask the service at
# its container's own addresses; the first address that answers counts.
probe_proxy() {
  local ids id ips ip code args=() f
  for f in $COMPOSE_FILES; do args+=(-f "$f"); done
  ids="$(docker compose -p "$PROJECT" --project-directory "$PROJECT_DIR" "${args[@]}" ps -q "$1" 2>/dev/null || true)"
  if [ -z "$ids" ]; then log "health: $1 has no running container"; return 1; fi
  for id in $ids; do
    code=000
    ips="$(docker inspect --format '{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}' "$id" 2>/dev/null || true)"
    for ip in $ips; do
      code="$(curl -s -o /dev/null -w '%{http_code}' --noproxy '*' --connect-timeout 2 --max-time 5 "http://$ip:4180$2" 2>/dev/null || true)"
      [ "$code" = 000 ] || break
    done
    if ! [[ "$code" =~ ^($3)$ ]]; then
      log "health: $1 answered '$code' without sign-in, expected $3"; return 1
    fi
  done
}

probe_auth() {
  local services args=() f bad=0
  [ "$AUTH_PROBE" = 1 ] || return 0
  for f in $COMPOSE_FILES; do args+=(-f "$f"); done
  # Service names only: the rendered configuration can hold secrets.
  services="$(docker compose -p "$PROJECT" --project-directory "$PROJECT_DIR" "${args[@]}" config --services 2>/dev/null)" ||
    { log "health: cannot list the compose services"; return 1; }
  if grep -qx mcp-auth <<<"$services"; then probe_proxy mcp-auth / '401' || bad=1; fi
  if grep -qx desk-auth <<<"$services"; then probe_proxy desk-auth /ui/ '302|401|403' || bad=1; fi
  return "$bad"
}

# One health pass. Prints the reason and returns 1 when something is wrong.
# $1: output of service_list.
health_once() {
  local ids id name ec state health code bad=0 line
  HEALTH_CALLS=$((HEALTH_CALLS + 1))
  if [ "$DRY" = 1 ]; then
    run docker compose -p "$PROJECT" --project-directory "$PROJECT_DIR" ps -a -q
    run docker inspect --format '{{.Name}} {{.State.Status}} {{.State.ExitCode}} {{if .State.Health}}{{.State.Health.Status}}{{end}}' "<project containers>"
    [ -z "$HEALTH_PROBE" ] || echo "+ $HEALTH_PROBE   (expect $HEALTH_EXPECT)"
    [ "$AUTH_PROBE" = 0 ] || echo "+ ask mcp-auth (expect 401) and desk-auth (expect 302, 401 or 403), when present"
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
  check_services "$1" || bad=1
  probe_auth || bad=1
  if [ -n "$FIREWALL_TIMER" ] && ! systemctl is-active --quiet "$FIREWALL_TIMER"; then
    log "health: $FIREWALL_TIMER is not active"; bad=1
  fi
  return "$bad"
}

health_wait() {
  local n=1 list=""
  if [ "$DRY" = 0 ]; then
    list="$(service_list)" || { log "health: cannot read the compose services"; return 1; }
  fi
  while :; do
    if health_once "$list"; then log "health OK"; return 0; fi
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
  FIREWALL_REV="$COMMIT"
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
      # A directory gets exactly the saved content. The directory itself stays,
      # because a container can have it mounted.
      if [ -d "$src" ] && [ ! -L "$src" ] && [ -d "$f" ] && [ ! -L "$f" ]; then
        run find "$f" -mindepth 1 -delete || { log "restore of $f failed"; rc=1; continue; }
      fi
      run cp -aT "$src" "$f" || { log "restore of $f failed"; rc=1; }
    fi
  done
  return "$rc"
}

rollback() {
  local i pre rc=0
  WANT_ID=()
  for i in "${!PRE_ID[@]}"; do WANT_ID[$i]="${PRE_ID[$i]}"; done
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
  FIREWALL_REV="$PREV_COMMIT"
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

if [ "$DRY" = 1 ]; then log "DRY RUN, nothing is executed"; else
  # One update at a time for this checkout, scheduled or by hand. The lock is on the
  # directory itself, needs no file, and ends with this process.
  [ -d "$LIVE_DIR" ] || { log "ERROR: LIVE_DIR is not a directory"; exit 64; }
  exec {LOCK_FD}<"$LIVE_DIR"
  flock -n "$LOCK_FD" || { log "ERROR: another update of $LIVE_DIR runs (or flock is missing). Nothing was changed."; exit 64; }
fi
PREV_COMMIT="$(git -C "$LIVE_DIR" rev-parse HEAD 2>/dev/null || true)"
log "target $COMMIT, previous ${PREV_COMMIT:-unknown}, stamp $STAMP"
check_cpus || exit 64
check_auth_tools || exit 64
check_local_changes || exit 64
if [ -z "$FIREWALL_INSTALL" ]; then
  log "WARNING: FIREWALL_INSTALL is not set, so root runs firewall.sh from the checkout $LIVE_DIR. Who can write there can become root. Run deploy/install-firewall.sh once and set FIREWALL_INSTALL=/opt/termiplus/deploy/firewall.sh. See docs/admin-hardening.md."
fi
if [ -n "$FIREWALL_INSTALL" ] && [ "$DRY" = 0 ]; then
  firewall_target_ok || { log "Nothing was changed."; exit 64; }
fi
read_deployed || exit 64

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
case "$FAILED_STEP" in
  backup|tag_pre)
    # Nothing live has changed. A rollback would only add risk.
    log "SUMMARY: update to $COMMIT stopped at $FAILED_STEP, the running stack was not changed"
    exit 64 ;;
esac
if rollback; then
  log "rolled back to ${PREV_COMMIT:-unknown}, health OK. SUMMARY: update to $COMMIT failed at $FAILED_STEP, old version restored"
  exit 1
fi
log "SUMMARY: update to $COMMIT failed at $FAILED_STEP and the stack is NOT healthy after the rollback; manual action needed"
exit 2
