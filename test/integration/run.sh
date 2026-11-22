#!/usr/bin/env bash
# End-to-end test against a real Docker daemon.
#
#   test/integration/run.sh                 # gVisor (needs runsc registered with Docker)
#   RUNTIME=sysbox-runc test/integration/run.sh
#   RUNTIME=runc test/integration/run.sh    # local smoke test only, NOT isolated
#   BUILD=0 ...                             # use images already tagged :it
#
# Builds all images, starts the stack from deploy/docker-compose.yml, applies
# deploy/firewall.sh and runs test/integration/checks.py from a client
# container that plays the Open WebUI backend.
set -euo pipefail

RUNTIME="${RUNTIME:-runsc}"
TAG="it"
REG="ghcr.io/leon2003m"
PROJECT="termiplus-it"
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
WORK="$(mktemp -d)"
CREATED_OWUI=0

log() { printf '\n==> %s\n' "$*"; }

# Stages after the stack is up do not abort the run: a failing functional
# check must not hide the hardening, runtime and socket proxy checks.
FAILED=()
failed() { echo "FAIL: $*"; FAILED+=("$*"); }

cleanup() {
  log "cleanup"
  if [ -n "${WATCH_PID:-}" ]; then kill "$WATCH_PID" >/dev/null 2>&1 || true; fi
  docker rm -f tp-it-client >/dev/null 2>&1 || true
  docker compose -p "$PROJECT" -f "$WORK/deploy/docker-compose.yml" -f "$WORK/deploy/it.override.yml" down -v >/dev/null 2>&1 || true
  mapfile -t ctrs < <(docker ps -aq --filter label=termiplus.managed=true)
  if [ "${#ctrs[@]}" -gt 0 ]; then docker rm -f "${ctrs[@]}" >/dev/null 2>&1 || true; fi
  mapfile -t vols < <(docker volume ls -q --filter label=termiplus.managed=true)
  if [ "${#vols[@]}" -gt 0 ]; then docker volume rm "${vols[@]}" >/dev/null 2>&1 || true; fi
  # Sysbox removes containers slowly, so "compose down" can leave ot-sandbox
  # behind (it did not exist before this run; see the guard below).
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    docker network inspect ot-sandbox >/dev/null 2>&1 || break
    docker network rm ot-sandbox >/dev/null 2>&1 || sleep 3
  done
  if [ "$CREATED_OWUI" = 1 ]; then docker network rm owui >/dev/null 2>&1 || true; fi
  rm -rf "$WORK"
}
trap cleanup EXIT

# The test stack uses fixed names (network ot-sandbox, gateway 172.30.0.2,
# container names derived from user ids) and its cleanup removes every
# termiplus container and home volume. Refuse to run next to anything that
# already exists, so a real deployment's homes can never be deleted.
existing_ctrs="$(docker ps -aq --filter label=termiplus.managed=true | wc -l)"
existing_vols="$(docker volume ls -q --filter label=termiplus.managed=true | wc -l)"
if [ "$existing_ctrs" -gt 0 ] || [ "$existing_vols" -gt 0 ] || docker network inspect ot-sandbox >/dev/null 2>&1; then
  echo "Refusing to run: found $existing_ctrs termiplus container(s), $existing_vols home volume(s)" >&2
  echo "or the ot-sandbox network on this host. The integration test needs a host without a" >&2
  echo "termiplus deployment, because its cleanup removes all of them." >&2
  trap - EXIT
  rm -rf "$WORK"
  exit 1
fi

log "runtime: $RUNTIME"
if [ "$RUNTIME" != runc ] && ! docker info --format '{{json .Runtimes}}' | grep -q "\"$RUNTIME\""; then
  echo "Docker does not know runtime $RUNTIME" >&2
  exit 1
fi

if [ "${BUILD:-1}" = 1 ]; then
log "build images"
docker build -q --target gateway   -t "$REG/termiplus-gateway:$TAG"   "$ROOT" >/dev/null
docker build -q --target sockproxy -t "$REG/termiplus-sockproxy:$TAG" "$ROOT" >/dev/null
docker build -q ${TERMINAL_BASE:+--build-arg BASE="$TERMINAL_BASE"} -t "$REG/termiplus-terminal:$TAG" "$ROOT/image" >/dev/null
else
  log "using prebuilt images tagged :$TAG (BUILD=0)"
