#!/usr/bin/env bash
# Decides what a test run may delete. Sourced by run.sh, alpha-e2e.sh,
# validate.sh, owui-browser/run.sh and owui-browser/timing.sh; does nothing when
# executed.
#
# The state of a run is a directory ($OWN_DIR) that is written only after a
# clean inventory of the Docker daemon. Cleanup needs that state, the same
# daemon and the same networks. It removes only the compose project ($PROJECT),
# the managed containers on the networks of the run and the volumes in the
# inventory of the run. The gateway sets the labels of workspaces, so a label
# alone never proves that a resource belongs to the run.
#
#   daemon, project   the Docker daemon ID and the compose project
#   names             the network names that the run creates
#   networks          "name ID" of each network that the run created
#   volumes           names of volumes that the run used (may repeat)
#   watch.pid         process group of own_watch
OWN_LIB="${BASH_SOURCE[0]}"
OWN_MANAGED="label=termiplus.managed=true"

own_err() { echo "cleanup: $*" >&2; }

# own_init NETWORK...: refuse a host that already has termiplus resources (or an
# unreadable daemon), else start the state. Arm the cleanup only after it.
own_init() {
  local daemon ctrs vols nets net found=""
  if ! daemon="$(docker info -f '{{.ID}}')" || [ -z "$daemon" ] ||
    ! ctrs="$(docker ps -aq --filter "$OWN_MANAGED")" ||
    ! vols="$(docker volume ls -q --filter "$OWN_MANAGED")" ||
    ! nets="$(docker network ls --format '{{.Name}}')"; then
    echo "Refusing to run: cannot list the containers, volumes and networks of Docker. Nothing was removed." >&2
    return 1
  fi
  for net in "$@"; do
    if grep -qxF -- "$net" <<<"$nets"; then found="$found $net"; fi
  done
  if [ -n "$ctrs" ] || [ -n "$vols" ] || [ -n "$found" ]; then
    echo "Refusing to run: this host has termiplus containers, home volumes or networks:" >&2
    echo "containers [${ctrs//$'\n'/ }] volumes [${vols//$'\n'/ }] networks [${found# }]" >&2
    echo "The test needs a host without a termiplus deployment. Nothing was removed." >&2
    return 1
  fi
  rm -rf "$OWN_DIR"
  mkdir -p "$OWN_DIR" || return 1
  printf '%s\n' "$@" >"$OWN_DIR/names"
  : >"$OWN_DIR/networks"
  : >"$OWN_DIR/volumes"
  printf '%s\n' "$PROJECT" >"$OWN_DIR/project"
  printf '%s\n' "$daemon" >"$OWN_DIR/daemon"
  # Own process group, so that own_cleanup can stop the watcher and its pipe.
  # shellcheck disable=SC2016 # expanded by the inner shell
  OWN_DIR="$OWN_DIR" PROJECT="$PROJECT" setsid bash -c '. "$1"; own_watch' _ "$OWN_LIB" >/dev/null 2>&1 &
  echo $! >"$OWN_DIR/watch.pid"
}

# own_watch: record the volumes of every workspace that starts. The gateway
# replaces and removes containers during the run; their homes stay.
own_watch() {
  docker events --filter type=container --filter event=start --filter "$OWN_MANAGED" --format '{{.Actor.ID}}' |
    while read -r _; do own_record || true; done
}

# own_volume NAME: the run created this volume by hand.
own_volume() { printf '%s\n' "$1" >>"$OWN_DIR/volumes"; }

