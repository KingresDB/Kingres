#!/usr/bin/env bash
#
# kingres/bench/workloads/w06-bulk-load/run.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# W6, bulk load of the kv shape (design 8.2). Usage:
#   run.sh --connstr STR --out DIR [--rows 100000] [--streams 4] [--seconds 10] [--clients 4] [--multirow-tx N] [--distributed]
# --multirow-tx N stops the multi-row phase after N transactions of 1000 rows (N a multiple of --clients) instead of after --seconds: the rows loaded no longer
# depend on the speed of the machine, so a run of the Tier 0 size (design 5.3 rule 5) fits the budget file system.
# Four loads, each timed: COPY in one stream, COPY in N streams, multi-row INSERT by pgbench, INSERT ... SELECT on the server. The CSV parts are
# written before the clock starts and are not part of the time. The rows loaded are counted; a count that differs from the rows sent stops the run.
# The WAL bytes written are read from pg_stat_wal of the instance the string names (P1); a cluster's other instances are read by the driver.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=../common/lib.sh
. "${here}/../common/lib.sh"
STREAMS=4
MULTIROW_TX=0   # total transactions of the multi-row phase; 0 keeps it bound by time (--seconds), as the measurement of a rate needs
args=()
while [ $# -gt 0 ]; do
  case "$1" in --streams) STREAMS="$2"; shift 2 ;; --multirow-tx) MULTIROW_TX="$2"; shift 2 ;; *) args+=("$1"); shift ;; esac
done
parse_common "${args[@]}"
[ "${STREAMS}" -ge 1 ] || die "--streams must be positive"
per=$(( ROWS / STREAMS ))
ROWS=$(( per * STREAMS ))

now_ms() { date +%s%3N; }
# the WAL an instance generates is counted by that instance: on a system of several primaries (S4) the counters of every primary are summed (one connection string per
# line in KINGRES_BENCH_WAL_CONNSTRS), and the standbys are not read (they generate almost none, design 10.2)
wal_bytes() {
  local s t=0 v
  while read -r s; do [ -n "${s}" ] || continue; v="$(psql_q "${s}" "SELECT wal_bytes::bigint FROM pg_stat_wal")"; t=$((t + v)); done <<<"${KINGRES_BENCH_WAL_CONNSTRS:-${SETUP_CONNSTR}}"
  echo "${t}"
}
fresh_table() {
  psql_q "${SETUP_CONNSTR}" "DROP TABLE IF EXISTS $1" >/dev/null
  psql_q "${SETUP_CONNSTR}" "CREATE TABLE $1 (id bigint PRIMARY KEY, v bigint NOT NULL, pad text NOT NULL)" >/dev/null
  if [ "${DISTRIBUTED}" -eq 1 ]; then psql_q "${SETUP_CONNSTR}" "SELECT kingres.create_distributed_table('$1', 'id')" >/dev/null; fi
}
figure() { printf '%s\t%s\t%s\n' "$1" "$2" "$3" | tee -a "${OUT}/summary.tsv"; }
# measure NAME TABLE COMMAND...: runs the command, checks the rows, prints rows per second and WAL bytes per row.
measure() {
  local name="$1" table="$2" want="$3"
  shift 3
  local w0 w1 t0 t1 got
  w0="$(wal_bytes)"; t0="$(now_ms)"
  "$@"
  t1="$(now_ms)"; w1="$(wal_bytes)"
  got="$(psql_q "${SETUP_CONNSTR}" "SELECT count(*) FROM ${table}")"
  [ "${got}" = "${want}" ] || die "${name}: ${got} rows loaded, ${want} sent"
  local ms=$(( t1 - t0 )); [ "${ms}" -ge 1 ] || ms=1
  figure "${name}_rows_per_s" "$(( want * 1000 / ms ))" rows/s
  figure "${name}_elapsed" "${ms}" ms
  figure "${name}_wal_bytes_per_row" "$(( (w1 - w0) / want ))" B/row
}

