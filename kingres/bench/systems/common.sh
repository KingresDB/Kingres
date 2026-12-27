#!/usr/bin/env bash
#
# kingres/bench/systems/common.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Shared functions of the system scripts of the developer-machine campaign (design 6.4 and the note of 2026-12-13). It is sourced, never run.
#
# All systems run as containers of the KingresDB release image (or the image derived from it for Patroni) on one docker network, one system at a time:
# the PostgreSQL is the same build everywhere (design 6.1), and a fault is a docker operation on a container that the harness named (pause, kill,
# network disconnect), never a change of the network or the clock of the WSL machine (design 5.3 rules 7 and 8). Nothing here touches a container
# that is not named kgb-*.
#
# Environment (defaults in brackets):
#   KGB_MAJOR [18]          the PostgreSQL major of the image
#   KGB_IMAGE  (REQUIRED, no default)  the full name of the image of the build under test, e.g. kingres-bench:int050-pg18; a default would let a campaign
#                           run on an old release without saying so (found 2026-12-13: a run on the 0.4.0 image reported "healthy" for a dead group)
#   KGB_DATA [$HOME/kw-p17bench-data]   the directory of the keys, the configuration and the results (nothing is written elsewhere)
#   KGB_SERVER_MEM [6g]  KGB_SERVER_CPUS [5]   limits of one server container
#   KGB_CLIENT_MEM [3g]  KGB_CLIENT_CPUS [6]   limits of the client container
#   KGB_PIN [0]             1 pins the containers to disjoint CPU sets (the measured campaign), 0 leaves the scheduler free (validation runs)

set -euo pipefail

# The owner's go-ahead (rig/go-ahead.sh): kgb_net_up and kgb_client_up, which every `up` calls, refuse without it. down, status and connstr start nothing.
# shellcheck source=../rig/go-ahead.sh
. "$(dirname "${BASH_SOURCE[0]}")/../rig/go-ahead.sh"

kgb_fatal() { echo "error: $*" >&2; exit 2; } # common.sh is sourced: this ends the script that sourced it
KGB_MAJOR="${KGB_MAJOR:-18}"
[ -n "${KGB_IMAGE:-}" ] || kgb_fatal "KGB_IMAGE is not set: name the image of the build under test (no default)"
docker image inspect "${KGB_IMAGE}" >/dev/null 2>&1 || kgb_fatal "the image ${KGB_IMAGE} does not exist"
KGB_IMAGE_ID="$(docker image inspect -f "{{.Id}}" "${KGB_IMAGE}" | sed "s/^sha256://" | cut -c1-12)"
KGB_DATA="${KGB_DATA:-${HOME}/kw-p17bench-data}"
KGB_SERVER_MEM="${KGB_SERVER_MEM:-6g}"
KGB_SERVER_CPUS="${KGB_SERVER_CPUS:-5}"
KGB_CLIENT_MEM="${KGB_CLIENT_MEM:-3g}"
KGB_CLIENT_CPUS="${KGB_CLIENT_CPUS:-6}"
KGB_PIN="${KGB_PIN:-0}"
KGB_NET="kgb-net"
KGB_SUBNET="172.30.0.0/24"
KGB_BASE_IMAGE="${KGB_IMAGE}"
# shellcheck disable=SC2034 # read by s2-patroni.sh
KGB_PATRONI_IMAGE="kgb-patroni:${KGB_IMAGE_ID}" # derived from the image of the build, so a new build never reuses an old derived image
here_systems="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck disable=SC1091
. "${here_systems}/versions.lock" 2>/dev/null || true

die() { echo "error: $*" >&2; exit 2; }
note() { printf '%s %s\n' "$(date -u +%H:%M:%S)" "$*" >&2; }

# kgb_cpuset ROLE prints the --cpuset-cpus argument of a container role when KGB_PIN is 1 (server 1..3: 5 CPUs each from 0, client 6 CPUs from 15, the
# rest to etcd and the control containers), and nothing otherwise.
kgb_cpuset() {
  [ "${KGB_PIN}" = 1 ] || return 0
  case "$1" in
    server1) echo "--cpuset-cpus=0-4" ;;
    server2) echo "--cpuset-cpus=5-9" ;;
    server3) echo "--cpuset-cpus=10-14" ;;
    client) echo "--cpuset-cpus=15-20" ;;
    server4) echo "--cpuset-cpus=21-23" ;; # the fourth server of W7 (it joins empty; the aux CPUs are idle then)
    aux) echo "--cpuset-cpus=21-23" ;;
  esac
}

