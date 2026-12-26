#!/usr/bin/env bash
# shellcheck disable=SC2030,SC2031,SC2317,SC2015 # subshells source the script on purpose
# Stub tests for scripts/nightly.sh: idle guard, CI status evaluation, local merge,
# lock regeneration, skip counter. No VM, no network. Run: test/nightly/test_nightly.sh
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
T="$(mktemp -d)"
trap '[ -n "${KEEP:-}" ] || rm -rf "$T"' EXIT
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
[ "$class" != error ] || exit 1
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
    guard_idle 2>"$T/idle.err"
    echo PASSED
  )"
  if [ "$want" = pass ] && [[ "$got" == *PASSED ]] && ! grep -q 'nightly: skip:' "$T/idle.err"; then ok "$name"
  elif [ "$want" = skip ] && [[ "$got" != *PASSED ]] && grep -q 'nightly: skip:' "$T/idle.err"; then ok "$name"
  else bad "$name (wanted $want, got '$got', log '$(cat "$T/idle.err")')"; fi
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
run_idle "show-session error fails closed (skip)" skip 's2|error|owner|wayland|no\n'
# no loginctl at all: the probe cannot run, so the guard skips (fail closed)
mkdir -p "$T/nologin"
for c in bash sed id timeout cat date mkdir grep rm head tr stat awk python3 sleep flock pgrep dirname; do
  p="$(command -v "$c" || true)"; [ -z "$p" ] || ln -sf "$p" "$T/nologin/$c"
done
PATH="$T/nologin" idle_case "missing loginctl fails closed (skip)" skip ''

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
[ -e /proc/self/fd/9 ] && echo open >>"$T/forge.fd9" || echo closed >>"$T/forge.fd9"
if [ "\$1" = GET ]; then
  case "\$2" in
    */pulls/[0-9]*)
      if [ -n "\${LM_ORIGIN:-}" ]; then sed "s/__DEV__/\$(git --git-dir="\$LM_ORIGIN" rev-parse dev)/" "$T/pr.json"
      else cat "$T/pr.json"; fi ;;
    *) cat "$T/forge.get" ;;
  esac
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

nightly_fn() { # nightly_fn <shell code>: source the script in a subshell and run the code
  ( export NIGHTLY_CONF="$T/conf" NIGHTLY_SOURCE_ONLY=1
    # shellcheck disable=SC1091
    . "$ROOT/scripts/nightly.sh" --force-window
    eval "$1" )
}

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
  ( export NIGHTLY_CONF="$T/conf" NIGHTLY_SOURCE_ONLY=1 GIT_NAME="$GIT_ID_NAME" GIT_EMAIL="$GIT_ID_EMAIL" MERGE_POLL_SECONDS=0 LM_ORIGIN="$1/origin.git"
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

# merge_commit_sha of the PR equals the pushed merge: it is used as MERGED_SHA
mk_repo "$T/r8"
echo "{\"head\":{\"sha\":\"$PRSHA\"},\"merged\":true,\"merge_commit_sha\":\"__DEV__\"}" >"$T/pr-match.json"
res="$(lm_run "$T/r8" "$T/pr-match.json")"
newdev="$(git -C "$T/r8/origin.git" rev-parse dev)"
chk "merge success path (merge_commit_sha matches): returns 0" 0 "${res%%|*}"
chk "merge success path: MERGED_SHA is the merge_commit_sha of the PR" "$newdev" "${res##*|}"
[ "$newdev" != "$DEV" ] && ok "merge success path: dev moved" || bad "merge success path: dev did not move"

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
# the push succeeded: with AUTO_DEPLOY=1 the pushed merge is recorded, so the next night deploys it
chk "mismatch without AUTO_DEPLOY writes no pending file" absent "$([ -e "$T/state/deploy-pending" ] && echo present || echo absent)"
mk_repo "$T/r2b"
echo "{\"head\":{\"sha\":\"$PRSHA\"},\"merged\":false,\"merge_commit_sha\":\"$(printf 'f%.0s' {1..40})\"}" >"$T/pr-bad.json"
res="$(AUTO_DEPLOY=1 LIVE_UPDATE_CONF="$T/conf" lm_run "$T/r2b" "$T/pr-bad.json")"
chk "mismatch after the push still returns 1" 1 "${res%%|*}"
chk "mismatch after the push: deploy-pending holds the pushed dev commit, 0 tries" \
  "$(git -C "$T/r2b/origin.git" rev-parse dev) 0 1.2 0" "$(cat "$T/state/deploy-pending" 2>/dev/null)"
rm -f "$T/state/deploy-pending"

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

# --- default LOCK_CMD (the bump commit stages both locks: checked in the full run below)
chk "default LOCK_CMD is make lock-python-shipped" "make lock-python-shipped" "$(nightly_fn 'echo "$LOCK_CMD"' 2>/dev/null)"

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

# =====================================================================
# Behaviour tests for the audit fixes
# =====================================================================
# running PID: true while the process runs. A zombie is dead: in a CI container
# PID 1 does not always collect the exit status of orphans, and kill -0 still
# finds them.
running() {
  local stat
  stat="$(cat "/proc/$1/stat" 2>/dev/null)" || return 1
  stat="${stat##*) }"
  [ "${stat%% *}" != Z ]
}
# --- F1: run_timed kills the whole process group (no --foreground); F14: no lock fd in the child
rm -f "$T/orphan.pid"
nightly_fn 'run_timed 1 1 bash -c "sleep 311 & echo \$! >\"$T/orphan.pid\"; wait"' >/dev/null 2>&1
rc=$?
sleep 1
orphan="$(cat "$T/orphan.pid" 2>/dev/null || true)"
chk "F1 timeout returns 124" 124 "$rc"
if [ -n "$orphan" ] && ! running "$orphan"; then ok "F1 the child of the command is killed too"
else bad "F1 orphan process $orphan survived"; [ -z "$orphan" ] || kill "$orphan" 2>/dev/null; fi
chk "F14 the child does not inherit lock fd 9" closed \
  "$(nightly_fn 'exec 9>"$T/fd9"; run_timed 5 1 bash -c "[ -e /proc/self/fd/9 ] && echo open || echo closed"')"

# --- F12: exact branch match
echo '[{"number":9,"head":{"ref":"chore/upstream-owui-0.1-ot-0.1.10"}}]' >"$T/forge.get"
chk "F12 a longer branch name does not match" "" "$(nightly_fn 'open_pr_for chore/upstream-owui-0.1-ot-0.1')"
chk "F12 the exact branch name matches" 9 "$(nightly_fn 'open_pr_for chore/upstream-owui-0.1-ot-0.1.10')"

# --- F7: E2E result evaluation
e2e() { printf '%s' "$1" >"$T/res.json"; nightly_fn "e2e_eval '$T/res.json'"; }
chk "F7 all PASS" pass "$(e2e '[{"id":"01","status":"PASS"}]')"
chk "F7 one FAIL names the check" "fail 02" "$(e2e '[{"id":"01","status":"PASS"},{"id":"02","status":"FAIL"}]')"
chk "F7 empty list is invalid" invalid "$(e2e '[]')"
chk "F7 parse error is invalid" invalid "$(e2e 'nope')"
chk "F7 not a list is invalid" invalid "$(e2e '{"id":"01"}')"
chk "F7 entry without id is invalid" invalid "$(e2e '[{"status":"PASS"}]')"
chk "F7 missing file is invalid" invalid "$(nightly_fn "e2e_eval '$T/does-not-exist.json'")"

# --- F10: author and committer are checked, and the env cannot override the identity
mk_repo "$T/r6"
echo "{\"head\":{\"sha\":\"$PRSHA\"},\"merged\":true,\"merge_commit_sha\":\"\"}" >"$T/pr-ok6.json"
res="$( export GIT_AUTHOR_NAME=Evil GIT_AUTHOR_EMAIL=evil@example.invalid GIT_COMMITTER_NAME=Evil GIT_COMMITTER_EMAIL=evil@example.invalid
  lm_run "$T/r6" "$T/pr-ok6.json" )"
