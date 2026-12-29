#!/usr/bin/env bash
#
# kingres/bench/workloads/w05-analytics/run.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# W5, analytics over all groups (design 8.2). Usage:
#   run.sh --connstr STR --out DIR [--rows 600000] [--clients 4] [--seconds 60] [--distributed] [--setup-connstr STR] [--reps 5]
# Two tables, lineitem (--rows rows) and orders (a quarter of that), distributed by the order key and colocated (S3, S4), made by arithmetic on
# generate_series (no random numbers, so every system holds the same rows and the digests of the answers can be compared, H8). Eight statements
# (w5_q1.sql to w5_q8.sql): each runs once unrecorded, then --reps times alone on one client, and the elapsed time (median, minimum, maximum) and
# the digest of the answer are written. With --distributed each statement runs a second time with kingres_shard.enable_pushdown = off (the complete scan,
# ADR 0022), and the digest of the two answers must be equal. Then --clients streams run the eight statements in turn for --seconds and the
# statements finished per second are written.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=../common/lib.sh
. "${here}/../common/lib.sh"
REPS=5
args=()
while [ $# -gt 0 ]; do
  case "$1" in --reps) REPS="$2"; shift 2 ;; *) args+=("$1"); shift ;; esac
done
parse_common "${args[@]}"
[ "${REPS}" -ge 1 ] || die "--reps must be positive"
[ "${ROWS}" -ne 100000 ] || ROWS=600000 # the default of the shared parser is the W6 size; W5 defaults to 600000
orders=$(( ROWS / 4 ))
[ "${orders}" -ge 1 ] || die "--rows is too small"

psql_q "${SETUP_CONNSTR}" "DROP TABLE IF EXISTS lineitem, orders" >/dev/null
psql -X -q -v ON_ERROR_STOP=1 "${SETUP_CONNSTR}" >/dev/null <<'SQL'
CREATE TABLE orders (o_orderkey bigint PRIMARY KEY, o_custkey bigint NOT NULL, o_orderdate date NOT NULL, o_priority text NOT NULL);
CREATE TABLE lineitem (l_id bigint NOT NULL, l_orderkey bigint NOT NULL, l_partkey bigint NOT NULL, l_suppkey bigint NOT NULL, l_quantity numeric NOT NULL,
  l_price numeric NOT NULL, l_discount numeric NOT NULL, l_tax numeric NOT NULL, l_returnflag text NOT NULL, l_linestatus text NOT NULL, l_shipdate date NOT NULL,
  PRIMARY KEY (l_orderkey, l_id));
SQL
if [ "${DISTRIBUTED}" -eq 1 ]; then
  psql_q "${SETUP_CONNSTR}" "SELECT kingres.create_distributed_table('orders', 'o_orderkey')" >/dev/null
  psql_q "${SETUP_CONNSTR}" "SELECT kingres.create_distributed_table('lineitem', 'l_orderkey', colocate_with => 'orders')" >/dev/null
fi
chunk=1000000
for ((lo = 1; lo <= orders; lo += chunk)); do
  hi=$(( lo + chunk - 1 )); [ "${hi}" -le "${orders}" ] || hi="${orders}"
  psql_q "${SETUP_CONNSTR}" "INSERT INTO orders SELECT k, 1 + (k * 7 % 150000), date '1992-01-01' + (k * 7 % 2400)::int, 'P' || (k % 5) FROM generate_series(${lo}::bigint, ${hi}) k" >/dev/null
done
for ((lo = 1; lo <= ROWS; lo += chunk)); do
  hi=$(( lo + chunk - 1 )); [ "${hi}" -le "${ROWS}" ] || hi="${ROWS}"
  psql_q "${SETUP_CONNSTR}" "INSERT INTO lineitem SELECT i, 1 + (i % ${orders}), 1 + (i * 7919 % 200000), 1 + (i * 104729 % 10000), 1 + (i * 13 % 50), 100 + (i * 31 % 9900), (i * 17 % 11) / 100.0, (i % 9) / 100.0, chr(65 + (i % 3)::int), chr(70 + (i % 2)::int), date '1992-01-02' + (i * 11 % 2500)::int FROM generate_series(${lo}::bigint, ${hi}) i" >/dev/null
