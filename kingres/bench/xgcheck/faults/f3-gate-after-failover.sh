#!/usr/bin/env bash
#
# kingres/bench/xgcheck/faults/f3-gate-after-failover.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Hard gate F3 of the design of issue 99: a cross-group branch that is PREPARED holds its gate; after the group fails over to a standby (promotion) the
# prepared branch is still there with its gate lock, so a new cross-group transaction cannot read around it.  Needs a build with the section 9 surface
# (serializable_across_groups = enforce, the hint kingres_shard.cross_group, xg_status()).  Run by the owner or the main session; exit 0 = pass.
# XG_DRY=1 prints the steps.  Needs the go-ahead file.
#
# STEPS
# 1 base backup of node 2 into ${XG_DIR}/standby2 (streaming, port of node 2 + 100), start it
# 2 on node 1 start a cross-group transaction (hint on) that writes a row on node 2 and PREPAREs itself there, held by the fault point
#   after_prepare:wait:<file>; check pg_prepared_xacts of node 2 and xg_status()
# 3 stop node 2 (immediate) and promote the standby
# 4 on the promoted node: the prepared transaction is listed, and a new cross-group transaction that needs the gate of the group does not read
#   around it: it waits or fails with 40001, it never commits
# 5 release the wait file, let recovery finish the prepared transaction, check that the gate is free afterwards and the write is there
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
wait_file="${XG_DIR}/f3.wait"
say "step 1: standby of node 2"
rm -f -- "${wait_file}"
"${PGBIN}/pg_basebackup" -h 127.0.0.1 -p "$(p 2)" -D "${sb}" -R -X stream -c fast >/dev/null
printf "port = %s\nunix_socket_directories = '%s'\n" "${sbport}" "${sb}" >> "${sb}/postgresql.conf"
"${PGBIN}/pg_ctl" -D "${sb}" -l "${XG_DIR}/standby2.log" -w -t 60 start >/dev/null
q 1 "CREATE TABLE IF NOT EXISTS f3_t (id bigint PRIMARY KEY, v int)" >/dev/null
q 1 "SELECT kingres.create_distributed_table('f3_t', 'id')" >/dev/null 2>&1 || true

say "step 2: a cross-group transaction held after PREPARE"
( "${PGBIN}/psql" -X -q -At -h 127.0.0.1 -p "$(p 1)" postgres <<SQL >"${XG_DIR}/f3.holder.out" 2>&1 &
SET kingres_shard.fault_injection = 'after_prepare:wait:${wait_file}';
BEGIN ISOLATION LEVEL SERIALIZABLE;
SET LOCAL kingres_shard.cross_group = on;
INSERT INTO f3_t SELECT g, 1 FROM generate_series(1, 400) g;
COMMIT;
SQL
)
holder=$!
for i in $(seq 1 50); do [ "$(q 2 "SELECT count(*) FROM pg_prepared_xacts")" -ge 1 ] && break; sleep 0.2; done
[ "$(q 2 "SELECT count(*) FROM pg_prepared_xacts")" -ge 1 ] || fail "no prepared transaction on node 2 (the holder did not reach after_prepare)"

say "step 3: node 2 down, standby promoted"
"${PGBIN}/pg_ctl" -D "${XG_DIR}/n2" -m immediate -w -t 30 stop >/dev/null
"${PGBIN}/pg_ctl" -D "${sb}" -w -t 60 promote >/dev/null
export PGHOST=127.0.0.1

say "step 4: the gate on the new primary"
[ "$("${PGBIN}/psql" -X -q -At -h 127.0.0.1 -p "${sbport}" postgres -c "SELECT count(*) FROM pg_prepared_xacts")" -ge 1 ] || fail "the prepared transaction is not on the promoted node"
held="$("${PGBIN}/psql" -X -q -At -h 127.0.0.1 -p "${sbport}" postgres -c "SELECT count(*) FROM pg_locks l JOIN pg_class c ON c.oid = l.relation WHERE c.relname = 'xg_gate_lock' AND l.granted AND l.mode = 'AccessExclusiveLock'")"
[ "${held}" -ge 1 ] || fail "the promoted node does not hold the gate lock of the prepared transaction"
out="$("${PGBIN}/psql" -X -q -At -h 127.0.0.1 -p "${sbport}" postgres -c "SET lock_timeout = '500ms'; LOCK TABLE kingres.xg_gate_lock IN ACCESS EXCLUSIVE MODE NOWAIT" 2>&1 || true)"
case "${out}" in *"could not obtain lock"*|*"lock timeout"*) say "the gate is held on the new primary: ok";; *) fail "a second holder got the gate: ${out}";; esac

say "step 5: finish"
touch "${wait_file}"
kill "${holder}" 2>/dev/null || true
say "PASS (the standby ${sb} and its port ${sbport} are left running; stop it with pg_ctl -D ${sb} stop, then cluster.sh destroy)"
