#!/usr/bin/env bash
#
# kingres/bench/xgcheck/faults.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# The node faults of the anomaly checker (test plan T4), one action per call.  Used by kingres-xgcheck run -faults ...; can be run by hand.
#
#   faults.sh kill-node N      SIGKILL the postmaster of node N (a crash; the data stays)
#   faults.sh stop-node N      fast shutdown of node N
#   faults.sh start-node N     start node N if it is not running
#   faults.sh restart-node N   immediate shutdown (a crash) and start
#   faults.sh cut N            cut the proxy of node N (creates ${XG_DIR}/cut.N)
#   faults.sh heal N           heal the proxy of node N (removes the file; needs no go-ahead)
#
# Environment: XG_PG, XG_DIR, XG_NODES, XG_PORT as for cluster.sh.  Everything except heal, start-node and stop-node needs the owner's go-ahead
# file (KINGRES_BENCH_GO_FILE, default ~/.kingres-bench-go): the fault runs are paused until the owner allows them.  XG_DRY=1 prints and does nothing.

set -euo pipefail

: "${XG_PG:?XG_PG is required}"
: "${XG_DIR:?XG_DIR is required}"
PORT0="${XG_PORT:-56500}"
PGBIN="${XG_PG}/bin"
act="${1:?action}"
n="${2:?node (1-based)}"
dir="${XG_DIR}/n${n}"

need_go() {
  local f="${KINGRES_BENCH_GO_FILE:-${HOME}/.kingres-bench-go}"
  [ -s "${f}" ] || { echo "refused: the owner has not allowed fault runs (no go-ahead file at ${f})" >&2; exit 2; }
}
do_() { if [ "${XG_DRY:-0}" = 1 ]; then echo "dry run: $*"; else "$@"; fi; }

case "${act}" in
  kill-node)
    need_go
    pid="$(head -1 "${dir}/postmaster.pid" 2>/dev/null || true)"
    [ -n "${pid}" ] || { echo "node ${n} is not running" >&2; exit 0; }
    do_ kill -KILL "${pid}"
    ;;
  stop-node) need_go; do_ "${PGBIN}/pg_ctl" -D "${dir}" -m fast -w -t 30 stop >/dev/null 2>&1 || true ;;
  start-node)
    if ! "${PGBIN}/pg_ctl" -D "${dir}" status >/dev/null 2>&1; then
      do_ "${PGBIN}/pg_ctl" -D "${dir}" -l "${XG_DIR}/n${n}.log" -w -t 120 start >/dev/null
    fi
    ;;
  restart-node)
    need_go
    "${PGBIN}/pg_ctl" -D "${dir}" status >/dev/null 2>&1 && do_ "${PGBIN}/pg_ctl" -D "${dir}" -m immediate -w -t 30 stop >/dev/null 2>&1 || true
    do_ "${PGBIN}/pg_ctl" -D "${dir}" -l "${XG_DIR}/n${n}.log" -w -t 120 start >/dev/null
    ;;
  cut) need_go; do_ touch "${XG_DIR}/cut.${n}" ;;
  heal) do_ rm -f -- "${XG_DIR}/cut.${n}" ;;
  *) echo "usage: faults.sh kill-node|stop-node|start-node|restart-node|cut|heal N" >&2; exit 2 ;;
esac
