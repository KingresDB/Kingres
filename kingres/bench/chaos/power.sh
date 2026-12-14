#!/usr/bin/env bash
#
# kingres/bench/chaos/power.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# N3: power off a server without syncing (design 12.4). There is no heal: the machine has to be started again by the provider or the rig tool.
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

# Usage: power.sh [--dry-run] off|reboot HOST
action="${1:-}"; host="${2:-}"
{ [ -n "${action}" ] && [ -n "${host}" ]; } || die "usage: power.sh [--dry-run] off|reboot HOST"
guard_destructive "${host}"
guard_go "${action}" # the owner's go-ahead for a fault that starts (a heal never needs it)
case "${action}" in
  off) run bash -c 'echo o > /proc/sysrq-trigger' ;;
  reboot) run bash -c 'echo b > /proc/sysrq-trigger' ;;
  *) die "unknown action ${action}" ;;
esac