done
[ "$(psql_q "${SETUP_CONNSTR}" "SELECT count(*) FROM lineitem")" = "${ROWS}" ] || die "lineitem holds a different number of rows than ${ROWS}"
[ "$(psql_q "${SETUP_CONNSTR}" "SELECT count(*) FROM orders")" = "${orders}" ] || die "orders holds a different number of rows than ${orders}"
psql_q "${SETUP_CONNSTR}" "ANALYZE" >/dev/null
psql_q "${SETUP_CONNSTR}" "CHECKPOINT" >/dev/null 2>&1 || true

now_ns() { date +%s%N; }
# run_one FILE [off]: prints "ms digest"; "off" runs the statement with the pushdown switched off
run_one() {
  local f="$1" off="${2:-}" t0 t1 digest
  t0="$(now_ns)"
  if [ "${off}" = off ]; then
    digest="$(PGOPTIONS='-c kingres_shard.enable_pushdown=off' psql -X -At -v ON_ERROR_STOP=1 "${CONNSTR}" -f "${f}" | md5sum | cut -c1-32)"
  else
    digest="$(psql -X -At -v ON_ERROR_STOP=1 "${CONNSTR}" -f "${f}" | md5sum | cut -c1-32)"
  fi
  t1="$(now_ns)"
  printf '%s %s\n' "$(( (t1 - t0) / 1000000 ))" "${digest}"
}
: >"${OUT}/summary.tsv"
mapfile -t qs < <(ls "${here}"/w5_q*.sql)
printf 'SCRIPTS_HASH=%s\nROWS=%s\nORDERS=%s\n' "$(script_hash "${qs[@]}")" "${ROWS}" "${orders}" >"${OUT}/run.env"
modes=("")
[ "${DISTRIBUTED}" -eq 0 ] || modes+=(off)
for f in "${qs[@]}"; do
  q="$(basename "${f}" .sql | sed 's/^w5_//')"
  digests=""
  for m in "${modes[@]}"; do
    label="${q}${m:+_${m}}"
    run_one "${f}" "${m}" >/dev/null # unrecorded
    ms=()
    dg=""
    for ((r = 0; r < REPS; r++)); do
      read -r t d < <(run_one "${f}" "${m}")
      ms+=("${t}")
      if [ -n "${dg}" ] && [ "${dg}" != "${d}" ]; then echo "DIGEST CHANGED between repetitions of ${label}" >&2; exit 1; fi
      dg="${d}"
    done
    mapfile -t sorted < <(printf '%s\n' "${ms[@]}" | sort -n)
    printf '%s_ms_median\t%s\tms\n%s_ms_min\t%s\tms\n%s_ms_max\t%s\tms\n%s_digest\t%s\t-\n' "${label}" "${sorted[$(( REPS / 2 ))]}" "${label}" "${sorted[0]}" "${label}" "${sorted[$(( REPS - 1 ))]}" "${label}" "${dg}" >>"${OUT}/summary.tsv"
    digests="${digests} ${dg}"
  done
  if [ "${DISTRIBUTED}" -eq 1 ]; then
    read -r d1 d2 <<<"${digests}"
    [ "${d1}" = "${d2}" ] || { echo "DIGEST MISMATCH ${q}: the pushdown and the complete scan gave different answers" >&2; exit 1; }
  fi
done
# the streams: --clients loops, each running the eight statements in a rotated order for --seconds
end=$(( $(date +%s) + SECONDS_RUN ))
for ((c = 0; c < CLIENTS; c++)); do
  (
    n=0
    while [ "$(date +%s)" -lt "${end}" ]; do
      for ((i = 0; i < ${#qs[@]}; i++)); do
        [ "$(date +%s)" -lt "${end}" ] || break
        psql -X -At -v ON_ERROR_STOP=1 "${CONNSTR}" -f "${qs[$(( (i + c) % ${#qs[@]} ))]}" >/dev/null && n=$((n + 1))
      done
    done
    echo "${n}" >"${OUT}/stream.${c}"
  ) &
done
wait
total=0
for ((c = 0; c < CLIENTS; c++)); do total=$(( total + $(cat "${OUT}/stream.${c}") )); rm -f "${OUT}/stream.${c}"; done
printf 'streams_statements\t%s\tcount\nstreams_per_second\t%s\tstatements/s\n' "${total}" "$(awk -v t="${total}" -v s="${SECONDS_RUN}" 'BEGIN { printf "%.3f", t / s }')" >>"${OUT}/summary.tsv"
cat "${OUT}/summary.tsv"
