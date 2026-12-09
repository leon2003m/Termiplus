#!/usr/bin/env bash
# Detect new releases of the two upstreams and optionally bump the pins.
#
#   scripts/upstream-check.sh [--apply] [--only owui|ot] [--root DIR]
#
# Pins that are read and rewritten (nothing else is touched):
#   image/Dockerfile                              ARG OPEN_TERMINAL_VERSION=<ver>
#   test/integration/owui-browser/run.sh          OWUI_IMAGE default ...open-webui:<ver>-slim
#
# Latest versions come from the public GitHub API (no token): the latest
# release that is neither a prerelease nor a draft. A pin is never lowered.
#
# Output (stdout, KEY=VALUE, one per line):
#   OWUI_CURRENT OWUI_LATEST OWUI_NEWER  OT_CURRENT OT_LATEST OT_NEWER  NEWER
#   and with --apply also APPLIED=<space separated list: owui ot, or empty>
# An Open Terminal bump also needs `make lock-python-shipped` (scripts/nightly.sh runs it).
#
# Exit codes:
#   0  up to date (or --apply finished)   10 newer release available (report)
#   2  network or API error               3  GitHub rate limit
#   4  pin not found or bad data          64 usage error
#
# Environment (for tests): UPSTREAM_API_BASE (default https://api.github.com).
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
APPLY=0
ONLY=""
API="${UPSTREAM_API_BASE:-https://api.github.com}"

usage() { sed -n '2,3p' "$0" >&2; exit 64; }

while [ $# -gt 0 ]; do
  case "$1" in
    --apply) APPLY=1 ;;
    --only) shift; [ $# -gt 0 ] || usage; ONLY="$1" ;;
    --root) shift; [ $# -gt 0 ] || usage; ROOT="$(cd "$1" && pwd)" ;;
    -h|--help) usage ;;
    *) echo "unknown argument: $1" >&2; usage ;;
  esac
  shift
done
case "$ONLY" in ""|owui|ot) ;; *) echo "--only takes owui or ot" >&2; exit 64 ;; esac

DOCKERFILE="$ROOT/image/Dockerfile"
RUNSH="$ROOT/test/integration/owui-browser/run.sh"
VER_RE='^[0-9]+(\.[0-9]+)*$'

die() { local rc="$1"; shift; echo "upstream-check: $*" >&2; exit "$rc"; }

current_ot() {
  sed -n 's/^ARG OPEN_TERMINAL_VERSION=\([0-9][0-9.]*\)$/\1/p' "$DOCKERFILE" | head -n1
}
current_owui() {
  # shellcheck disable=SC2016 # the ${...} is literal text in run.sh
  sed -n 's/^OWUI_IMAGE="\${OWUI_IMAGE:-ghcr\.io\/open-webui\/open-webui:\([0-9][0-9.]*\)-slim}"$/\1/p' "$RUNSH" | head -n1
}

latest() { # latest <owner/repo>
  local repo="$1" body code
  body="$(mktemp)"
  code="$(curl -sS --max-time 30 -o "$body" -w '%{http_code}' \
    -H 'Accept: application/vnd.github+json' -H 'User-Agent: termiplus-upstream-check' \
    "$API/repos/$repo/releases/latest")" || { rm -f "$body"; die 2 "cannot reach GitHub for $repo"; }
  case "$code" in
    200) ;;
    403|429) rm -f "$body"; die 3 "GitHub rate limit or access denied (HTTP $code) for $repo" ;;
    *) rm -f "$body"; die 2 "GitHub API returned HTTP $code for $repo" ;;
  esac
  python3 -I -c '
import json, re, sys
d = json.load(open(sys.argv[1]))
if d.get("prerelease") or d.get("draft"):
    sys.exit(1)
t = str(d.get("tag_name", "")).lstrip("v")
if not re.fullmatch(r"[0-9]+(\.[0-9]+)*", t):
    sys.exit(2)
print(t)' "$body" || { rm -f "$body"; die 4 "unusable release data for $repo"; }
  rm -f "$body"
}

newer() { # newer <latest> <current>: true when latest > current
  python3 -I -c '
import sys
a, b = ([int(x) for x in v.split(".")] for v in sys.argv[1:3])
sys.exit(0 if a > b else 1)' "$1" "$2"
}

[ -f "$DOCKERFILE" ] || die 4 "missing $DOCKERFILE"
[ -f "$RUNSH" ] || die 4 "missing $RUNSH"

OT_CUR="" OT_LAT="" OT_NEW=0 OWUI_CUR="" OWUI_LAT="" OWUI_NEW=0

if [ "$ONLY" != ot ]; then
  OWUI_CUR="$(current_owui)"
  [[ "$OWUI_CUR" =~ $VER_RE ]] || die 4 "OWUI_IMAGE pin not found in $RUNSH"
  OWUI_LAT="$(latest open-webui/open-webui)"
  if newer "$OWUI_LAT" "$OWUI_CUR"; then OWUI_NEW=1; fi
fi
if [ "$ONLY" != owui ]; then
  OT_CUR="$(current_ot)"
  [[ "$OT_CUR" =~ $VER_RE ]] || die 4 "OPEN_TERMINAL_VERSION pin not found in $DOCKERFILE"
  OT_LAT="$(latest open-webui/open-terminal)"
  if newer "$OT_LAT" "$OT_CUR"; then OT_NEW=1; fi
fi

APPLIED=""
if [ "$APPLY" = 1 ]; then
  if [ "$OWUI_NEW" = 1 ]; then
    sed -i "s#^\\(OWUI_IMAGE=\"\${OWUI_IMAGE:-ghcr\\.io/open-webui/open-webui:\\)[0-9][0-9.]*\\(-slim}\"\\)\$#\\1${OWUI_LAT}\\2#" "$RUNSH"
    [ "$(current_owui)" = "$OWUI_LAT" ] || die 4 "could not rewrite the Open WebUI pin"
    APPLIED="owui"
  fi
  if [ "$OT_NEW" = 1 ]; then
    sed -i "s#^\\(ARG OPEN_TERMINAL_VERSION=\\)[0-9][0-9.]*\$#\\1${OT_LAT}#" "$DOCKERFILE"
    [ "$(current_ot)" = "$OT_LAT" ] || die 4 "could not rewrite the Open Terminal pin"
    APPLIED="${APPLIED:+$APPLIED }ot"
    echo "upstream-check: regenerate the shipped locks now: make lock-python-shipped (needs docker); make lint fails without it" >&2
  fi
fi

NEWER=0
if [ "$OWUI_NEW" = 1 ] || [ "$OT_NEW" = 1 ]; then NEWER=1; fi
echo "OWUI_CURRENT=$OWUI_CUR"
echo "OWUI_LATEST=$OWUI_LAT"
echo "OWUI_NEWER=$OWUI_NEW"
echo "OT_CURRENT=$OT_CUR"
echo "OT_LATEST=$OT_LAT"
echo "OT_NEWER=$OT_NEW"
echo "NEWER=$NEWER"
if [ "$APPLY" = 1 ]; then
  echo "APPLIED=$APPLIED"
  exit 0
fi
if [ "$NEWER" = 1 ]; then exit 10; fi
exit 0
