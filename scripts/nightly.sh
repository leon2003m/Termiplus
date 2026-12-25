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
#   --force-window  ignore WINDOW_START / LATEST_START and HARD_STOP (manual runs).
#                   The deadline is MAX_MINUTES only. All other guards stay on.
#
# Exit codes: 0 done or quietly skipped, 1 red run or error, 64 usage/config,
# 143 stopped by SIGTERM, SIGINT or SIGHUP (the running command is stopped too).
#
# Config file: shell KEY=value lines (sourced; keep it private, mode 600).
# Required keys have no default.
#
#   Repository
#     REPO_DIR        git clone with remote "origin" used to create worktrees
#                     (default: the repository that holds this script)
#     WORK_DIR        (required) path of the temporary worktree; it is removed at the end.
#                     The script refuses /, $HOME, REPO_DIR and their parents. An existing
#                     path is accepted only if it is an empty directory or a worktree that
#                     this script created (marker "nightly-owned" in its git dir). Any other
#                     directory, also a developer worktree of REPO_DIR, is refused.
#     STATE_DIR       (required) holds the state file (last green dev commit) and the log
#     ARTIFACT_DIR    (required) base dir; each run writes to <dir>/<YYYY-MM-DD-HHMM>
#     GIT_NAME, GIT_EMAIL  (required) author and committer of the bump commit and of
#                     the merge commit on dev. Use the maintainer identity: the GitHub
#                     mirror gate rejects bot identities. A bot or AI identity is refused.
#                     GIT_AUTHOR_* and GIT_COMMITTER_* from the environment are overridden,
#                     and the script checks both commits before it pushes.
#
#   Guards (each one ends the run quietly with a logged reason)
#     WINDOW_START    earliest start, HH:MM            (default 01:00)
#     LATEST_START    no new run starts after, HH:MM   (default 01:50)
#                     The window must lie inside one day: LATEST_START must not be
#                     earlier than WINDOW_START, and HARD_STOP must be later than
#                     LATEST_START. Otherwise the script stops with exit 64.
#     LOCK_FILE       flock file                       (default $STATE_DIR/nightly.lock)
#     IDLE_GUARD      1 = skip while the owner has an active, non-idle graphical
#                     session (loginctl, only Class=user sessions of IDLE_USER,
#                     so the login-screen greeter never counts); 0 = off (default 1)
#     IDLE_USER       user name whose sessions count   (default: the user running this script)
#     IDLE_MIN_MINUTES  second signal: when the user D-Bus offers
#                     org.freedesktop.ScreenSaver GetSessionIdleTime (KDE), the
#                     owner is active if the idle time is below this (default 30).
#                     A missing screensaver probe is ignored; logind alone decides then.
#                     A failing logind probe (no loginctl, list-sessions or show-session
#                     error) is a guard skip (fail closed). Set IDLE_GUARD=0 on a host
#                     without logind.
#     BUSY_FILE       marker file; line 1 = expiry epoch (seconds). Ignored, with a
#                     warning, when missing/unparsable/expired or older than 12 h.
#                     (default: empty = no busy guard)
#     MIN_MEM_GB      minimum MemAvailable in GB       (default 9)
#     GAME_PATTERN    ERE for pgrep -f; a match = a game runs (default: Steam
#                     games, gamescope, wine, proton)
#
#   Time limits
#     HARD_STOP       HH:MM; the end of the run. If a local check, the lock step, the
#                     VM step or the CI wait still runs then, the run ends as
#                     "timeout" (default 03:20). --force-window ignores it.
#     MAX_MINUTES     upper limit of the run in minutes, also applied (default 120)
#     DEPLOY_MIN_SECONDS  a deploy starts only when at least this many seconds remain
#                     before the deadline; else it is skipped and retried the next
#                     night (default 900)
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
#                     The commands run under timeout without --foreground, so the
#                     whole process group is killed at the deadline.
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
#     AUTO_DEPLOY     1 = run deploy after the merge (default 0). The script writes
#                     $STATE_DIR/deploy-pending before the deploy and removes it after
#                     a healthy deploy. If a deploy fails or is skipped, the next
#                     night deploys the same commit again (without a new E2E run) as
#                     long as dev has not moved. A skipped retry counts as a try.
#     DEPLOY_MAX_RETRIES  failed retries of a pending deploy before the script gives up,
#                     drops deploy-pending, notifies once and lets new bumps run (default 3)
#     LIVE_UPDATE_CONF  config file for deploy/live-update.sh. AUTO_DEPLOY=1 needs a readable
#                     file, and DEPLOY_MIN_SECONDS must be less than MAX_MINUTES*60.
#                     Else the script stops at startup with exit 64.
#     OWUI_HOOK       command called as $OWUI_HOOK <version> after a successful live
#                     update when the Open WebUI version changed (only the version
#                     is passed). Skipped when empty.
#     NOTIFY          command called as $NOTIFY "<text>" (default: none)
#
# The log and the messages never contain a command line from this file. They can
# contain paths, thresholds and the IDLE_USER name. Keep tokens out of this file;
# FORGE_API and NOTIFY must authenticate by themselves.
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
DEPLOY_MIN_SECONDS="${DEPLOY_MIN_SECONDS:-900}"
DEPLOY_MAX_RETRIES="${DEPLOY_MAX_RETRIES:-3}"
BUSY_MAX_AGE=$((12 * 3600))

HM_RE='^([01][0-9]|2[0-3]):[0-5][0-9]$'
for v in WINDOW_START LATEST_START HARD_STOP; do
  [[ "${!v}" =~ $HM_RE ]] || { echo "$v must be HH:MM" >&2; exit 64; }
