#!/usr/bin/env bash
#
# kingres/bench/workloads/w02a-routed-tpcb/run.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# W2a, the routed tpcb-like workload (design 8.2). Usage:
#   run.sh --connstr STR --out DIR [--scale 1] [--clients 4] [--seconds 10] [--rate R] [--mode prepared|simple] [--distributed] [--sampling-rate F]
# The tables are made by `pgbench -i -I dt` and loaded by `pgbench -i -I g`. With --distributed (S3 and S4) the keys become (bid, ...) and the four
# tables are distributed by bid and colocated. The load through the router is [Needs verification] on the first S4 run (design 8.2); the fallback is
# the loader of W6.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=../common/lib.sh
. "${here}/../common/lib.sh"
parse_common "$@"

pgbench -i -I dt -q "${SETUP_CONNSTR}" >/dev/null 2>&1 || die "pgbench -i -I dt failed"
if [ "${DISTRIBUTED}" -eq 1 ]; then
  psql -X -q -v ON_ERROR_STOP=1 "${SETUP_CONNSTR}" <<'SQL'
ALTER TABLE pgbench_accounts ADD PRIMARY KEY (bid, aid);
ALTER TABLE pgbench_tellers ADD PRIMARY KEY (bid, tid);
ALTER TABLE pgbench_branches ADD PRIMARY KEY (bid);
SELECT kingres.create_distributed_table('pgbench_branches', 'bid');
SELECT kingres.create_distributed_table('pgbench_accounts', 'bid', colocate_with => 'pgbench_branches');
SELECT kingres.create_distributed_table('pgbench_tellers', 'bid', colocate_with => 'pgbench_branches');
SELECT kingres.create_distributed_table('pgbench_history', 'bid', colocate_with => 'pgbench_branches');
SQL
else
  psql -X -q -v ON_ERROR_STOP=1 "${SETUP_CONNSTR}" <<'SQL'
ALTER TABLE pgbench_accounts ADD PRIMARY KEY (bid, aid);
ALTER TABLE pgbench_tellers ADD PRIMARY KEY (bid, tid);
ALTER TABLE pgbench_branches ADD PRIMARY KEY (bid);
SQL
fi
pgbench -i -I g -s "${SCALE}" -q "${SETUP_CONNSTR}" >/dev/null 2>&1 || die "pgbench -i -I g failed"
accounts="$(psql_q "${SETUP_CONNSTR}" "SELECT count(*) FROM pgbench_accounts")"
[ "${accounts}" = "$(( SCALE * 100000 ))" ] || die "loaded ${accounts} accounts, expected $(( SCALE * 100000 ))"
psql_q "${SETUP_CONNSTR}" "ANALYZE" >/dev/null
psql_q "${SETUP_CONNSTR}" "CHECKPOINT" >/dev/null 2>&1 || true

mapfile -t flags < <(pgbench_flags "${OUT}/w2a")
# The check reads the data and not pg_stat_user_tables (see w01-single-key/run.sh). One transaction adds delta to one account, one teller and one branch
# and writes one history row, so after the run the three balance sums and the history sum have moved by the same amount, and the history rows by the count.
sums() { psql_q "${SETUP_CONNSTR}" "SELECT (SELECT coalesce(sum(abalance),0) FROM pgbench_accounts), (SELECT coalesce(sum(tbalance),0) FROM pgbench_tellers), (SELECT coalesce(sum(bbalance),0) FROM pgbench_branches), (SELECT coalesce(sum(delta),0) FROM pgbench_history), (SELECT count(*) FROM pgbench_history)"; }
before="$(sums)"
cmd=(pgbench "${flags[@]}" -s "${SCALE}" -f "${here}/w2a_routed.sql" "${CONNSTR}")
printf 'COMMAND=%q ' "${cmd[@]}" >"${OUT}/run.env"; printf '\nSCRIPTS_HASH=%s\nSAMPLING=%s\n' "$(script_hash "${here}/w2a_routed.sql")" "${SAMPLING}" >>"${OUT}/run.env"
"${cmd[@]}" >"${OUT}/w2a.pgbench.txt" 2>&1 || die "pgbench failed, see ${OUT}/w2a.pgbench.txt"
: >"${OUT}/summary.tsv"
pgbench_figures "${OUT}/w2a.pgbench.txt" "${OUT}/summary.tsv"
log_percentiles "${OUT}/w2a" "${OUT}/summary.tsv"
# Every transaction must have touched one account, one teller, one branch and added one history row (the teller of the first draft matched nothing).
tx="$(script_transactions "${OUT}/w2a.pgbench.txt" 1)"
after="$(sums)"
IFS='|' read -r a0 t0 b0 h0 n0 <<<"${before}"
IFS='|' read -r a1 t1 b1 h1 n1 <<<"${after}"
if [ "$(( a1 - a0 ))" != "$(( t1 - t0 ))" ] || [ "$(( a1 - a0 ))" != "$(( b1 - b0 ))" ] || [ "$(( a1 - a0 ))" != "$(( h1 - h0 ))" ]; then
  echo "ROWS-AFFECTED MISMATCH: the sums moved by accounts $(( a1 - a0 )), tellers $(( t1 - t0 )), branches $(( b1 - b0 )), history $(( h1 - h0 )): a statement matched no row; the workload is invalid on this system" >&2
  exit 1
fi
check_rows "pgbench_history rows" "${tx}" "$(( n1 - n0 ))" "${CLIENTS}" || exit 1
cat "${OUT}/summary.tsv"
