#!/usr/bin/env bash
# Stub tests for scripts/nightly.sh: idle guard, CI status evaluation, merge body,
# skip counter. No VM, no network. Run: test/nightly/test_nightly.sh
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
T="$(mktemp -d)"
trap 'rm -rf "$T"' EXIT
mkdir -p "$T/bin" "$T/state"
fails=0
ok() { echo "ok   $1"; }
bad() { echo "FAIL $1"; fails=$((fails + 1)); }

cat >"$T/conf" <<CONF
WORK_DIR=$T/work
STATE_DIR=$T/state
ARTIFACT_DIR=$T/art
IDLE_USER=owner
FORGE_OWNER=o
FORGE_REPO=r
FORGE_API=$T/forge
NOTIFY=$T/notify
CONF
cat >"$T/notify" <<EOF2
#!/usr/bin/env bash
echo "\$1" >>"$T/notified"
EOF2
chmod +x "$T/notify"

# Stub loginctl: sessions come from \$T/sessions (one "id|Class|Name|Type|IdleHint" per line).
cat >"$T/bin/loginctl" <<'EOF2'
#!/usr/bin/env bash
if [ "$1" = list-sessions ]; then
  while IFS='|' read -r id _; do echo "$id 1000 x seat0 tty"; done <"$STUB_DIR/sessions"
  exit 0
fi
id="$2"
line="$(grep "^$id|" "$STUB_DIR/sessions")"
IFS='|' read -r _ class name type idle <<<"$line"
echo "Class=$class"; echo "Name=$name"; echo "Type=$type"
[ "$idle" = unreadable ] || echo "IdleHint=$idle"
EOF2
chmod +x "$T/bin/loginctl"
cat >"$T/bin/busctl" <<'EOF2'
#!/usr/bin/env bash
[ -f "$STUB_DIR/busctl-out" ] || exit 1
cat "$STUB_DIR/busctl-out"
EOF2
chmod +x "$T/bin/busctl"
export STUB_DIR="$T"

# idle_case <name> <expect skip|pass> <sessions> [busctl-minutes]
idle_case() {
  local name="$1" want="$2" got
  printf '%b' "$3" >"$T/sessions"
  rm -f "$T/busctl-out" "$T/notified" "$T/state/skip-count"
  [ -z "${4:-}" ] || echo "u $(($4 * 60000))" >"$T/busctl-out"
  got="$(
    # Sourced in a subshell: guard_idle exits 0 on a skip, so mark the pass explicitly.
    export NIGHTLY_CONF="$T/conf" NIGHTLY_SOURCE_ONLY=1
    # shellcheck disable=SC1091
    . "$ROOT/scripts/nightly.sh" 2>/dev/null
    # With the busctl stub absent from PATH the probe is "missing".
    if [ -n "${NO_BUSCTL:-}" ]; then PATH="$T/nobus:$PATH"; fi
    guard_idle 2>/dev/null
    echo PASSED
  )"
  if [ "$want" = pass ] && [[ "$got" == *PASSED ]]; then ok "$name"
  elif [ "$want" = skip ] && [[ "$got" != *PASSED ]]; then ok "$name"
  else bad "$name (wanted $want, got '$got')"; fi
}

# A PATH without busctl and gdbus, but with loginctl and the coreutils the script needs.
mkdir -p "$T/nobus"
for c in loginctl; do ln -s "$T/bin/$c" "$T/nobus/$c"; done
for c in bash sed id timeout cat date mkdir grep rm head tr stat awk python3 sleep flock pgrep dirname; do
  p="$(command -v "$c" || true)"; [ -z "$p" ] || ln -sf "$p" "$T/nobus/$c"
done

run_idle() { # run_idle <name> <want> <sessions> [minutes]; PATH has busctl only when minutes given
  if [ -n "${4:-}" ]; then
    PATH="$T/bin:$PATH" idle_case "$1" "$2" "$3" "$4"
  else
    PATH="$T/nobus" idle_case "$1" "$2" "$3"
  fi
}

run_idle "greeter only passes" pass 's1|greeter|sddm|x11|no\n'
run_idle "own wayland IdleHint=no skips" skip 's2|user|owner|wayland|no\n'
run_idle "other user's session ignored" pass 's3|user|someoneelse|wayland|no\n'
run_idle "greeter + own idle session (IdleHint=yes), no busctl passes" pass 's1|greeter|sddm|x11|no\ns2|user|owner|wayland|yes\n'
run_idle "session, IdleHint unreadable, no busctl skips" skip 's2|user|owner|wayland|unreadable\n'
run_idle "IdleHint=yes + screensaver idle 5 min skips" skip 's2|user|owner|wayland|yes\n' 5
run_idle "IdleHint=yes + screensaver idle 45 min passes" pass 's2|user|owner|wayland|yes\n' 45
run_idle "IdleHint unreadable + screensaver idle 45 min passes" pass 's2|user|owner|wayland|unreadable\n' 45
run_idle "no session at all passes" pass ''

