#!/usr/bin/env bash
# Tests .github/scripts/{release-notes,scan-image,promote-images}.sh with a stub
# trivy and a stub registry (no docker, no network).
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
S="$ROOT/.github/scripts"
W="$(mktemp -d)"
trap 'rm -rf "$W"' EXIT
FAILED=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1"; FAILED=1; }
is() { if [ "$2" = "$3" ]; then pass "$1"; else fail "$1: got [$2], want [$3]"; fi; }

# --- release-notes.sh
cat >"$W/CHANGELOG.md" <<'MD'
# Changelog

## [Unreleased]

- next

## [1.4.0] - 2026-12-30

- final

## [1.3.0] - 2026-12-09

## [1.2.0-rc.1] - 2026-12-01

- candidate
MD
notes() { "$S/release-notes.sh" "$1" "${2:-$W/CHANGELOG.md}" 2>/dev/null | grep .; }
is "notes of a release" "$(notes v1.4.0)" "- final"
is "notes of a release candidate" "$(notes v1.2.0-rc.1)" "- candidate"
is "a candidate without a section uses the section of its release" "$(notes v1.4.0-rc.2)" "- final"
is "a candidate of an unwritten release uses Unreleased" "$(notes v1.5.0-rc.1)" "- next"
for tag in v1.5.0 v1.3.0 v1x4.0 1.4.0 ""; do
  if "$S/release-notes.sh" "$tag" "$W/CHANGELOG.md" >/dev/null 2>&1; then fail "notes: '$tag' is refused"; else pass "notes: '$tag' is refused"; fi
done
printf '## [Unreleased]\n\n## [1.0.0]\n' >"$W/empty.md"
if "$S/release-notes.sh" v2.0.0-rc.1 "$W/empty.md" >/dev/null 2>&1; then fail "empty notes are refused"; else pass "empty notes are refused"; fi

# --- stubs
mkdir "$W/bin"
cat >"$W/bin/trivy" <<'SH'
#!/bin/sh
# A finding fails the scan only with --exit-code, as in Trivy.
code=0 out=/dev/null
for a in "$@"; do
  case "$prev" in --exit-code) code="$a" ;; --output) out="$a" ;; esac
  prev="$a"
done
echo "report" >"$out"
[ "$TRIVY" = clean ] || exit "$code"
SH
# docker buildx imagetools: the registry is a file with lines "TAG DIGEST".
cat >"$W/bin/docker" <<'SH'
#!/usr/bin/env bash
[ "$1 $2" = "buildx imagetools" ] || exit 1
ref="${!#}"
case "$3" in
  inspect)
    case "$ref" in
      *@sha256:*) ! grep -qxF "$ref" "$REGISTRY.missing" ;;
      *) d="$(awk -v t="$ref" '$1 == t {print $2}' "$REGISTRY")"; [ -n "$d" ] && printf '{"digest":"%s"}\n' "$d" ;;
    esac ;;
  create)
    while [ "$#" -gt 1 ]; do
      if [ "$1" = -t ]; then
        d="${ref#*@}"
        [ "${COPY:-}" != changed ] || d="sha256:changed"
        grep -v "^$2 " "$REGISTRY" >"$REGISTRY.new"
        echo "$2 $d" >>"$REGISTRY.new"
        mv "$REGISTRY.new" "$REGISTRY"
      fi
      shift
    done ;;
