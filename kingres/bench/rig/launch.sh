#!/usr/bin/env bash
#
# kingres/bench/rig/launch.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Starts a command of a Tier 0 run under the limits of design 5.3 rules 13 to 15: an empty environment plus a short list that points every cache and
# temporary path into the budget, a hard core limit of zero, low CPU and I/O priority, a CPU set of at most half of the CPUs (at least two), GOMAXPROCS
# of 2, a wall-clock timeout, and a memory limit of the user's slice where systemd exists. It refuses to start when the root has no harness marker.
#
# Usage: launch.sh [--dry-run] --root DIR --timeout SECONDS -- COMMAND [ARGS...]
#
# It never signals another process and never starts wsl.exe.

set -euo pipefail
# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"

root=""
timeout_s=""
cmd=()
while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) DRY_RUN=1 ;;
    --root) root="${2:?}"; shift ;;
    --timeout) timeout_s="${2:?}"; shift ;;
    --) shift; cmd=("$@"); break ;;
    *) die "unknown option $1" ;;
  esac
  shift
done
{ [ -n "${root}" ] && [ -n "${timeout_s}" ] && [ "${#cmd[@]}" -gt 0 ]; } || die "usage: launch.sh [--dry-run] --root DIR --timeout SECONDS -- COMMAND [ARGS...]"
case "${timeout_s}" in '' | *[!0-9]*) die "--timeout must be a number of seconds" ;; esac
{ [ "${timeout_s}" -gt 0 ]; } || die "every command runs under a timeout"
if [ "${DRY_RUN}" -eq 0 ]; then
  [ -e "${root}/.kingres-bench-root" ] || die "${root} carries no harness marker: refused"
  bench_require_go # the owner's go-ahead (a dry run only prints the command)
fi

ncpu="$(nproc 2>/dev/null || echo 2)"
use=$((ncpu / 2))
[ "${use}" -ge 2 ] || use=2
[ "${use}" -le "${ncpu}" ] || use="${ncpu}"
cpus="0-$((use - 1))"

# The scripts of the workloads call psql and pgbench: the bin directory of the PostgreSQL installation of the run (when given) comes first on the PATH.
path_value="/usr/local/bin:/usr/bin:/bin"
if [ "${DRY_RUN}" -eq 0 ] && [ -n "${KINGRES_PG_BIN:-}" ]; then
  path_value="${KINGRES_PG_BIN}:${path_value}"
fi

env_args=(
  "HOME=${root}/home"
  "TMPDIR=${root}/tmp"
  "XDG_CACHE_HOME=${root}/cache"
  "GOCACHE=${root}/gocache"
  "GOTMPDIR=${root}/gotmp"
  "KINGRES_TEST_ROOT=${root}/test"
  "PSQL_HISTORY=/dev/null"
  "GOMAXPROCS=2"
  "PATH=${path_value}"
)

# The binaries and the port ranges of the cluster glue (the product server, the PostgreSQL installation of the major, the harness directory) are passed
# through when set; nothing else of the caller's environment is. A dry run prints the fixed list only, so that its output does not depend on the host.
if [ "${DRY_RUN}" -eq 0 ]; then
  env_args+=("KINGRES_BENCH_GO_FILE=$(bench_go_file)") # the runners below check the go-ahead again (workloads/common/lib.sh)
fi
if [ "${DRY_RUN}" -eq 0 ]; then
  for v in KINGRES_BENCH_STAT_CONNSTRS KINGRESD_BIN KINGRES_PG_BIN KINGRES_PG18 KINGRES_PG19 LD_LIBRARY_PATH KINGRES_BENCH_DIR KINGRES_TEST_PORT_BASE KINGRES_TEST_PORT_END KINGRES_TEST_STANDBY_PORT_BASE KINGRES_TEST_STANDBY_PORT_END; do
    [ -z "${!v:-}" ] || env_args+=("${v}=${!v}")
  done
fi

prefix=()
if command -v systemd-run >/dev/null 2>&1 && [ "${DRY_RUN}" -eq 0 ] && systemd-run --user --scope true >/dev/null 2>&1; then
  prefix=(systemd-run --user --scope -p MemoryMax=4G)
fi

# The directories that the environment above names are made inside the budget file system, once it is mounted. Before the mount the root must stay empty (the marker
# only): a directory made here would make the mount refuse the root (checkMountRoot of the machine, review M5), and the mount would hide it. The command that mounts the
# budget (kingres-bench selftest) makes the same directories itself right after the mount (Machine.MountBudget).
if [ "${DRY_RUN}" -eq 0 ] && command -v mountpoint >/dev/null 2>&1 && mountpoint -q "${root}"; then
  mkdir -p "${root}/home" "${root}/tmp" "${root}/cache" "${root}/gocache" "${root}/gotmp" "${root}/test"
fi

# Not mounted: HOME, TMPDIR and the caches name directories that do not exist, and every command but the one that mounts the budget (kingres-bench selftest) would fail late with an error
# about a missing path. Refuse early, and say why. A root that already holds the directories (made by an earlier mount of the same root, or by hand) is accepted.
if [ "${DRY_RUN}" -eq 0 ]; then
  mounted=0
  command -v mountpoint >/dev/null 2>&1 && mountpoint -q "${root}" && mounted=1
  if [ "${mounted}" -eq 0 ]; then
    mounts=0
    for a in "${cmd[@]}"; do [ "${a}" != "selftest" ] || mounts=1; done
    if [ "${mounts}" -eq 0 ]; then
      for d in home tmp cache gocache gotmp test; do
        [ -d "${root}/${d}" ] || die "${root} is not a mounted budget and ${root}/${d} does not exist: mount the budget first (kingres-bench selftest makes the file system and the directories); refused"
      done
    fi
  fi
fi

run ${prefix[@]+"${prefix[@]}"} env -i "${env_args[@]}" \
  timeout --kill-after=10 "${timeout_s}" \
  prlimit --core=0:0 \
  nice -n 10 ionice -c 3 taskset -c "${cpus}" \
  "${cmd[@]}"
