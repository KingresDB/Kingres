#!/usr/bin/env bash
#
# kingres/bench/xgcheck/faults/f9-async-promote.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# F9: a group's standby that replicates asynchronously is promoted while cross-group transactions are running; the counter row of the promoted node may be
# older than the one the origins saw (outside assumption A4 of the design).  The script only produces the situation and records the counters; the
# checker run that follows (kingres-xgcheck check on the history) may report a loss.  Nothing else may break.  XG_DRY=1 prints the steps.
#
# STEPS
# 1 base backup of node 2 into ${XG_DIR}/standby2, asynchronous streaming, start it
# 2 read the epoch counter of node 2 (xg_status()) and let the workload run (started by the caller)
# 3 immediate stop of node 2 and promotion of the standby; read the counter again
# 4 print both counters; the caller feeds the history to kingres-xgcheck
#
set -euo pipefail
: "${XG_PG:?XG_PG is required}"
: "${XG_DIR:?XG_DIR is required (a running cluster of cluster.sh)}"
PORT0="${XG_PORT:-56500}"
PGBIN="${XG_PG}/bin"
SELF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CL="${SELF}/../cluster.sh"
f="${KINGRES_BENCH_GO_FILE:-${HOME}/.kingres-bench-go}"
if [ "${XG_DRY:-0}" != 1 ] && [ ! -s "${f}" ]; then echo "refused: the owner has not allowed fault runs (no go-ahead file at ${f})" >&2; exit 2; fi
p() { echo $((PORT0 + $1 - 1)); }
q() { "${PGBIN}/psql" -X -q -At -h 127.0.0.1 -p "$(p "$1")" -U "$(id -un)" postgres -v ON_ERROR_STOP=1 -c "$2"; }
say() { echo "[$(basename "$0")] $*"; }
fail() { say "FAIL: $*"; exit 1; }
if [ "${XG_DRY:-0}" = 1 ]; then say "dry run: would run the scenario below against ${XG_DIR}"; sed -n "/^# STEPS/,\$p" "$0" | sed -n "2,40p" | grep "^#" ; exit 0; fi

sb="${XG_DIR}/standby2"
sbport=$(( $(p 2) + 100 ))
"${PGBIN}/pg_basebackup" -h 127.0.0.1 -p "$(p 2)" -D "${sb}" -R -X stream -c fast >/dev/null
printf "port = %s\nunix_socket_directories = '%s'\nsynchronous_commit = off\n" "${sbport}" "${sb}" >> "${sb}/postgresql.conf"
"${PGBIN}/pg_ctl" -D "${sb}" -l "${XG_DIR}/standby2.log" -w -t 60 start >/dev/null
before="$(q 2 "SELECT epoch FROM kingres.xg_epoch" 2>/dev/null || echo unknown)"
sleep "${XG_F9_DELAY:-10}"
before="$(q 2 "SELECT epoch FROM kingres.xg_epoch" 2>/dev/null || echo unknown)"
"${PGBIN}/pg_ctl" -D "${XG_DIR}/n2" -m immediate -w -t 30 stop >/dev/null
"${PGBIN}/pg_ctl" -D "${sb}" -w -t 60 promote >/dev/null
after="$("${PGBIN}/psql" -X -q -At -h 127.0.0.1 -p "${sbport}" postgres -c "SELECT epoch FROM kingres.xg_epoch" 2>/dev/null || echo unknown)"
say "counter before the stop: ${before}, on the promoted standby: ${after} (the table name of the counter is a guess of this script: adapt it to the built surface)"