done
[[ "$DEPLOY_MIN_SECONDS" =~ ^[0-9]+$ ]] || { echo "DEPLOY_MIN_SECONDS must be a number" >&2; exit 64; }
[[ "$DEPLOY_MAX_RETRIES" =~ ^[0-9]+$ ]] || { echo "DEPLOY_MAX_RETRIES must be a number" >&2; exit 64; }
[[ "$MAX_MINUTES" =~ ^[0-9]+$ ]] || { echo "MAX_MINUTES must be a number" >&2; exit 64; }
if [ "$AUTO_DEPLOY" = 1 ]; then
  # A deploy that can never start must not block the bumps for ever: refuse it at startup.
  if [ -z "$LIVE_UPDATE_CONF" ] || [ ! -f "$LIVE_UPDATE_CONF" ] || [ ! -r "$LIVE_UPDATE_CONF" ]; then
    echo "AUTO_DEPLOY=1 needs LIVE_UPDATE_CONF to name a readable file" >&2
    exit 64
  fi
  if [ "$DEPLOY_MIN_SECONDS" -ge $((MAX_MINUTES * 60)) ]; then
    echo "DEPLOY_MIN_SECONDS ($DEPLOY_MIN_SECONDS) must be less than MAX_MINUTES*60 ($((MAX_MINUTES * 60))); the deploy could never start" >&2
    exit 64
  fi
fi
# HH:MM strings compare correctly as text. A window across midnight is not supported.
if [[ "$LATEST_START" < "$WINDOW_START" ]]; then
  echo "LATEST_START ($LATEST_START) is earlier than WINDOW_START ($WINDOW_START); a window across midnight is not supported" >&2
  exit 64
fi
if ! [[ "$HARD_STOP" > "$LATEST_START" ]]; then
  echo "HARD_STOP ($HARD_STOP) must be later than LATEST_START ($LATEST_START)" >&2
  exit 64
fi

STAMP="$(date +%Y-%m-%d-%H%M)"
NOW="$(date +%s)"
LOG_FILE="$STATE_DIR/nightly.log"
STATE_FILE="$STATE_DIR/last-green"
SKIP_FILE="$STATE_DIR/skip-count"
NOTIFIED_DIR="$STATE_DIR/notified"
PENDING_FILE="$STATE_DIR/deploy-pending"
DETECT_FAIL_FILE="$STATE_DIR/detect-failed"

# log, notify and NOTIFIED are defined before the traps, so a failure of the first
# command after the traps (for example mkdir of STATE_DIR) is still reported.
NOTIFIED=0
CHILD_PID=""
log() {
  local line
  line="$(date '+%F %T') nightly: $*"
  echo "$line" >&2
  if [ "$DRY" = 0 ]; then echo "$line" >>"$LOG_FILE"; fi
}

# Every abnormal exit must notify. notify() sets NOTIFIED; an EXIT with a non-zero
# code and no notification (a bare command failed under set -e) sends one here.
# on_exit also runs cleanup (defined later) and removes the detection dir.
cleanup_detect() { [ -z "${DETECT_DIR:-}" ] || rm -rf "$DETECT_DIR"; }
on_exit() {
  local rc=$?
  trap - EXIT
  if declare -F cleanup >/dev/null; then cleanup || true; fi
  cleanup_detect || true
  if [ "$rc" != 0 ] && [ "$NOTIFIED" = 0 ]; then
    log "RED: unexpected exit $rc with no result recorded" || true
    notify "termiplus nightly: unexpected exit $rc (a command failed unexpectedly), see $LOG_FILE" || true
  fi
  exit "$rc"
}
on_signal() {
  trap - TERM INT HUP
  stop_child || true
  log "terminated by signal" || true
  notify "termiplus nightly: terminated by a signal, the run was stopped, see $LOG_FILE" || true
  exit 143
}

# stop_child: stop the command that run_timed runs (timeout puts it in its own process
# group, so a signal to this script alone would not reach it). TERM first, KILL after 3 s.
stop_child() {
  [ -n "$CHILD_PID" ] || return 0
  kill -TERM -- "-$CHILD_PID" 2>/dev/null || kill -TERM "$CHILD_PID" 2>/dev/null || true
  for _ in 1 2 3 4 5 6; do
    kill -0 "$CHILD_PID" 2>/dev/null || return 0
    sleep 0.5
  done
  kill -KILL -- "-$CHILD_PID" 2>/dev/null || kill -KILL "$CHILD_PID" 2>/dev/null || true
}

quiet_exit() { log "skip: $*"; exit 0; }

notify() {
  NOTIFIED=1
  if [ "$DRY" = 1 ]; then log "would notify: $1"; return 0; fi
  if [ -z "$NOTIFY" ]; then return 0; fi
  # shellcheck disable=SC2086
  $NOTIFY "$1" 9>&- || log "notify command failed"
}

# All git calls run with the lock fd 9 closed, so a background "git gc --auto" can
# never keep the flock after this script ends.
git() { command git "$@" 9>&-; }
python3() { command python3 "$@" 9>&-; }
# forge_api <METHOD> <PATH> [curl options]: FORGE_API without the lock fd.
forge_api() {
  # shellcheck disable=SC2086
  $FORGE_API "$@" 9>&-
}

