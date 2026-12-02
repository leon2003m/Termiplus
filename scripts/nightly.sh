#!/usr/bin/env bash
# shellcheck disable=SC2317,SC2153 # functions run from traps; VM_START is a config key
# Nightly upstream update: detect new Open WebUI / Open Terminal releases, bump
# the pins, run every check (make check plus the browser E2E in a disposable
# VM) and, only if all is green, merge to dev through the Forgejo API and
# optionally deploy.
#
#   NIGHTLY_CONF=/path/to/nightly.conf scripts/nightly.sh [--dry-run] [--force-window]
#
#   --dry-run       run the guards and the detection, print the plan, change nothing
#                   (no fetch, no worktree, no VM, no push, no notification)
#   --force-window  ignore WINDOW_START / LATEST_START (manual runs). All other
#                   guards and the hard stop still apply.
#
# Exit codes: 0 done or quietly skipped, 1 red run or error, 64 usage/config.
#
# Config file: shell KEY=value lines (sourced; keep it private, mode 600).
# Required keys have no default.
#
#   Repository
#     REPO_DIR        git clone with remote "origin" used to create worktrees
#                     (default: the repository that holds this script)
#     WORK_DIR        (required) path of the temporary worktree; it is removed at the end
#     STATE_DIR       (required) holds the state file (last green dev commit) and the log
#     ARTIFACT_DIR    (required) base dir; each run writes to <dir>/<YYYY-MM-DD-HHMM>
#     GIT_NAME, GIT_EMAIL  author of the bump commit (default: git config of REPO_DIR)
#
#   Guards (each one ends the run quietly with a logged reason)
#     WINDOW_START    earliest start, HH:MM            (default 01:00)
#     LATEST_START    no new run starts after, HH:MM   (default 01:50)
#     LOCK_FILE       flock file                       (default $STATE_DIR/nightly.lock)
#     IDLE_GUARD      1 = skip while the owner has an active, non-idle graphical
#                     session (loginctl); 0 = off      (default 1)
#     BUSY_FILE       marker file; line 1 = expiry epoch (seconds). Ignored, with a
#                     warning, when missing/unparsable/expired or older than 12 h.
#                     (default: empty = no busy guard)
#     MIN_MEM_GB      minimum MemAvailable in GB       (default 9)
#     GAME_PATTERN    ERE for pgrep -f; a match = a game runs (default: Steam
#                     games, gamescope, wine, proton)
#
#   Time limits
#     HARD_STOP       HH:MM; if the check/VM step still runs then, the VM is stopped
#                     and the run ends as "timeout" (default 03:20)
#     MAX_MINUTES     upper limit of the run in minutes, also applied (default 120)
#
#   VM
#     VM_START        (required) command that starts the VM
#     VM_STOP         (required) command that stops the VM; always runs at the end
#     VM_SSH          (required) ssh command prefix for the VM (as for remote.sh)
#     VM_WAIT_SECONDS seconds to wait for ssh        (default 300)
#     E2E_ARGS        run.sh arguments               (default all)
#     CHECK_CMD       local checks in WORK_DIR       (default make check)
#
#   Forgejo and merge
#     FORGE_API       (required) command that calls the Forgejo API with auth, used as
#                     $FORGE_API METHOD PATH [curl options]
#     FORGE_OWNER, FORGE_REPO  (required) repository of the pull request
#     CI_WAIT_MINUTES wait for the required CI on the PR commit (default 45)
#     CI_POLL_SECONDS poll interval                  (default 30)
#
#   Deploy and reporting
#     AUTO_DEPLOY     1 = run deploy after the merge (default 0)
#     LIVE_UPDATE_CONF  config file for deploy/live-update.sh (needed when AUTO_DEPLOY=1)
#     OWUI_HOOK       command called as $OWUI_HOOK <version> after a successful live
#                     update when the Open WebUI version changed (only the version
#                     is passed). Skipped when empty.
#     NOTIFY          command called as $NOTIFY "<text>" (default: none)
#
# Messages never contain config values. Keep tokens out of this file; FORGE_API
# and NOTIFY must authenticate by themselves.
set -euo pipefail
export LC_ALL=C

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
DRY=0
FORCE_WINDOW=0
while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) DRY=1 ;;
    --force-window) FORCE_WINDOW=1 ;;
    -h|--help) sed -n '2,12p' "$0"; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 64 ;;
  esac
  shift
