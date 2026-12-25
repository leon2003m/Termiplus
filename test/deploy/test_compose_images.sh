#!/usr/bin/env bash
# Tests .github/scripts/compose-images.sh with stub digests (no docker).
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
SCRIPT="$ROOT/.github/scripts/compose-images.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

die() { echo "FAIL  $*" >&2; exit 1; }

HEX="$(printf 'a%.0s' $(seq 1 64))"
digests() { # dir
  rm -rf "$1"
  mkdir -p "$1"
  local img
  for img in gateway sockproxy mcp dns-forwarder desktop terminal; do
    echo "$img ghcr.io/leon2003m/termiplus-$img@sha256:$HEX" >"$1/digest-$img.txt"
  done
}

digests "$WORK/in"
"$SCRIPT" "$WORK/in" "$WORK/out"
grep -qxF "# TERMINAL_IMAGE=ghcr.io/leon2003m/termiplus-desktop@sha256:$HEX" "$WORK/out/docker-compose.images.yml" ||
  die "no TERMINAL_IMAGE line for the desktop image"
grep -qxF "# TERMINAL_IMAGE=ghcr.io/leon2003m/termiplus-terminal@sha256:$HEX" "$WORK/out/docker-compose.images.yml" ||
  die "no TERMINAL_IMAGE line for the terminal image"

# "service image-name" for every service with a termiplus image in a compose file.
ours() {
  awk '
    /^[^ #]/ { in_services = ($0 == "services:") }
    in_services && /^  [a-z0-9-]+:/ { svc = $1; sub(/:$/, "", svc) }
    in_services && /^    image: ghcr\.io\/leon2003m\/termiplus-/ {
      img = $2; sub(/.*\/termiplus-/, "", img); sub(/[:@].*/, "", img); print svc, img
    }' "$1" | sort
}
# Every compose file with our images has an overlay that pins exactly those.
checked=0
for file in "$ROOT"/deploy/docker-compose*.yml; do
  name="${file##*/docker-compose}"
  case "$name" in
    .images*) continue ;; # overlays of a release, downloaded into the checkout
    .yml) overlay=docker-compose.images.yml ;;
    *) overlay="docker-compose.images$name" ;;
  esac
  want="$(ours "$file")"
  [ -n "$want" ] || continue
  [ -f "$WORK/out/$overlay" ] || die "${file##*/} has termiplus images but there is no $overlay"
  got="$(ours "$WORK/out/$overlay")"
  [ "$got" = "$want" ] || die "$overlay pins [$got], ${file##*/} has [$want]"
  checked=$((checked + 1))
done
made="$(find "$WORK/out" -type f | wc -l)"
[ "$checked" = "$made" ] || die "$made overlays written, $checked match a compose file"

refuses() { # description
  if "$SCRIPT" "$WORK/bad" "$WORK/badout" 2>/dev/null; then die "accepted $1"; fi
  [ ! -e "$WORK/badout" ] || die "wrote files for $1"
}
for img in gateway sockproxy mcp dns-forwarder desktop terminal; do
  digests "$WORK/bad"
  rm "$WORK/bad/digest-$img.txt"
  refuses "a missing $img digest"
done
ref="ghcr.io/leon2003m/termiplus-gateway"
for line in "" "gateway $ref:1.3.1" "gateway $ref@sha256:abc" "gateway $ref@sha256:${HEX}a" \
  "gateway $ref@sha256:${HEX%a}g" "mcp $ref@sha256:$HEX" "gateway ghcr.io/leon2003m/termiplus-mcp@sha256:$HEX" \
  "gateway docker.io/leon2003m/termiplus-gateway@sha256:$HEX" "gateway $ref@sha256:$HEX extra" \
  "gateway $ref@sha256:$HEX"$'\n'"gateway $ref@sha256:$HEX"; do
  digests "$WORK/bad"
  printf '%s\n' "$line" >"$WORK/bad/digest-gateway.txt"
  refuses "the line '$line'"
done
echo "ok  compose-images.sh"