# git_id <git args>: run git with the configured identity. The GIT_AUTHOR_* and
# GIT_COMMITTER_* variables beat -c user.*, so they are set to the same values.
git_id() {
  GIT_AUTHOR_NAME="$GIT_NAME" GIT_AUTHOR_EMAIL="$GIT_EMAIL" \
  GIT_COMMITTER_NAME="$GIT_NAME" GIT_COMMITTER_EMAIL="$GIT_EMAIL" \
    git -c "user.name=$GIT_NAME" -c "user.email=$GIT_EMAIL" "$@"
}

# assert_identity <rev>: author and committer of <rev> must be GIT_NAME/GIT_EMAIL.
assert_identity() {
  [ "$(git log -1 --format='%an|%ae|%cn|%ce' "$1" 2>/dev/null)" = "$GIT_NAME|$GIT_EMAIL|$GIT_NAME|$GIT_EMAIL" ]
}

# The traps are set before the first write to STATE_DIR (tests source the file only).
if [ "${NIGHTLY_SOURCE_ONLY:-0}" != 1 ]; then
  trap on_exit EXIT
  trap on_signal TERM INT HUP
fi
mkdir -p "$STATE_DIR"

# run_timed <seconds> <kill-after-seconds> <command...>: plain timeout, no
# --foreground, so the signal reaches the whole process group (make, docker, go).
# Children do not inherit the lock fd. RT_DIR, when set, is the working directory.
# The command runs in the background and this function waits for it, so a signal to
# this script is handled at once (on_signal stops the command through CHILD_PID).
run_timed() {
  local rc=0
  ( if [ -n "${RT_DIR:-}" ]; then cd "$RT_DIR" || exit 126; fi
    exec timeout -k "$2" "$1" "${@:3}" 9>&- ) &
  CHILD_PID=$!
  wait "$CHILD_PID" || rc=$?
  CHILD_PID=""
  return "$rc"
}