done

: "${NIGHTLY_CONF:?set NIGHTLY_CONF to the config file}"
[ -f "$NIGHTLY_CONF" ] || { echo "config file not found" >&2; exit 64; }
# shellcheck disable=SC1090
. "$NIGHTLY_CONF"

for k in WORK_DIR STATE_DIR ARTIFACT_DIR; do
  [ -n "${!k:-}" ] || { echo "config key $k is required" >&2; exit 64; }
done
if [ "$DRY" = 0 ]; then
  for k in VM_START VM_STOP VM_SSH FORGE_API FORGE_OWNER FORGE_REPO; do
    [ -n "${!k:-}" ] || { echo "config key $k is required" >&2; exit 64; }
  done
fi

REPO_DIR="${REPO_DIR:-$(cd "$SCRIPT_DIR/.." && pwd)}"
WINDOW_START="${WINDOW_START:-01:00}"
LATEST_START="${LATEST_START:-01:50}"
HARD_STOP="${HARD_STOP:-03:20}"
MAX_MINUTES="${MAX_MINUTES:-120}"
LOCK_FILE="${LOCK_FILE:-$STATE_DIR/nightly.lock}"
IDLE_GUARD="${IDLE_GUARD:-1}"
BUSY_FILE="${BUSY_FILE:-}"
MIN_MEM_GB="${MIN_MEM_GB:-9}"
MEMINFO_FILE="${MEMINFO_FILE:-/proc/meminfo}"
GAME_PATTERN="${GAME_PATTERN:-steamapps/common/|gamescope|(^|/)wineserver|(^|/)wine(64)?(-preloader)?( |$)|proton|pressure-vessel}"
VM_WAIT_SECONDS="${VM_WAIT_SECONDS:-300}"
E2E_ARGS="${E2E_ARGS:-all}"
CHECK_CMD="${CHECK_CMD:-make check}"
CI_WAIT_MINUTES="${CI_WAIT_MINUTES:-45}"
CI_POLL_SECONDS="${CI_POLL_SECONDS:-30}"
AUTO_DEPLOY="${AUTO_DEPLOY:-0}"
LIVE_UPDATE_CONF="${LIVE_UPDATE_CONF:-}"
OWUI_HOOK="${OWUI_HOOK:-}"
NOTIFY="${NOTIFY:-}"
BUSY_MAX_AGE=$((12 * 3600))

HM_RE='^([01][0-9]|2[0-3]):[0-5][0-9]$'
for v in WINDOW_START LATEST_START HARD_STOP; do
  [[ "${!v}" =~ $HM_RE ]] || { echo "$v must be HH:MM" >&2; exit 64; }
done

STAMP="$(date +%Y-%m-%d-%H%M)"
NOW="$(date +%s)"
mkdir -p "$STATE_DIR"
LOG_FILE="$STATE_DIR/nightly.log"
STATE_FILE="$STATE_DIR/last-green"

log() {
  local line
  line="$(date '+%F %T') nightly: $*"
  echo "$line" >&2
  if [ "$DRY" = 0 ]; then echo "$line" >>"$LOG_FILE"; fi
}

quiet_exit() { log "skip: $*"; exit 0; }

notify() {
  if [ "$DRY" = 1 ]; then log "would notify: $1"; return 0; fi
  if [ -z "$NOTIFY" ]; then return 0; fi
  # shellcheck disable=SC2086
  $NOTIFY "$1" || log "notify command failed"
}

hm_epoch() { date -d "today $1" +%s; }

# ------------------------------------------------------------------ guards

guard_window() {
  [ "$FORCE_WINDOW" = 0 ] || { log "window guard bypassed (--force-window)"; return 0; }
  local a b
  a="$(hm_epoch "$WINDOW_START")"
  b="$(hm_epoch "$LATEST_START")"
  if [ "$NOW" -lt "$a" ] || [ "$NOW" -gt "$b" ]; then
    quiet_exit "outside the start window $WINDOW_START-$LATEST_START"
  fi
}

guard_lock() {
  exec 9>"$LOCK_FILE"
  flock -n 9 || quiet_exit "another run holds the lock"
}

