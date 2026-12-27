#!/usr/bin/env bash
#
# kingres/bench/workloads/w01-single-key/run.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# W1, single-key reads and writes (design 8.2). Usage:
#   run.sh --connstr STR --out DIR [--mix READ/WRITE (90/10)] [--clients 4] [--seconds 10] [--rate R] [--rows 100000] [--mode prepared|simple]
#          [--distributed] [--sampling-rate F]
# --distributed (S3 and S4) distributes kv on the map group; the load then goes through COPY so that the router distributes the rows.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=../common/lib.sh
. "${here}/../common/lib.sh"
MIX="90/10"
args=()
while [ $# -gt 0 ]; do
  case "$1" in --mix) MIX="$2"; shift 2 ;; *) args+=("$1"); shift ;; esac
done
parse_common "${args[@]}"
R="${MIX%%/*}"; W="${MIX##*/}"
[ "$((R + W))" -gt 0 ] || die "--mix must be READ/WRITE with a positive sum"

psql_q "${SETUP_CONNSTR}" "DROP TABLE IF EXISTS kv" >/dev/null
psql -X -q -v ON_ERROR_STOP=1 "${SETUP_CONNSTR}" -f "${here}/schema.sql"
if [ "${DISTRIBUTED}" -eq 1 ]; then
  psql_q "${SETUP_CONNSTR}" "SELECT kingres.create_distributed_table('kv', 'id')" >/dev/null
  psql -X -q -v ON_ERROR_STOP=1 "${SETUP_CONNSTR}" -c "\\copy (SELECT g, 0, repeat('x', 100) FROM generate_series(1, ${ROWS}) g) TO STDOUT WITH (FORMAT csv)" |
    psql -X -q -v ON_ERROR_STOP=1 "${SETUP_CONNSTR}" -c "\\copy kv FROM STDIN WITH (FORMAT csv)"
else
  psql_q "${SETUP_CONNSTR}" "INSERT INTO kv SELECT g, 0, repeat('x', 100) FROM generate_series(1, ${ROWS}) g" >/dev/null
fi
loaded="$(psql_q "${SETUP_CONNSTR}" "SELECT count(*) FROM kv")"
[ "${loaded}" = "${ROWS}" ] || die "loaded ${loaded} rows, expected ${ROWS}"
psql_q "${SETUP_CONNSTR}" "ANALYZE kv" >/dev/null
psql_q "${SETUP_CONNSTR}" "CHECKPOINT" >/dev/null 2>&1 || true

scripts=(); weights=()
[ "${R}" -eq 0 ] || { scripts+=("${here}/w1_read.sql"); weights+=("${R}"); }
[ "${W}" -eq 0 ] || { scripts+=("${here}/w1_write.sql"); weights+=("${W}"); }
fargs=()
for i in "${!scripts[@]}"; do fargs+=(-f "${scripts[$i]}@${weights[$i]}"); done

mapfile -t flags < <(pgbench_flags "${OUT}/w1")
sum0="$(psql_q "${SETUP_CONNSTR}" "SELECT coalesce(sum(v), 0) FROM kv")"
cmd=(pgbench "${flags[@]}" -D "rows=${ROWS}" "${fargs[@]}" "${CONNSTR}")
printf 'COMMAND=%q ' "${cmd[@]}" >"${OUT}/run.env"; printf '\nSCRIPTS_HASH=%s\nSAMPLING=%s\nMIX=%s\n' "$(script_hash "${scripts[@]}")" "${SAMPLING}" "${MIX}" >>"${OUT}/run.env"
"${cmd[@]}" >"${OUT}/w1.pgbench.txt" 2>&1 || die "pgbench failed, see ${OUT}/w1.pgbench.txt"
: >"${OUT}/summary.tsv"
pgbench_figures "${OUT}/w1.pgbench.txt" "${OUT}/summary.tsv"
log_percentiles "${OUT}/w1" "${OUT}/summary.tsv"
# Every write script transaction must have updated exactly one row: each adds 1 to v, so the sum of v moves by the committed write transactions. The sum is
# read from the data and not from pg_stat_user_tables: on 2026-12-13 the statistics counter ran ahead of the committed count by tens of updates under 16
# clients on a synchronously replicated primary, while the sum of v matched pgbench's count exactly.
if [ "${W}" -gt 0 ]; then
  idx=1; [ "${R}" -eq 0 ] || idx=2
  tx="$(script_transactions "${OUT}/w1.pgbench.txt" "${idx}")"
  sum1="$(psql_q "${SETUP_CONNSTR}" "SELECT coalesce(sum(v), 0) FROM kv")"
  check_rows "kv updates" "${tx}" "$(( sum1 - sum0 ))" "$(( CLIENTS + $(unattributed "${OUT}/w1.pgbench.txt") ))"
fi
cat "${OUT}/summary.tsv"
