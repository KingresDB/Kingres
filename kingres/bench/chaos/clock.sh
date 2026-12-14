#!/usr/bin/env bash
#
# kingres/bench/chaos/clock.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# N8: a small stepped clock, forward or backward (design 12.4). Leases use the monotonic clock, so a step must change nothing about leases.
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

# Usage: clock.sh [--dry-run] apply|heal HOST SECONDS
# SECONDS is a signed whole number of seconds, at most 600 in size. Heal steps back by the same amount and re-enables synchronisation.
action="${1:-}"; host="${2:-}"; secs="${3:-}"
{ [ -n "${action}" ] && [ -n "${host}" ] && [ -n "${secs}" ]; } || die "usage: clock.sh [--dry-run] apply|heal HOST SECONDS"
guard_destructive "${host}"
guard_go "${action}" # the owner's go-ahead for a fault that starts (a heal never needs it)
case "${secs#-}" in '' | *[!0-9]*) die "SECONDS is a signed whole number" ;; esac
abs="${secs#-}"
{ [ "${abs}" -le 600 ]; } || die "a step above 600 seconds is not allowed"
back=$(( -secs ))
fmt() { if [ "$1" -ge 0 ]; then echo "+$1 seconds"; else echo "$1 seconds"; fi; }
case "${action}" in
  apply)
    deadman 150 "${SELF}" heal "${host}" "${secs}"
    run timedatectl set-ntp false
    run date -s "$(fmt "${secs}")"
    ;;
  heal)
    run date -s "$(fmt "${back}")"
    run timedatectl set-ntp true
    ;;
  *) die "unknown action ${action}" ;;
esac