guard_idle() {
  [ "$IDLE_GUARD" = 1 ] || { log "idle guard off"; return 0; }
  command -v loginctl >/dev/null 2>&1 || { log "loginctl not found, idle guard cannot check"; return 0; }
  local id info active type idle
  while read -r id _; do
    [ -n "$id" ] || continue
    info="$(loginctl show-session "$id" -p Active -p Type -p IdleHint 2>/dev/null || true)"
    active="$(sed -n 's/^Active=//p' <<<"$info")"
    type="$(sed -n 's/^Type=//p' <<<"$info")"
    idle="$(sed -n 's/^IdleHint=//p' <<<"$info")"
    if [ "$active" = yes ] && { [ "$type" = x11 ] || [ "$type" = wayland ]; } && [ "$idle" = no ]; then
      quiet_exit "owner is active (graphical session $id)"
    fi
  done < <(loginctl list-sessions --no-legend 2>/dev/null || true)
}

guard_busy() {
  [ -n "$BUSY_FILE" ] || return 0
  [ -e "$BUSY_FILE" ] || return 0
  local exp mt
  exp="$(head -n1 "$BUSY_FILE" 2>/dev/null | tr -d '[:space:]' || true)"
  if ! [[ "$exp" =~ ^[0-9]+$ ]]; then
    log "warning: busy marker ignored, first line is not an expiry epoch"; return 0
  fi
  mt="$(stat -c %Y "$BUSY_FILE" 2>/dev/null || echo 0)"
  if [ $((NOW - mt)) -gt "$BUSY_MAX_AGE" ]; then
    log "warning: busy marker ignored, file is older than 12 h"; return 0
  fi
  if [ "$exp" -le "$NOW" ]; then
    log "warning: busy marker ignored, it expired"; return 0
  fi
  quiet_exit "busy marker is set (expires in $((exp - NOW)) s)"
}

guard_mem() {
  local kb gb ok
  kb="$(awk '/^MemAvailable:/ {print $2}' "$MEMINFO_FILE")"
  [[ "$kb" =~ ^[0-9]+$ ]] || { log "cannot read MemAvailable"; exit 1; }
  gb="$(awk -v k="$kb" 'BEGIN {printf "%.1f", k/1048576}')"
  ok="$(awk -v k="$kb" -v m="$MIN_MEM_GB" 'BEGIN {print (k/1048576 >= m) ? 1 : 0}')"
  [ "$ok" = 1 ] || quiet_exit "MemAvailable ${gb} GB is below MIN_MEM_GB=${MIN_MEM_GB}"
}

guard_games() {
  local hit
  hit="$(pgrep -f -- "$GAME_PATTERN" 2>/dev/null | head -n1 || true)"
  [ -z "$hit" ] || quiet_exit "a game process matches GAME_PATTERN (pid $hit)"
}

guard_window
guard_lock
guard_idle
guard_busy
guard_mem
guard_games
log "guards passed"

# --------------------------------------------------------------- detection

# Deadline: HARD_STOP (next occurrence), at most MAX_MINUTES from now. A forced
# run outside the night uses MAX_MINUTES only.
DEADLINE=$((NOW + MAX_MINUTES * 60))
if [ "$FORCE_WINDOW" = 0 ]; then
  hs="$(hm_epoch "$HARD_STOP")"
  [ "$hs" -gt "$NOW" ] || hs=$((hs + 86400))
  [ "$hs" -ge "$DEADLINE" ] || DEADLINE="$hs"
fi

OWUI_CUR="" OWUI_LAT="" OT_CUR="" OT_LAT="" NEWER=0
DEV_SHA=""
if [ "$DRY" = 0 ]; then
  git -C "$REPO_DIR" fetch --quiet origin dev
fi
DEV_SHA="$(git -C "$REPO_DIR" rev-parse --verify origin/dev)"
LAST_GREEN="$(cat "$STATE_FILE" 2>/dev/null || true)"

