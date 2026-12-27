#!/usr/bin/env bash
#
# kingres/bench/workloads/w03-remote-share/run.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# W3, transactions that write in several groups (design 8.2). Usage:
#   run.sh --connstr STR --out DIR [--scale 12] [--clients 8] [--seconds 60] [--remote-pct 5] [--distributed] [--setup-connstr STR]
# The tables of W2a (the same loader), a table bid_pick(bid, grp) that lists the branches with their group (from kingres.buckets on S3 and S4, bid mod 3 on
# S1 and S2), and the script w3_remote.sql with --remote-pct percent of the transactions updating an account of a branch of another group. The scale must be
# at least 3 so that every group holds a branch. After the run the prepared transactions must be none (the window of two-phase commit, design 8.2).
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=../common/lib.sh
. "${here}/../common/lib.sh"
P=5
args=()
while [ $# -gt 0 ]; do
  case "$1" in --remote-pct) P="$2"; shift 2 ;; *) args+=("$1"); shift ;; esac
done
parse_common "${args[@]}"
[ "${SCALE}" -ge 3 ] || die "--scale must be at least 3"
case "${P}" in '' | *[!0-9]*) die "--remote-pct is a whole number" ;; esac
[ "${P}" -le 100 ] || die "--remote-pct is at most 100"

pgbench -i -I dt -q "${SETUP_CONNSTR}" >/dev/null 2>&1 || die "pgbench -i -I dt failed"
ddl="ALTER TABLE pgbench_accounts ADD PRIMARY KEY (bid, aid); ALTER TABLE pgbench_tellers ADD PRIMARY KEY (bid, tid); ALTER TABLE pgbench_branches ADD PRIMARY KEY (bid);"
if [ "${DISTRIBUTED}" -eq 1 ]; then
  ddl="${ddl} SELECT kingres.create_distributed_table('pgbench_branches', 'bid');
SELECT kingres.create_distributed_table('pgbench_accounts', 'bid', colocate_with => 'pgbench_branches');
SELECT kingres.create_distributed_table('pgbench_tellers', 'bid', colocate_with => 'pgbench_branches');
SELECT kingres.create_distributed_table('pgbench_history', 'bid', colocate_with => 'pgbench_branches');"
fi
psql -X -q -v ON_ERROR_STOP=1 "${SETUP_CONNSTR}" -c "${ddl}" >/dev/null
pgbench -i -I g -s "${SCALE}" -q "${SETUP_CONNSTR}" >/dev/null 2>&1 || die "pgbench -i -I g failed"
psql_q "${SETUP_CONNSTR}" "DROP TABLE IF EXISTS bid_pick" >/dev/null
psql_q "${SETUP_CONNSTR}" "CREATE TABLE bid_pick (bid int PRIMARY KEY, grp int NOT NULL)" >/dev/null
if [ "${DISTRIBUTED}" -eq 1 ]; then
  psql_q "${SETUP_CONNSTR}" "SELECT kingres.create_reference_table('bid_pick')" >/dev/null
  # the group of a branch: the group that owns the bucket of its key (kingres.bucket_for and kingres.buckets, README "Views")
  # a statement that writes a reference table and reads a distributed one is not supported (found 2026-12-13), so the placement is read first and written as literal rows
  rows="$(psql_q "${SETUP_CONNSTR}" "SELECT string_agg('(' || b.bid || ',' || (SELECT k.group_id FROM kingres.buckets k WHERE k.table_name = 'pgbench_branches'::regclass AND k.bucket = kingres.bucket_for('pgbench_branches'::regclass, b.bid)) || ')', ',') FROM pgbench_branches b")"
  psql_q "${SETUP_CONNSTR}" "INSERT INTO bid_pick VALUES ${rows}" >/dev/null
else
  psql_q "${SETUP_CONNSTR}" "INSERT INTO bid_pick SELECT bid, bid % 3 FROM pgbench_branches" >/dev/null
fi
groups="$(psql_q "${SETUP_CONNSTR}" "SELECT count(DISTINCT grp) FROM bid_pick")"
[ "${groups}" -ge 2 ] || [ "${P}" = 0 ] || die "bid_pick holds ${groups} group(s): the branches are not spread, the remote share would be empty"
[ "$(psql_q "${SETUP_CONNSTR}" "SELECT count(*) FROM bid_pick WHERE grp IS NULL")" = 0 ] || die "bid_pick holds branches without a group"
psql_q "${SETUP_CONNSTR}" "ANALYZE" >/dev/null
psql_q "${SETUP_CONNSTR}" "CHECKPOINT" >/dev/null 2>&1 || true

mapfile -t flags < <(pgbench_flags "${OUT}/w3")
sums() { psql_q "${SETUP_CONNSTR}" "SELECT (SELECT coalesce(sum(abalance),0) FROM pgbench_accounts), (SELECT coalesce(sum(tbalance),0) FROM pgbench_tellers), (SELECT coalesce(sum(bbalance),0) FROM pgbench_branches), (SELECT coalesce(sum(delta),0) FROM pgbench_history), (SELECT count(*) FROM pgbench_history)"; }
before="$(sums)"
cmd=(pgbench "${flags[@]}" -s "${SCALE}" -D "p=${P}" -f "${here}/w3_remote.sql" "${CONNSTR}")
printf 'COMMAND=%q ' "${cmd[@]}" >"${OUT}/run.env"; printf '\nSCRIPTS_HASH=%s\nREMOTE_PCT=%s\nSAMPLING=%s\n' "$(script_hash "${here}/w3_remote.sql")" "${P}" "${SAMPLING}" >>"${OUT}/run.env"
"${cmd[@]}" >"${OUT}/w3.pgbench.txt" 2>&1 || die "pgbench failed, see ${OUT}/w3.pgbench.txt"
: >"${OUT}/summary.tsv"
pgbench_figures "${OUT}/w3.pgbench.txt" "${OUT}/summary.tsv"
log_percentiles "${OUT}/w3" "${OUT}/summary.tsv"
tx="$(script_transactions "${OUT}/w3.pgbench.txt" 1)"
after="$(sums)"
IFS='|' read -r a0 t0 b0 h0 n0 <<<"${before}"
IFS='|' read -r a1 t1 b1 h1 n1 <<<"${after}"
if [ "$(( a1 - a0 ))" != "$(( t1 - t0 ))" ] || [ "$(( a1 - a0 ))" != "$(( b1 - b0 ))" ] || [ "$(( a1 - a0 ))" != "$(( h1 - h0 ))" ]; then
  echo "ROWS-AFFECTED MISMATCH: the sums moved by accounts $(( a1 - a0 )), tellers $(( t1 - t0 )), branches $(( b1 - b0 )), history $(( h1 - h0 ))" >&2
  exit 1
fi
check_rows "pgbench_history rows" "${tx}" "$(( n1 - n0 ))" "${CLIENTS}" || exit 1
if [ "${DISTRIBUTED}" -eq 1 ]; then
  # the window of two-phase commit: nothing may stay prepared once the clients are gone
  left=0
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    left="$(psql_q "${SETUP_CONNSTR}" "SELECT count(*) FROM pg_prepared_xacts")"
    [ "${left}" = 0 ] && break
    sleep 1
  done
  printf 'prepared_after_run\t%s\tcount\n' "${left}" >>"${OUT}/summary.tsv"
  [ "${left}" = 0 ] || echo "WARNING: ${left} prepared transaction(s) on the set-up node 10 s after the run" >&2
fi
cat "${OUT}/summary.tsv"
