#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/bench/systems/s3-kingres-single.sh: S3, one KingresDB server (design 6.2). Usage: s3-kingres-single.sh up|down|connstr|status [options of kingres-cluster.sh up]
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
sub="${1:-}"
[ -n "${sub}" ] || { echo "usage: s3-kingres-single.sh up|down|connstr|status" >&2; exit 2; }
shift
case "${sub}" in
  up) exec "${here}/kingres-cluster.sh" up --servers 1 "$@" ;;
  *) exec "${here}/kingres-cluster.sh" "${sub}" "$@" ;;
esac
