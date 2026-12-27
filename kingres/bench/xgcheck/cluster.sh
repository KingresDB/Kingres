#!/usr/bin/env bash
#
# kingres/bench/xgcheck/cluster.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# A throwaway KingresDB cluster of N nodes (node i is shard group i - 1 and listens on 127.0.0.1) for the anomaly checker
# kingres-xgcheck.  One cluster of one PostgreSQL installation per run; it never touches an installation or another cluster.
#
#   cluster.sh start     initdb, configure, start every node, create the extension, init_cluster and add_node
#                       (needs the owner's go-ahead file, ../rig/go-ahead.sh)
#   cluster.sh stop      stop every node (fast, then immediate) and keep the data
#   cluster.sh destroy   stop and remove the data directory of this cluster (only the one in XG_DIR)
#   cluster.sh dsn       print one DSN per node, one per line
#   cluster.sh set NAME VALUE   ALTER DATABASE postgres SET NAME = 'VALUE' on every node (the 0.5.5 trap: set it on all)
#   cluster.sh status    one line per node: running or not
#   cluster.sh sql N SQL run SQL on node N (1-based) and print the rows
#
# Environment:
#   XG_PG      the PostgreSQL installation (a directory with bin/ and the extension installed); required
#   XG_DIR     the work directory of this cluster (data directories, logs); required, must not exist at "start"
#   XG_NODES   number of nodes (default 3)
#   XG_PORT    first port (default 56500); node i uses XG_PORT + i - 1
#   XG_EXTRA   extra postgresql.conf lines appended to every node (a test build's switches, a different timeout)
#   XG_MAXCONN max_connections of every node (default 200)
#   XG_SYNC_COMMIT synchronous_commit of every node (default on, as the product sets it; off loses commits on a kill and shows as false lost writes)
#   XG_FSYNC   fsync of every node (default off: a killed process loses nothing, a power cut is not simulated)
#   XG_PROXY   1: every node is reached through a cut-able TCP proxy (port + 1000, made by "XG_BIN proxy"; the file $XG_DIR/cut.N cuts node N, see faults.sh cut and heal);
#              the nodes are registered with each other through the proxy ports, and "dsn" prints the proxy ports. Needs XG_BIN (the kingres-xgcheck binary).

set -euo pipefail

# shellcheck source=../rig/go-ahead.sh
. "$(dirname "${BASH_SOURCE[0]}")/../rig/go-ahead.sh"

: "${XG_PG:?XG_PG (the PostgreSQL installation) is required}"
: "${XG_DIR:?XG_DIR (the work directory) is required}"
NODES="${XG_NODES:-3}"
PORT0="${XG_PORT:-56500}"
MAXCONN="${XG_MAXCONN:-200}"
PGBIN="${XG_PG}/bin"

port_of() { echo $((PORT0 + $1 - 1)); }
cport_of() { if [ "${XG_PROXY:-0}" = 1 ]; then echo $((PORT0 + $1 - 1 + 1000)); else port_of "$1"; fi; } # the port that clients and other nodes use
dir_of() { echo "${XG_DIR}/n$1"; }
run_psql() { # node sql
  "${PGBIN}/psql" -X -q -At -h 127.0.0.1 -p "$(port_of "$1")" -U "${XG_USER:-$(id -un)}" postgres -v ON_ERROR_STOP=1 -c "$2"
}

