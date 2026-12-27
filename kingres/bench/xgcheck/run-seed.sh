#!/usr/bin/env bash
#
# kingres/bench/xgcheck/run-seed.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# One seed of the anomaly checker (test plan T3) on a fresh cluster: start the cluster, run `kingres-xgcheck run`, stop and remove the cluster.
# It needs the owner's go-ahead file (rig/go-ahead.sh): cluster.sh start asks for it.
# The caller claims a heavy slot first (RULES: ~/bin/heavy.sh claim NAME) and releases it afterwards; this script never does.
#
#   run-seed.sh SEED [kingres-xgcheck run flags...]
#
# Environment (all required unless a default is given):
#   XG_PG          the PostgreSQL installation with the extension installed
#   XG_WORK        a directory for this run's data and reports (it is created; the cluster lives in $XG_WORK/seed-SEED)
#   XG_BIN         the kingres-xgcheck binary
#   XG_NODES       3 or 5 (default 3)         XG_PORT   first port (default 56500)
#   XG_MODE        value of kingres_shard.serializable_across_groups for the run (default: leave the default, warn)
#   XG_EXPECT      clean | anomalies (default clean)
#   XG_KEEP        1 keeps the cluster directory after the run (default: removed)
#
# The exit code is that of `kingres-xgcheck run`: 0 as expected, 1 anomalies where none were expected (or none when "anomalies" was expected), 2 a
# usage or environment problem.
# shellcheck disable=SC2317

set -uo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
seed="${1:?seed}"
shift
: "${XG_PG:?}" "${XG_WORK:?}" "${XG_BIN:?}"
# The history check of a 200,000 transaction run peaked at about 8.2 GB resident (see the README): a soft cap makes the Go collector work harder before it.
export GOMEMLIMIT="${GOMEMLIMIT:-12GiB}"
if [ "${XG_EXPECT:-clean}" = clean ] && [ -z "${XG_MODE:-}" ]; then
  echo "run-seed: XG_MODE is empty: a clean verdict needs the expected mode (enforce, or the mode under test)" >&2
  exit 2
fi
export XG_NODES="${XG_NODES:-3}" XG_PORT="${XG_PORT:-56500}"
export XG_DIR="${XG_WORK}/seed-${seed}"
mkdir -p "${XG_WORK}"
[ ! -e "${XG_DIR}" ] || { echo "run-seed: ${XG_DIR} exists" >&2; exit 2; }

cleanup() {
  if [ "${XG_KEEP:-0}" = 1 ]; then "${here}/cluster.sh" stop; else "${here}/cluster.sh" destroy; fi
}
trap cleanup EXIT

"${here}/cluster.sh" start >"${XG_WORK}/seed-${seed}.cluster.log" 2>&1 || { cat "${XG_WORK}/seed-${seed}.cluster.log" >&2; exit 2; }
dsns="$("${here}/cluster.sh" dsn | paste -sd, -)"
extra=()
[ -z "${XG_MODE:-}" ] || extra+=(-set-mode "${XG_MODE}")
"${XG_BIN}" run -dsn "${dsns}" -seed "${seed}" -expect "${XG_EXPECT:-clean}" "${extra[@]}" \
  -history "${XG_WORK}/seed-${seed}.history.json" -report "${XG_WORK}/seed-${seed}.report.txt" "$@"
rc=$?
echo "run-seed: seed ${seed} exit ${rc}"
exit "${rc}"
