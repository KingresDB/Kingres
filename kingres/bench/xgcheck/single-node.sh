#!/usr/bin/env bash
#
# kingres/bench/xgcheck/single-node.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# T2 of the test plan of issue 99: the SSI of one plain PostgreSQL server (no extension) under the same workloads, with low max_pred_locks_* settings
# and few connections so that the predicate-lock structures fill up (granularity promotion, summarisation of committed transactions). The assumption A1
# of the design (the node-local SSI aborts every dangerous structure whose T_out committed first) must hold there too: the verdict must be clean.
#
#   single-node.sh SEED [kingres-xgcheck run flags...]
#
# Environment: XG_PG (a PostgreSQL installation; the extension is not needed), XG_WORK (a directory for the run), XG_BIN (the kingres-xgcheck binary),
# XG_PORT (default 56800), XG_LOW (extra postgresql.conf lines; default: the low limits below).  The caller claims a heavy slot.
# shellcheck disable=SC2317

set -uo pipefail
# shellcheck source=../rig/go-ahead.sh
. "$(dirname "${BASH_SOURCE[0]}")/../rig/go-ahead.sh"
bench_require_go # the owner's go-ahead: this starts a server and a load
set +e # go-ahead.sh turns it on; this script handles its own exit codes
seed="${1:?seed}"
shift
: "${XG_PG:?}" "${XG_WORK:?}" "${XG_BIN:?}"
port="${XG_PORT:-56800}"
dir="${XG_WORK}/single-${seed}"
mkdir -p "${XG_WORK}"
[ ! -e "${dir}" ] || { echo "single-node: ${dir} exists" >&2; exit 2; }
cleanup() { "${XG_PG}/bin/pg_ctl" -D "${dir}/data" -m immediate -w -t 30 stop >/dev/null 2>&1 || true; [ -f "${dir}/data/PG_VERSION" ] && rm -rf -- "${dir}"; }
trap cleanup EXIT
"${XG_PG}/bin/initdb" -D "${dir}/data" -A trust --no-sync >"${dir}.initdb.log" 2>&1 || { cat "${dir}.initdb.log" >&2; exit 2; }
cat >>"${dir}/data/postgresql.conf" <<CONF
listen_addresses = '127.0.0.1'
port = ${port}
unix_socket_directories = '${dir}/data'
max_connections = 24
fsync = off
${XG_LOW:-max_pred_locks_per_transaction = 10
max_pred_locks_per_relation = 2
max_pred_locks_per_page = 1}
CONF
"${XG_PG}/bin/pg_ctl" -D "${dir}/data" -l "${dir}.log" -w -t 60 start >/dev/null || exit 2
dsn="postgres://$(id -un)@127.0.0.1:${port}/postgres?sslmode=disable"
"${XG_BIN}" run -plain -dsn "${dsn}" -seed "${seed}" -expect clean -workers 16 -long-holders 3 -pair-workers 1 \
  -history "${XG_WORK}/single-${seed}.history.json" -report "${XG_WORK}/single-${seed}.report.txt" "$@"
rc=$?
echo "single-node: seed ${seed} exit ${rc}; server log lines about predicate locks: $(grep -ci 'predicate\|serializ' "${dir}.log" 2>/dev/null || echo 0)"
exit "${rc}"
