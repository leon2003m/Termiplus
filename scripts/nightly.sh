#!/usr/bin/env bash
# shellcheck disable=SC2317,SC2153 # functions run from traps; VM_START is a config key
# Nightly upstream update: detect new Open WebUI / Open Terminal releases, bump
# the pins, run every check (make check plus the browser E2E in a disposable
# VM) and, only if all is green, merge to dev with a local git merge (author and
# committer from GIT_NAME and GIT_EMAIL) and optionally deploy.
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
#     GIT_NAME, GIT_EMAIL  (required) author and committer of the bump commit and of
#                     the merge commit on dev. Use the maintainer identity: the GitHub
#                     mirror gate rejects bot identities. A bot or AI identity is refused.
#
#   Guards (each one ends the run quietly with a logged reason)
#     WINDOW_START    earliest start, HH:MM            (default 01:00)
#     LATEST_START    no new run starts after, HH:MM   (default 01:50)
#     LOCK_FILE       flock file                       (default $STATE_DIR/nightly.lock)
#     IDLE_GUARD      1 = skip while the owner has an active, non-idle graphical
#                     session (loginctl, only Class=user sessions of IDLE_USER,
#                     so the login-screen greeter never counts); 0 = off (default 1)
#     IDLE_USER       user name whose sessions count   (default: the user running this script)
#     IDLE_MIN_MINUTES  second signal: when the user D-Bus offers
#                     org.freedesktop.ScreenSaver GetSessionIdleTime (KDE), the
#                     owner is active if the idle time is below this (default 30).
#                     A missing probe is ignored; logind alone decides then.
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
#     LOCK_CMD        runs in WORK_DIR after an Open Terminal bump and regenerates
#                     the shipped Python locks (needs docker). If it fails, the run
#                     is red and no PR is opened     (default make lock-python-shipped)
#
#   Forgejo and merge
#     FORGE_API       (required) command that calls the Forgejo API with auth, used as
#                     $FORGE_API METHOD PATH [curl options]. The merge itself is a
#                     local git merge, because the Forgejo merge API would write the
#                     bot identity. The script pushes dev with the origin credentials.
#     FORGE_OWNER, FORGE_REPO  (required) repository of the pull request
#     CI_WAIT_MINUTES wait for the required CI on the PR commit (default 45); the wait
#                     never outlasts the hard stop (the run deadline)
#     REQUIRED_CONTEXTS  ';' separated commit status contexts that must all be
#                     "success" before the merge (dev has no required checks on
#                     Forgejo, so the script enforces them)
#                     (default: CI / lint (pull_request);CI / test (pull_request))
#     CI_POLL_SECONDS poll interval                  (default 30)
#
#   Skip counter
#     The 3rd consecutive guard skip (and every 3rd after) sends a notification that
#     names the guard. The counter lives in $STATE_DIR/skip-count and resets on any
#     run that passes the guards.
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
  for k in VM_START VM_STOP VM_SSH FORGE_API FORGE_OWNER FORGE_REPO GIT_NAME GIT_EMAIL; do
    [ -n "${!k:-}" ] || { echo "config key $k is required" >&2; exit 64; }
  done
  # Fail closed: the bump and merge commits must carry the maintainer identity, never
  # the host git config or a bot identity (the mirror gate rejects those at release).
  shopt -s nocasematch
  if [[ "$GIT_NAME $GIT_EMAIL" =~ (claude|anthropic|codex|openai|\[bot\]|bot@) ]]; then
    echo "GIT_NAME/GIT_EMAIL look like a bot or AI identity; use the maintainer identity" >&2
    exit 64
  fi
  shopt -u nocasematch
fi

