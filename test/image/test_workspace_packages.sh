#!/usr/bin/env bash
# Checks the workspace package scripts without docker: argument validation of
# image/lock-python.sh, the staleness and hash checks of image/build-desktop.sh,
# and the build context hook in image/desktop/Dockerfile.
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
W="$(mktemp -d)"
trap 'rm -rf "$W"' EXIT
FAILED=0

pass() { echo "ok   $1"; }
fail() { echo "FAIL $1"; FAILED=1; }

# expect_fail NAME PATTERN CMD...: the command must fail and print PATTERN.
expect_fail() {
  local name="$1" pat="$2" out
  shift 2
  if out="$("$@" 2>&1)"; then fail "$name (command succeeded)"; return; fi
  if grep -q -- "$pat" <<<"$out"; then pass "$name"; else fail "$name (message: $out)"; fi
}
# expect_ok NAME PATTERN CMD...
expect_ok() {
  local name="$1" pat="$2" out
  shift 2
  if ! out="$("$@" 2>&1)"; then fail "$name (command failed: $out)"; return; fi
  if grep -q -- "$pat" <<<"$out"; then pass "$name"; else fail "$name (output: $out)"; fi
}

LOCKPY="$ROOT/image/lock-python.sh"
BUILD="$ROOT/image/build-desktop.sh"

echo "numpy==1.26.4" > "$W/my.in"
expect_ok   "lock-python default dry run" "mode: shipped locks" "$LOCKPY" --dry-run
expect_ok   "lock-python custom dry run" "mode: custom workspace lock" "$LOCKPY" --dry-run --add "$W/my.in" --out "$W/my.lock"
expect_fail "lock-python needs --out" "--out is required" "$LOCKPY" --dry-run --add "$W/my.in"
expect_fail "lock-python rejects missing file" "no such file" "$LOCKPY" --dry-run --add "$W/none.in" --out "$W/my.lock"
expect_fail "lock-python rejects shipped lock as output" "shipped lock" "$LOCKPY" --dry-run --add "$W/my.in" --out "$W/requirements-workspace.lock"
expect_fail "lock-python rejects unknown option" "unknown option" "$LOCKPY" --bogus

# build-desktop.sh: no local files means the shipped lock.
export DRY_RUN=1 WORKSPACE_IN="$W/ws.in" WORKSPACE_LOCK="$W/ws.lock"
expect_ok   "build uses shipped lock by default" "using shipped lock" "$BUILD" t:1 base:1

# .in without a lock, then a lock older than the .in.
echo "polars==1.9.0" > "$W/ws.in"
expect_fail "build fails when the lock is missing" "run make lock-python" "$BUILD" t:1 base:1
printf 'polars==1.9.0 \\\n    --hash=sha256:00\n' > "$W/ws.lock"
touch -d '2 hours ago' "$W/ws.lock"
expect_fail "build fails when the .in is newer" "run make lock-python" "$BUILD" t:1 base:1

# A fresh lock is used through the named build context.
touch "$W/ws.lock"
expect_ok   "build uses the local lock" "build-context workspace-lock=" "$BUILD" t:1 base:1

# A lock without hashes fails.
echo "polars==1.9.0" > "$W/ws.lock"
expect_fail "build fails on a lock without hashes" "no hashes" "$BUILD" t:1 base:1

# Dockerfile keeps the default context stage, the hash check and --require-hashes.
DF="$ROOT/image/desktop/Dockerfile"
# check_grep NAME PATTERN FILE: the file must contain PATTERN.
check_grep() {
  if grep -q -- "$2" "$3"; then pass "$1"; else fail "$1"; fi
}
check_grep "Dockerfile has the workspace-lock stage" '^FROM scratch AS workspace-lock$' "$DF"
check_grep "Dockerfile installs from the workspace-lock stage" 'COPY --from=workspace-lock' "$DF"
check_grep "Dockerfile requires hashes" '--require-hashes' "$DF"
check_grep "shipped lock has hashes" '--hash=sha256:' "$ROOT/image/desktop/requirements-workspace.lock"

# The lock generator is pinned: a hashed tools lock, installed with --require-hashes.
expect_ok   "lock-python tools dry run" "mode: tools lock" "$LOCKPY" --dry-run --tools
expect_fail "lock-python --tools rejects --add" "cannot be combined" "$LOCKPY" --dry-run --tools --add "$W/my.in" --out "$W/my.lock"
check_grep "tools lock has hashes" '--hash=sha256:' "$ROOT/image/pip-tools.lock"
check_grep "tools lock pins pip-tools" '^pip-tools==' "$ROOT/image/pip-tools.lock"
check_grep "lock-python installs the tools with --require-hashes" 'pip install -q --require-hashes -r /work/pip-tools.lock' "$LOCKPY"
if grep -n 'pip install' "$LOCKPY" | grep -v -- '--require-hashes' | grep -q 'pip-tools'; then
  # Only the documented bootstrap of --tools may install pip-tools without hashes.
  if [ "$(grep -c 'pip install -q pip-tools' "$LOCKPY")" = 1 ]; then pass "only the --tools bootstrap installs without hashes"; else fail "unhashed pip-tools install outside the bootstrap"; fi
else
  pass "only the --tools bootstrap installs without hashes"
fi

exit "$FAILED"
