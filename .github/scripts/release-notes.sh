#!/usr/bin/env bash
# Prints the CHANGELOG.md section of a release tag. Fails if there are no notes.
#
#   release-notes.sh TAG CHANGELOG
#
# A release (v1.2.3) needs its own section. A release candidate (v1.2.3-rc.4)
# uses the first section with text of: [1.2.3-rc.4], [1.2.3], [Unreleased].
set -euo pipefail

[ "$#" = 2 ] || { echo "usage: $0 TAG CHANGELOG" >&2; exit 2; }
[[ "$1" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$ ]] || { echo "not a release tag: '$1'" >&2; exit 1; }
version="${1#v}"
names=("$version")
[ "$version" = "${version%%-*}" ] || names+=("${version%%-*}" Unreleased)

for name in "${names[@]}"; do
  notes="$(awk -v h="## [$name]" 'index($0, h) == 1 {f=1; next} /^## \[/ {f=0} f' "$2")"
  if [[ "$notes" =~ [^[:space:]] ]]; then
    printf '%s\n' "$notes"
    exit 0
  fi
done
echo "$2 has no notes for $1 (looked for: ${names[*]})" >&2
exit 1