REPO_DIR="${REPO_DIR:-$(cd "$SCRIPT_DIR/.." && pwd)}"
WINDOW_START="${WINDOW_START:-01:00}"
LATEST_START="${LATEST_START:-01:50}"
HARD_STOP="${HARD_STOP:-03:20}"
MAX_MINUTES="${MAX_MINUTES:-120}"
LOCK_FILE="${LOCK_FILE:-$STATE_DIR/nightly.lock}"
IDLE_GUARD="${IDLE_GUARD:-1}"
IDLE_USER="${IDLE_USER:-$(id -un)}"
IDLE_MIN_MINUTES="${IDLE_MIN_MINUTES:-30}"
REQUIRED_CONTEXTS="${REQUIRED_CONTEXTS-CI / lint (pull_request);CI / test (pull_request)}"
BUSY_FILE="${BUSY_FILE:-}"
MIN_MEM_GB="${MIN_MEM_GB:-9}"
MEMINFO_FILE="${MEMINFO_FILE:-/proc/meminfo}"
GAME_PATTERN="${GAME_PATTERN:-steamapps/common/|gamescope|(^|/)wineserver|(^|/)wine(64)?(-preloader)?( |$)|proton|pressure-vessel}"
VM_WAIT_SECONDS="${VM_WAIT_SECONDS:-300}"
E2E_ARGS="${E2E_ARGS:-all}"
CHECK_CMD="${CHECK_CMD:-make check}"
LOCK_CMD="${LOCK_CMD:-make lock-python-shipped}"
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
SKIP_FILE="$STATE_DIR/skip-count"
NOTIFIED_FILE="$STATE_DIR/last-notified"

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

# A guard skip: counts consecutive skips and warns on the 3rd, 6th, ...
guard_skip() { # guard_skip <reason>
  log "skip: $*"
  if [ "$DRY" = 0 ]; then
    local n
    n="$(cat "$SKIP_FILE" 2>/dev/null || echo 0)"
    [[ "$n" =~ ^[0-9]+$ ]] || n=0
    n=$((n + 1))
    echo "$n" >"$SKIP_FILE"
    if [ $((n % 3)) -eq 0 ]; then
      notify "termiplus nightly: skipped $n runs in a row, last reason: $*"
    fi
  fi
  exit 0
}

# Send a notification once per key value (for example per branch name).
notify_once() { # notify_once <key> <text>
  if [ "$(cat "$NOTIFIED_FILE" 2>/dev/null || true)" = "$1" ]; then return 0; fi
  notify "$2"
  if [ "$DRY" = 0 ]; then echo "$1" >"$NOTIFIED_FILE"; fi
}

api_json() { # api_json <file> <key>
  python3 -I -c '
import json, sys
d = json.load(open(sys.argv[1]))
print(d.get(sys.argv[2], ""))' "$1" "$2"
}

# ci_eval <status.json> <contexts, ';' separated>
# Prints success, failure or pending. Success needs the combined state success
# and every listed context present in .statuses with state success.
ci_eval() {
  python3 -I -c '
import json, sys
try:
    d = json.load(open(sys.argv[1]))
except Exception:
    print("pending"); sys.exit(0)
if not isinstance(d, dict):
    print("pending"); sys.exit(0)
req = [c for c in sys.argv[2].split(";") if c]
state = d.get("state", "")
by = {}
for st in d.get("statuses") or []:
    c = st.get("context") or st.get("Context") or ""
    cur = by.get(c)
    if cur is None or (st.get("id") or 0) >= (cur.get("id") or 0):
        by[c] = st
if state in ("failure", "error"):
    print("failure"); sys.exit(0)
ok = state == "success"
for c in req:
    s = (by.get(c) or {}).get("status") or (by.get(c) or {}).get("state") or ""
    if s in ("failure", "error"):
        print("failure"); sys.exit(0)
    if s != "success":
        ok = False
print("success" if ok else "pending")' "$1" "$2"
}

# pr_field <pr-number> <out-file> <key>: GET the pull request, print one field of
# the response (dotted key, for example head.sha). Fails when the call fails.
pr_field() {
  # shellcheck disable=SC2086
  $FORGE_API GET "/repos/$FORGE_OWNER/$FORGE_REPO/pulls/$1" >"$2" 2>>"${ART:-/dev/null}/forge.log" || return 1
  python3 -I -c '
import json, sys
d = json.load(open(sys.argv[1]))
for k in sys.argv[2].split("."):
    d = d.get(k) if isinstance(d, dict) else None
print("" if d is None else str(d).lower() if isinstance(d, bool) else d)' "$2" "$3"
}