# work_dir_ok: refuse a WORK_DIR that must never be deleted.
work_dir_ok() {
  local w r h
  w="$(realpath -m -- "$WORK_DIR")" || return 1
  r="$(realpath -m -- "$REPO_DIR")"
  h="$(realpath -m -- "${HOME:-/nonexistent}")"
  case "$w" in /|"$h"|"$r") return 1 ;; esac
  # a parent of the repository or of $HOME must not be deleted either
  case "$r/" in "$w"/*) return 1 ;; esac
  case "$h/" in "$w"/*) return 1 ;; esac
  [ -e "$w" ] || return 0
  # An existing path must be an empty directory or a worktree that this script created
  # (marker file "nightly-owned" in its git dir under REPO_DIR/.git/worktrees/). A
  # developer worktree of REPO_DIR has no marker and is never removed.
  [ -d "$w" ] || return 1
  local common gd
  if [ -f "$w/.git" ]; then
    common="$(git -C "$REPO_DIR" rev-parse --git-common-dir 2>/dev/null || true)"
    [ -n "$common" ] || return 1
    common="$(cd "$REPO_DIR" && realpath -m -- "$common")"
    gd="$(sed -n '1s/^gitdir: //p' "$w/.git")"
    [ -n "$gd" ] || return 1
    gd="$(cd "$w" && realpath -m -- "$gd")"
    case "$gd" in "$common"/worktrees/?*) [ -f "$gd/nightly-owned" ] && return 0 ;; esac
    return 1
  fi
  [ -z "$(ls -A -- "$w" 2>/dev/null)" ]
}

# e2e_eval <results.json>: prints "pass", "fail <ids>" or "invalid" (missing file,
# parse error, not a list, empty list, or an entry without an id).
e2e_eval() {
  python3 -I -c '
import json, sys
try:
    r = json.load(open(sys.argv[1]))
except Exception:
    print("invalid"); sys.exit(0)
if not isinstance(r, list) or not r or not all(isinstance(c, dict) and c.get("id") for c in r):
    print("invalid"); sys.exit(0)
bad = [str(c["id"]) for c in r if c.get("status") != "PASS"]
print("fail " + " ".join(bad) if bad else "pass")' "$1" 2>/dev/null || echo invalid
}

# pins_match <root>: after --apply the pins must equal the detected versions.
pins_match() {
  local ow ot want_ow want_ot
  # shellcheck disable=SC2016 # the ${...} is literal text in run.sh
  ow="$(sed -n 's/^OWUI_IMAGE="\${OWUI_IMAGE:-ghcr\.io\/open-webui\/open-webui:\([0-9][0-9.]*\)-slim}"$/\1/p' "$1/test/integration/owui-browser/run.sh" | head -n1)"
  ot="$(sed -n 's/^ARG OPEN_TERMINAL_VERSION=\([0-9][0-9.]*\)$/\1/p' "$1/image/Dockerfile" | head -n1)"
  want_ow="$OWUI_CUR"; [ "$OWUI_NEW" != 1 ] || want_ow="$OWUI_LAT"
  want_ot="$OT_CUR"; [ "$OT_NEW" != 1 ] || want_ot="$OT_LAT"
  [ -n "$ow" ] && [ "$ow" = "$want_ow" ] && [ -n "$ot" ] && [ "$ot" = "$want_ot" ]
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

# Send a notification once per key value (for example per branch name). Each key is a
# file in $NOTIFIED_DIR, so alternating failures do not notify again every night. The
# 20 newest keys are kept.
notify_once() { # notify_once <key> <text>
  local f
  f="$NOTIFIED_DIR/$(tr -c 'A-Za-z0-9._-' '_' <<<"$1")"
  if [ -e "$f" ]; then return 0; fi
  notify "$2"
  if [ "$DRY" = 0 ]; then
    { mkdir -p "$NOTIFIED_DIR" && : >"$f"; } || log "cannot record the notice key"
    # shellcheck disable=SC2012
    ls -t "$NOTIFIED_DIR" 2>/dev/null | tail -n +21 | while read -r old; do rm -f -- "$NOTIFIED_DIR/$old"; done
  fi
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
  forge_api GET "/repos/$FORGE_OWNER/$FORGE_REPO/pulls/$1" >"$2" 2>>"${ART:-/dev/null}/forge.log" || return 1
  python3 -I -c '
import json, sys
d = json.load(open(sys.argv[1]))
for k in sys.argv[2].split("."):
    d = d.get(k) if isinstance(d, dict) else None
print("" if d is None else str(d).lower() if isinstance(d, bool) else d)' "$2" "$3"
}

# open_pr_for <branch>: prints the number of an open PR whose head branch equals
# <branch> (empty when none). Returns 1 when the API call fails.
open_pr_for() {
  local out
  out="$(forge_api GET "/repos/$FORGE_OWNER/$FORGE_REPO/pulls?state=open&limit=50" 2>/dev/null)" || return 1
  python3 -I -c '
import json, sys
try:
    d = json.loads(sys.stdin.read())
except Exception:
    sys.exit(1)
for pr in d if isinstance(d, list) else []:
    ref = ((pr.get("head") or {}).get("ref")) or ""
    if ref == sys.argv[1]:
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
  # Fail closed: a probe that does not work is not a pass.
  if command -v loginctl >/dev/null 2>&1; then
    local id info class name type idle list
    list="$(loginctl list-sessions --no-legend 2>/dev/null)" \
      || guard_skip "idle probe failed: loginctl list-sessions returned an error (fail closed; set IDLE_GUARD=0 to turn the guard off)"
    while read -r id _; do
      [ -n "$id" ] || continue
      info="$(loginctl show-session "$id" -p Class -p Name -p Type -p IdleHint 2>/dev/null)" \
        || guard_skip "idle probe failed: loginctl show-session $id returned an error (fail closed)"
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
    done <<<"$list"
  else
    guard_skip "idle probe failed: loginctl not found (fail closed; set IDLE_GUARD=0 on a host without logind)"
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
  kb="$(awk '/^MemAvailable:/ {print $2}' "$MEMINFO_FILE" 2>/dev/null || true)"
  [[ "$kb" =~ ^[0-9]+$ ]] || guard_skip "cannot read MemAvailable (fail closed)"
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

# record_pending <sha>: dev was pushed but the run ends without a deploy; with AUTO_DEPLOY=1
# the next night deploys that commit (0 retries done).
record_pending() {
  [ "$AUTO_DEPLOY" = 1 ] || return 0
  echo "$1 ${OWUI_NEW:-0} ${OWUI_LAT:-none} 0" >"$PENDING_FILE" || log "cannot write $PENDING_FILE"
}

# local_merge <pr> <pr-sha> <dev-sha> <branch>: run in the worktree. Merges the PR
# commit into dev with git merge --no-ff and the GIT_NAME/GIT_EMAIL identity, pushes
# dev, makes sure Forgejo shows the PR as merged and sets MERGED_SHA. The Forgejo
# merge API is not used: it would write the bot identity, which the GitHub mirror
# gate rejects. Guards: the PR head is still the tested commit, and dev did not move
# since the tested base (a moved dev leaves the PR open for a manual merge).
# On failure it sets MERGE_ERR and returns 1.
local_merge() {
  local pr="$1" pr_sha="$2" dev_sha="$3" branch="$4" head_now merged local_sha pr_merge_sha
  MERGE_NOTE=""
  head_now="$(pr_field "$pr" "$ART/pr-check.json" head.sha || true)"
  [ "$head_now" = "$pr_sha" ] || { MERGE_ERR="head of PR #$pr moved (or the API failed), PR left open, nothing merged or deployed"; return 1; }
  git fetch --quiet origin dev || { MERGE_ERR="fetch of dev failed, PR #$pr left open, nothing merged"; return 1; }
  [ "$(git rev-parse --verify origin/dev)" = "$dev_sha" ] \
    || { MERGE_ERR="dev moved during the run, PR #$pr left open for a manual merge, nothing deployed"; return 1; }
  git checkout -q --detach "$dev_sha" \
    || { MERGE_ERR="checkout of dev failed, PR #$pr left open, nothing merged"; return 1; }
  if ! git_id merge --no-ff -q -m "Merge pull request 'chore(upstream): Open WebUI $OWUI_LAT, Open Terminal $OT_LAT' (#$pr) from $branch into dev" "$pr_sha" >>"$ART/merge.log" 2>&1; then
    git merge --abort >/dev/null 2>&1 || true
    MERGE_ERR="local merge of PR #$pr failed, PR left open, nothing deployed"; return 1
  fi
  local_sha="$(git rev-parse HEAD)" || { MERGE_ERR="cannot read the merge commit, PR #$pr left open, nothing merged"; return 1; }
  assert_identity "$local_sha" \
    || { MERGE_ERR="merge commit of PR #$pr does not carry GIT_NAME/GIT_EMAIL, nothing pushed, PR left open"; return 1; }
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
    printf '{"state":"closed"}\n' >"$ART/pr-close.json" || log "could not write pr-close.json"
    forge_api PATCH "/repos/$FORGE_OWNER/$FORGE_REPO/pulls/$pr" -H 'Content-Type: application/json' -d "@$ART/pr-close.json" >/dev/null 2>>"$ART/forge.log" \
      || log "could not close PR #$pr"
  fi
  pr_merge_sha="$(pr_field "$pr" "$ART/pr-after.json" merge_commit_sha || true)"
  if [[ "$pr_merge_sha" =~ ^[0-9a-f]{40}$ ]]; then
    [ "$pr_merge_sha" = "$local_sha" ] \
      || { record_pending "$local_sha"
           MERGE_ERR="merge_commit_sha of PR #$pr differs from the pushed merge; dev was pushed, the next night deploys the pushed merge (AUTO_DEPLOY=1)"; return 1; }
    MERGED_SHA="$pr_merge_sha"
  else
    log "PR has no merge_commit_sha, using the pushed merge commit"
    MERGED_SHA="$local_sha"
  fi
}

# regen_locks: run in the worktree after an Open Terminal bump. Sets LOCK_ERR on failure.
regen_locks() {
  local rem lrc=0
  log "regenerating the shipped locks (LOCK_CMD)"
  rem="$(remaining)"
  [ "$rem" -gt 0 ] || { LOCK_ERR="timeout before the lock regeneration, nothing pushed, artifacts: $ART"; return 1; }
  RT_DIR="$WORK_DIR" run_timed "$rem" 30 bash -c "$LOCK_CMD" >"$ART/lock.log" 2>&1 || lrc=$?
  [ "$lrc" = 0 ] || { LOCK_ERR="lock regeneration failed (exit $lrc), no PR, nothing pushed or deployed, log: $ART/lock.log"; return 1; }
}

finish_red() { # finish_red <text>
  RESULT="$1"
  log "RED: $RESULT"
  notify "termiplus nightly: $RESULT"
  exit 1
}

# do_deploy: needs WORK_DIR (with deploy/live-update.sh), ART, MERGED_SHA, SUMMARY,
# OWUI_NEW and OWUI_LAT. Writes $PENDING_FILE before the deploy and removes it after
# a healthy deploy (or after exit 2, which needs a manual action). Always exits.
do_deploy() {
  local drc=0 hrc=0 rem
  if [ "$AUTO_DEPLOY" != 1 ]; then
    notify "termiplus nightly: $SUMMARY, not deployed (AUTO_DEPLOY=0)"
    exit 0
  fi
  # A deploy that fails or is skipped is tried again the next night.
  echo "$MERGED_SHA ${OWUI_NEW:-0} ${OWUI_LAT:-none} ${PENDING_TRIES:-0}" >"$PENDING_FILE" \
    || finish_red "$SUMMARY, cannot write $PENDING_FILE, not deployed"
  if [ "${DEPLOY_ONLY:-0}" = 1 ]; then
    # Count this retry before anything can skip or crash it, so DEPLOY_MAX_RETRIES
    # always ends the loop (also when the deploy is skipped for lack of time).
    echo "$MERGED_SHA ${OWUI_NEW:-0} ${OWUI_LAT:-none} $((${PENDING_TRIES:-0} + 1))" >"$PENDING_FILE" \
      || finish_red "$SUMMARY, cannot write $PENDING_FILE, not deployed"
  fi
  rem="$(remaining)"
  if [ "$rem" -lt "$DEPLOY_MIN_SECONDS" ]; then
    # A deploy that starts late could overlap the backup window.
    notify "termiplus nightly: $SUMMARY, deploy skipped: ${rem}s left before the hard stop, less than DEPLOY_MIN_SECONDS=$DEPLOY_MIN_SECONDS; the next night retries"
    exit 1
  fi
  [ -n "$LIVE_UPDATE_CONF" ] || { notify "termiplus nightly: $SUMMARY, deploy skipped: LIVE_UPDATE_CONF is not set"; exit 1; }
  log "deploying $MERGED_SHA"
  "$WORK_DIR/deploy/live-update.sh" --config "$LIVE_UPDATE_CONF" "$MERGED_SHA" >"$ART/deploy.log" 2>&1 9>&- || drc=$?
  if [ "$drc" = 2 ]; then
    rm -f "$PENDING_FILE"
    notify "termiplus nightly: $SUMMARY, deploy FAILED and the stack is UNHEALTHY after the rollback, manual action needed, log: $ART/deploy.log"
    exit 1
  elif [ "$drc" = 64 ]; then
    notify "termiplus nightly: $SUMMARY, deploy REFUSED before any change (exit 64), the next night retries, log: $ART/deploy.log"
    exit 1
  elif [ "$drc" != 0 ]; then
    notify "termiplus nightly: $SUMMARY, deploy FAILED (exit $drc), rolled back by live-update, the next night retries, log: $ART/deploy.log"
    exit 1
  fi
  rm -f "$PENDING_FILE"
  SUMMARY="$SUMMARY, deployed, health OK"
  if [ "${OWUI_NEW:-0}" = 1 ] && [ -n "$OWUI_HOOK" ]; then
    # shellcheck disable=SC2086
    $OWUI_HOOK "$OWUI_LAT" >"$ART/owui-hook.log" 2>&1 9>&- || hrc=$?
    if [ "$hrc" != 0 ]; then
      notify "termiplus nightly: $SUMMARY, OWUI hook for $OWUI_LAT FAILED (exit $hrc), log: $ART/owui-hook.log"
      exit 1
    fi
    SUMMARY="$SUMMARY, OWUI hook $OWUI_LAT done"
  fi
  notify "termiplus nightly: $SUMMARY"
  exit 0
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

OWUI_CUR="" OWUI_LAT="" OT_CUR="" OT_LAT="" NEWER=0 OWUI_NEW=0 OT_NEW=0
DEV_SHA=""
ART="$ARTIFACT_DIR/$STAMP"
if [ "$DRY" = 0 ]; then
  git -C "$REPO_DIR" fetch --quiet origin dev \
    || finish_red "fetch of origin/dev failed, nothing done"
fi
DEV_SHA="$(git -C "$REPO_DIR" rev-parse --verify origin/dev)" \
  || finish_red "origin/dev not found in the repository, nothing done"
LAST_GREEN="$(cat "$STATE_FILE" 2>/dev/null || true)"

DETECT_DIR="$(mktemp -d)"
git -C "$REPO_DIR" archive origin/dev image/Dockerfile test/integration/owui-browser/run.sh | tar -x -C "$DETECT_DIR" \
  || finish_red "cannot read the pins from origin/dev, nothing done"
rc=0
detect_out="$("$SCRIPT_DIR/upstream-check.sh" --root "$DETECT_DIR" 9>&-)" || rc=$?
case "$rc" in
  0|10) rm -f "$DETECT_FAIL_FILE" ;;
  *)
    log "upstream-check failed (exit $rc)"
    # One notice per outage: the marker is removed when a detection works again.
    if [ "$DRY" = 0 ] && [ "$(cat "$DETECT_FAIL_FILE" 2>/dev/null || true)" != "$rc" ]; then
      notify "termiplus nightly: upstream detection failed (exit $rc: 2 network, 3 rate limit, 4 bad pin data), nothing done"
      echo "$rc" >"$DETECT_FAIL_FILE" || true
    fi
    NOTIFIED=1   # one notice per outage: a repeated outage exits silent on purpose
    exit 1
    ;;
esac
get() { sed -n "s/^$1=//p" <<<"$detect_out"; }
OWUI_CUR="$(get OWUI_CURRENT)"; OWUI_LAT="$(get OWUI_LATEST)"
OT_CUR="$(get OT_CURRENT)"; OT_LAT="$(get OT_LATEST)"; NEWER="$(get NEWER)"
OWUI_NEW="$(get OWUI_NEWER)"
OT_NEW="$(get OT_NEWER)"
log "pins: OWUI $OWUI_CUR (latest $OWUI_LAT), OT $OT_CUR (latest $OT_LAT)"

# A deploy that failed or was skipped after a merge is tried again while dev has not moved.
DEPLOY_ONLY=0
MERGED_SHA="" PENDING_SHA="" PENDING_OWUI_NEW=0 PENDING_OWUI_LAT="" PENDING_TRIES=0
if [ "$AUTO_DEPLOY" = 1 ] && [ -f "$PENDING_FILE" ]; then
  # Format: <sha> <owui-new 0|1> <owui-version|none> [<retries done>]. A file without the
  # last field (older format) counts as 0 retries.
  read -r PENDING_SHA PENDING_OWUI_NEW PENDING_OWUI_LAT PENDING_TRIES <"$PENDING_FILE" || true
  PENDING_TRIES="${PENDING_TRIES:-0}"
  if [[ "$PENDING_SHA" =~ ^[0-9a-f]{40}$ ]] && [[ "$PENDING_OWUI_NEW" =~ ^[01]$ ]] \
     && [[ "$PENDING_OWUI_LAT" =~ ^([0-9]+(\.[0-9]+)*|none)$ ]] && [[ "$PENDING_TRIES" =~ ^[0-9]+$ ]] \
     && [ "$PENDING_SHA" = "$DEV_SHA" ] && [ "$PENDING_TRIES" -ge "$DEPLOY_MAX_RETRIES" ]; then
    log "deploy of $DEV_SHA failed $PENDING_TRIES retries (DEPLOY_MAX_RETRIES=$DEPLOY_MAX_RETRIES), giving up"
    if [ "$DRY" = 0 ]; then
      notify "termiplus nightly: the deploy of dev $(printf %.8s "$PENDING_SHA") failed after $PENDING_TRIES retries, no more automatic retries; deploy by hand. New bumps can run again"
      rm -f "$PENDING_FILE"
    fi
    PENDING_SHA=""
  elif [[ "$PENDING_SHA" =~ ^[0-9a-f]{40}$ ]] && [[ "$PENDING_OWUI_NEW" =~ ^[01]$ ]] \
     && [[ "$PENDING_OWUI_LAT" =~ ^([0-9]+(\.[0-9]+)*|none)$ ]] && [[ "$PENDING_TRIES" =~ ^[0-9]+$ ]] \
     && [ "$PENDING_SHA" = "$DEV_SHA" ]; then
    DEPLOY_ONLY=1
    log "deploy of $DEV_SHA is pending from an earlier night, deploy only (no new checks)"
  else
    log "deploy-pending file is stale or unusable (dev moved), ignored"
    if [ "$DRY" = 0 ]; then
      notify_once "stale-pending-$PENDING_SHA" "termiplus nightly: the deploy of an earlier merge ($(printf %.8s "$PENDING_SHA")) never completed and dev has moved; deploy by hand if needed"
      rm -f "$PENDING_FILE"
    fi
  fi
fi

if [ "$NEWER" = 0 ] && [ "$DEV_SHA" = "$LAST_GREEN" ] && [ "$DEPLOY_ONLY" = 0 ]; then
  quiet_exit "nothing new and dev has not moved since the last green run"
fi

BRANCH="chore/upstream-owui-${OWUI_LAT}-ot-${OT_LAT}"

if [ "$DRY" = 1 ]; then
  cat <<EOF
PLAN (dry run, nothing was changed)
  dev commit        : $DEV_SHA (last green: ${LAST_GREEN:-none})
  upstream newer    : $NEWER  (OWUI $OWUI_CUR -> $OWUI_LAT, OT $OT_CUR -> $OT_LAT)
  deadline          : $(date -d "@$DEADLINE" '+%F %T')
  artifacts         : $ART
  deploy only       : $DEPLOY_ONLY (1 = retry the pending deploy of dev, steps 2-4 are skipped)
  1. fetch origin/dev, worktree in WORK_DIR
  2. upstream-check --apply, then CHECK_CMD
  3. start VM, wait for ssh, remote.sh BUILD=1 $E2E_ARGS, always stop VM
  4. green: commit on $BRANCH (with regenerated locks after an Open Terminal bump,
     LOCK_CMD), push that branch, open PR to dev, wait for CI, merge locally
     (git merge --no-ff, maintainer identity) and push dev
  5. AUTO_DEPLOY=$AUTO_DEPLOY: ${OWUI_HOOK:+OWUI hook only after live-update; }live-update.sh when 1,
     only if at least DEPLOY_MIN_SECONDS=$DEPLOY_MIN_SECONDS remain before the deadline
  6. notify with a one-line result
EOF
  exit 0
fi

# ------------------------------------------------------------------- run

# No PR pile-up: one open bump PR per pair of target versions.
if [ "$NEWER" = 1 ] && [ "$DEPLOY_ONLY" = 0 ]; then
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

mkdir -p "$ART" || finish_red "cannot create the artifact directory, nothing done"
VM_STARTED=0
WT_CREATED=0
RESULT=""

vm_stop() {
  if [ "$VM_STARTED" = 1 ]; then
    log "stopping the VM"
    bash -c "$VM_STOP" >>"$ART/vm.log" 2>&1 9>&- || log "VM_STOP failed"
    VM_STARTED=0
  fi
}
cleanup() {
  vm_stop
  if [ "$WT_CREATED" = 1 ]; then
    git -C "$REPO_DIR" worktree remove --force "$WORK_DIR" >/dev/null 2>&1 || true
  fi
}
# systemd stops the unit with SIGTERM: on_signal notifies and exits, so on_exit stops the VM.

work_dir_ok || finish_red "WORK_DIR is not safe to delete (it must not be /, HOME, the repository or a parent of them, and an existing path must be an empty directory or a worktree that this script created), nothing done"
if [ -e "$WORK_DIR" ]; then
  # work_dir_ok passed: this is a worktree of REPO_DIR or an empty directory. Nothing else is removed.
  git -C "$REPO_DIR" worktree remove --force "$WORK_DIR" >/dev/null 2>&1 \
    || rm -rf -- "$WORK_DIR" \
    || finish_red "cannot remove the old WORK_DIR, nothing done"
fi
git -C "$REPO_DIR" worktree prune \
  || finish_red "git worktree prune failed, nothing done, artifacts: $ART"
git -C "$REPO_DIR" worktree add --detach "$WORK_DIR" "$DEV_SHA" >/dev/null \
  || finish_red "cannot create the worktree, nothing done, artifacts: $ART"
WT_CREATED=1
# Mark the worktree as ours: work_dir_ok removes an existing WORK_DIR only with this marker.
: >"$(git -C "$WORK_DIR" rev-parse --absolute-git-dir)/nightly-owned" \
  || finish_red "cannot mark the worktree, nothing done, artifacts: $ART"

if [ "$DEPLOY_ONLY" = 1 ]; then
  MERGED_SHA="$PENDING_SHA"
  OWUI_NEW="$PENDING_OWUI_NEW"
  OWUI_LAT="$PENDING_OWUI_LAT"
  SUMMARY="dev $(printf %.8s "$MERGED_SHA") (merged earlier, deploy retried)"
  do_deploy
fi

if [ "$NEWER" = 1 ]; then
  "$SCRIPT_DIR/upstream-check.sh" --apply --root "$WORK_DIR" >"$ART/upstream-apply.txt" 9>&- \
    || finish_red "upstream-check --apply failed, nothing pushed or deployed, artifacts: $ART"
  pins_match "$WORK_DIR" \
    || finish_red "pins after --apply differ from the detected versions (a release landed in between?), nothing pushed, artifacts: $ART"
  if [ "$OT_NEW" = 1 ]; then
    # make lint fails when the shipped lock does not match OPEN_TERMINAL_VERSION.
    regen_locks || finish_red "$LOCK_ERR"
  fi
fi

log "running the local checks (CHECK_CMD)"
rem="$(remaining)"
[ "$rem" -gt 0 ] || finish_red "timeout before the local checks, nothing deployed, artifacts: $ART"
crc=0
RT_DIR="$WORK_DIR" PATH="$HOME/.local/bin:$PATH" run_timed "$rem" 30 bash -c "$CHECK_CMD" >"$ART/check.log" 2>&1 || crc=$?
if [ "$crc" != 0 ]; then
  if [ "$crc" = 124 ] || [ "$crc" = 137 ]; then
    finish_red "timeout during local checks, nothing deployed, artifacts: $ART"
  fi
  finish_red "local checks failed, nothing pushed or deployed, log: $ART/check.log"
fi

log "starting the VM"
VM_STARTED=1
bash -c "$VM_START" >"$ART/vm.log" 2>&1 9>&- || finish_red "VM start failed, nothing deployed, artifacts: $ART"

up=0
waited=0
while [ "$waited" -lt "$VM_WAIT_SECONDS" ] && [ "$(remaining)" -gt 0 ]; do
  # shellcheck disable=SC2086
  if timeout 20 $VM_SSH true >/dev/null 2>&1 9>&-; then up=1; break; fi
  sleep 5; waited=$((waited + 5))
done
[ "$up" = 1 ] || finish_red "VM did not become reachable, nothing deployed, artifacts: $ART"

rem="$(remaining)"
[ "$rem" -gt 0 ] || finish_red "timeout before the E2E run, nothing deployed, artifacts: $ART"
log "running the E2E ($E2E_ARGS), at most ${rem}s"
erc=0
rm -rf "$ART/e2e"   # a stale result from an earlier run must never count
# shellcheck disable=SC2086
VM_SSH="$VM_SSH" LOCAL_OUT="$ART/e2e" BUILD=1 run_timed "$rem" 60 \
  "$WORK_DIR/test/integration/owui-browser/remote.sh" $E2E_ARGS >"$ART/e2e.log" 2>&1 || erc=$?
vm_stop
if [ "$erc" = 124 ] || [ "$erc" = 137 ]; then
  finish_red "timeout (hard stop reached), VM stopped, nothing deployed, artifacts: $ART"
fi
verdict="$(e2e_eval "$ART/e2e/results.json")"
case "$verdict" in
  pass) ;;
  invalid) finish_red "E2E produced no usable results (missing, unreadable or empty results.json, exit $erc), nothing deployed, artifacts: $ART" ;;
  *) finish_red "E2E failed (check ${verdict#fail }), nothing deployed, artifacts: $ART" ;;
esac
[ "$erc" = 0 ] || finish_red "E2E failed (exit $erc), nothing deployed, artifacts: $ART"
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
# -B: a leftover local branch from an earlier failed run must not block this run.
git checkout -q -B "$BRANCH" || finish_red "cannot create the branch $BRANCH, nothing pushed, artifacts: $ART"
git add image/Dockerfile test/integration/owui-browser/run.sh \
  || finish_red "git add failed, nothing pushed, artifacts: $ART"
if [ "$OT_NEW" = 1 ]; then
  git add image/requirements-open-terminal.lock image/desktop/requirements-workspace.lock \
    || finish_red "git add of the locks failed, nothing pushed, artifacts: $ART"
fi
git_id commit -q -m "chore(upstream): Open WebUI $OWUI_LAT, Open Terminal $OT_LAT" \
  -m "Automated nightly bump. make check and the browser E2E passed in a disposable VM." \
  || finish_red "commit failed, nothing pushed, artifacts: $ART"
PR_SHA="$(git rev-parse HEAD)" || finish_red "cannot read the bump commit, nothing pushed"
# The checks and the E2E ran on the whole working tree, the commit holds only the pins and
# locks. Any other change means dev would get a tree that was not tested.
dirty="$(git status --porcelain --untracked-files=all 2>&1)" \
  || finish_red "git status failed after the commit, nothing pushed, artifacts: $ART"
[ -z "$dirty" ] \
  || finish_red "the worktree has changes outside the bump commit (the tested tree differs from the commit), nothing pushed, artifacts: $ART, first: $(head -n1 <<<"$dirty")"
assert_identity "$PR_SHA" || finish_red "bump commit does not carry GIT_NAME/GIT_EMAIL, nothing pushed, artifacts: $ART"
git push --quiet origin "refs/heads/$BRANCH:refs/heads/$BRANCH" \
  || finish_red "push of $BRANCH failed, nothing merged or deployed"

REPO_PATH="/repos/$FORGE_OWNER/$FORGE_REPO"
printf '{"title":"chore(upstream): Open WebUI %s, Open Terminal %s","head":"%s","base":"dev","body":"Automated nightly bump. make check and the browser E2E passed in a disposable VM."}\n' \
  "$OWUI_LAT" "$OT_LAT" "$BRANCH" >"$ART/pr-create.json"
forge_api POST "$REPO_PATH/pulls" -H 'Content-Type: application/json' -d "@$ART/pr-create.json" >"$ART/pr-response.json" 2>>"$ART/forge.log" \
  || finish_red "could not open the pull request, branch $BRANCH pushed, nothing merged, artifacts: $ART"
PR_NUM="$(api_json "$ART/pr-response.json" number || true)"
[[ "$PR_NUM" =~ ^[0-9]+$ ]] || finish_red "pull request response unusable, branch $BRANCH pushed, nothing merged, artifacts: $ART"
log "opened PR #$PR_NUM"

# The CI wait never outlasts the run deadline (hard stop).
ci_deadline=$(($(date +%s) + CI_WAIT_MINUTES * 60))
[ "$ci_deadline" -le "$DEADLINE" ] || ci_deadline="$DEADLINE"
ci_state=""
while :; do
  forge_api GET "$REPO_PATH/commits/$PR_SHA/status" >"$ART/ci-status.json" 2>>"$ART/forge.log" || true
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

[ "$(remaining)" -gt 0 ] || finish_red "timeout: CI turned green after the hard stop, PR #$PR_NUM left open, nothing merged or deployed"
local_merge "$PR_NUM" "$PR_SHA" "$DEV_SHA" "$BRANCH" || finish_red "$MERGE_ERR"
echo "$MERGED_SHA" >"$STATE_FILE"
# The merge is on dev, but Forgejo did not confirm it: report red and do not deploy.
[ -z "$MERGE_NOTE" ] || finish_red "$MERGE_NOTE"
SUMMARY="OWUI $OWUI_LAT + OT $OT_LAT green, merged to dev"
log "$SUMMARY ($MERGED_SHA)"

# ------------------------------------------------------------------ deploy

do_deploy
