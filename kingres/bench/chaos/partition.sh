#!/usr/bin/env bash
#
# kingres/bench/chaos/partition.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# N4: a network partition. Cuts all ports (internal API, PostgreSQL replication and clients) between this host and the listed peers.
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

# Usage: partition.sh [--dry-run] apply|heal HOST PEER_ADDR [PEER_ADDR...] [--heal-after SEC]
action="${1:-}"; host="${2:-}"
{ [ -n "${action}" ] && [ -n "${host}" ]; } || die "usage: partition.sh [--dry-run] apply|heal HOST PEER_ADDR..."
shift 2
guard_destructive "${host}"
guard_go "${action}" # the owner's go-ahead for a fault that starts (a heal never needs it)
heal_after=120
peers=()
while [ $# -gt 0 ]; do
  case "$1" in
    --heal-after) heal_after="${2:?}"; shift ;;
    *) peers+=("$1") ;;
  esac
  shift
done
{ [ "${#peers[@]}" -gt 0 ]; } || die "at least one peer is required"
heal() {
  for p in "${peers[@]}"; do
    # -D fails if the rule is absent; heal is idempotent, so that is not an error.
    run iptables -D INPUT -s "${p}" -j DROP -m comment --comment "${CHAOS_COMMENT}" || true
    run iptables -D OUTPUT -d "${p}" -j DROP -m comment --comment "${CHAOS_COMMENT}" || true
  done
}
case "${action}" in
  apply)
    deadman "$((heal_after + 30))" "${SELF}" heal "${host}" "${peers[@]}"
    for p in "${peers[@]}"; do
      run iptables -I INPUT 1 -s "${p}" -j DROP -m comment --comment "${CHAOS_COMMENT}"
      run iptables -I OUTPUT 1 -d "${p}" -j DROP -m comment --comment "${CHAOS_COMMENT}"
    done
    ;;
  heal) heal ;;
  *) die "unknown action ${action}" ;;
esac