# own_verify: the state exists and still describes this daemon.
own_verify() {
  local daemon name id
  if [ ! -s "$OWN_DIR/daemon" ] || [ ! -f "$OWN_DIR/networks" ] ||
    [ "$(cat "$OWN_DIR/project" 2>/dev/null)" != "$PROJECT" ]; then
    own_err "no state of a $PROJECT run in $OWN_DIR. Nothing was removed."
    return 1
  fi
  daemon="$(docker info -f '{{.ID}}')" || daemon=""
  if [ "$daemon" != "$(cat "$OWN_DIR/daemon")" ]; then
    own_err "this is not the Docker daemon of the run. Nothing was removed."
    return 1
  fi
  while read -r name id; do
    if [ "$(docker network inspect -f '{{.Id}}' "$id" 2>/dev/null)" != "$id" ]; then
      own_err "network $name ($id) of the run no longer exists: the state is stale. Nothing was removed."
      return 1
    fi
  done <"$OWN_DIR/networks"
}

# own_containers: IDs of the managed containers on the networks of the run.
own_containers() {
  local id
  while read -r _ id; do
    docker ps -aq --no-trunc --filter "$OWN_MANAGED" --filter "network=$id" || return 1
  done <"$OWN_DIR/networks"
}

# own_record: add the networks that the project created (once per name) and the
# volumes that the containers on them mount.
own_record() {
  local nets name id ctrs c
  nets="$(docker network ls --no-trunc --filter "label=com.docker.compose.project=$PROJECT" --format '{{.Name}} {{.ID}}')" || return 1
  while read -r name id; do
    if grep -qxF -- "$name" "$OWN_DIR/names" && ! grep -qF -- "$name " "$OWN_DIR/networks"; then
      echo "$name $id" >>"$OWN_DIR/networks"
    fi
  done <<<"$nets"
  ctrs="$(own_containers)" || return 1
  for c in $ctrs; do
    # The container can be gone by now; then its volumes are reported at the end.
    docker inspect -f '{{range .Mounts}}{{if eq .Type "volume"}}{{println .Name}}{{end}}{{end}}' "$c" 2>/dev/null |
      grep . >>"$OWN_DIR/volumes" || true
  done
}

# own_cleanup COMMAND...: verify the state, run COMMAND (it removes the compose
# project and the helper containers), then remove the rest of the run. Fails if
# it refuses or if managed resources are left.
own_cleanup() {
  local ctrs vols c name id left="" keep="" rc=0
  own_verify || return 1
  own_record || rc=1
  "$@" >/dev/null 2>&1 || true
  own_record || rc=1
  if [ -s "$OWN_DIR/watch.pid" ]; then kill -- "-$(cat "$OWN_DIR/watch.pid")" >/dev/null 2>&1 || true; fi
  ctrs="$(own_containers)" || rc=1
  for c in $ctrs; do docker rm -f "$c" >/dev/null 2>&1 || true; done
  # Sysbox removes containers slowly, so "compose down" can leave a network.
  while read -r name id; do
    for _ in 1 2 3 4 5 6 7 8 9 10; do
      docker network inspect "$id" >/dev/null 2>&1 || continue 2
      docker network rm "$id" >/dev/null 2>&1 || sleep 3
    done
    if docker network inspect "$id" >/dev/null 2>&1; then left="${left}network $name"$'\n'; keep=1; fi
  done <"$OWN_DIR/networks"
  while read -r name; do
    docker volume rm "$name" >/dev/null 2>&1 || true
  done < <(sort -u "$OWN_DIR/volumes")
  if ! ctrs="$(docker ps -a --filter "$OWN_MANAGED" --format 'container {{.Names}}')" ||
    ! vols="$(docker volume ls --filter "$OWN_MANAGED" --format 'volume {{.Name}}')"; then
    own_err "cannot list what is left"
    rc=1 keep=1
  fi
  left="$(grep . <<<"$left$ctrs"$'\n'"$vols" || true)"
  if [ -n "$left" ]; then
    own_err "these resources are left. The run cannot prove that it created them, or could not remove them:"
    printf '%s\n' "$left" >&2
    rc=1
  fi
  # Without its networks the state is stale. Keep it only for a second try.
  if [ -z "$keep" ]; then rm -rf "$OWN_DIR"; fi
  return "$rc"
}
