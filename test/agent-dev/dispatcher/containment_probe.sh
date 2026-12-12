#!/usr/bin/env bash
# Controller-side synthetic containment test. No real agent, keys, or mounts.
set -Eeuo pipefail
umask 077
[[ $# == 1 ]] || { echo 'Pass a locally available trusted Debian-based image' >&2; exit 2; }
image_id=$(timeout 20s docker image inspect --format '{{.Id}}' "$1")
[[ $image_id =~ ^sha256:[0-9a-f]{64}$ ]]
scratch=$(mktemp -d)
name=dispatcher-probe-$(basename "$scratch")
cid=
cleanup() {
  local rc=$?
  trap - EXIT
  if [[ -n $cid ]]; then
    if ! timeout 20s docker container rm -f "$cid" >/dev/null; then
      printf 'Containment cleanup uncertain: %s\n' "$cid" >&2
      rc=1
    fi
  fi
  rm -f "$scratch/controller-only"
  rmdir "$scratch"
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
printf 'synthetic controller-only marker\n' >"$scratch/controller-only"
export DISPATCHER_PROBE_CONTROLLER_ONLY=synthetic-not-a-secret

create_probe() {
  local command=$1 mode=$2 returned
  # Name is unique; if create fails ambiguously, report it, never guess/delete.
  if ! returned=$(timeout 20s docker container create \
      --name "$name-$mode" --label "dev.vnzzzz.dispatcher-probe=$name" \
      --pull=never --network none --ipc none --cgroupns private \
      --read-only --cap-drop ALL --security-opt no-new-privileges \
      --user 65534:65534 --pids-limit 64 --memory 128m --cpus 0.5 \
      --restart no --no-healthcheck --log-driver none \
      --tmpfs /tmp:rw,noexec,nosuid,nodev,size=16m,mode=1777 \
      --entrypoint /bin/sh "$image_id" -eu -c "$command" probe "$scratch/controller-only"); then
    printf 'Create uncertain; inspect exact name %s-%s, no automatic retry\n' "$name" "$mode" >&2
    return 1
  fi
  [[ $returned =~ ^[0-9a-f]{64}$ ]] || return 1
  cid=$returned
  timeout 20s docker container inspect "$cid" |
    jq -e --arg image "$image_id" --arg name "$name" '
      length == 1 and (.[0] |
        .Image == $image and .Config.Labels["dev.vnzzzz.dispatcher-probe"] == $name and
        .Config.User == "65534:65534" and .State.Status == "created" and
        (.Mounts | all(.Type == "tmpfs" and .Destination == "/tmp")) and
        (.HostConfig | .Privileged == false and .ReadonlyRootfs == true and
          .NetworkMode == "none" and .IpcMode == "none" and .CgroupnsMode == "private" and
          (.PidMode == "" or .PidMode == "private") and
          (.Binds // [] | length == 0) and (.Devices // [] | length == 0) and
          (.DeviceRequests // [] | length == 0) and
          (.CapAdd // [] | length == 0) and (.CapDrop | map(ascii_upcase) == ["ALL"]) and
          (.SecurityOpt | any(startswith("no-new-privileges"))) and
          (.SecurityOpt | all(startswith("no-new-privileges"))) and
          (.PortBindings // {} | length == 0) and .PublishAllPorts == false and
          .PidsLimit == 64 and .Memory == 134217728 and .NanoCpus == 500000000 and
          .RestartPolicy.Name == "no" and .LogConfig.Type == "none" and
          (.Tmpfs | keys == ["/tmp"])))' >/dev/null
}

remove_probe() {
  local removed=$cid remaining
  timeout 20s docker container rm "$removed" >/dev/null
  cid=
  remaining=$(timeout 20s docker container ls -a --no-trunc --filter "id=$removed" --format '{{.ID}}')
  [[ -z $remaining ]]
}

# The shell strings below are deliberately evaluated inside the worker.
# shellcheck disable=SC2016
probe='
  test "$(id -u)" = 65534
  test "$(id -g)" = 65534
  for key in CapPrm CapEff CapBnd; do
    grep -Eq "^$key:[[:space:]]+0+$" /proc/self/status
  done
  grep -Eq "^NoNewPrivs:[[:space:]]+1$" /proc/self/status
  grep -Eq "^Seccomp:[[:space:]]+2$" /proc/self/status
  test ! -e "$1"
  test ! -e /var/run/docker.sock
  test ! -e /run/docker.sock
  if printenv DISPATCHER_PROBE_CONTROLLER_ONLY >/dev/null; then exit 1; fi
  set -- /sys/class/net/*
  test "$#" = 1
  test "$1" = /sys/class/net/lo
  grep -Eq "^[^ ]+ / [^ ]+ ro(,| )" /proc/mounts
  test -w /tmp
  touch /tmp/probe
  if touch /var/tmp/dispatcher-write-probe 2>/dev/null; then exit 1; fi
  printf "CONTAINMENT_PROBE_OK\n"
'
create_probe "$probe" denial
output=$(timeout 30s docker container start -a "$cid")
[[ $output == CONTAINMENT_PROBE_OK ]]
timeout 20s docker container inspect "$cid" |
  jq -e '.[0].State | .Running == false and .ExitCode == 0' >/dev/null
remove_probe
printf 'CONTAINMENT_DENIAL_PASS\n'

# Confirm a detached session exists, then terminate the entire boundary.
probe='
  setsid /bin/sh -c "while :; do sleep 1; done" dispatcher-detached-probe &
  wait
'
create_probe "$probe" stop
timeout 20s docker container start "$cid" >/dev/null
seen=0
for _ in $(seq 1 30); do
  processes=$(timeout 5s docker container top "$cid" -eo pid,ppid,sid,args)
  if awk '$1 == $3 && $4 == "/bin/sh" && $5 == "-c" && $NF == "dispatcher-detached-probe" { found=1 } END { exit !found }' <<<"$processes"; then
    seen=1
    break
  fi
  sleep 0.2
done
[[ $seen == 1 ]]
timeout 20s docker container kill --signal KILL "$cid" >/dev/null
[[ $(timeout 20s docker container wait "$cid") == 137 ]]
timeout 20s docker container inspect "$cid" |
  jq -e '.[0].State | .Running == false and .Pid == 0 and .ExitCode == 137' >/dev/null
remove_probe
printf 'CONTAINMENT_STOP_PASS\n'
printf 'CONTAINMENT_SYNTHETIC_PASS image=%s\n' "$image_id"
