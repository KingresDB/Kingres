#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Spike P8-S: runs the checks on one private PostgreSQL install.
#   run.sh <install dir> <work dir> <port>
# The install must be a cassert build with av_spike installed. Prints one
# line per check, "PASS name" or "FAIL name: why", and exits non-zero on a FAIL.
set -u
PGHOME=$1
WORK=$2
PORT=$3
export PATH="$PGHOME/bin:$PATH"
export PGHOST="$WORK/sock" PGPORT=$PORT PGDATABASE=spike
DATA="$WORK/data"
fails=0

pass() { echo "PASS $1"; }
fail() { echo "FAIL $1: $2"; fails=$((fails + 1)); }
q() { psql -X -qAt -v ON_ERROR_STOP=1 "$@"; }

rm -rf "$WORK"
mkdir -p "$WORK/sock"
initdb -D "$DATA" -A trust >/dev/null
cat >> "$DATA/postgresql.conf" <<EOC
port = $PORT
unix_socket_directories = '$WORK/sock'
listen_addresses = ''
shared_preload_libraries = 'av_spike'
max_prepared_transactions = 10
log_min_messages = warning
logging_collector = off
max_worker_processes = 8
EOC
pg_ctl -D "$DATA" -l "$WORK/server.log" -w start >/dev/null || { echo "FAIL start"; exit 1; }
trap 'pg_ctl -D "$DATA" -m fast stop >/dev/null 2>&1' EXIT
createdb spike
q -c "CREATE EXTENSION av_spike" -c "SELECT version()" | head -1
q -c "SHOW debug_assertions"

q <<'EOS'
CREATE TABLE t (id int PRIMARY KEY, v int);
INSERT INTO t SELECT g, g FROM generate_series(1, 100000) g;
ANALYZE t;
EOS

# ---- 1a. the swap makes the statement read the candidate's state
out=$(q <<'EOS' 2>&1
BEGIN;
SELECT av_capture() \gset
\! psql -X -qAt -c "INSERT INTO t VALUES (200000, 1)" >/dev/null
SELECT count(*) FROM t;
SELECT av_swaps();
SET av_spike.swap = off;
SELECT count(*) FROM t;
COMMIT;
EOS
)
if [ "$out" = "$(printf '100000
2
100001')" ]; then pass swap-seqscan; else fail swap-seqscan "got: $out"; fi
q -c "DELETE FROM t WHERE id = 200000"

# ---- 1b. parallel query under the swapped snapshot (execParallel.c assert)
out=$(q <<'EOS' 2>&1
SET max_parallel_workers_per_gather = 2;
SET parallel_setup_cost = 0; SET parallel_tuple_cost = 0;
SET min_parallel_table_scan_size = 0; SET min_parallel_index_scan_size = 0;
SET debug_parallel_query = off;
BEGIN;
SELECT av_capture() \gset
\! psql -X -qAt -c "INSERT INTO t VALUES (200001, 1)" >/dev/null
EXPLAIN (COSTS OFF) SELECT count(*) FROM t;
SELECT count(*) FROM t;
SELECT sum(v) FROM t;
COMMIT;
EOS
)
if echo "$out" | grep -q 'Gather' && echo "$out" | grep -q '^100000$' && echo "$out" | grep -q '^5000050000$'; then
	pass swap-parallel-query
else fail swap-parallel-query "got: $out"; fi
q -c "DELETE FROM t WHERE id = 200001"

# 1b2. workers really ran under the swapped snapshot and the result is the candidate's
out=$(q <<'EOS' 2>&1
SET max_parallel_workers_per_gather = 2;
SET parallel_setup_cost = 0; SET parallel_tuple_cost = 0;
SET min_parallel_table_scan_size = 0;
BEGIN;
SELECT av_capture() \gset
\! psql -X -qAt -c "INSERT INTO t VALUES (200005, 1)" >/dev/null
EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF, SUMMARY OFF, BUFFERS OFF) SELECT count(*) FROM t;
COMMIT;
EOS
)
q -c "DELETE FROM t WHERE id = 200005"
if echo "$out" | grep -q 'Workers Launched: [1-9]' && echo "$out" | grep -q 'Seq Scan on t (actual rows=[0-9.]* loops=[1-9]' ; then pass parallel-workers-launched-under-swap; else fail parallel-workers-launched-under-swap "got: $out"; fi

