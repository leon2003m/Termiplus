#!/usr/bin/env bash
# Gives the image candidates of a release their public tags. Last step before the
# GitHub release: every build, scan and signature is done.
#
#   promote-images.sh TAG DIR           # v1.2.3 or v1.2.3-rc.4
#
# DIR holds, for each image, digest-<image>.txt ("<image> <repository>@sha256:...")
# and tags-<image>.txt (one "<repository>:<tag>" per line). Everything is checked
# before the first tag changes. A second run gives the same result.
set -euo pipefail

[ "$#" = 2 ] || { echo "usage: $0 TAG DIR" >&2; exit 2; }
version="${1#v}"
DIR="$2"
IMAGES=(gateway sockproxy mcp dns-forwarder desktop terminal)
die() { echo "::error::$*. No tag was changed." >&2; exit 1; }

declare -A REF TAGS
for img in "${IMAGES[@]}"; do
  line="$(cat "$DIR/digest-$img.txt")" || die "no digest for $img"
  re="^$img (ghcr\.io/[a-z0-9._-]+/termiplus-$img)@(sha256:[0-9a-f]{64})\$"
  [[ "$line" =~ $re ]] || die "malformed digest for $img: $line"
  repo="${BASH_REMATCH[1]}"
  REF[$img]="$repo@${BASH_REMATCH[2]}"
  TAGS[$img]="$(cat "$DIR/tags-$img.txt")" || die "no tags for $img"
  grep -qxF -- "$repo:$version" <<<"${TAGS[$img]}" || die "$repo:$version is not in the tags of $img"
  while read -r tag; do
    [[ "$tag" == "$repo":* ]] || die "unexpected tag for $img: $tag"
    # A release candidate must not move latest or 1.2.
    [[ "$version" != *-* || "$tag" == "$repo:$version" ]] || die "$tag for the pre-release $version"
  done <<<"${TAGS[$img]}"
done
for img in "${IMAGES[@]}"; do
  docker buildx imagetools inspect "${REF[$img]}" >/dev/null || die "${REF[$img]} is not in the registry"
done

for img in "${IMAGES[@]}"; do
  while read -r tag; do
    # --prefer-index=false copies the candidate as it is, so the digest stays.
    docker buildx imagetools create --prefer-index=false -t "$tag" "${REF[$img]}" </dev/null
    got="$(docker buildx imagetools inspect --format '{{json .Manifest}}' "$tag" </dev/null | jq -r .digest)"
    [ "$got" = "${REF[$img]#*@}" ] || { echo "::error::$tag is $got, want ${REF[$img]#*@}" >&2; exit 1; }
    echo "$tag -> $got"
  done <<<"${TAGS[$img]}"
done