esac
SH
chmod +x "$W"/bin/*
export PATH="$W/bin:$PATH" REGISTRY="$W/registry" TRIVY COPY

# --- scan-image.sh
HEX="$(printf 'a%.0s' $(seq 1 64))"
REPO=ghcr.io/leon2003m/termiplus
scan() { # in a new directory; exit status in RC
  rm -rf "$W/scan"; mkdir "$W/scan"
  RC=0
  (cd "$W/scan" && GITHUB_STEP_SUMMARY="$W/scan/summary" "$S/scan-image.sh" mcp "$REPO-mcp@sha256:$HEX") >/dev/null 2>&1 || RC=$?
}
TRIVY=clean; scan
is "a clean scan writes the digest file" "$RC $(cat "$W/scan/digest-mcp.txt")" "0 mcp $REPO-mcp@sha256:$HEX"
if [ -s "$W/scan/sbom-mcp.spdx.json" ] && [ -s "$W/scan/trivy-mcp.txt" ]; then pass "a clean scan writes report and SBOM"; else fail "a clean scan writes report and SBOM"; fi
TRIVY=finding; scan
if [ "$RC" != 0 ] && [ ! -e "$W/scan/digest-mcp.txt" ]; then pass "a finding fails the scan and gives no digest"; else fail "a finding fails the scan and gives no digest"; fi
if grep -q report "$W/scan/summary"; then pass "a finding is in the summary"; else fail "a finding is in the summary"; fi

# --- promote-images.sh
IMAGES="gateway sockproxy mcp dns-forwarder desktop terminal"
OLD="sha256:old"
candidate() { # TAG...: the artifacts of the image jobs, and a registry with old aliases
  rm -rf "$W/dist"; mkdir "$W/dist"
  : >"$REGISTRY"; : >"$REGISTRY.missing"
  local img t
  for img in $IMAGES; do
    echo "$img $REPO-$img@sha256:$HEX" >"$W/dist/digest-$img.txt"
    for t in "$@"; do echo "$REPO-$img:$t"; done >"$W/dist/tags-$img.txt"
    echo "$REPO-$img:latest $OLD" >>"$REGISTRY"
  done
}
promote() { RC=0; "$S/promote-images.sh" "$1" "$W/dist" >"$W/log" 2>&1 || RC=$?; }
count() { grep -c ":$1 $2\$" "$REGISTRY"; }

candidate 1.4.0 1.4 latest
promote v1.4.0
is "a release moves every alias" "$RC $(count 1.4.0 "sha256:$HEX") $(count 1.4 "sha256:$HEX") $(count latest "sha256:$HEX")" "0 6 6 6"
promote v1.4.0
is "a second run gives the same result" "$RC $(count latest "sha256:$HEX") $(wc -l <"$REGISTRY")" "0 6 18"

candidate 1.4.0-rc.1
promote v1.4.0-rc.1
is "a candidate gets only its own tag" "$RC $(count 1.4.0-rc.1 "sha256:$HEX") $(count latest "$OLD")" "0 6 6"

refused() { # description TAG: fails and leaves the registry as it was
  cp "$REGISTRY" "$W/before"
  promote "$2"
  if [ "$RC" != 0 ] && cmp -s "$W/before" "$REGISTRY"; then pass "$1: no tag changes"; else fail "$1: no tag changes (exit $RC)"; fi
}
candidate 1.4.0-rc.1; rm "$W/dist/digest-desktop.txt"
refused "failed desktop build or scan" v1.4.0-rc.1
candidate 1.4.0-rc.1; rm "$W/dist/tags-terminal.txt"
refused "missing tag list" v1.4.0-rc.1
candidate 1.4.0-rc.1; : >"$W/dist/tags-terminal.txt"
refused "empty tag list" v1.4.0-rc.1
candidate 1.4.0-rc.1 latest
refused "candidate that would move latest" v1.4.0-rc.1
candidate 1.4.0 latest
refused "tags of another version" v1.4.1
candidate 1.4.0; echo "$REPO-mcp:1.4.0" >"$W/dist/tags-gateway.txt"
refused "tag of another image" v1.4.0
candidate 1.4.0; echo "gateway $REPO-gateway@sha256:abc" >"$W/dist/digest-gateway.txt"
refused "malformed digest" v1.4.0
candidate 1.4.0; echo "$REPO-terminal@sha256:$HEX" >"$REGISTRY.missing"
refused "digest that is not in the registry" v1.4.0

candidate 1.4.0
COPY=changed; promote v1.4.0; COPY=
if [ "$RC" != 0 ]; then pass "a tag with another digest fails the job"; else fail "a tag with another digest fails the job"; fi

exit "$FAILED"