DETECT_DIR="$(mktemp -d)"
cleanup_detect() { rm -rf "$DETECT_DIR"; }
trap cleanup_detect EXIT
git -C "$REPO_DIR" archive origin/dev image/Dockerfile test/integration/owui-browser/run.sh | tar -x -C "$DETECT_DIR"
rc=0
detect_out="$("$SCRIPT_DIR/upstream-check.sh" --root "$DETECT_DIR")" || rc=$?
case "$rc" in
  0|10) ;;
  *) log "upstream-check failed (exit $rc)"; exit 1 ;;
esac
get() { sed -n "s/^$1=//p" <<<"$detect_out"; }
OWUI_CUR="$(get OWUI_CURRENT)"; OWUI_LAT="$(get OWUI_LATEST)"
OT_CUR="$(get OT_CURRENT)"; OT_LAT="$(get OT_LATEST)"; NEWER="$(get NEWER)"
OWUI_NEW="$(get OWUI_NEWER)"
log "pins: OWUI $OWUI_CUR (latest $OWUI_LAT), OT $OT_CUR (latest $OT_LAT)"

if [ "$NEWER" = 0 ] && [ "$DEV_SHA" = "$LAST_GREEN" ]; then
  quiet_exit "nothing new and dev has not moved since the last green run"
fi

BRANCH="chore/upstream-owui-${OWUI_LAT}-ot-${OT_LAT}"
ART="$ARTIFACT_DIR/$STAMP"

if [ "$DRY" = 1 ]; then
  cat <<EOF
PLAN (dry run, nothing was changed)
  dev commit        : $DEV_SHA (last green: ${LAST_GREEN:-none})
  upstream newer    : $NEWER  (OWUI $OWUI_CUR -> $OWUI_LAT, OT $OT_CUR -> $OT_LAT)
  deadline          : $(date -d "@$DEADLINE" '+%F %T')
  artifacts         : $ART
  1. fetch origin/dev, worktree in WORK_DIR
  2. upstream-check --apply, then: $CHECK_CMD
  3. start VM, wait for ssh, remote.sh BUILD=1 $E2E_ARGS, always stop VM
  4. green: commit on $BRANCH, push that branch, open PR to dev, wait for CI, merge
  5. AUTO_DEPLOY=$AUTO_DEPLOY: ${OWUI_HOOK:+OWUI hook only after live-update; }live-update.sh when 1
  6. notify with a one-line result
EOF
  exit 0
fi

# ------------------------------------------------------------------- run

mkdir -p "$ART"
VM_STARTED=0
WT_CREATED=0
RESULT=""

vm_stop() {
  if [ "$VM_STARTED" = 1 ]; then
    log "stopping the VM"
    bash -c "$VM_STOP" >>"$ART/vm.log" 2>&1 || log "VM_STOP failed"
    VM_STARTED=0
  fi
}
cleanup() {
  vm_stop
  if [ "$WT_CREATED" = 1 ]; then
    git -C "$REPO_DIR" worktree remove --force "$WORK_DIR" >/dev/null 2>&1 || true
  fi
  cleanup_detect
}
trap cleanup EXIT
# systemd stops the unit with SIGTERM: leave through exit so the EXIT trap stops the VM.
trap 'log "terminated by signal"; exit 143' TERM INT HUP

finish_red() { # finish_red <text>
  RESULT="$1"
  log "RED: $RESULT"
  notify "termiplus nightly: $RESULT"
  exit 1
}

remaining() { echo $((DEADLINE - $(date +%s))); }

if [ -e "$WORK_DIR" ]; then
  git -C "$REPO_DIR" worktree remove --force "$WORK_DIR" >/dev/null 2>&1 || rm -rf "$WORK_DIR"
fi
git -C "$REPO_DIR" worktree prune
git -C "$REPO_DIR" worktree add --detach "$WORK_DIR" "$DEV_SHA" >/dev/null
WT_CREATED=1

if [ "$NEWER" = 1 ]; then
  "$SCRIPT_DIR/upstream-check.sh" --apply --root "$WORK_DIR" >"$ART/upstream-apply.txt"
fi

log "running: $CHECK_CMD"
rem="$(remaining)"
[ "$rem" -gt 0 ] || finish_red "timeout before the local checks, nothing deployed, artifacts: $ART"
crc=0
(cd "$WORK_DIR" && PATH="$HOME/.local/bin:$PATH" timeout --foreground -k 30 "$rem" bash -c "$CHECK_CMD") >"$ART/check.log" 2>&1 || crc=$?
if [ "$crc" != 0 ]; then
  if [ "$crc" = 124 ]; then
    finish_red "timeout during local checks, nothing deployed, artifacts: $ART"
  fi
  finish_red "local checks failed, nothing pushed or deployed, log: $ART/check.log"