chk "F10 local merge succeeds with hostile GIT_AUTHOR_* in the environment" 0 "${res%%|*}"
chk "F10 hostile env does not change author and committer" \
  "$GIT_ID_NAME <$GIT_ID_EMAIL> | $GIT_ID_NAME <$GIT_ID_EMAIL>" \
  "$(git -C "$T/r6/origin.git" log -1 --format='%an <%ae> | %cn <%ce>' dev)"
( cd "$T/r6/w" && GIT_AUTHOR_NAME=Evil GIT_AUTHOR_EMAIL=evil@example.invalid git -c user.name=X -c user.email=x@example.invalid commit -q --allow-empty -m other )
chk "F10 assert_identity rejects a foreign commit" bad \
  "$( ( export GIT_NAME="$GIT_ID_NAME" GIT_EMAIL="$GIT_ID_EMAIL"; nightly_fn "cd '$T/r6/w'; assert_identity HEAD && echo good || echo bad" ) )"

# --- F5: a failing checkout in local_merge fails closed and pushes nothing
mk_repo "$T/r7"
echo "{\"head\":{\"sha\":\"$PRSHA\"},\"merged\":true,\"merge_commit_sha\":\"\"}" >"$T/pr-ok7.json"
: >"$T/r7/w/.git/index.lock"
res="$(lm_run "$T/r7" "$T/pr-ok7.json")"
chk "F5 failing checkout: local_merge returns 1" 1 "${res%%|*}"
[[ "$res" == *"checkout of dev failed"* ]] && ok "F5 checkout failure is named" || bad "F5 message ($res)"
chk "F5 dev on origin unchanged" "$DEV" "$(git -C "$T/r7/origin.git" rev-parse dev)"