# --- CI status evaluation
ctx="CI / lint (pull_request);CI / test (pull_request)"
ev() { # ev <json> <contexts>
  printf '%s' "$1" >"$T/st.json"
  ( export NIGHTLY_CONF="$T/conf" NIGHTLY_SOURCE_ONLY=1
    # shellcheck disable=SC1091
    . "$ROOT/scripts/nightly.sh" 2>/dev/null
    ci_eval "$T/st.json" "$2" )
}
chk() { [ "$2" = "$3" ] && ok "$1" || bad "$1 (got $3, wanted $2)"; }
chk "combined success, lint context missing -> pending" pending \
  "$(ev '{"state":"success","statuses":[{"id":2,"context":"CI / test (pull_request)","status":"success"}]}' "$ctx")"
chk "both contexts success -> success" success \
  "$(ev '{"state":"success","statuses":[{"id":1,"context":"CI / lint (pull_request)","status":"success"},{"id":2,"context":"CI / test (pull_request)","status":"success"}]}' "$ctx")"
chk "a required context failed -> failure" failure \
  "$(ev '{"state":"pending","statuses":[{"id":1,"context":"CI / lint (pull_request)","status":"failure"}]}' "$ctx")"
chk "combined failure -> failure" failure "$(ev '{"state":"failure","statuses":[]}' "$ctx")"
chk "contexts success but combined pending -> pending" pending \
  "$(ev '{"state":"pending","statuses":[{"id":1,"context":"CI / lint (pull_request)","status":"success"},{"id":2,"context":"CI / test (pull_request)","status":"success"}]}' "$ctx")"
chk "empty REQUIRED_CONTEXTS uses combined only" success "$(ev '{"state":"success","statuses":[]}' "")"
chk "garbage -> pending" pending "$(ev 'not json' "$ctx")"

# --- merge body and open-PR lookup through a fake FORGE_API
cat >"$T/forge" <<EOF2
#!/usr/bin/env bash
# fake FORGE_API: METHOD PATH [curl options]
echo "\$1 \$2" >>"$T/forge.calls"
if [ "\$1" = GET ]; then cat "$T/forge.get"; exit 0; fi
while [ \$# -gt 0 ]; do case "\$1" in -d) cp "\${2#@}" "$T/forge.body"; shift ;; esac; shift; done
EOF2
chmod +x "$T/forge"
( export NIGHTLY_CONF="$T/conf" NIGHTLY_SOURCE_ONLY=1
  # shellcheck disable=SC1091
  . "$ROOT/scripts/nightly.sh" 2>/dev/null
  merge_pr 7 abc123 "$T/body.json" )
if grep -q '"Do":"merge"' "$T/forge.body" && grep -q '"head_commit_id":"abc123"' "$T/forge.body" \
  && grep -q 'POST /repos/o/r/pulls/7/merge' "$T/forge.calls"; then ok "merge body has Do and head_commit_id"; else bad "merge body"; fi

echo '[{"number":4,"head":{"ref":"chore/upstream-owui-1.2-ot-3.4"}},{"number":5,"head":{"ref":"feature/x"}}]' >"$T/forge.get"
got="$( export NIGHTLY_CONF="$T/conf" NIGHTLY_SOURCE_ONLY=1
  # shellcheck disable=SC1091
  . "$ROOT/scripts/nightly.sh" 2>/dev/null
  open_pr_for chore/upstream-owui-1.2-ot-3.4 )"
chk "open PR for same versions found" 4 "$got"
got="$( export NIGHTLY_CONF="$T/conf" NIGHTLY_SOURCE_ONLY=1
  # shellcheck disable=SC1091
  . "$ROOT/scripts/nightly.sh" 2>/dev/null
  open_pr_for chore/upstream-owui-9-ot-9 )"
chk "no open PR for other versions" "" "$got"

# --- skip counter: notify on the 3rd skip, not before
rm -f "$T/notified" "$T/state/skip-count"
for _ in 1 2 3; do
  ( export NIGHTLY_CONF="$T/conf" NIGHTLY_SOURCE_ONLY=1
    # shellcheck disable=SC1091
    . "$ROOT/scripts/nightly.sh" 2>/dev/null
    guard_skip "test reason" ) 2>/dev/null
done
chk "skip counter reaches 3" 3 "$(cat "$T/state/skip-count")"
chk "notify sent once at the 3rd skip" 1 "$(wc -l <"$T/notified")"
grep -q "test reason" "$T/notified" && ok "notify names the reason" || bad "notify reason"

# --- dry run with stubs completes
mkdir -p "$T/repo"
cat >>"$T/conf" <<CONF
IDLE_GUARD=1
MIN_MEM_GB=0
GAME_PATTERN='^no-such-process-xyzzy$'
REPO_DIR=$ROOT
CONF
printf 's1|greeter|sddm|x11|no\n' >"$T/sessions"
if PATH="$T/bin:$PATH" NIGHTLY_CONF="$T/conf" "$ROOT/scripts/nightly.sh" --dry-run --force-window >"$T/dry.out" 2>&1 \
  || grep -q "skip:" "$T/dry.out"; then ok "dry run with stubs completes"; else bad "dry run: $(tail -3 "$T/dry.out")"; fi

[ "$fails" = 0 ] && echo "all nightly tests passed" || { echo "$fails nightly test(s) failed"; exit 1; }
