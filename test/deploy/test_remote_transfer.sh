#!/usr/bin/env bash
# What test/integration/owui-browser/remote.sh copies to the VM, and that it
# removes the copy again. The "VM" is a local directory (no ssh, no docker).
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
W="$(mktemp -d)"
trap 'rm -rf "$W"' EXIT
FAILED=0
pass() { echo "ok   $1"; }
fail() { echo "FAIL $1"; FAILED=1; }
is() { if [ "$2" = "$3" ]; then pass "$1"; else fail "$1: got [$2], want [$3]"; fi; }

# A checkout with candidate edits and the state of a deployment.
R="$W/repo"
mkdir -p "$R/test/integration/owui-browser" "$R/deploy" "$R/.claude" "$W/bin" "$W/vm"
cp "$ROOT/test/integration/owui-browser/remote.sh" "$R/test/integration/owui-browser/"
cp "$ROOT/.gitignore" "$R/"
cp "$ROOT/deploy/.env.example" "$R/deploy/"
echo committed >"$R/image file"
echo gone >"$R/deleted"
git -C "$R" init -q
git -C "$R" add -A
echo candidate >"$R/image file"
rm "$R/deleted"
echo new >"$R/new-file"
git -C "$R" add -N new-file
for f in secrets/proxy_token .env .env.local mcp-data/identity.json backups/home.tar.gz netpolicy/policy.json; do
  mkdir -p "$(dirname "$R/deploy/$f")"
  echo private >"$R/deploy/$f"
done
echo private >"$R/.env"

# ssh: run the command in the VM directory. sudo: tar gives an empty archive;
# run.sh records what arrived and ends with $RUN_RC.
cat >"$W/bin/fake-ssh" <<'SH'
#!/bin/sh
cd "$VM" && exec sh -c "$*"
SH
cat >"$W/bin/sudo" <<'SH'
#!/bin/sh
if [ "$1" = tar ]; then exec tar -czf - -T /dev/null; fi
find . -type f | sort >"$VM/arrived"
cat "image file" >"$VM/content"
exit "$RUN_RC"
SH
chmod +x "$W"/bin/*
export VM="$W/vm" RUN_RC
remote() { # exit status in RC
  RC=0
  PATH="$W/bin:$PATH" VM_SSH=fake-ssh LOCAL_OUT="$W/out" "$R/test/integration/owui-browser/remote.sh" all >"$W/log" 2>&1 || RC=$?
}

RUN_RC=0
remote
is "remote.sh runs the test" "$RC" 0
is "only tracked files are copied" "$(tr '\n' ' ' <"$VM/arrived")" \
  "./.gitignore ./deploy/.env.example ./image file ./new-file ./test/integration/owui-browser/remote.sh "
is "uncommitted edits are copied" "$(cat "$VM/content")" candidate
if [ ! -e "$VM/owui-e2e/repo" ]; then pass "the remote copy is removed"; else fail "the remote copy is removed"; fi

RUN_RC=7
remote
is "a failed test keeps its exit status" "$RC" 7
if [ ! -e "$VM/owui-e2e/repo" ]; then pass "the remote copy is removed after a failure"; else fail "the remote copy is removed after a failure"; fi

# The transfer breaks after a part of the files.
printf '#!/bin/sh\nmkdir -p owui-e2e/repo/part\nexit 1\n' >"$W/bin/broken-tar"
cat >"$W/bin/fake-ssh" <<'SH'
#!/bin/sh
cd "$VM" || exit 1
case "$*" in *"tar -xzf"*) cat >/dev/null; exec broken-tar ;; esac
exec sh -c "$*"
SH
chmod +x "$W/bin/broken-tar"
rm -f "$VM/arrived"
remote
if [ "$RC" != 0 ] && [ ! -e "$VM/arrived" ] && [ ! -e "$VM/owui-e2e/repo" ]; then
  pass "the remote copy is removed after a broken transfer"
else fail "the remote copy is removed after a broken transfer (exit $RC)"; fi

exit "$FAILED"