# --- F11: WORK_DIR sanity
wd() { # wd <dir> -> ok or refused
  nightly_fn "WORK_DIR='$1'; REPO_DIR='$T/r1/w'; work_dir_ok && echo ok || echo refused"
}
chk "F11 / is refused" refused "$(wd /)"
chk "F11 HOME is refused" refused "$(wd "$HOME")"
chk "F11 the repository is refused" refused "$(wd "$T/r1/w")"
chk "F11 a parent of the repository is refused" refused "$(wd "$T/r1")"
mkdir -p "$T/data-dir" && echo x >"$T/data-dir/file"
chk "F11 an existing plain directory is refused" refused "$(wd "$T/data-dir")"
chk "F11 a missing path is accepted" ok "$(wd "$T/new-work")"
git -C "$T/r1/w" worktree add -q --detach "$T/dev-wt" HEAD 2>/dev/null
chk "F11 a developer worktree of the repository (no marker) is refused" refused "$(wd "$T/dev-wt")"
: >"$(git -C "$T/dev-wt" rev-parse --absolute-git-dir)/nightly-owned"
chk "F11 a worktree this script created (marker) is accepted" ok "$(wd "$T/dev-wt")"
git -C "$T/r1/w" worktree remove --force "$T/dev-wt" 2>/dev/null
# a stale worktree directory whose .git file points into REPO_DIR/.git/worktrees/ needs the marker too
mkdir -p "$T/stale2" "$T/r1/w/.git/worktrees/gone" && echo "gitdir: $T/r1/w/.git/worktrees/gone" >"$T/stale2/.git"
chk "F11 a stale worktree dir without marker is refused" refused "$(wd "$T/stale2")"
: >"$T/r1/w/.git/worktrees/gone/nightly-owned"
chk "F11 a stale worktree dir with marker is accepted" ok "$(wd "$T/stale2")"
# a worktree of an unrelated repository is refused
mk_repo "$T/unrel"
git -C "$T/unrel/w" worktree add -q --detach "$T/unrel-wt" HEAD 2>/dev/null
chk "F11 a worktree of an unrelated repository is refused" refused "$(wd "$T/unrel-wt")"
mkdir -p "$T/stale3" && echo "gitdir: $T/unrel/w/.git/worktrees/x" >"$T/stale3/.git"
chk "F11 a .git file pointing elsewhere is refused" refused "$(wd "$T/stale3")"
mkdir -p "$T/empty-dir"
chk "F11 an empty directory is accepted" ok "$(wd "$T/empty-dir")"

# --- git runs with the lock fd closed (a background "git gc --auto" must not keep the flock)
chk "git calls do not inherit lock fd 9" closed \
  "$(nightly_fn 'exec 9>"$T/fd9g"; git -c "alias.fd9=!if [ -e /proc/self/fd/9 ]; then echo open; else echo closed; fi" fd9')"

# --- S8: window validation
win() { # win <WINDOW_START> <LATEST_START> <HARD_STOP> -> exit code and message
  ( export NIGHTLY_CONF="$T/conf" NIGHTLY_SOURCE_ONLY=1 WINDOW_START="$1" LATEST_START="$2" HARD_STOP="$3"
    # shellcheck disable=SC1091
    . "$ROOT/scripts/nightly.sh" --force-window ) 2>&1
  echo "rc=$?"
}
[[ "$(win 02:00 01:00 03:20)" == *"rc=64" ]] && ok "S8 LATEST_START before WINDOW_START is refused" || bad "S8 latest<start"
[[ "$(win 02:00 01:00 03:20)" == *"across midnight"* ]] && ok "S8 the message names the reason" || bad "S8 message"
[[ "$(win 01:00 01:50 01:30)" == *"rc=64" ]] && ok "S8 HARD_STOP before LATEST_START is refused" || bad "S8 hard stop"
[[ "$(win 01:00 01:50 03:20)" == *"rc=0" ]] && ok "S8 the default window is accepted" || bad "S8 default"

# --- item 1: startup validation of AUTO_DEPLOY, and a skipped deploy counts as a try
startup() { # startup <env assignments...> -> exit code of sourcing the script
  ( export NIGHTLY_CONF="$T/conf" NIGHTLY_SOURCE_ONLY=1 "$@"
    # shellcheck disable=SC1091
    . "$ROOT/scripts/nightly.sh" --force-window ) >/dev/null 2>&1
  echo $?
}
chk "AUTO_DEPLOY=1 without LIVE_UPDATE_CONF is refused" 64 "$(startup AUTO_DEPLOY=1 LIVE_UPDATE_CONF=)"
chk "AUTO_DEPLOY=1 with a missing LIVE_UPDATE_CONF file is refused" 64 "$(startup AUTO_DEPLOY=1 LIVE_UPDATE_CONF="$T/none.conf")"
chk "AUTO_DEPLOY=1 with DEPLOY_MIN_SECONDS >= MAX_MINUTES*60 is refused" 64 "$(startup AUTO_DEPLOY=1 LIVE_UPDATE_CONF="$T/conf" DEPLOY_MIN_SECONDS=3600 MAX_MINUTES=60)"
chk "AUTO_DEPLOY=1 with a valid setup is accepted" 0 "$(startup AUTO_DEPLOY=1 LIVE_UPDATE_CONF="$T/conf")"
chk "AUTO_DEPLOY=0 does not need LIVE_UPDATE_CONF" 0 "$(startup AUTO_DEPLOY=0 LIVE_UPDATE_CONF=)"