fi

log "starting the VM"
VM_STARTED=1
bash -c "$VM_START" >"$ART/vm.log" 2>&1 || finish_red "VM start failed, nothing deployed, artifacts: $ART"

up=0
waited=0
while [ "$waited" -lt "$VM_WAIT_SECONDS" ] && [ "$(remaining)" -gt 0 ]; do
  # shellcheck disable=SC2086
  if timeout 20 $VM_SSH true >/dev/null 2>&1; then up=1; break; fi
  sleep 5; waited=$((waited + 5))
done
[ "$up" = 1 ] || finish_red "VM did not become reachable, nothing deployed, artifacts: $ART"

rem="$(remaining)"
[ "$rem" -gt 0 ] || finish_red "timeout before the E2E run, nothing deployed, artifacts: $ART"
log "running the E2E ($E2E_ARGS), at most ${rem}s"
erc=0
# shellcheck disable=SC2086
VM_SSH="$VM_SSH" LOCAL_OUT="$ART/e2e" BUILD=1 timeout --foreground -k 60 "$rem" \
  "$WORK_DIR/test/integration/owui-browser/remote.sh" $E2E_ARGS >"$ART/e2e.log" 2>&1 || erc=$?
vm_stop
if [ "$erc" = 124 ] || [ "$erc" = 137 ]; then
  finish_red "timeout (hard stop reached), VM stopped, nothing deployed, artifacts: $ART"
fi
failed=""
if [ -f "$ART/e2e/results.json" ]; then
  failed="$(python3 -I -c '
import json, sys
r = json.load(open(sys.argv[1]))
print(" ".join(c["id"] for c in r if c.get("status") != "PASS"))' "$ART/e2e/results.json" || true)"
fi
if [ "$erc" != 0 ] || [ -n "$failed" ]; then
  finish_red "E2E failed (check ${failed:-unknown}), nothing deployed, artifacts: $ART"
fi
log "all checks green"

# ------------------------------------------------------------- merge to dev

if [ "$NEWER" = 0 ]; then
  echo "$DEV_SHA" >"$STATE_FILE"
  RESULT="dev $(printf %.8s "$DEV_SHA") green, no upstream update, nothing merged"
  log "$RESULT"
  notify "termiplus nightly: $RESULT"
  exit 0
fi

if git -C "$REPO_DIR" ls-remote --exit-code --heads origin "$BRANCH" >/dev/null 2>&1; then
  BRANCH="$BRANCH-$STAMP"
fi
case "$BRANCH" in chore/upstream-*) ;; *) finish_red "unsafe branch name, nothing pushed" ;; esac

cd "$WORK_DIR"
git checkout -q -b "$BRANCH"
git add image/Dockerfile test/integration/owui-browser/run.sh
author=()
[ -z "${GIT_NAME:-}" ] || author+=(-c "user.name=$GIT_NAME")
[ -z "${GIT_EMAIL:-}" ] || author+=(-c "user.email=$GIT_EMAIL")
git "${author[@]}" commit -q -m "chore(upstream): Open WebUI $OWUI_LAT, Open Terminal $OT_LAT" \
  -m "Automated nightly bump. make check and the browser E2E passed in a disposable VM."
PR_SHA="$(git rev-parse HEAD)"
git push --quiet origin "refs/heads/$BRANCH:refs/heads/$BRANCH"

api_json() { # api_json <file> <jq-key>
  python3 -I -c '
import json, sys
d = json.load(open(sys.argv[1]))
print(d.get(sys.argv[2], ""))' "$1" "$2"
}

REPO_PATH="/repos/$FORGE_OWNER/$FORGE_REPO"
printf '{"title":"chore(upstream): Open WebUI %s, Open Terminal %s","head":"%s","base":"dev","body":"Automated nightly bump. make check and the browser E2E passed in a disposable VM."}\n' \
  "$OWUI_LAT" "$OT_LAT" "$BRANCH" >"$ART/pr-create.json"
