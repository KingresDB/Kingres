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
  for v in KINGRES_BENCH_STAT_CONNSTRS KINGRESD_BIN KINGRES_PG_BIN KINGRES_PG18 KINGRES_PG19 LD_LIBRARY_PATH KINGRES_BENCH_DIR KINGRES_TEST_PORT_BASE KINGRES_TEST_PORT_END KINGRES_TEST_STANDBY_PORT_BASE KINGRES_TEST_STANDBY_PORT_END; do
    [ -z "${!v:-}" ] || env_args+=("${v}=${!v}")
  done
fi

prefix=()
if command -v systemd-run >/dev/null 2>&1 && [ "${DRY_RUN}" -eq 0 ] && systemd-run --user --scope true >/dev/null 2>&1; then
  prefix=(systemd-run --user --scope -p MemoryMax=4G)
fi

if [ "${DRY_RUN}" -eq 0 ]; then
  # the directories of a run are made only inside the mounted budget file system: made in an unmounted root they would hide nothing and break the mount (the trial refuses a
  # root that is not empty), and the disk budget would not hold (found 2026-12-13)
  grep -q " $(cd "${root}" && pwd -P) " /proc/mounts || die "${root} is not a mounted file system: mount the budget file system first (rig/budget-fs.sh mount)"
  mkdir -p "${root}/home" "${root}/tmp" "${root}/cache" "${root}/gocache" "${root}/gotmp" "${root}/test"
fi

run ${prefix[@]+"${prefix[@]}"} env -i "${env_args[@]}" \
  timeout --kill-after=10 "${timeout_s}" \
  prlimit --core=0:0 \
  nice -n 10 ionice -c 3 taskset -c "${cpus}" \
  "${cmd[@]}"