# ---- 1c. EXPLAIN and EXPLAIN ANALYZE
out=$(q <<'EOS' 2>&1
BEGIN;
SELECT av_capture() \gset
\! psql -X -qAt -c "INSERT INTO t VALUES (200002, 1)" >/dev/null
EXPLAIN (COSTS OFF) SELECT count(*) FROM t;
EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF, SUMMARY OFF) SELECT count(*) FROM t WHERE id > 99990;
SELECT av_swaps() >= 2;
COMMIT;
EOS
)
if echo "$out" | grep -q 'rows=10.' && echo "$out" | grep -q '^t$' ; then pass explain-analyze; else fail explain-analyze "got: $out"; fi
q -c "DELETE FROM t WHERE id = 200002"

# ---- 1d. cursors are refused, a plain select in the same transaction is swapped
out=$(q <<'EOS' 2>&1
BEGIN;
SELECT av_capture() \gset
\! psql -X -qAt -c "INSERT INTO t VALUES (200003, 1)" >/dev/null
DECLARE c CURSOR FOR SELECT count(*) FROM t;
FETCH c;
SELECT count(*) FROM t;
COMMIT;
EOS
)
if [ "$out" = "$(printf 'DECLARE CURSOR\n100001\n100000')" ] || [ "$out" = "$(printf '100001\n100000')" ]; then pass cursor-refused; else fail cursor-refused "got: $out"; fi
q -c "DELETE FROM t WHERE id = 200003"

# ---- 1e. many statements, then commit and abort: no snapshot leak, no warning
q <<'EOS' >/dev/null 2>"$WORK/leak.err"
BEGIN;
SELECT av_capture();
DO $$ BEGIN FOR i IN 1..300 LOOP PERFORM count(*) FROM t WHERE id < 10; END LOOP; END $$;
SELECT count(*) FROM t;
SELECT count(*) FROM t;
COMMIT;
BEGIN;
SELECT av_capture();
SELECT count(*) FROM t;
ROLLBACK;
BEGIN;
SELECT av_capture();
SELECT av_capture();
SELECT 1/0;
ROLLBACK;
SELECT av_swaps() > 0;
EOS
if grep -qiE 'leak|still referenced|not owned|WARNING|TRAP|Assert' "$WORK/leak.err" "$WORK/server.log"; then
	fail no-snapshot-leak "$(grep -hiE 'leak|still referenced|not owned|WARNING|TRAP|Assert' "$WORK/leak.err" "$WORK/server.log" | head -3)"
else pass no-snapshot-leak; fi

# ---- 1f. PortalRunSelect: the swapped snapshot is the one that runs, also in a portal
# fetched in pieces by a prepared statement through the extended protocol of psql.
out=$(q <<'EOS' 2>&1
BEGIN;
SELECT av_capture() \gset
\! psql -X -qAt -c "INSERT INTO t VALUES (200004, 1)" >/dev/null
\set FETCH_COUNT 7
SELECT id FROM t WHERE id > 99995 OR id = 200004 ORDER BY id;
COMMIT;
EOS
)
# psql 18 FETCH_COUNT uses chunked rows mode of the extended protocol (one portal, run in
# pieces), not a cursor: the statement is swapped, the new row 200004 is not seen.
if [ "$(echo "$out" | wc -l)" = 5 ] && ! echo "$out" | grep -q '^200004$'; then pass portal-chunked-run-swapped; else fail portal-chunked-run-swapped "got: $out"; fi
q -c "DELETE FROM t WHERE id = 200004"

