#!/usr/bin/env bash
# Builds the desktop image on top of a terminal image.
#   image/build-desktop.sh TAG BASE [docker build args...]
# It uses deploy/workspace-packages.lock when that file exists. Otherwise it
# uses the shipped lock. A local lock older than deploy/workspace-packages.in
# stops the build. DRY_RUN=1 prints the docker command and exits.
# See docs/workspace-packages.md.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
IN="${WORKSPACE_IN:-$ROOT/deploy/workspace-packages.in}"
LOCK="${WORKSPACE_LOCK:-$ROOT/deploy/workspace-packages.lock}"

if [ $# -lt 2 ]; then
  echo "usage: build-desktop.sh TAG BASE [docker build args...]" >&2
  exit 2
fi
TAG="$1"
BASE="$2"
shift 2

if [ -f "$IN" ] && { [ ! -f "$LOCK" ] || [ "$IN" -nt "$LOCK" ]; }; then
  echo "build-desktop.sh: deploy/workspace-packages.in is newer than deploy/workspace-packages.lock (or the lock is missing): run make lock-python" >&2
  exit 1
fi

CTX=()
TMP="<tmpdir>"
if [ -f "$LOCK" ]; then
  if ! grep -q -- '--hash=sha256:' "$LOCK"; then
    echo "build-desktop.sh: deploy/workspace-packages.lock has no hashes: run make lock-python" >&2
    exit 1
  fi
  echo "using local lock deploy/workspace-packages.lock"
  if [ "${DRY_RUN:-0}" != 1 ]; then
    TMP="$(mktemp -d)"
    trap 'rm -rf "$TMP"' EXIT
    cp "$LOCK" "$TMP/requirements-workspace.lock"
  fi
  CTX=(--build-context "workspace-lock=$TMP")
else
  echo "using shipped lock image/desktop/requirements-workspace.lock"
fi

CMD=(docker build "$@" --build-arg "BASE=$BASE" "${CTX[@]}" -t "$TAG" "$ROOT/image/desktop")
if [ "${DRY_RUN:-0}" = 1 ]; then
  echo "${CMD[*]}"
  exit 0
fi
"${CMD[@]}"
