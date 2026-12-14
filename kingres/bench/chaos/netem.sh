#!/usr/bin/env bash
#
# kingres/bench/chaos/netem.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# N5: delay, jitter and loss on an interface (design 12.4). Applies to the whole interface; a per-destination filter is added by the driver when needed.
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

# Usage: netem.sh [--dry-run] apply|heal HOST IFACE [DELAY_MS JITTER_MS LOSS_PERCENT] [--heal-after SEC]
action="${1:-}"; host="${2:-}"; iface="${3:-}"
{ [ -n "${action}" ] && [ -n "${host}" ] && [ -n "${iface}" ]; } || die "usage: netem.sh [--dry-run] apply|heal HOST IFACE [DELAY_MS JITTER_MS LOSS_PERCENT]"
guard_destructive "${host}"
guard_go "${action}" # the owner's go-ahead for a fault that starts (a heal never needs it)
delay="${4:-100}"; jitter="${5:-30}"; loss="${6:-2}"
for v in "${delay}" "${jitter}" "${loss}"; do case "${v}" in '' | *[!0-9]*) die "delay, jitter and loss are whole numbers" ;; esac; done
{ [ "${iface}" != "lo" ]; } || die "the loopback interface is never touched"
case "${action}" in
  apply)
    deadman 150 "${SELF}" heal "${host}" "${iface}"
    run tc qdisc add dev "${iface}" root netem delay "${delay}ms" "${jitter}ms" loss "${loss}%"
    ;;
  heal) run tc qdisc del dev "${iface}" root || true ;;
  *) die "unknown action ${action}" ;;
esac
