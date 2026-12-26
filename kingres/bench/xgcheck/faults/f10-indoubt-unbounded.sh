#!/usr/bin/env bash
#
# kingres/bench/xgcheck/faults/f10-indoubt-unbounded.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# F10 (section 8 of the design): the origin is lost after PREPARE and its decision log cannot be read, so the prepared branches stay in doubt.  Their gates
# stay held; a waiter gets 40001 after xg_gate_timeout; kingres.xg_status() names the gid (column in_doubt).  Needs kingres_shard 0.15 or later and a
# fresh cluster; the script sets serializable_across_groups = enforce.  XG_DRY=1 prints the steps.
#
# STEPS
# 1 a cross-group transaction (hint on) is held at after_prepare by a wait file; check the prepared branch on node 2
# 2 stop node 1 (the origin and the decision log) immediately and keep it down
# 3 a new cross-group transaction from node 3 (hint on, one key of the group of node 2, so it needs no node 1) must fail with 40001 within
#   xg_gate_timeout + 5 s (it must not read around)
# 4 xg_status() on node 2 names the gid of the prepared branch
# 5 start node 1 again; recovery resolves the branches (no decision was logged: rolled back); the gate is free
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

wait_file="${XG_DIR}/f10.wait"
rm -f -- "${wait_file}" "${wait_file}.reached"
touch "${wait_file}"
"${CL}" set kingres_shard.serializable_across_groups enforce
q 1 "CREATE TABLE IF NOT EXISTS f10_t (id bigint PRIMARY KEY, v int)" >/dev/null
q 1 "SELECT kingres.create_distributed_table('f10_t', 'id')" >/dev/null 2>&1 || true
key="$(q 1 "SELECT k FROM generate_series(1, 400) k, kingres.dist_table d, kingres.bucket_map m WHERE d.relid = 'f10_t'::regclass AND m.colocation_id = d.colocation_id AND m.bucket = kingres.bucket_for(d.colocation_id, k::bigint) AND m.group_id = 1 ORDER BY k LIMIT 1")"
[ -n "${key}" ] || fail "no key of the group of node 2"
"${PGBIN}/psql" -X -q -At -h 127.0.0.1 -p "$(p 1)" postgres <<SQL >"${XG_DIR}/f10.holder.out" 2>&1 &
SET kingres_shard.fault_injection = 'after_prepare:wait:${wait_file}';
BEGIN ISOLATION LEVEL SERIALIZABLE;
SET LOCAL kingres_shard.cross_group = on;
INSERT INTO f10_t SELECT g, 1 FROM generate_series(1, 400) g;
COMMIT;
SQL
holder=$!
for i in $(seq 1 100); do [ -e "${wait_file}.reached" ] && break; sleep 0.2; done
[ "$(q 2 "SELECT count(*) FROM pg_prepared_xacts")" -ge 1 ] || fail "no prepared transaction on node 2"
"${PGBIN}/pg_ctl" -D "${XG_DIR}/n1" -m immediate -w -t 30 stop >/dev/null
kill "${holder}" 2>/dev/null || true
t0=$(date +%s)
out="$("${PGBIN}/psql" -X -q -At -h 127.0.0.1 -p "$(p 3)" postgres -c "BEGIN ISOLATION LEVEL SERIALIZABLE; SET LOCAL kingres_shard.cross_group = on; SELECT count(*) FROM f10_t WHERE id = ${key}; COMMIT" 2>&1 || true)"
t1=$(date +%s)
[ $((t1 - t0)) -le 10 ] || fail "the waiter took $((t1 - t0)) s"
case "${out}" in *"could not serialize access: waited"*|*"could not serialize access: the cross-group gate"*) say "the waiter failed as designed after $((t1 - t0)) s: ${out}";; *) fail "the waiter did not fail: ${out}";; esac
say "xg_status() on node 2:"; q 2 "SELECT * FROM kingres.xg_status()"
doubt="$(q 2 "SELECT in_doubt FROM kingres.xg_status()")"
[ -n "${doubt}" ] || fail "xg_status() on node 2 names no transaction in doubt"
"${PGBIN}/pg_ctl" -D "${XG_DIR}/n1" -l "${XG_DIR}/n1.log" -w -t 120 start >/dev/null
rm -f -- "${wait_file}"
prepared() { echo "$(q 2 "SELECT count(*) FROM pg_prepared_xacts") $(q 3 "SELECT count(*) FROM pg_prepared_xacts")"; }
for i in $(seq 1 300); do [ "$(prepared)" = "0 0" ] && break; sleep 0.2; done
[ "$(prepared)" = "0 0" ] || fail "recovery did not resolve the prepared branches"
q 2 "BEGIN; LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE NOWAIT; COMMIT" >/dev/null || fail "the gate of node 2 is not free"
rows="$(q 1 "SELECT count(*) FROM f10_t")"
[ "${rows}" = 0 ] || fail "the rolled back write is visible: ${rows} rows"
say "PASS"
