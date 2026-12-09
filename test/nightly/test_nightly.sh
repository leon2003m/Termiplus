#!/usr/bin/env bash
# shellcheck disable=SC2030,SC2031,SC2317,SC2015 # subshells source the script on purpose
# Stub tests for scripts/nightly.sh: idle guard, CI status evaluation, local merge,
# lock regeneration, skip counter. No VM, no network. Run: test/nightly/test_nightly.sh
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
VM_START=true
VM_STOP=true
VM_SSH=true
GIT_NAME="\${GIT_NAME-Test Maintainer}"
GIT_EMAIL="\${GIT_EMAIL-maint@example.invalid}"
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
    . "$ROOT/scripts/nightly.sh" --force-window
    guard_idle 2>/dev/null
    echo PASSED
  )"
  if [ "$want" = pass ] && [[ "$got" == *PASSED ]]; then ok "$name"
  elif [ "$want" = skip ] && [[ "$got" != *PASSED ]]; then ok "$name"
  else bad "$name (wanted $want, got '$got')"; fi
}

# A PATH without busctl and gdbus, but with loginctl and the coreutils the script needs.
mkdir -p "$T/nobus"
ln -s "$T/bin/loginctl" "$T/nobus/loginctl"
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
    . "$ROOT/scripts/nightly.sh" --force-window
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

# --- fake FORGE_API: GET pulls/<n> answers from $T/pr.json, everything else is logged
cat >"$T/forge" <<EOF2
#!/usr/bin/env bash
# fake FORGE_API: METHOD PATH [curl options]
echo "\$1 \$2" >>"$T/forge.calls"
if [ "\$1" = GET ]; then
  case "\$2" in */pulls/[0-9]*) cat "$T/pr.json" ;; *) cat "$T/forge.get" ;; esac
  exit 0
fi
EOF2
chmod +x "$T/forge"

echo '[{"number":4,"head":{"ref":"chore/upstream-owui-1.2-ot-3.4"}},{"number":5,"head":{"ref":"feature/x"}}]' >"$T/forge.get"
got="$( export NIGHTLY_CONF="$T/conf" NIGHTLY_SOURCE_ONLY=1
  # shellcheck disable=SC1091
  . "$ROOT/scripts/nightly.sh" --force-window
  open_pr_for chore/upstream-owui-1.2-ot-3.4 )"
chk "open PR for same versions found" 4 "$got"
got="$( export NIGHTLY_CONF="$T/conf" NIGHTLY_SOURCE_ONLY=1
  # shellcheck disable=SC1091
  . "$ROOT/scripts/nightly.sh" --force-window
  open_pr_for chore/upstream-owui-9-ot-9 )"
chk "no open PR for other versions" "" "$got"

# --- local merge: identity, push to dev, guards (real git, local bare origin)
GIT_ID_NAME="Test Maintainer"; GIT_ID_EMAIL="maint@example.invalid"
gitq() { git -c user.name=Setup -c user.email=setup@example.invalid "$@"; }
mk_repo() { # mk_repo <dir>: bare origin + clone with dev and a PR branch; sets DEV PRSHA
  rm -rf "$1"; mkdir -p "$1"
  git init -q --bare -b dev "$1/origin.git"
  git clone -q "$1/origin.git" "$1/w" 2>/dev/null
  ( cd "$1/w" && git checkout -q -b dev && echo a >a && git add a && gitq commit -q -m base && git push -q origin dev
    git checkout -q -b chore/upstream-x && echo b >b && git add b && gitq commit -q -m bump \
    && git push -q origin chore/upstream-x && git checkout -q dev )
  DEV="$(git -C "$1/w" rev-parse dev)"; PRSHA="$(git -C "$1/w" rev-parse chore/upstream-x)"
}
# lm_run <repo-dir> <pr.json>: run local_merge in the clone; prints "rc|MERGE_ERR|MERGED_SHA"
lm_run() {
  cp "$2" "$T/pr.json"; : >"$T/forge.calls"; mkdir -p "$T/art"
  ( export NIGHTLY_CONF="$T/conf" NIGHTLY_SOURCE_ONLY=1 GIT_NAME="$GIT_ID_NAME" GIT_EMAIL="$GIT_ID_EMAIL" MERGE_POLL_SECONDS=0
    # shellcheck disable=SC1091
    . "$ROOT/scripts/nightly.sh" --force-window
    cd "$1/w" || exit
    ART="$T/art"; OWUI_LAT=1.2; OT_LAT=3.4; MERGE_ERR=""; MERGED_SHA=""
    rc=0; local_merge 7 "$PRSHA" "$DEV" chore/upstream-x 2>/dev/null || rc=$?
    echo "$rc|$MERGE_ERR|$MERGE_NOTE|$MERGED_SHA" )
}
mk_repo "$T/r1"
echo "{\"head\":{\"sha\":\"$PRSHA\"},\"merged\":true,\"merge_commit_sha\":\"\"}" >"$T/pr-ok.json"
res="$(lm_run "$T/r1" "$T/pr-ok.json")"
newdev="$(git -C "$T/r1/origin.git" rev-parse dev)"
chk "local merge succeeds" 0 "${res%%|*}"
[ "$newdev" != "$DEV" ] && ok "dev on origin moved" || bad "dev did not move"
chk "merge commit has two parents" 2 "$(git -C "$T/r1/origin.git" log -1 --format=%P dev | wc -w | tr -d ' ')"
chk "merge author and committer are the configured identity" \
  "$GIT_ID_NAME <$GIT_ID_EMAIL> | $GIT_ID_NAME <$GIT_ID_EMAIL>" \
  "$(git -C "$T/r1/origin.git" log -1 --format='%an <%ae> | %cn <%ce>' dev)"