kgb_net_up() {
  bench_require_go
  docker network inspect "${KGB_NET}" >/dev/null 2>&1 || docker network create --subnet "${KGB_SUBNET}" "${KGB_NET}" >/dev/null
}

# kgb_names PREFIX prints the names of the containers that carry the prefix (the harness only ever stops what starts with kgb-).
kgb_names() { docker ps -a --format '{{.Names}}' | grep -E "^${1:-kgb-}" || true; }

# kgb_down_all removes every kgb-* container and the volumes of the systems; the images and the network stay.
kgb_down_all() {
  local c
  for c in $(kgb_names "kgb-"); do docker rm -f "${c}" >/dev/null; done
  for c in $(docker volume ls -q | grep -E '^kgb-' || true); do docker volume rm "${c}" >/dev/null; done
}

# kgb_conf_to_yaml FILE prints the settings of a pg-common.conf as the lines of a YAML mapping, each value quoted.
kgb_conf_to_yaml() {
  awk -F' *= *' '/^[a-z_.]+ *=/ { v = $2; sub(/ *#.*/, "", v); printf "        %s: \"%s\"\n", $1, v }' "$1"
}

# kgb_pki DIR NAME... makes a CA and one server certificate per NAME (subject alternative names: the name and localhost) in DIR, once.
kgb_pki() {
  local dir="$1" n
  shift
  mkdir -p "${dir}"
  if [ ! -f "${dir}/ca.crt" ]; then
    openssl req -x509 -newkey rsa:2048 -nodes -days 30 -subj "/CN=kgb-ca" -keyout "${dir}/ca.key" -out "${dir}/ca.crt" 2>/dev/null
  fi
  for n in "$@"; do
    [ -f "${dir}/${n}.crt" ] && continue
    openssl req -newkey rsa:2048 -nodes -subj "/CN=${n}" -keyout "${dir}/${n}.key" -out "${dir}/${n}.csr" 2>/dev/null
    printf 'subjectAltName=DNS:%s,DNS:localhost,IP:127.0.0.1\nextendedKeyUsage=serverAuth,clientAuth\n' "${n}" >"${dir}/${n}.ext"
    openssl x509 -req -in "${dir}/${n}.csr" -CA "${dir}/ca.crt" -CAkey "${dir}/ca.key" -CAcreateserial -days 30 -extfile "${dir}/${n}.ext" -out "${dir}/${n}.crt" 2>/dev/null
  done
  chmod 0644 "${dir}"/*.crt "${dir}"/*.key
}

# kgb_wait SECONDS COMMAND...: runs the command once a second until it succeeds or the time is up.
kgb_wait() {
  local s="$1" i
  shift
  for ((i = 0; i < s; i++)); do
    if "$@" >/dev/null 2>&1; then return 0; fi
    sleep 1
  done
  return 1
}

# kgb_client_up: the client container (psql, pgbench and the workload scripts of the repository mounted read-only at /bench), on the benchmark network.
# The results directory KGB_DATA/out is mounted at /out. One client serves every system.
kgb_client_up() {
  bench_require_go
  kgb_net_up
  if [ "$(docker inspect -f "{{.State.Running}}" kgb-client 2>/dev/null)" = true ]; then kgb_client_bin; return 0; fi
  docker rm -f kgb-client >/dev/null 2>&1 || true # a client left over from a restart of the machine is not running: make it again
  mkdir -p "${KGB_DATA}/out"
  kgb_bench_sync
  # shellcheck disable=SC2046
  docker run -d --name kgb-client --network "${KGB_NET}" --user root --entrypoint sleep \
    --memory "${KGB_CLIENT_MEM}" --cpus "${KGB_CLIENT_CPUS}" $(kgb_cpuset client) \
    -v "${KGB_DATA}/bench:/bench:ro" -v "${KGB_DATA}/out:/out" -v "$(bench_go_file):/etc/kingres-bench-go:ro" -e KINGRES_BENCH_GO_FILE=/etc/kingres-bench-go "${KGB_BASE_IMAGE}" infinity >/dev/null
  kgb_client_bin
}

# kgb_client_bin puts the kingres-bench binary (KGB_BENCH_BIN, set by campaign-run.sh) into the client container: the workloads that are not pgbench (W9, W8) run it there.
kgb_client_bin() {
  [ -n "${KGB_BENCH_BIN:-}" ] && [ -x "${KGB_BENCH_BIN}" ] || return 0
  docker cp "${KGB_BENCH_BIN}" kgb-client:/usr/local/bin/kingres-bench >/dev/null
  docker exec --user root kgb-client chmod 0755 /usr/local/bin/kingres-bench
}

# kgb_bench_sync copies the bench directory of the repository to KGB_DATA/bench, which the client container mounts read-only at /bench (the files are
# replaced in place, so a running client sees them).
kgb_bench_sync() {
  mkdir -p "${KGB_DATA}/bench"
  cp -a "$(cd "${here_systems}/.." && pwd)/." "${KGB_DATA}/bench/"
}

# kgb_client_stop_loads ends every wallet load (kingres-bench wallet-run) that still runs in the client container. A cell that stopped early (a failed step, a refused
# check) leaves its load running, and the load then writes into the next system of the same host names: the pilot of 2026-12-22 found a stale load writing into a
# fresh cluster, and the invariant checks reported 5,885 transfers nobody had sent in it. Every wallet cell calls this at its start and in its exit trap.
kgb_client_stop_loads() {
  [ "$(docker inspect -f "{{.State.Running}}" kgb-client 2>/dev/null)" = true ] || return 0
  docker exec kgb-client sh -c 'for p in $(pgrep -f "[k]ingres-bench wallet-run"); do kill "$p" 2>/dev/null; done; true' >/dev/null 2>&1 || true
}

# kgb_clock_check stops (return 1) when the events of the scripts and the load of the client container do not share one clock. The events are read from /proc/uptime of
# the shell that runs the scripts, the load reads /proc/uptime inside kgb-client: that is one clock only when the Docker daemon runs in the same kernel as the shell
# (Docker Engine in the same WSL2 distribution or on the same Linux host). Docker Desktop's own virtual machine, a remote Docker context or an lxcfs-virtualised
# uptime break it. Compared at the start of a cell, with the 10 ms resolution of the file in mind: a reading outside the interval of the shell by more than 0.25 s stops the cell.
kgb_clock_check() {
  local h1 h2 c
  h1="$(cut -d" " -f1 /proc/uptime)" || return 1
  c="$(docker exec kgb-client cut -d" " -f1 /proc/uptime)" || return 1
  h2="$(cut -d" " -f1 /proc/uptime)" || return 1
  [ -n "${h1}" ] && [ -n "${c}" ] && [ -n "${h2}" ] || return 1
  # the container's reading was taken between the two readings of the shell (the latency of docker exec, which grows under load, is inside that interval): one clock when
  # it lies in [h1, h2] within 0.25 s
  awk -v a="${h1}" -v b="${h2}" -v c="${c}" 'BEGIN { exit (c >= a - 0.25 && c <= b + 0.25) ? 0 : 1 }'
}

# kgb_ip_of CONTAINER prints the address of the container on the benchmark network (empty when it is not connected).
kgb_ip_of() { docker inspect --format "{{with index .NetworkSettings.Networks \"${KGB_NET}\"}}{{.IPAddress}}{{end}}" "$1"; }

# kgb_reconnect CONTAINER ADDRESS ends the isolation of the fault P2: the container is connected to the benchmark network again WITH ITS OLD ADDRESS (a plain
# "docker network connect" gives it a new one, so the cell would have measured a partition plus an address change, and KingresDB's access rules, which are keyed to the
# address, would refuse the returning server). It fails loudly when the connect fails or the address is not the old one: the cell must not go on.
kgb_reconnect() {
  local c="$1" ip="$2" now
  [ -n "${ip}" ] || die "no recorded address of ${c}: the reconnect would change it"
  docker network connect --ip "${ip}" "${KGB_NET}" "${c}" || die "the reconnect of ${c} to ${KGB_NET} with its address ${ip} failed"
  now="$(kgb_ip_of "${c}")"
  [ "${now}" = "${ip}" ] || die "${c} came back with the address '${now}', not ${ip}"
}