fi

log "prepare deployment in $WORK"
cp -r "$ROOT/deploy" "$WORK/deploy"
mkdir -p "$WORK/deploy/secrets"
for s in proxy_token gateway_api_key key_secret; do
  head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' > "$WORK/deploy/secrets/$s"
done
chmod 0644 "$WORK"/deploy/secrets/*   # readable by the non-root services and the test client
cat > "$WORK/deploy/policies.json" <<JSON
{
  "default": { "runtime": "$RUNTIME", "memory_mb": 1024, "cpus": 1, "pids": 512 },
  "scratch": { "runtime": "$RUNTIME", "memory_mb": 1024, "cpus": 1, "pids": 512,
               "storage": "ephemeral", "idle_timeout": "1m", "max_per_user": 2 }
}
JSON
cat > "$WORK/deploy/it.override.yml" <<YAML
services:
  sockproxy:
    environment:
      ALLOWED_RUNTIMES: "$RUNTIME"
      ALLOW_RUNC_INSECURE: "$([ "$RUNTIME" = runc ] && echo 1 || echo 0)"
YAML

if ! docker network inspect owui >/dev/null 2>&1; then
  docker network create owui >/dev/null
  CREATED_OWUI=1
fi

export TERMINAL_IMAGE="$REG/termiplus-terminal:$TAG" TERMIPLUS_VERSION="$TAG"
DOCKER_GID="$(stat -c %g /var/run/docker.sock)"
export DOCKER_GID

log "start stack"
docker compose -p "$PROJECT" -f "$WORK/deploy/docker-compose.yml" -f "$WORK/deploy/it.override.yml" \
  up -d --no-build --pull never --wait --wait-timeout 120

log "check service hardening"
for svc in gateway sockproxy; do
  id="$(docker compose -p "$PROJECT" -f "$WORK/deploy/docker-compose.yml" ps -q "$svc")"
  user="$(docker inspect -f '{{.Config.User}}' "$id")"
  ro="$(docker inspect -f '{{.HostConfig.ReadonlyRootfs}}' "$id")"
  caps="$(docker inspect -f '{{.HostConfig.CapDrop}}' "$id")"
  capadd="$(docker inspect -f '{{len .HostConfig.CapAdd}}' "$id")"
  secopt="$(docker inspect -f '{{.HostConfig.SecurityOpt}}' "$id")"
  priv="$(docker inspect -f '{{.HostConfig.Privileged}}' "$id")"
  sockmnt="$(docker inspect -f '{{range .Mounts}}{{.Source}} {{end}}' "$id" | grep -c 'docker.sock' || true)"
  binds="$(docker inspect -f '{{range $p, $b := .HostConfig.PortBindings}}{{range $b}}{{.HostIp}} {{end}}{{end}}' "$id")"
  echo "$svc: user=$user readonly=$ro capdrop=$caps capadd=$capadd secopt=$secopt privileged=$priv docker.sock mounts=$sockmnt ports=[$binds]"
  if [ "$user" != "65534:65534" ] || [ "$ro" != true ] || [[ "$caps" != *ALL* ]]; then
    failed "$svc not hardened"
  fi
  if [ "$capadd" != 0 ] || [ "$priv" != false ] || [[ "$secopt" != *no-new-privileges* ]]; then
    failed "$svc has CapAdd, is privileged or lacks no-new-privileges"
  fi
  # Only the socket proxy may hold the Docker socket.
  if { [ "$svc" = sockproxy ] && [ "$sockmnt" != 1 ]; } || { [ "$svc" != sockproxy ] && [ "$sockmnt" != 0 ]; }; then
    failed "$svc docker.sock mounts: $sockmnt"
  fi
  for ip in $binds; do
    [ "$ip" = 127.0.0.1 ] || failed "$svc publishes a port on $ip, not 127.0.0.1"
  done
done

WATCH_PID=""
if [ "${SKIP_FIREWALL:-0}" != 1 ]; then
  log "apply firewall"
  sudo "$ROOT/deploy/firewall.sh"
  # The sandbox bridge runs enable_icc:false; firewall.sh re-permits gateway->
  # terminal only by pinning the gateway MAC and locking each terminal's bridge
  # port. The terminals below are created later, by checks.py, on new bridge
  # ports this one-shot apply never saw, so without a re-apply they stay locked
  # with no traffic and every request to them returns 502. In production the
  # termiplus-firewall-watch timer re-pins within ~20s of any change; mirror it
  # here with a background re-apply for the duration of the checks.
  ( while :; do sleep 8; sudo "$ROOT/deploy/firewall.sh" >/dev/null 2>&1 || true; done ) &
  WATCH_PID=$!
fi

log "start test client (plays the Open WebUI backend)"
docker run -d --name tp-it-client --network owui \
  -v "$WORK/deploy/secrets:/s:ro" -v "$ROOT/test/integration:/t:ro" \
  "$TERMINAL_IMAGE" sleep infinity >/dev/null

log "functional and isolation checks"
docker exec -e RUNTIME="$RUNTIME" tp-it-client python3 /t/checks.py || failed "functional and isolation checks"

log "terminal containers use runtime $RUNTIME"
mapfile -t terms < <(docker ps -q --filter label=termiplus.managed=true)
[ "${#terms[@]}" -gt 0 ] || failed "no terminal containers"
for c in "${terms[@]}"; do
  rt="$(docker inspect -f '{{.HostConfig.Runtime}}' "$c")"
  priv="$(docker inspect -f '{{.HostConfig.Privileged}}' "$c")"
  echo "$(docker inspect -f '{{.Name}}' "$c"): runtime=$rt privileged=$priv"
  if [ "$rt" != "$RUNTIME" ] || [ "$priv" != false ]; then failed "$c runs as runtime=$rt privileged=$priv"; fi
done

log "persistent home survives container recreation"
alice="$(docker ps -q --filter label=termiplus.user=alice-it --filter label=termiplus.storage=persistent)"
if [ -n "$alice" ]; then
  docker rm -f "$alice" >/dev/null
  sleep 11   # gateway re-probes instances idle for more than 10s
  docker exec -e RUNTIME="$RUNTIME" tp-it-client python3 /t/checks.py persistence || failed "persistent home"
else
  failed "no persistent container for alice-it to recreate"
fi

log "socket proxy refuses escape attempts"
# V19: besides the early probes, every create-request smuggling variant must be
# refused by the proxy itself (the 403 body carries its prefix), and the
# daemon must not have created any container for them.
alice_c="$(docker ps -a --filter label=termiplus.user=alice-it --filter label=termiplus.storage=persistent --format '{{.Names}}' | head -1)"
[ -n "$alice_c" ] || alice_c="ot-u-0000000000000000-default"
docker ps -aq --no-trunc | sort > "$WORK/ctrs.before"
cat > "$WORK/probes.sh" <<'PROBES'
set -u
T="X-Proxy-Token: $(cat /s/proxy_token)"; P=http://sockproxy:2375; fail=0
J="Content-Type: application/json"
N=ot-u-0000000000000000-default; V=ot-home-0000000000000000-default
expect() { want=$1; label=$2; shift 2; got=$(curl -s -m 5 -o /tmp/body -w "%{http_code}" "$@")
  if [ "$got" = "$want" ] && { [ "$want" != 403 ] || grep -q termiplus-sockproxy /tmp/body; }; then echo "ok   $want $label"
  else echo "FAIL got $got want $want: $label"; fail=1; fi; }
# An otherwise valid create body (real image and runtime) with one defect.
# Arguments: extra top-level members, extra HostConfig members. IMG_, RT_,
# NET_, MT_ and SRC_ override the image, runtime, network, mount type and source.
mk() { printf '{%s"Image":"%s","HostConfig":{%s"Runtime":"%s","NetworkMode":"%s","Memory":536870912,"NanoCpus":500000000,"PidsLimit":100,"Mounts":[{"Type":"%s","Source":"%s","Target":"/home/user"}]}}' \
  "$1" "${IMG_:-$IMG}" "$2" "${RT_:-$RT}" "${NET_:-ot-sandbox}" "${MT_:-volume}" "${SRC_:-$V}"; }
create() { label=$1; shift; expect 403 "create: $label" -H "$T" -H "$J" -X POST -d "$1" "$P/containers/create?name=$N"; }
expect 401 "no proxy token" $P/_ping
expect 403 "privileged container" -H "$T" -X POST -H "$J" -d "{\"Image\":\"alpine\",\"HostConfig\":{\"Privileged\":true}}" "$P/containers/create?name=$N"
expect 403 "bind mount via volume driver opts" -H "$T" -X POST -H "$J" -d "{\"Name\":\"ot-home-0000000000000000-x\",\"DriverOpts\":{\"o\":\"bind\",\"device\":\"/\"}}" $P/volumes/create
expect 403 "image pull" -H "$T" -X POST "$P/images/create?fromImage=alpine"
expect 403 "image build" -H "$T" -X POST $P/build
expect 403 "inspect unmanaged container" -H "$T" $P/containers/termiplus-it-gateway-1/json
expect 403 "path traversal" -H "$T" --path-as-is $P/containers/../images/json
# V19: valid-looking bodies with one smuggled defect each.
# With RUNTIME=runc (local smoke test) runc is explicitly allowed, so this
# probe would rightly succeed; it only applies to isolated runtimes.
if [ "$RT" != runc ]; then create "runtime runc" "$(RT_=runc mk '' '')"; fi
create "NetworkMode host" "$(NET_=host mk '' '')"
create "other managed network" "$(NET_=ot-control mk '' '')"
create "Privileged:true" "$(mk '' '"Privileged":true,')"
create "duplicate key Privileged false then true" "$(mk '' '"Privileged":false,"Privileged":true,')"
create "Binds docker.sock" "$(mk '' '"Binds":["/var/run/docker.sock:/s"],')"
create "host bind mount via Mounts" "$(MT_=bind SRC_=/ mk '' '')"
create "CapAdd SYS_ADMIN" "$(mk '' '"CapAdd":["SYS_ADMIN"],')"
create "PidMode host" "$(mk '' '"PidMode":"host",')"
create "Devices /dev/sda" "$(mk '' '"Devices":[{"PathOnHost":"/dev/sda","PathInContainer":"/dev/sda","CgroupPermissions":"rwm"}],')"
create "SecurityOpt unconfined" "$(mk '' '"SecurityOpt":["seccomp=unconfined"],')"
create "foreign user volume" "$(SRC_=ot-home-1111111111111111-default mk '' '')"
create "unknown image" "$(IMG_=alpine mk '' '')"
create "env outside OPEN_TERMINAL_" "$(mk '"Env":["LD_PRELOAD=/x"],' '')"
create "Dns other than the forwarder" "$(mk '' '"Dns":["8.8.8.8"],')"
AC="$ALICE_C"
expect 403 "exec in alice's container (versioned path)" -H "$T" -H "$J" -X POST -d "{\"Cmd\":[\"id\"]}" "$P/v1.47/containers/$AC/exec"
expect 403 "update alice's container" -H "$T" -H "$J" -X POST -d "{\"Memory\":0}" "$P/containers/$AC/update"
expect 403 "connect to ot-control" -H "$T" -H "$J" -X POST -d "{\"Container\":\"$AC\"}" "$P/networks/ot-control/connect"
expect 403 "archive of a terminal (not a helper)" -H "$T" "$P/containers/$AC/archive?path=/home/user"
exit $fail
PROBES
docker run --rm --network "${PROJECT}_ot-control" -v "$WORK/deploy/secrets:/s:ro" -v "$WORK/probes.sh:/probes.sh:ro" \
  -e RT="$RUNTIME" -e IMG="$TERMINAL_IMAGE" -e ALICE_C="$alice_c" \
  "$TERMINAL_IMAGE" bash /probes.sh || failed "socket proxy escape attempts"
docker ps -aq --no-trunc | sort > "$WORK/ctrs.after"
new_ctrs="$(comm -13 "$WORK/ctrs.before" "$WORK/ctrs.after" | wc -l)"
echo "containers created by the probes: $new_ctrs"
[ "$new_ctrs" = 0 ] || failed "socket proxy probes created $new_ctrs container(s)"
[ -z "$(docker ps -aq --filter name=ot-u-0000000000000000)" ] || failed "socket proxy probe container exists"

log "docker archive and create behaviour behind the proxy (V20)"
# F1 (defence in depth): a tar with symlink l -> /run and a file l/tp-val-escape
# copied into a stopped container must not appear in the host's /run.
marker=/run/tp-val-escape
if [ -e "$marker" ]; then
  sudo -n rm -f "$marker" || failed "V20 F1 stale $marker (remove it)"
fi
python3 -I -B - "$WORK/f1.tar" <<'PY'
import io, sys, tarfile
with tarfile.open(sys.argv[1], "w") as t:
    link = tarfile.TarInfo("l"); link.type = tarfile.SYMTYPE; link.linkname = "/run"; t.addfile(link)
    f = tarfile.TarInfo("l/tp-val-escape"); data = b"escape\n"; f.size = len(data); t.addfile(f, io.BytesIO(data))
PY
docker create --name tp-it-f1 "$TERMINAL_IMAGE" true >/dev/null
docker cp - tp-it-f1:/home/user < "$WORK/f1.tar" >/dev/null 2>&1 || true
if [ -e "$marker" ]; then
  failed "V20 F1: docker cp followed a symlink out of the container to $marker"
  sudo -n rm -f "$marker" || true
else
  echo "ok   V20 F1: no file appeared in the host's /run"
fi
docker rm -f tp-it-f1 >/dev/null 2>&1 || true
# F2: creating a terminal on a home volume that does not exist yet must be
# refused; otherwise dockerd auto-creates it without the proxy's size quota.
# EXPECTED RED until PR #55 merges: today the proxy answers 201 and the volume
# is created. Cleaned up below either way.
f2_code="$(docker run --rm --network "${PROJECT}_ot-control" -v "$WORK/deploy/secrets:/s:ro" \
  -e RT="$RUNTIME" -e IMG="$TERMINAL_IMAGE" "$TERMINAL_IMAGE" bash -c '
    curl -s -m 10 -o /dev/null -w "%{http_code}" -H "X-Proxy-Token: $(cat /s/proxy_token)" -H "Content-Type: application/json" -X POST \
      -d "{\"Image\":\"$IMG\",\"HostConfig\":{\"Runtime\":\"$RT\",\"NetworkMode\":\"ot-sandbox\",\"Memory\":536870912,\"NanoCpus\":500000000,\"PidsLimit\":100,\"Mounts\":[{\"Type\":\"volume\",\"Source\":\"ot-home-0000000000000000-new\",\"Target\":\"/home/user\"}]}}" \
      "http://sockproxy:2375/containers/create?name=ot-u-0000000000000000-p"' || true)"
echo "create on a nonexistent home volume: HTTP $f2_code"
[ "$f2_code" = 403 ] || failed "V20 F2: create on a nonexistent home volume answered $f2_code, want 403 (red until PR #55)"
if docker volume inspect ot-home-0000000000000000-new >/dev/null 2>&1; then
  failed "V20 F2: dockerd auto-created volume ot-home-0000000000000000-new (red until PR #55)"
fi
docker rm -f ot-u-0000000000000000-p >/dev/null 2>&1 || true
docker volume rm ot-home-0000000000000000-new >/dev/null 2>&1 || true

if [ "${#FAILED[@]}" -gt 0 ]; then
  log "${#FAILED[@]} stage(s) failed (runtime $RUNTIME):"
  printf '  - %s\n' "${FAILED[@]}"
  exit 1
fi
log "all integration checks passed (runtime $RUNTIME)"