cmd_start() {
  [ ! -e "${XG_DIR}" ] || { echo "error: ${XG_DIR} exists; destroy it first" >&2; exit 2; }
  mkdir -p "${XG_DIR}"
  local i
  for i in $(seq 1 "${NODES}"); do
    "${PGBIN}/initdb" -D "$(dir_of "$i")" -A trust --no-sync >"${XG_DIR}/initdb$i.log" 2>&1
    cat >>"$(dir_of "$i")/postgresql.conf" <<EOF
listen_addresses = '127.0.0.1'
port = $(port_of "$i")
unix_socket_directories = '$(dir_of "$i")'
max_connections = ${MAXCONN}
shared_preload_libraries = 'kingres_shard'
max_prepared_transactions = $((MAXCONN * 2))
kingres_shard.recovery_interval = ${XG_RECOVERY_INTERVAL:-5}
kingres_shard.deadlock_check_interval = ${XG_DEADLOCK_INTERVAL:-1000}
kingres_shard.deadlock_confirm_delay = 200
kingres_shard.enable_partial_aggregation = off
kingres_shard.enable_pushdown_join = off
fsync = ${XG_FSYNC:-off}
synchronous_commit = ${XG_SYNC_COMMIT:-on}
max_pred_locks_per_transaction = 256
log_min_messages = warning
${XG_EXTRA:-}
EOF
    echo "host all all 127.0.0.1/32 trust" >>"$(dir_of "$i")/pg_hba.conf"
    "${PGBIN}/pg_ctl" -D "$(dir_of "$i")" -l "${XG_DIR}/n$i.log" -w -t 60 start >/dev/null
  done
  if [ "${XG_PROXY:-0}" = 1 ]; then
    : "${XG_BIN:?XG_BIN (the kingres-xgcheck binary) is required with XG_PROXY=1}"
    for i in $(seq 1 "${NODES}"); do
      nohup "${XG_BIN}" proxy -listen "127.0.0.1:$(cport_of "$i")" -target "127.0.0.1:$(port_of "$i")" -ctl "${XG_DIR}/cut.$i" >"${XG_DIR}/proxy$i.log" 2>&1 &
      echo $! >"${XG_DIR}/proxy$i.pid"
    done
    sleep 1
  fi
  run_psql 1 "CREATE EXTENSION kingres_shard"
  run_psql 1 "SELECT kingres.init_cluster('127.0.0.1', $(cport_of 1))" >/dev/null
  for i in $(seq 2 "${NODES}"); do
    run_psql 1 "SELECT kingres.add_node('127.0.0.1', $(cport_of "$i"))" >/dev/null
  done
  echo "cluster of ${NODES} nodes up in ${XG_DIR}, ports $(port_of 1)-$(port_of "${NODES}")"
}

cmd_stop() {
  local i
  for i in $(seq 1 "${NODES}"); do
    if [ -f "${XG_DIR}/proxy$i.pid" ]; then kill "$(cat "${XG_DIR}/proxy$i.pid")" 2>/dev/null || true; rm -f -- "${XG_DIR}/proxy$i.pid"; fi
  done
  for i in $(seq 1 "${NODES}"); do
    [ -d "$(dir_of "$i")" ] || continue
    "${PGBIN}/pg_ctl" -D "$(dir_of "$i")" -m fast -w -t 30 stop >/dev/null 2>&1 \
      || "${PGBIN}/pg_ctl" -D "$(dir_of "$i")" -m immediate -w -t 30 stop >/dev/null 2>&1 || true
  done
}

cmd_destroy() {
  cmd_stop
  # only a directory that this script made (it holds n1/PG_VERSION) is ever removed
  if [ -f "${XG_DIR}/n1/PG_VERSION" ]; then rm -rf -- "${XG_DIR}"; else echo "refusing to remove ${XG_DIR}: not a cluster of this script" >&2; exit 2; fi
}

cmd_dsn() {
  local i
  for i in $(seq 1 "${NODES}"); do
    echo "postgres://$(id -un)@127.0.0.1:$(cport_of "$i")/postgres?sslmode=disable"
  done
}

cmd_set() {
  local i
  for i in $(seq 1 "${NODES}"); do
    run_psql "$i" "ALTER DATABASE postgres SET $1 = '$2'" >/dev/null
  done
}

cmd_status() {
  local i
  for i in $(seq 1 "${NODES}"); do
    if "${PGBIN}/pg_ctl" -D "$(dir_of "$i")" status >/dev/null 2>&1; then echo "node $i: running (port $(port_of "$i"))"; else echo "node $i: stopped"; fi
  done
}

case "${1:-}" in
  start) bench_require_go; cmd_start ;; # the owner's go-ahead (../rig/go-ahead.sh); stop, destroy, dsn, set, status and sql start nothing
  stop) cmd_stop ;;
  destroy) cmd_destroy ;;
  dsn) cmd_dsn ;;
  set) cmd_set "${2:?name}" "${3:?value}" ;;
  status) cmd_status ;;
  sql) run_psql "${2:?node}" "${3:?sql}" ;;
  *) echo "usage: cluster.sh start|stop|destroy|dsn|set NAME VALUE|status|sql N SQL" >&2; exit 2 ;;
esac
