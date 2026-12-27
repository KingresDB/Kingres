#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/bench/systems/s4-kingres-cluster.sh: S4, the three-server KingresDB cluster (design 6.2). Usage: s4-kingres-cluster.sh up|down|connstr|status [options of kingres-cluster.sh up]
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
sub="${1:-}"
[ -n "${sub}" ] || { echo "usage: s4-kingres-cluster.sh up|down|connstr|status" >&2; exit 2; }
shift
case "${sub}" in
  up) exec "${here}/kingres-cluster.sh" up --servers 3 "$@" ;;
  *) exec "${here}/kingres-cluster.sh" "${sub}" "$@" ;;
esac