# open_pr_for <branch-prefix>: prints the number of an open PR whose head branch
# starts with the prefix (empty when none). Returns 1 when the API call fails.
open_pr_for() {
  local out
  # shellcheck disable=SC2086
  out="$($FORGE_API GET "/repos/$FORGE_OWNER/$FORGE_REPO/pulls?state=open&limit=50" 2>/dev/null)" || return 1
  python3 -I -c '
import json, sys
try:
    d = json.loads(sys.stdin.read())
except Exception:
    sys.exit(1)
for pr in d if isinstance(d, list) else []:
    ref = ((pr.get("head") or {}).get("ref")) or ""
    if ref.startswith(sys.argv[1]):
        print(pr.get("number", "")); break' "$1" <<<"$out"
}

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
  flock -n 9 || guard_skip "another run holds the lock"
}

# Idle time in minutes from the user D-Bus (KDE), or empty when not available.
screensaver_idle_minutes() {
  local out ms=""
  export XDG_RUNTIME_DIR="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}"
  if command -v busctl >/dev/null 2>&1; then
    out="$(timeout 5 busctl --user call org.freedesktop.ScreenSaver /ScreenSaver \
      org.freedesktop.ScreenSaver GetSessionIdleTime 2>/dev/null || true)"
    ms="$(sed -n 's/^u \([0-9][0-9]*\)$/\1/p' <<<"$out")"
  elif command -v gdbus >/dev/null 2>&1; then
    out="$(timeout 5 gdbus call --session --dest org.freedesktop.ScreenSaver \
      --object-path /ScreenSaver --method org.freedesktop.ScreenSaver.GetSessionIdleTime 2>/dev/null || true)"
    ms="$(sed -n 's/^(uint32 \([0-9][0-9]*\),)$/\1/p' <<<"$out")"
  fi
  [ -z "$ms" ] || echo $((ms / 60000))
}

# Fail closed: when a graphical user session of IDLE_USER exists, the run goes on
# only if some signal positively says idle and no signal says active.
guard_idle() {
  [ "$IDLE_GUARD" = 1 ] || { log "idle guard off"; return 0; }
  local found=0 idle_yes=0 active_why="" sess_info=""
  if command -v loginctl >/dev/null 2>&1; then
    local id info class name type idle
    while read -r id _; do
      [ -n "$id" ] || continue
      info="$(loginctl show-session "$id" -p Class -p Name -p Type -p IdleHint 2>/dev/null || true)"
      class="$(sed -n 's/^Class=//p' <<<"$info")"
      name="$(sed -n 's/^Name=//p' <<<"$info")"
      type="$(sed -n 's/^Type=//p' <<<"$info")"
      idle="$(sed -n 's/^IdleHint=//p' <<<"$info")"
      # The login-screen greeter and manager sessions are never the owner.
      [ "$class" = user ] || continue
      [ "$name" = "$IDLE_USER" ] || continue
      { [ "$type" = x11 ] || [ "$type" = wayland ]; } || continue
      found=1
      sess_info="$sess_info session $id Type=$type IdleHint=${idle:-unreadable};"
      case "$idle" in
        yes) idle_yes=1 ;;
        no) active_why="${active_why:-owner is active (session $id, Type=$type, IdleHint=no)}" ;;
      esac
    done < <(loginctl list-sessions --no-legend 2>/dev/null || true)
  else
    log "loginctl not found, no logind signal"
  fi
  if [ "$found" = 0 ]; then
    log "idle guard: no graphical user session of $IDLE_USER, passing"
    return 0
  fi
  local m
  m="$(screensaver_idle_minutes || true)"
  if [[ "$m" =~ ^[0-9]+$ ]]; then
    if [ "$m" -lt "$IDLE_MIN_MINUTES" ]; then
      active_why="${active_why:-owner is active (screensaver idle time ${m} min < IDLE_MIN_MINUTES=$IDLE_MIN_MINUTES)}"
    else
      idle_yes=1
    fi
  else
    log "screensaver idle time not available"
  fi
  [ -z "$active_why" ] || guard_skip "$active_why"
  if [ "$idle_yes" = 0 ]; then
    guard_skip "no signal reports the owner idle (fail closed;$sess_info no usable screensaver time)"
  fi
  log "idle guard: owner idle,$sess_info passing"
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
  guard_skip "busy marker is set (expires in $((exp - NOW)) s)"
}