# --- F9 and F3: do_deploy writes deploy-pending, keeps it after a failure, removes it after success
mkdir -p "$T/dwork/deploy" "$T/art"
cat >"$T/dwork/deploy/live-update.sh" <<EOF2
#!/usr/bin/env bash
exit "\$(cat "$T/lu.rc")"
EOF2
chmod +x "$T/dwork/deploy/live-update.sh"
dep() { # dep <live-update exit code> <AUTO_DEPLOY> [DEADLINE offset]
  echo "$1" >"$T/lu.rc"; rm -f "$T/notified" "$T/state/deploy-pending"
  ( export NIGHTLY_CONF="$T/conf" NIGHTLY_SOURCE_ONLY=1 AUTO_DEPLOY="$2" LIVE_UPDATE_CONF="$T/conf"
    # shellcheck disable=SC1091
    . "$ROOT/scripts/nightly.sh" --force-window
    WORK_DIR="$T/dwork"; ART="$T/art"; DEADLINE=$(($(date +%s) + ${3:-3600})); MERGED_SHA="$(printf 'a%.0s' {1..40})"
    SUMMARY="OWUI 0.2 + OT 1.1 green, merged to dev"; OWUI_NEW=1; OWUI_LAT=0.2
    do_deploy ) >/dev/null 2>&1
  echo $?
}
chk "F9 failed deploy exits 1" 1 "$(dep 1 1)"
[ -f "$T/state/deploy-pending" ] && ok "F9 failed deploy leaves deploy-pending" || bad "F9 deploy-pending missing"
grep -q "retries" "$T/notified" && ok "F9 message says the next night retries" || bad "F9 message"
chk "F3 exit 2 exits 1" 1 "$(dep 2 1)"
grep -q "UNHEALTHY" "$T/notified" && ! grep -q "rolled back by live-update" "$T/notified" && ok "F3 exit 2 reports an unhealthy stack, not a rollback" || bad "F3 message"
[ ! -f "$T/state/deploy-pending" ] && ok "F3 exit 2 needs manual action, no automatic retry" || bad "F3 pending kept"
chk "good deploy exits 0" 0 "$(dep 0 1)"
[ ! -f "$T/state/deploy-pending" ] && ok "F9 good deploy removes deploy-pending" || bad "F9 pending kept after success"
chk "F8 too little time left: deploy skipped, exit 1" 1 "$(dep 0 1 60)"
grep -q "DEPLOY_MIN_SECONDS" "$T/notified" && [ -f "$T/state/deploy-pending" ] && ok "F8 skipped deploy is reported and retried" || bad "F8 message/pending"
# a retry that is skipped (no time left, or LIVE_UPDATE_CONF lost) still counts as a try
retry_skip() { # retry_skip <deadline offset> <LIVE_UPDATE_CONF> -> pending tries after one skipped retry
  rm -f "$T/state/deploy-pending"
  ( export NIGHTLY_CONF="$T/conf" NIGHTLY_SOURCE_ONLY=1 AUTO_DEPLOY=1 LIVE_UPDATE_CONF="$T/conf"
    # shellcheck disable=SC1091
    . "$ROOT/scripts/nightly.sh" --force-window
    LIVE_UPDATE_CONF="$2"
    WORK_DIR="$T/dwork"; ART="$T/art"; DEADLINE=$(($(date +%s) + $1)); MERGED_SHA="$(printf 'a%.0s' {1..40})"
    SUMMARY=s; OWUI_NEW=0; OWUI_LAT=none; DEPLOY_ONLY=1; PENDING_TRIES=1
    do_deploy ) >/dev/null 2>&1
  awk '{print $4}' "$T/state/deploy-pending"
}
chk "skipped retry (not enough time) counts as a try" 2 "$(retry_skip 60 "$T/conf")"
chk "skipped retry (no LIVE_UPDATE_CONF) counts as a try" 2 "$(retry_skip 3600 "")"
chk "AUTO_DEPLOY=0 does not deploy and exits 0" 0 "$(dep 0 0)"
[ ! -f "$T/state/deploy-pending" ] && ok "AUTO_DEPLOY=0 writes no deploy-pending" || bad "pending with AUTO_DEPLOY=0"

# --- F4: live-update.sh rolls back on SIGTERM after the images are tagged
mkdir -p "$T/fbin" "$T/lu"
cat >"$T/fbin/docker" <<EOF2
#!/usr/bin/env bash
echo "\$*" >>"$T/docker.calls"
case "\$1" in
  image) exit 0 ;;
  build) : >"$T/build-started"; sleep 2; exit 0 ;;
  compose) case " \$* " in *" config "*) echo '{}' ;; *" ps "*) echo c1 ;; esac; exit 0 ;;
  inspect) echo "/c1 running 0 healthy"; exit 0 ;;
esac
exit 0
EOF2
chmod +x "$T/fbin/docker"
mk_repo "$T/lr"
cat >"$T/lu.conf" <<EOF2
LIVE_DIR=$T/lr/w
PROJECT=p
PROJECT_DIR=$T/lr/w
COMPOSE_FILES=c.yml
REGISTRY=reg.example
TAG=t
BACKUP_DIR=$T/lu/backup
HEALTH_RETRIES=5
HEALTH_INTERVAL=1
FIREWALL_TIMER=
SUDO=true
EOF2
rm -f "$T/docker.calls" "$T/build-started"
PATH="$T/fbin:$PATH" bash "$ROOT/deploy/live-update.sh" --config "$T/lu.conf" "$PRSHA" >"$T/lu.log" 2>&1 &
lupid=$!
for _ in $(seq 1 50); do [ -f "$T/build-started" ] && break; sleep 0.2; done
kill -TERM "$lupid"
wait "$lupid"; lurc=$?
chk "F4 SIGTERM during the build: rolled back, healthy, exit 3" 3 "$lurc"
grep -q "interrupted by a signal" "$T/lu.log" && ok "F4 the signal is logged" || bad "F4 log"
grep -q "ROLLBACK" "$T/lu.log" && grep -q "tag reg.example/termiplus-gateway:pre-" "$T/docker.calls" && ok "F4 rollback ran (pre images retagged)" || bad "F4 no rollback"

