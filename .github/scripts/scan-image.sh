#!/usr/bin/env bash
# Scans a pushed image candidate. A HIGH or CRITICAL vulnerability with a fix
# fails the job, so the image is not signed and gets no release tag.
#
#   scan-image.sh IMAGE REFERENCE       # gateway ghcr.io/<owner>/termiplus-gateway@sha256:...
#
# Writes trivy-IMAGE.txt, sbom-IMAGE.spdx.json and digest-IMAGE.txt (only after a
# clean scan: compose-images.sh and promote-images.sh need it).
set -euo pipefail

[ "$#" = 2 ] || { echo "usage: $0 IMAGE REFERENCE" >&2; exit 2; }
image="$1" ref="$2" report="trivy-$1.txt"

rc=0
: >"$report"
trivy image --quiet --scanners vuln --severity HIGH,CRITICAL --ignore-unfixed --exit-code 1 \
  --format table --output "$report" "$ref" || rc=$?
{ echo "## termiplus-$image"; echo "\`$ref\`"; echo '```'; cat "$report"; echo '```'; } >>"${GITHUB_STEP_SUMMARY:-/dev/null}"
if [ "$rc" != 0 ]; then
  cat "$report"
  echo "::error::scan of termiplus-$image failed or found fixable HIGH/CRITICAL vulnerabilities"
  exit 1
fi
trivy image --quiet --format spdx-json --output "sbom-$image.spdx.json" "$ref"
echo "$image $ref" >"digest-$image.txt"