chk "MERGED_SHA falls back to the pushed merge when the PR has none" "$newdev" "${res##*|}"
grep -q 'POST .*/merge' "$T/forge.calls" && bad "Forgejo merge API was called" || ok "Forgejo merge API not called"
grep -q PATCH "$T/forge.calls" && bad "merged PR was closed again" || ok "PR already merged is not closed"
[ -z "$(cut -d'|' -f3 <<<"$res")" ] && ok "confirmed merge has no merge note" || bad "unexpected merge note ($res)"

# Forgejo never marks the PR merged: dev is pushed, PR closed, merge note set (caller goes red, no deploy)
mk_repo "$T/r5"
echo "{\"head\":{\"sha\":\"$PRSHA\"},\"merged\":false,\"merge_commit_sha\":\"\"}" >"$T/pr-unmarked.json"
res="$(lm_run "$T/r5" "$T/pr-unmarked.json")"
chk "unmarked merge: local_merge returns 0" 0 "${res%%|*}"
[[ "$(cut -d'|' -f3 <<<"$res")" == *"PR closed by hand, not deployed"* ]] && ok "unmarked merge sets the merge note" || bad "merge note missing ($res)"
grep -q 'PATCH /repos/o/r/pulls/7' "$T/forge.calls" && ok "unmarked PR is closed" || bad "unmarked PR not closed"
grep -q '\[ -z "\$MERGE_NOTE" \] || finish_red' "$ROOT/scripts/nightly.sh" && ok "merge note ends the run red before deploy" || bad "merge note not handled"

# --- identity fails closed: missing or bot GIT_NAME/GIT_EMAIL stops the run before any push
id_case() { # id_case <name> <email> -> exit code of sourcing the script
  ( export NIGHTLY_CONF="$T/conf" NIGHTLY_SOURCE_ONLY=1 GIT_NAME="$1" GIT_EMAIL="$2"
    # shellcheck disable=SC1091
    . "$ROOT/scripts/nightly.sh" --force-window ) >/dev/null 2>&1
  echo $?
}
chk "empty GIT_EMAIL is refused" 64 "$(id_case "Test Maintainer" "")"
chk "empty GIT_NAME is refused" 64 "$(id_case "" "maint@example.invalid")"
chk "bot identity is refused" 64 "$(id_case "forgejo-bot[bot]" "bot@example.invalid")"
chk "AI identity is refused" 64 "$(id_case "Claude" "noreply@anthropic.com")"
chk "maintainer identity is accepted" 0 "$(id_case "Test Maintainer" "maint@example.invalid")"