# --- Full run with stubs: F2 (leftover branch), F7, F10, F13, F9 (retry), no network beyond loopback
cat >"$T/api.py" <<'EOF2'
import http.server, json, os
hits = {}
BASE = {"/repos/open-webui/open-webui/releases/latest": "0.2",
        "/repos/open-webui/open-terminal/releases/latest": "1.1"}
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        hits[self.path] = hits.get(self.path, 0) + 1
        v = BASE.get(self.path)
        if v is None:
            self.send_response(404); self.end_headers(); return
        if os.environ.get("API_DRIFT") == "1" and hits[self.path] > 1:
            v = "0.3" if "webui" in self.path else "1.2"
        b = json.dumps({"tag_name": "v" + v, "prerelease": False, "draft": False}).encode()
        self.send_response(200); self.send_header("Content-Length", str(len(b))); self.end_headers()
        self.wfile.write(b)
    def log_message(self, *a): pass
s = http.server.HTTPServer(("127.0.0.1", 0), H)
print(s.server_port, flush=True)
s.serve_forever()
EOF2
cat >"$T/forge_fr" <<'EOF2'
#!/usr/bin/env bash
# fake Forgejo for the full run: METHOD PATH [curl options]
[ -e /proc/self/fd/9 ] && echo open >>"$FR_ORIGIN/../fd9.log" || echo closed >>"$FR_ORIGIN/../fd9.log"
case "$1 $2" in
  "GET "*"/pulls?state=open"*) echo '[]' ;;
  "POST "*"/pulls") echo '{"number":7}' ;;
  "GET "*"/commits/"*"/status") echo '{"state":"success","statuses":[]}' ;;
  "GET "*"/pulls/7")
    br="$(git --git-dir="$FR_ORIGIN" for-each-ref --format='%(refname)' 'refs/heads/chore/*' | head -n1)"
    sha="$(git --git-dir="$FR_ORIGIN" rev-parse --verify -q "$br")"
    echo "{\"head\":{\"sha\":\"$sha\"},\"merged\":${FR_MERGED:-true},\"merge_commit_sha\":\"\"}" ;;
  *) echo '{}' ;;
esac
EOF2
chmod +x "$T/forge_fr"

fr_setup() { # fr_setup <name>: fake origin + repo with pins 0.1 / 1.0; sets FR (dir)
  FR="$T/fr-$1"; rm -rf "$FR"; mkdir -p "$FR/state" "$FR/art"
  git init -q --bare -b dev "$FR/origin.git"
  git clone -q "$FR/origin.git" "$FR/repo" 2>/dev/null
  ( cd "$FR/repo" && git checkout -q -b dev
    mkdir -p image/desktop test/integration/owui-browser deploy
    echo 'ARG OPEN_TERMINAL_VERSION=1.0' >image/Dockerfile
    echo lock >image/requirements-open-terminal.lock; echo lock >image/desktop/requirements-workspace.lock
    # shellcheck disable=SC2016
    echo 'OWUI_IMAGE="${OWUI_IMAGE:-ghcr.io/open-webui/open-webui:0.1-slim}"' >test/integration/owui-browser/run.sh
    cat >test/integration/owui-browser/remote.sh <<'EOS'
#!/usr/bin/env bash
mkdir -p "$LOCAL_OUT"
case "${E2E_MODE:-pass}" in
  pass) echo '[{"id":"01","status":"PASS"}]' >"$LOCAL_OUT/results.json" ;;
  empty) echo '[]' >"$LOCAL_OUT/results.json" ;;
  none) : ;;
esac
EOS
    cat >deploy/live-update.sh <<'EOS'
#!/usr/bin/env bash
echo "$*" >>"$LU_CALLS"
exit "$(cat "$LU_RC")"
EOS
    chmod +x test/integration/owui-browser/remote.sh deploy/live-update.sh
    git add -A && gitq commit -q -m base && git push -q origin dev )
  cat >"$FR/conf" <<EOF2
REPO_DIR=$FR/repo
WORK_DIR=$FR/work
STATE_DIR=$FR/state
ARTIFACT_DIR=$FR/art
IDLE_GUARD=0
MIN_MEM_GB=0
GAME_PATTERN='no-such-process-xyzzy'
FORGE_OWNER=o
FORGE_REPO=r
FORGE_API=$T/forge_fr
NOTIFY=$T/notify
VM_START=true
VM_STOP=true
VM_SSH=true
CHECK_CMD=true
LOCK_CMD='echo regen >>image/requirements-open-terminal.lock; echo regen >>image/desktop/requirements-workspace.lock'
REQUIRED_CONTEXTS=
CI_POLL_SECONDS=1
MERGE_POLL_SECONDS=0
MAX_MINUTES=60
AUTO_DEPLOY=\${AUTO_DEPLOY:-0}
LIVE_UPDATE_CONF=$T/conf
GIT_NAME="Test Maintainer"
GIT_EMAIL="maint@example.invalid"
EOF2
}
fr_run() { # fr_run [env assignments...]: runs the script, prints the exit code
  local port
  rm -f "$T/notified"
  : >"$T/api.out"
  local drift=0
  [[ " $* " == *" API_DRIFT=1 "* ]] && drift=1
  API_DRIFT="$drift" python3 -I "$T/api.py" >"$T/api.out" &
  apipid=$!
  for _ in $(seq 1 50); do port="$(head -n1 "$T/api.out")"; [ -n "$port" ] && break; sleep 0.1; done
  ( export UPSTREAM_API_BASE="http://127.0.0.1:$port" NIGHTLY_CONF="$FR/conf" FR_ORIGIN="$FR/origin.git" \
      LU_CALLS="$FR/lu.calls" LU_RC="$FR/lu.rc" PATH="$T/fbin:$PATH" "$@"
    "$ROOT/scripts/nightly.sh" --force-window >"$FR/run.out" 2>&1 )
  local rc=$?
  kill "$apipid" 2>/dev/null; wait "$apipid" 2>/dev/null
  echo "$rc"
}