guard_mem() {
  local kb gb ok
  kb="$(awk '/^MemAvailable:/ {print $2}' "$MEMINFO_FILE")"
  [[ "$kb" =~ ^[0-9]+$ ]] || { log "cannot read MemAvailable"; exit 1; }
  gb="$(awk -v k="$kb" 'BEGIN {printf "%.1f", k/1048576}')"
  ok="$(awk -v k="$kb" -v m="$MIN_MEM_GB" 'BEGIN {print (k/1048576 >= m) ? 1 : 0}')"
  [ "$ok" = 1 ] || guard_skip "MemAvailable ${gb} GB is below MIN_MEM_GB=${MIN_MEM_GB}"
}

guard_games() {
  local hit
  hit="$(pgrep -f -- "$GAME_PATTERN" 2>/dev/null | head -n1 || true)"
  [ -z "$hit" ] || guard_skip "a game process matches GAME_PATTERN (pid $hit)"
}

remaining() { echo $((DEADLINE - $(date +%s))); }

# local_merge <pr> <pr-sha> <dev-sha> <branch>: run in the worktree. Merges the PR
# commit into dev with git merge --no-ff and the GIT_NAME/GIT_EMAIL identity, pushes
# dev, makes sure Forgejo shows the PR as merged and sets MERGED_SHA. The Forgejo
# merge API is not used: it would write the bot identity, which the GitHub mirror
# gate rejects. Guards: the PR head is still the tested commit, and dev did not move
# since the tested base (a moved dev leaves the PR open for a manual merge).
# On failure it sets MERGE_ERR and returns 1.
local_merge() {
  local pr="$1" pr_sha="$2" dev_sha="$3" branch="$4" head_now merged local_sha pr_merge_sha
  local -a who=(-c "user.name=$GIT_NAME" -c "user.email=$GIT_EMAIL")
  MERGE_NOTE=""
  head_now="$(pr_field "$pr" "$ART/pr-check.json" head.sha || true)"
  [ "$head_now" = "$pr_sha" ] || { MERGE_ERR="head of PR #$pr moved (or the API failed), PR left open, nothing merged or deployed"; return 1; }
  git fetch --quiet origin dev || { MERGE_ERR="fetch of dev failed, PR #$pr left open, nothing merged"; return 1; }
  [ "$(git rev-parse --verify origin/dev)" = "$dev_sha" ] \
    || { MERGE_ERR="dev moved during the run, PR #$pr left open for a manual merge, nothing deployed"; return 1; }
  git checkout -q --detach "$dev_sha"
  if ! git "${who[@]}" merge --no-ff -q -m "Merge pull request 'chore(upstream): Open WebUI $OWUI_LAT, Open Terminal $OT_LAT' (#$pr) from $branch into dev" "$pr_sha" >>"$ART/merge.log" 2>&1; then
    git merge --abort >/dev/null 2>&1 || true
    MERGE_ERR="local merge of PR #$pr failed, PR left open, nothing deployed"; return 1
  fi
  local_sha="$(git rev-parse HEAD)"
  git push --quiet origin "$local_sha:refs/heads/dev" >>"$ART/merge.log" 2>&1 \
    || { MERGE_ERR="push of the merge to dev failed (rejected?), PR #$pr left open, nothing deployed"; return 1; }
  # Forgejo marks the PR merged when it sees the push. Wait for that; close it if it does not.
  merged=""
  for _ in 1 2 3 4 5 6; do
    merged="$(pr_field "$pr" "$ART/pr-after.json" merged || true)"
    [ "$merged" = true ] && break
    sleep "${MERGE_POLL_SECONDS:-5}"
  done
  if [ "$merged" != true ]; then
    log "Forgejo did not mark PR #$pr merged, closing it"
    MERGE_NOTE="dev pushed ($(printf %.8s "$local_sha")), but Forgejo did not mark PR #$pr merged; PR closed by hand, not deployed"
    printf '{"state":"closed"}\n' >"$ART/pr-close.json"
    # shellcheck disable=SC2086
    $FORGE_API PATCH "/repos/$FORGE_OWNER/$FORGE_REPO/pulls/$pr" -H 'Content-Type: application/json' -d "@$ART/pr-close.json" >/dev/null 2>>"$ART/forge.log" \
      || log "could not close PR #$pr"
  fi
  pr_merge_sha="$(pr_field "$pr" "$ART/pr-after.json" merge_commit_sha || true)"
  if [[ "$pr_merge_sha" =~ ^[0-9a-f]{40}$ ]]; then
    [ "$pr_merge_sha" = "$local_sha" ] \
      || { MERGE_ERR="merge_commit_sha of PR #$pr differs from the pushed merge, nothing deployed"; return 1; }
    MERGED_SHA="$pr_merge_sha"
  else
    log "PR has no merge_commit_sha, using the pushed merge commit"
    MERGED_SHA="$local_sha"
  fi
}