# merge_commit_sha from the PR is used when valid and equal to the pushed merge
mk_repo "$T/r2"
git -C "$T/r2/w" fetch -q origin
# precompute the merge sha by merging in a scratch clone is not stable (timestamps), so test mismatch instead
echo "{\"head\":{\"sha\":\"$PRSHA\"},\"merged\":false,\"merge_commit_sha\":\"$(printf 'f%.0s' {1..40})\"}" >"$T/pr-bad.json"
res="$(lm_run "$T/r2" "$T/pr-bad.json")"
chk "merge_commit_sha mismatch fails closed" 1 "${res%%|*}"
grep -q 'PATCH /repos/o/r/pulls/7' "$T/forge.calls" && ok "unmerged PR is closed after the push" || bad "PR not closed"

# head moved
mk_repo "$T/r3"
echo '{"head":{"sha":"0000000000000000000000000000000000000000"},"merged":false}' >"$T/pr-moved.json"
res="$(lm_run "$T/r3" "$T/pr-moved.json")"
chk "moved PR head: no merge" 1 "${res%%|*}"
chk "moved PR head: dev unchanged" "$DEV" "$(git -C "$T/r3/origin.git" rev-parse dev)"

# dev moved since the tested base
mk_repo "$T/r4"
( cd "$T/r4/w" && echo c >c && git add c && gitq commit -q -m other && git push -q origin dev )
git -C "$T/r4/w" reset -q --hard "$DEV"
echo "{\"head\":{\"sha\":\"$PRSHA\"},\"merged\":false}" >"$T/pr-ok2.json"
res="$(lm_run "$T/r4" "$T/pr-ok2.json")"
chk "dev moved: no merge" 1 "${res%%|*}"
[[ "$res" == *"dev moved"* ]] && ok "dev moved is reported" || bad "dev moved message ($res)"

# --- lock regeneration after an Open Terminal bump (stub LOCK_CMD)
lock_case() { # lock_case <LOCK_CMD> -> prints rc|LOCK_ERR
  mkdir -p "$T/lockwork" "$T/art"
  ( export NIGHTLY_CONF="$T/conf" NIGHTLY_SOURCE_ONLY=1
    # shellcheck disable=SC1091
    . "$ROOT/scripts/nightly.sh" --force-window
    WORK_DIR="$T/lockwork"; ART="$T/art"; DEADLINE=$(($(date +%s) + 60)); LOCK_CMD="$1"; LOCK_ERR=""
    rc=0; regen_locks 2>/dev/null || rc=$?
    echo "$rc|$LOCK_ERR" )
}
rm -f "$T/lockwork/lock-ran"
res="$(lock_case 'touch lock-ran')"
[ "${res%%|*}" = 0 ] && [ -f "$T/lockwork/lock-ran" ] && ok "lock command runs in the worktree" || bad "lock command ($res)"
res="$(lock_case 'echo no docker >&2; exit 3')"
chk "failing lock command fails closed" 1 "${res%%|*}"
[[ "$res" == *"exit 3"* ]] && ok "lock failure names the exit code" || bad "lock failure message ($res)"

# --- upstream-check bump + lock in one commit: the default LOCK_CMD is the make target
grep -q '^LOCK_CMD="${LOCK_CMD:-make lock-python-shipped}"' "$ROOT/scripts/nightly.sh" && ok "default LOCK_CMD is make lock-python-shipped" || bad "default LOCK_CMD"
if grep -q 'regen_locks || finish_red' "$ROOT/scripts/nightly.sh" && grep -q 'git add image/Dockerfile.*' "$ROOT/scripts/nightly.sh" \
  && grep -q 'git add image/requirements-open-terminal.lock image/desktop/requirements-workspace.lock' "$ROOT/scripts/nightly.sh"; then
  ok "bump commit stages both shipped locks"; else bad "bump commit lock staging"; fi

# --- skip counter: notify on the 3rd skip, not before
rm -f "$T/notified" "$T/state/skip-count"
for _ in 1 2 3; do
  ( export NIGHTLY_CONF="$T/conf" NIGHTLY_SOURCE_ONLY=1
    # shellcheck disable=SC1091
    . "$ROOT/scripts/nightly.sh" --force-window
    guard_skip "test reason" ) 2>/dev/null
done
chk "skip counter reaches 3" 3 "$(cat "$T/state/skip-count")"
chk "notify sent once at the 3rd skip" 1 "$(wc -l <"$T/notified")"
grep -q "test reason" "$T/notified" && ok "notify names the reason" || bad "notify reason"

[ "$fails" = 0 ] && echo "all nightly tests passed" || { echo "$fails nightly test(s) failed"; exit 1; }