# F2 + F10: a leftover local branch does not block the run; hostile git env does not change the identity
fr_setup ok
git -C "$FR/repo" branch chore/upstream-owui-0.2-ot-1.1 HEAD
rc="$(fr_run GIT_AUTHOR_NAME=Evil GIT_AUTHOR_EMAIL=evil@example.invalid GIT_COMMITTER_NAME=Evil GIT_COMMITTER_EMAIL=evil@example.invalid)"
chk "F2 full run with a leftover local branch succeeds" 0 "$rc"
chk "F2 dev on origin is the merge commit (two parents)" 2 "$(git -C "$FR/origin.git" log -1 --format=%P dev | wc -w | tr -d ' ')"
chk "F10 full run: bump commit identity" "$GIT_ID_NAME <$GIT_ID_EMAIL> | $GIT_ID_NAME <$GIT_ID_EMAIL>" \
  "$(git -C "$FR/origin.git" log -1 --format='%an <%ae> | %cn <%ce>' chore/upstream-owui-0.2-ot-1.1)"
chk "F10 full run: merge commit identity" "$GIT_ID_NAME <$GIT_ID_EMAIL> | $GIT_ID_NAME <$GIT_ID_EMAIL>" \
  "$(git -C "$FR/origin.git" log -1 --format='%an <%ae> | %cn <%ce>' dev)"
grep -q 'not deployed' "$T/notified" && ok "full run notifies the result" || bad "full run notification"
chk "bump commit holds both regenerated shipped locks" "image/Dockerfile image/desktop/requirements-workspace.lock image/requirements-open-terminal.lock test/integration/owui-browser/run.sh" \
  "$(git -C "$FR/origin.git" diff-tree --no-commit-id --name-only -r chore/upstream-owui-0.2-ot-1.1 | LC_ALL=C sort | tr '\n' ' ' | sed 's/ $//')"
grep -q open "$FR/fd9.log" && bad "FORGE_API call inherited the lock fd" || ok "FORGE_API calls do not inherit the lock fd (full run)"

# F7: no usable E2E result is red, nothing is pushed
for mode in none empty; do
  fr_setup "e2e-$mode"
  before="$(git -C "$FR/origin.git" rev-parse dev)"
  rc="$(fr_run E2E_MODE="$mode")"
  chk "F7 E2E mode '$mode' (exit 0, no usable results) is red" 1 "$rc"
  grep -q 'no usable results' "$T/notified" && ok "F7 '$mode' notified" || bad "F7 '$mode' notification ($(cat "$T/notified" 2>/dev/null))"
  chk "F7 '$mode' pushed nothing to dev" "$before" "$(git -C "$FR/origin.git" rev-parse dev)"
  git -C "$FR/origin.git" for-each-ref 'refs/heads/chore/*' | grep -q . && bad "F7 '$mode' pushed a branch" || ok "F7 '$mode' pushed no branch"
done

# F13: a release that lands between detection and --apply is red
fr_setup drift
rc="$(fr_run API_DRIFT=1)"
chk "F13 pins differ from the detected versions: red" 1 "$rc"
grep -q 'differ from the detected versions' "$T/notified" && ok "F13 notified" || bad "F13 notification ($(cat "$T/notified" 2>/dev/null))"
git -C "$FR/origin.git" for-each-ref 'refs/heads/chore/*' | grep -q . && bad "F13 pushed a branch" || ok "F13 pushed nothing"

# F6: a failing fetch of origin/dev is red and notifies (no silent exit)
fr_setup fetch
git -C "$FR/repo" remote set-url origin "$FR/does-not-exist.git"
rc="$(fr_run)"
chk "F6 failed fetch: exit 1" 1 "$rc"
grep -q 'fetch of origin/dev failed' "$T/notified" && ok "F6 failed fetch notifies" || bad "F6 notification"

# F9 full: failed deploy, then the next night retries the deploy of the same dev commit
fr_setup retry
echo 1 >"$FR/lu.rc"
rc="$(fr_run AUTO_DEPLOY=1)"
chk "F9 night 1: deploy fails, run is red" 1 "$rc"
[ -s "$FR/state/deploy-pending" ] && ok "F9 night 1: deploy-pending is kept" || bad "F9 pending"
echo 0 >"$FR/lu.rc"; : >"$FR/lu.calls"
rc="$(fr_run AUTO_DEPLOY=1)"
chk "F9 night 2: retry deploys, run is green" 0 "$rc"
[ ! -e "$FR/state/deploy-pending" ] && ok "F9 night 2: deploy-pending removed" || bad "F9 pending kept"
grep -q "$(git -C "$FR/origin.git" rev-parse dev)" "$FR/lu.calls" && ok "F9 night 2: live-update got the merged commit" || bad "F9 retry commit ($(cat "$FR/lu.calls"))"