# regen_locks: run in the worktree after an Open Terminal bump. Sets LOCK_ERR on failure.
regen_locks() {
  local rem lrc=0
  log "regenerating the shipped locks: $LOCK_CMD"
  rem="$(remaining)"
  [ "$rem" -gt 0 ] || { LOCK_ERR="timeout before the lock regeneration, nothing pushed, artifacts: $ART"; return 1; }
  (cd "$WORK_DIR" && timeout --foreground -k 30 "$rem" bash -c "$LOCK_CMD") >"$ART/lock.log" 2>&1 || lrc=$?
  [ "$lrc" = 0 ] || { LOCK_ERR="lock regeneration failed (exit $lrc), no PR, nothing pushed or deployed, log: $ART/lock.log"; return 1; }
}

# Tests source this file to call the functions above.
if [ "${NIGHTLY_SOURCE_ONLY:-0}" = 1 ]; then return 0 2>/dev/null || exit 0; fi

guard_window
guard_lock
guard_idle
guard_busy
guard_mem
guard_games
log "guards passed"
if [ "$DRY" = 0 ]; then rm -f "$SKIP_FILE"; fi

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
OT_NEW="$(get OT_NEWER)"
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
  4. green: commit on $BRANCH (with regenerated locks after an Open Terminal bump:
     ${LOCK_CMD}), push that branch, open PR to dev, wait for CI, merge locally
     (git merge --no-ff, maintainer identity) and push dev
  5. AUTO_DEPLOY=$AUTO_DEPLOY: ${OWUI_HOOK:+OWUI hook only after live-update; }live-update.sh when 1
  6. notify with a one-line result
EOF
  exit 0
fi

# ------------------------------------------------------------------- run

# No PR pile-up: one open bump PR per pair of target versions.
if [ "$NEWER" = 1 ]; then
  if open_num="$(open_pr_for "$BRANCH")" && [ -n "$open_num" ]; then
    log "PR #$open_num for these versions is still open, nothing to do"
    notify_once "pr-$BRANCH" "termiplus nightly: PR #$open_num for these versions is still open"
    exit 0
  fi
  if git -C "$REPO_DIR" ls-remote --exit-code --heads origin "$BRANCH" >/dev/null 2>&1; then
    log "branch $BRANCH exists on origin without an open PR, not creating a duplicate"
    notify_once "branch-$BRANCH" "termiplus nightly: branch $BRANCH exists without an open PR; delete it or merge by hand"
    exit 0
  fi
fi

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

if [ -e "$WORK_DIR" ]; then
  git -C "$REPO_DIR" worktree remove --force "$WORK_DIR" >/dev/null 2>&1 || rm -rf "$WORK_DIR"