# shellcheck disable=SC2086
$FORGE_API POST "$REPO_PATH/pulls" -H 'Content-Type: application/json' -d "@$ART/pr-create.json" >"$ART/pr-response.json" 2>>"$ART/forge.log" \
  || finish_red "could not open the pull request, branch $BRANCH pushed, nothing merged, artifacts: $ART"
PR_NUM="$(api_json "$ART/pr-response.json" number || true)"
[[ "$PR_NUM" =~ ^[0-9]+$ ]] || finish_red "pull request response unusable, branch $BRANCH pushed, nothing merged, artifacts: $ART"
log "opened PR #$PR_NUM"

ci_deadline=$(($(date +%s) + CI_WAIT_MINUTES * 60))
ci_state=""
while :; do
  # shellcheck disable=SC2086
  $FORGE_API GET "$REPO_PATH/commits/$PR_SHA/status" >"$ART/ci-status.json" 2>>"$ART/forge.log" || true
  ci_state="$(api_json "$ART/ci-status.json" state 2>/dev/null || true)"
  case "$ci_state" in
    success) break ;;
    failure|error) finish_red "CI on PR #$PR_NUM is $ci_state, PR left open, nothing merged or deployed" ;;
  esac
  if [ "$(date +%s)" -ge "$ci_deadline" ]; then
    finish_red "timeout waiting for CI on PR #$PR_NUM (state ${ci_state:-none}), PR left open, nothing merged or deployed"
  fi
  sleep "$CI_POLL_SECONDS"
done
log "CI is green"

printf '{"Do":"merge"}\n' >"$ART/pr-merge.json"
# shellcheck disable=SC2086
$FORGE_API POST "$REPO_PATH/pulls/$PR_NUM/merge" -H 'Content-Type: application/json' -d "@$ART/pr-merge.json" >"$ART/pr-merge-response.txt" 2>>"$ART/forge.log" \
  || finish_red "merge of PR #$PR_NUM failed, PR left open, nothing deployed"
git -C "$REPO_DIR" fetch --quiet origin dev
MERGED_SHA="$(git -C "$REPO_DIR" rev-parse --verify origin/dev)"
echo "$MERGED_SHA" >"$STATE_FILE"
SUMMARY="OWUI $OWUI_LAT + OT $OT_LAT green, merged to dev"
log "$SUMMARY ($MERGED_SHA)"

# ------------------------------------------------------------------ deploy

if [ "$AUTO_DEPLOY" != 1 ]; then
  notify "termiplus nightly: $SUMMARY, not deployed (AUTO_DEPLOY=0)"
  exit 0
fi
if [ "$(remaining)" -le 0 ]; then
  # The CI wait ran past the hard stop; a deploy now could overlap the backup window.
  notify "termiplus nightly: $SUMMARY, deploy skipped: past the hard stop, deploy by hand"
  exit 1
fi
[ -n "$LIVE_UPDATE_CONF" ] || { notify "termiplus nightly: $SUMMARY, deploy skipped: LIVE_UPDATE_CONF is not set"; exit 1; }
log "deploying $MERGED_SHA"
drc=0
"$WORK_DIR/deploy/live-update.sh" --config "$LIVE_UPDATE_CONF" "$MERGED_SHA" >"$ART/deploy.log" 2>&1 || drc=$?
if [ "$drc" != 0 ]; then
  notify "termiplus nightly: $SUMMARY, deploy FAILED (exit $drc), rolled back by live-update, log: $ART/deploy.log"
  exit 1
fi
SUMMARY="$SUMMARY, deployed, health OK"
if [ "$OWUI_NEW" = 1 ] && [ -n "$OWUI_HOOK" ]; then
  hrc=0
  # shellcheck disable=SC2086
  $OWUI_HOOK "$OWUI_LAT" >"$ART/owui-hook.log" 2>&1 || hrc=$?
  if [ "$hrc" != 0 ]; then
    notify "termiplus nightly: $SUMMARY, OWUI hook for $OWUI_LAT FAILED (exit $hrc), log: $ART/owui-hook.log"
    exit 1
  fi
  SUMMARY="$SUMMARY, OWUI hook $OWUI_LAT done"
fi
notify "termiplus nightly: $SUMMARY"
exit 0
