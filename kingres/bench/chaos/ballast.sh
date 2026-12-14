#!/usr/bin/env bash
#
# kingres/bench/chaos/ballast.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# N7: a full disk. Fills the free space of a directory with a ballast file; heal removes it.
#
# The nemesis scripts run on the Tier 1 (rented) rig only, as root, started over SSH by the driver. They are fatal on a developer machine, so each calls
# guard_destructive: the host must be listed in rig.env AND carry the marker AND not be a WSL machine. Every rule carries the marker comment
# "kingres-chaos" (or a name that holds it) so that "kingres-bench clean" removes exactly what the harness made. Heal is idempotent. A dead-man timer on
# the host heals a fault that the driver did not heal within HEAL_AFTER_SEC plus a margin (design 12.10).
#
# --dry-run prints the commands and runs none of them.

set -euo pipefail
# shellcheck source=../rig/common.sh
. "$(dirname "$0")/../rig/common.sh"

args=()
for a in "$@"; do
  if [ "$a" = "--dry-run" ]; then DRY_RUN=1; else args+=("$a"); fi
done
set -- ${args[@]+"${args[@]}"}

# Usage: ballast.sh [--dry-run] apply|heal HOST DIR
action="${1:-}"; host="${2:-}"; dir="${3:-}"
{ [ -n "${action}" ] && [ -n "${host}" ] && [ -n "${dir}" ]; } || die "usage: ballast.sh [--dry-run] apply|heal HOST DIR"
guard_destructive "${host}"
guard_go "${action}" # the owner's go-ahead for a fault that starts (a heal never needs it)
ballast="${dir}/chaos-ballast-${CHAOS_COMMENT}"
case "${action}" in
  apply)
    [ -d "${dir}" ] || [ "${DRY_RUN}" -eq 1 ] || die "${dir} is not a directory"
    deadman 150 "${SELF}" heal "${host}" "${dir}"
    if [ "${DRY_RUN}" -eq 1 ]; then
      free="<free bytes of ${dir}>"
    else
      free="$(df -PB1 "${dir}" | awk 'NR==2 {print $4}')"
      [ "${free:-0}" -gt 0 ] || die "no free space to fill in ${dir}"
    fi
    run fallocate -l "${free}" "${ballast}"
    ;;
  heal) run rm -f -- "${ballast}" ;;
  *) die "unknown action ${action}" ;;
esac