# ---- 2. helper REPEATABLE READ READ ONLY session: the report equals the snapshot's content
q <<'EOS' >/dev/null
INSERT INTO av_member VALUES ('kingres_0_1_1', 1::text::xid8);
EOS
out=$(q <<'EOS' 2>&1
BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
SELECT members FROM av_report() \gset r1_
\! psql -X -qAt -c "INSERT INTO av_member VALUES ('kingres_0_2_2', 2::text::xid8)" >/dev/null
SELECT :'r1_members' = members AS same, (SELECT count(*) FROM av_member) AS direct FROM av_report();
COMMIT;
EOS
)
if [ "$out" = "t|1" ]; then pass helper-report-equals-snapshot; else fail helper-report-equals-snapshot "got: $out"; fi

# local group: SPI read-only under the pushed candidate equals the candidate's content
out=$(q <<'EOS' 2>&1
BEGIN;
SELECT av_capture() \gset
\! psql -X -qAt -c "INSERT INTO av_member VALUES ('kingres_0_3_3', 3::text::xid8)" >/dev/null
SELECT av_local_query('SELECT count(*)::text FROM av_member');
SELECT count(*) FROM av_member;
COMMIT;
EOS
)
first=$(echo "$out" | sed -n 1p)
if [ "$first" = "2" ]; then pass local-spi-under-candidate; else fail local-spi-under-candidate "got: $out"; fi

# ---- 2b. pending: a prepared transaction is in xip, mapped by gid with no row; after its
# commit an older snapshot still lists it in xip and the latest lookup finds its row.
q <<'EOS' >/dev/null
BEGIN;
INSERT INTO av_member VALUES ('kingres_0_9_900', pg_current_xact_id());
PREPARE TRANSACTION 'kingres_0_9_900_t1';
EOS
px=$(q -c "SELECT transaction::text FROM pg_prepared_xacts WHERE gid = 'kingres_0_9_900_t1'")
out=$(q -v px="$px" <<'EOS' 2>&1
BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
SELECT prepared FROM av_report() \gset p_
\! psql -X -qAt -c "COMMIT PREPARED 'kingres_0_9_900_t1'" >/dev/null
SELECT :'p_prepared' AS before_commit,
       (SELECT prepared FROM av_report()) AS after_commit,
       (SELECT members LIKE '%kingres_0_9_900%' FROM av_report()) AS row_visible_in_old_snapshot,
       av_latest_lookup(:'px'::xid8) AS latest_lookup;
COMMIT;
EOS
)
# before commit the prepared transaction is listed; after its commit the prepared list is empty
# (so the gap lookup by xid is needed); the old snapshot does not see the row
if echo "$out" | grep -q '^kingres_0_9_900||f|kingres_0_9_900$'; then pass pending-prepared-and-gap-lookup; else fail pending-prepared-and-gap-lookup "got: $out"; fi

# ---- 2c. FINDING: a prepared transaction can be invisible and NOT in xip (xid >= snapshot xmax)
q -c "TRUNCATE av_member"
q <<'EOS' >/dev/null
BEGIN;
INSERT INTO av_member VALUES ('kingres_0_9_950', pg_current_xact_id());
PREPARE TRANSACTION 'kingres_0_9_950_t1';
EOS
out=$(q <<'EOS' 2>&1
BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
SELECT cardinality(xip) AS in_xip, prepared FROM av_report();
COMMIT;
EOS
)
q -c "COMMIT PREPARED 'kingres_0_9_950_t1'" >/dev/null
# xip is empty while the prepared transaction is invisible: a pending rule that reads xip would
# miss it; the invisibility test (pg_visible_in_snapshot) finds it
if [ "$out" = "0|kingres_0_9_950" ]; then pass prepared-not-in-xip-but-invisible; else fail prepared-not-in-xip-but-invisible "got: $out"; fi

echo "--- server log warnings:"
grep -ciE 'WARNING|TRAP|Assert|leak' "$WORK/server.log" || true
echo "fails=$fails"
exit $fails