# F9 cap: a deploy that always fails is dropped after DEPLOY_MAX_RETRIES retries
fr_setup cap
echo 1 >"$FR/lu.rc"
rc="$(fr_run AUTO_DEPLOY=1 DEPLOY_MAX_RETRIES=2)"
chk "cap night 1: deploy fails, run is red" 1 "$rc"
chk "cap night 1: pending has 0 retries" 0 "$(awk '{print $4}' "$FR/state/deploy-pending")"
rc="$(fr_run AUTO_DEPLOY=1 DEPLOY_MAX_RETRIES=2)"
chk "cap night 2: retry fails, run is red" 1 "$rc"
chk "cap night 2: pending has 1 retry" 1 "$(awk '{print $4}' "$FR/state/deploy-pending")"
rc="$(fr_run AUTO_DEPLOY=1 DEPLOY_MAX_RETRIES=2)"
chk "cap night 3: retry fails, run is red" 1 "$rc"
chk "cap night 3: pending has 2 retries" 2 "$(awk '{print $4}' "$FR/state/deploy-pending")"
: >"$FR/lu.calls"
rc="$(fr_run AUTO_DEPLOY=1 DEPLOY_MAX_RETRIES=2)"
chk "cap night 4: gives up, normal path (nothing new) exits 0" 0 "$rc"
[ ! -e "$FR/state/deploy-pending" ] && ok "cap night 4: pending dropped" || bad "cap pending kept"
[ ! -s "$FR/lu.calls" ] && ok "cap night 4: no deploy was tried" || bad "cap deploy tried"
[ "$(grep -c 'failed after 2 retries' "$T/notified")" = 1 ] && ok "cap night 4: one clear notice" || bad "cap notice ($(cat "$T/notified" 2>/dev/null))"
# an older pending file without the counter counts as 0 retries
fr_setup legacy
echo 1 >"$FR/lu.rc"
fr_run AUTO_DEPLOY=1 >/dev/null
sha="$(awk '{print $1}' "$FR/state/deploy-pending")"
echo "$sha 0 none" >"$FR/state/deploy-pending"
rc="$(fr_run AUTO_DEPLOY=1)"
chk "legacy 3-field pending is retried" 1 "$rc"
chk "legacy pending now has 1 retry" 1 "$(awk '{print $4}' "$FR/state/deploy-pending")"

# Silent exits: a bare command that fails under set -e still notifies
fr_setup silent
mkdir "$FR/state/skip-count"   # rm -f of a directory fails in the guards
rc="$(fr_run)"
chk "silent failure: exit 1" 1 "$rc"
grep -q 'unexpected exit' "$T/notified" && ok "silent failure notifies" || bad "silent failure notification ($(cat "$T/notified" 2>/dev/null))"
[ "$(wc -l <"$T/notified")" = 1 ] && ok "silent failure notifies once" || bad "notified more than once"

# a state write that fails after the push (STATE_FILE is a directory)
fr_setup statew
mkdir "$FR/state/last-green"
rc="$(fr_run)"
chk "state write failure: exit 1" 1 "$rc"
[ -s "$T/notified" ] && ok "state write failure notifies" || bad "state write failure: no notification"
[ "$(wc -l <"$T/notified")" = 1 ] && ok "state write failure notifies once" || bad "state write: more than one notice"

# Item 2: a change outside the bump commit (the tested tree differs from the commit) is red
for kind in untracked tracked; do
  fr_setup "dirty-$kind"
  if [ "$kind" = untracked ]; then
    sed -i "s|^CHECK_CMD=.*|CHECK_CMD='echo junk >stray.txt'|" "$FR/conf"
  else
    sed -i "s|^CHECK_CMD=.*|CHECK_CMD='echo junk >>deploy/live-update.sh'|" "$FR/conf"
  fi
  before="$(git -C "$FR/origin.git" rev-parse dev)"
  rc="$(fr_run)"
  chk "dirty tree ($kind): red" 1 "$rc"
  grep -q 'changes outside the bump commit' "$T/notified" && ok "dirty tree ($kind): notified" || bad "dirty tree ($kind) notice ($(cat "$T/notified" 2>/dev/null))"
  chk "dirty tree ($kind): dev unchanged" "$before" "$(git -C "$FR/origin.git" rev-parse dev)"
  git -C "$FR/origin.git" for-each-ref 'refs/heads/chore/*' | grep -q . && bad "dirty tree ($kind): pushed a branch" || ok "dirty tree ($kind): pushed no branch"
done

# Item 3: a developer worktree of REPO_DIR (no marker) as WORK_DIR is refused and kept
fr_setup wdev
git -C "$FR/repo" worktree add -q --detach "$FR/work" HEAD 2>/dev/null
echo precious >"$FR/work/keep.txt"
rc="$(fr_run)"
chk "item 3 developer worktree as WORK_DIR: red" 1 "$rc"
[ "$(cat "$FR/work/keep.txt" 2>/dev/null)" = precious ] && ok "item 3 developer worktree was not deleted" || bad "item 3 developer worktree deleted"
# a leftover worktree of an earlier run (SIGKILL) carries the marker and is replaced
fr_setup wleft
git -C "$FR/repo" worktree add -q --detach "$FR/work" HEAD 2>/dev/null
: >"$(git -C "$FR/work" rev-parse --absolute-git-dir)/nightly-owned"
rc="$(fr_run)"
chk "item 3 leftover worktree of the script itself is replaced" 0 "$rc"