: >"${OUT}/summary.tsv"
parts="${OUT}/parts"; mkdir -p "${parts}"
for i in $(seq 1 "${STREAMS}"); do
  psql -X -At "${SETUP_CONNSTR}" -c "SELECT g, 0, repeat('x', 100) FROM generate_series($(( (i - 1) * per + 1 )), $(( i * per ))) g" | tr '|' ',' >"${parts}/part-${i}.csv"
done

fresh_table kv_one
one() { cat "${parts}"/part-*.csv | psql -X -q -v ON_ERROR_STOP=1 "${CONNSTR}" -c "\\copy kv_one FROM STDIN WITH (FORMAT csv)"; }
measure copy_1_stream kv_one "${ROWS}" one

fresh_table kv_n
many() {
  local pids=() i
  for i in $(seq 1 "${STREAMS}"); do
    psql -X -q -v ON_ERROR_STOP=1 "${CONNSTR}" -c "\\copy kv_n FROM '${parts}/part-${i}.csv' WITH (FORMAT csv)" &
    pids+=($!)
  done
  for p in "${pids[@]}"; do wait "${p}"; done
}
measure copy_n_streams kv_n "${ROWS}" many

fresh_table kv2
w0="$(wal_bytes)"
mapfile -t flags < <(pgbench_flags "${OUT}/w6")
t0="$(now_ms)"
if [ "${MULTIROW_TX}" -gt 0 ]; then
  [ $(( MULTIROW_TX % CLIENTS )) -eq 0 ] || die "--multirow-tx ${MULTIROW_TX} is not a multiple of --clients ${CLIENTS}"
  swapped=()
  skip=0
  for f in "${flags[@]}"; do
    if [ "${skip}" -eq 1 ]; then skip=0; swapped+=("$(( MULTIROW_TX / CLIENTS ))"); continue; fi
    case "${f}" in
      -T) swapped+=("-t"); skip=1; continue ;;
      -T[0-9]*) swapped+=("-t" "$(( MULTIROW_TX / CLIENTS ))"); continue ;;
      --time=*) swapped+=("--transactions=$(( MULTIROW_TX / CLIENTS ))"); continue ;;
    esac
    swapped+=("${f}")
  done
  flags=("${swapped[@]}")
fi
cmd=(pgbench "${flags[@]}" -D n=0 -f "${here}/w6_multirow.sql" "${CONNSTR}")
printf 'COMMAND=%q ' "${cmd[@]}" >"${OUT}/run.env"; printf '\nSCRIPTS_HASH=%s\nSAMPLING=%s\n' "$(script_hash "${here}/w6_multirow.sql")" "${SAMPLING}" >>"${OUT}/run.env"
"${cmd[@]}" >"${OUT}/w6.pgbench.txt" 2>&1 || die "pgbench failed, see ${OUT}/w6.pgbench.txt"
w1="$(wal_bytes)"
t1="$(now_ms)"
tx="$(script_transactions "${OUT}/w6.pgbench.txt" 1)"
got="$(psql_q "${SETUP_CONNSTR}" "SELECT count(*) FROM kv2")"
[ "${got}" = "$(( tx * 1000 ))" ] || die "multi-row: ${got} rows after ${tx} transactions of 1000"
if [ "${MULTIROW_TX}" -gt 0 ]; then ms=$(( t1 - t0 )); [ "${ms}" -ge 1 ] || ms=1; figure multirow_rows_per_s "$(( got * 1000 / ms ))" rows/s; else figure multirow_rows_per_s "$(( got / SECONDS_RUN ))" rows/s; fi
figure multirow_wal_bytes_per_row "$(( (w1 - w0) / got ))" B/row

fresh_table kv_sel
sel() { psql_q "${SETUP_CONNSTR}" "INSERT INTO kv_sel SELECT g, 0, repeat('x', 100) FROM generate_series(1, ${ROWS}) g" >/dev/null; }
measure insert_select kv_sel "${ROWS}" sel
rm -rf -- "${parts:?}"
