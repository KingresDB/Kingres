#!/usr/bin/env bash
#
# kingres/bench/rig/common.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Shared functions of the harness scripts (design 5.3 and 12.10). It is sourced, never run.
#
# Every script that changes the machine has --dry-run, which prints the commands and runs none of them. Every script that is fatal on the wrong machine
# (sysrq, date, dmsetup, fallocate, iptables, tc) calls guard_destructive first.

# shellcheck source=go-ahead.sh
. "$(dirname "${BASH_SOURCE[0]}")/go-ahead.sh"

DRY_RUN=0
MARKER_FILE="${KINGRES_BENCH_HOST_MARKER:-/etc/kingres-bench-host}"
RIG_ENV="${KINGRES_BENCH_RIG_ENV:-/etc/kingres-bench/rig.env}"
# shellcheck disable=SC2034 # read by the nemesis scripts that source this file
CHAOS_COMMENT="kingres-chaos"

die() {
  echo "error: $*" >&2
  exit 2
}

# run prints the command in a dry run and executes it otherwise. Arguments are never passed through a shell.
run() {
  if [ "${DRY_RUN}" -eq 1 ]; then
    printf '+'
    printf ' %s' "$@"
    printf '\n'
    return 0
  fi
  "$@"
}

# guard_destructive HOST: the host must be listed in rig.env AND carry the marker written by prepare-host.sh AND not be a WSL machine. Either refusal is
# enough. In a dry run nothing is executed, so the guard is reported and skipped.
guard_destructive() {
  local host="${1:?host}"
  if [ "${DRY_RUN}" -eq 1 ]; then
    echo "# guard: skipped (dry run, nothing is executed)"
    return 0
  fi
  [ -r "${RIG_ENV}" ] || die "rig.env not found at ${RIG_ENV}: refused"
  grep -E '^RIG_HOSTS=' "${RIG_ENV}" | tr ',"' '  ' | tr -s ' ' '\n' | grep -qxF "${host}" || die "host ${host} is not listed in rig.env: refused"
  [ -e "${MARKER_FILE}" ] || die "host ${host} carries no marker (${MARKER_FILE}): refused"
  [ -r /proc/version ] || die "/proc/version cannot be read: refused"
  if grep -qiE 'microsoft|wsl' /proc/version; then
    die "this is a WSL machine: refused"
  fi
}

# guard_go ACTION: a fault that starts needs the owner's go-ahead (rig/go-ahead.sh). A heal never does (a fault must always be possible to undo), nor does a dry run.
guard_go() {
  if [ "${DRY_RUN}" -eq 1 ] || [ "${1:-}" = heal ]; then return 0; fi
  bench_require_go
}

# deadman SECONDS HEAL_COMMAND...: arms a timer on the host that heals a fault that the driver did not heal (design 12.10).
deadman() {
  local secs="${1:?seconds}"
  shift
  # KINGRES_BENCH_DEADMAN=setsid forces the second form (the tests do, so that their output does not depend on the host).
  if [ "${KINGRES_BENCH_DEADMAN:-}" != setsid ] && command -v systemd-run >/dev/null 2>&1; then
    run systemd-run --on-active="${secs}" --unit="kingres-chaos-heal-$$" "$@"
  else
    # shellcheck disable=SC2016 # the inner shell expands them, not this one
    run setsid bash -c 'sleep "$1"; shift; exec "$@"' _ "${secs}" "$@"
  fi
}

# SELF is the absolute path of the script that sourced this file; the dead-man timer runs it again with "heal".
# shellcheck disable=SC2034 # read by the scripts that source this file
SELF="$(cd "$(dirname "$0")" && pwd)/$(basename "$0")"