# Item 7: an early failure (STATE_DIR cannot be created) is still reported
fr_setup early
echo x >"$FR/afile"
sed -i "s|^STATE_DIR=.*|STATE_DIR=$FR/afile/sub|" "$FR/conf"
rc="$(fr_run)"
chk "item 7 early failure: exit 1" 1 "$rc"
grep -q 'unexpected exit' "$T/notified" && ok "item 7 early failure is notified" || bad "item 7 early failure not notified ($(cat "$T/notified" 2>/dev/null); $(cat "$FR/run.out"))"

# merge note: Forgejo does not mark the PR merged -> red, and no deploy even with AUTO_DEPLOY=1
fr_setup unmarked
echo 0 >"$FR/lu.rc"; : >"$FR/lu.calls"
rc="$(fr_run AUTO_DEPLOY=1 FR_MERGED=false)"
chk "unmarked merge in a full run: red" 1 "$rc"
[ ! -s "$FR/lu.calls" ] && ok "unmarked merge: nothing deployed" || bad "unmarked merge deployed"
grep -q 'PR closed by hand' "$T/notified" && ok "unmarked merge: notified" || bad "unmarked merge notice"

# Item 9: notify_once remembers several keys
rm -f "$T/notified"; rm -rf "$T/state/notified"
nightly_fn 'notify_once a "msg a"; notify_once b "msg b"; notify_once a "msg a"; notify_once b "msg b"; notify_once "c/x y" "msg c"; notify_once "c/x y" "msg c"' >/dev/null 2>&1
chk "item 9 alternating keys notify once each" 3 "$(wc -l <"$T/notified")"

# Item 8: python3, FORGE_API and git calls do not inherit the lock fd
: >"$T/forge.fd9"
nightly_fn 'exec 9>"$T/fd9p"; ART="$T/art"; pr_field 7 "$T/pf.json" head.sha' >/dev/null 2>&1
grep -q open "$T/forge.fd9" && bad "item 8 forge_api inherited the lock fd" || ok "item 8 forge_api does not inherit the lock fd"
chk "item 8 python3 does not inherit the lock fd" closed \
  "$(nightly_fn 'exec 9>"$T/fd9q"; python3 -I -c "import os; print(\"open\" if os.path.exists(\"/proc/self/fd/9\") else \"closed\")"')"

# SIGTERM during the checks: notice, exit 143, worktree removed
fr_setup sig
sed -i "s|^CHECK_CMD=.*|CHECK_CMD='touch $FR/check-started; sleep 61 \& echo \$! >$FR/check.pid; wait'|" "$FR/conf"
rm -f "$T/notified" "$FR/check-started"
: >"$T/api.out" # else the loop may read the port of the server before
python3 -I "$T/api.py" >"$T/api.out" & apipid=$!
for _ in $(seq 1 50); do port="$(head -n1 "$T/api.out")"; [ -n "$port" ] && break; sleep 0.1; done
( export UPSTREAM_API_BASE="http://127.0.0.1:$port" NIGHTLY_CONF="$FR/conf" FR_ORIGIN="$FR/origin.git" \
    LU_CALLS="$FR/lu.calls" LU_RC="$FR/lu.rc" PATH="$T/fbin:$PATH"
  exec "$ROOT/scripts/nightly.sh" --force-window >"$FR/run.out" 2>&1 ) &
npid=$!
for _ in $(seq 1 100); do [ -s "$FR/check.pid" ] && break; sleep 0.2; done
sleep 0.3
t0=$SECONDS
kill -TERM "$npid"; wait "$npid"; rc=$?
elapsed=$((SECONDS - t0))
kill "$apipid" 2>/dev/null; wait "$apipid" 2>/dev/null
chk "SIGTERM: exit 143" 143 "$rc"
[ "$elapsed" -le 10 ] && ok "SIGTERM: the script ends promptly (${elapsed}s)" || bad "SIGTERM: took ${elapsed}s"
kid="$(cat "$FR/check.pid" 2>/dev/null || true)"
if [ -n "$kid" ] && ! running "$kid"; then ok "SIGTERM: the CHECK_CMD child is gone"
else bad "SIGTERM: CHECK_CMD child $kid still runs"; [ -z "$kid" ] || kill "$kid" 2>/dev/null; fi
grep -q 'terminated by a signal' "$T/notified" && ok "SIGTERM notifies" || bad "SIGTERM notification ($(cat "$T/notified" 2>/dev/null))"
[ ! -e "$FR/work" ] && ok "SIGTERM: worktree cleaned up" || bad "SIGTERM: worktree left"

# F11 full: an unrelated worktree as WORK_DIR is refused and not deleted; an empty dir is accepted
fr_setup wdir
mk_repo "$T/unrel2"
git -C "$T/unrel2/w" worktree add -q --detach "$FR/work" HEAD 2>/dev/null
echo precious >"$FR/work/keep.txt"
rc="$(fr_run)"
chk "F11 unrelated worktree as WORK_DIR: red" 1 "$rc"
grep -q 'not safe to delete' "$T/notified" && ok "F11 refusal is notified" || bad "F11 refusal notice"
[ "$(cat "$FR/work/keep.txt" 2>/dev/null)" = precious ] && ok "F11 the unrelated worktree was not deleted" || bad "F11 unrelated worktree deleted"
fr_setup wempty
mkdir "$FR/work"
rc="$(fr_run)"
chk "F11 empty pre-created WORK_DIR is accepted" 0 "$rc"

[ "$fails" = 0 ] && echo "all nightly tests passed" || { echo "$fails nightly test(s) failed"; exit 1; }