fi
git -C "$REPO_DIR" worktree prune
git -C "$REPO_DIR" worktree add --detach "$WORK_DIR" "$DEV_SHA" >/dev/null
WT_CREATED=1

if [ "$NEWER" = 1 ]; then
  "$SCRIPT_DIR/upstream-check.sh" --apply --root "$WORK_DIR" >"$ART/upstream-apply.txt"
  if [ "$OT_NEW" = 1 ]; then
    # make lint fails when the shipped lock does not match OPEN_TERMINAL_VERSION.
    regen_locks || finish_red "$LOCK_ERR"
  fi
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

case "$BRANCH" in chore/upstream-*) ;; *) finish_red "unsafe branch name, nothing pushed" ;; esac

cd "$WORK_DIR"
git checkout -q -b "$BRANCH"
git add image/Dockerfile test/integration/owui-browser/run.sh
if [ "$OT_NEW" = 1 ]; then
  git add image/requirements-open-terminal.lock image/desktop/requirements-workspace.lock
fi
author=(-c "user.name=$GIT_NAME" -c "user.email=$GIT_EMAIL")
git "${author[@]}" commit -q -m "chore(upstream): Open WebUI $OWUI_LAT, Open Terminal $OT_LAT" \
  -m "Automated nightly bump. make check and the browser E2E passed in a disposable VM."
PR_SHA="$(git rev-parse HEAD)"
git push --quiet origin "refs/heads/$BRANCH:refs/heads/$BRANCH" \
  || finish_red "push of $BRANCH failed, nothing merged or deployed"

REPO_PATH="/repos/$FORGE_OWNER/$FORGE_REPO"
printf '{"title":"chore(upstream): Open WebUI %s, Open Terminal %s","head":"%s","base":"dev","body":"Automated nightly bump. make check and the browser E2E passed in a disposable VM."}\n' \
  "$OWUI_LAT" "$OT_LAT" "$BRANCH" >"$ART/pr-create.json"
# shellcheck disable=SC2086
$FORGE_API POST "$REPO_PATH/pulls" -H 'Content-Type: application/json' -d "@$ART/pr-create.json" >"$ART/pr-response.json" 2>>"$ART/forge.log" \
  || finish_red "could not open the pull request, branch $BRANCH pushed, nothing merged, artifacts: $ART"
PR_NUM="$(api_json "$ART/pr-response.json" number || true)"
[[ "$PR_NUM" =~ ^[0-9]+$ ]] || finish_red "pull request response unusable, branch $BRANCH pushed, nothing merged, artifacts: $ART"
log "opened PR #$PR_NUM"

# The CI wait never outlasts the run deadline (hard stop).
ci_deadline=$(($(date +%s) + CI_WAIT_MINUTES * 60))
[ "$ci_deadline" -le "$DEADLINE" ] || ci_deadline="$DEADLINE"
ci_state=""
while :; do
  # shellcheck disable=SC2086
  $FORGE_API GET "$REPO_PATH/commits/$PR_SHA/status" >"$ART/ci-status.json" 2>>"$ART/forge.log" || true
  ci_state="$(ci_eval "$ART/ci-status.json" "$REQUIRED_CONTEXTS" 2>/dev/null || echo pending)"
  case "$ci_state" in
    success) break ;;
    failure) finish_red "CI on PR #$PR_NUM failed, PR left open, nothing merged or deployed" ;;
  esac
  if [ "$(date +%s)" -ge "$ci_deadline" ]; then
    finish_red "timeout waiting for CI on PR #$PR_NUM (required contexts not all green), PR left open, nothing merged or deployed"
  fi
  sleep "$CI_POLL_SECONDS"
done
log "CI is green"

local_merge "$PR_NUM" "$PR_SHA" "$DEV_SHA" "$BRANCH" || finish_red "$MERGE_ERR"
echo "$MERGED_SHA" >"$STATE_FILE"
# The merge is on dev, but Forgejo did not confirm it: report red and do not deploy.
[ -z "$MERGE_NOTE" ] || finish_red "$MERGE_NOTE"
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
