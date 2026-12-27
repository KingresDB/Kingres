#!/usr/bin/env bash
#
# kingres/bench/workloads/common/lib.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Shared functions of the workload runners (design 7.3 and 8.0). It is sourced, never run.
#
# A runner takes a connection string and an output directory, runs one workload against the system the string names (S1 to S4 look the same to a
# client), and writes: the per-transaction logs, the pgbench output, `summary.tsv` (one "name<TAB>value<TAB>unit" per figure) and `run.env` (the
# command lines and the hash of the scripts, for the run descriptor). Nothing here changes the machine.

die() { echo "error: $*" >&2; exit 2; }

# The owner's go-ahead (rig/go-ahead.sh): a runner that sources this file starts its load only with it. In the client container the file is mounted by kgb_client_up.
# shellcheck source=../../rig/go-ahead.sh
. "$(dirname "${BASH_SOURCE[0]}")/../../rig/go-ahead.sh"
bench_require_go

# psql_q CONNSTR SQL... prints the single value of a query.
psql_q() {
  local c="${1:?connstr}"
  shift
  psql -X -At -v ON_ERROR_STOP=1 "${c}" -c "$*"
}

# script_hash FILE... prints the SHA-256 of the scripts, in the order given, each prefixed by its base name (a renamed script is a different hash).
script_hash() {
  local f
  for f in "$@"; do
    printf '%s\n' "$(basename "${f}")"
    cat -- "${f}"
  done | sha256sum | cut -d' ' -f1
}

# pgbench_figures OUTFILE SUMMARY: reads the text that pgbench printed and appends the figures to SUMMARY.
pgbench_figures() {
  local out="${1:?pgbench output}" sum="${2:?summary}"
  awk '
    /^tps = / && /without initial connection/ { printf "tps\t%s\ttx/s\n", $3 }
    /^latency average = / { printf "latency_avg\t%s\tms\n", $4 }
    /^number of transactions actually processed:/ { printf "transactions\t%s\ttx\n", $NF }
    /^number of failed transactions:/ { printf "failed\t%s\ttx\n", $5 }
    /^number of serialization failures:/ { printf "failed_serialization\t%s\ttx\n", $5 }
    /^number of deadlock failures:/ { printf "failed_deadlock\t%s\ttx\n", $5 }
    /^number of other failures:/ { printf "failed_other\t%s\ttx\n", $5 }
    /^schedule lag/ { printf "schedule_lag_avg\t%s\tms\n", $6 }
  ' "${out}" >>"${sum}"
}

# script_transactions OUTFILE N prints the transactions of the N-th script. pgbench lists the scripts one by one only when it ran more than one
# ("SQL script N: ..." then " - K transactions"); with one script the total is the figure.
script_transactions() {
  local out="${1:?pgbench output}" n="${2:?n}"
  if grep -q '^SQL script ' "${out}"; then
    awk -v n="${n}" '$0 ~ "^SQL script " n ":" { f = 1; next } f && /transactions/ { sub(/\/.*/, "", $2); print $2; exit }' "${out}"
  else
    awk '/^number of transactions actually processed:/ { sub(/\/.*/, "", $NF); print $NF }' "${out}"   # a run counted in transactions (-t) prints 8/8
  fi
}

# log_percentiles PREFIX SUMMARY: p50, p95, p99 and p99.9 of the per-transaction latency from the logs written with `-l --log-prefix=PREFIX`. A
# percentile above p99.9 is not reported from a sampled log (design 7.4); a sampled run says so with SAMPLING in run.env and the reader must check it.
log_percentiles() {
  local prefix="${1:?prefix}" sum="${2:?summary}"
  cat "${prefix}".[0-9]* 2>/dev/null | awk '{ print $3 }' | sort -n | awk '
    { v[NR] = $1 }
    END {
      if (NR == 0) { print "latency_log\t0\tlines"; exit }
      split("50 95 99 99.9", p, " ")
      for (i = 1; i <= 4; i++) {
        k = int(p[i] / 100 * NR + 0.999999); if (k < 1) k = 1; if (k > NR) k = NR
        printf "latency_p%s\t%.3f\tms\n", p[i], v[k] / 1000
      }
      printf "latency_log\t%d\tlines\n", NR
    }' >>"${sum}"
}

# stat_counter CONNSTR TABLE COLUMN prints a counter of pg_stat_user_tables (n_tup_ins, n_tup_upd) after the statistics are flushed. A distributed table
# keeps its rows in the bucket tables TABLE_bNNNN, and a system of several servers (S4) spreads them over the primaries of its groups, each with its own
# service password: the counters of the table and of its bucket tables are summed over the connection strings in KINGRES_BENCH_STAT_CONNSTRS (one per
# line, set by the smoke for S4) and over CONNSTR alone when it is not set.
stat_counter() {
  local c="${1:?connstr}" t="${2:?table}" col="${3:?column}" q v total=0
  sleep 2 # a backend flushes its statistics at most once a second
  q="SELECT coalesce(sum(${col}), 0) FROM pg_stat_user_tables WHERE relname = '${t}' OR relname ~ ('^' || '${t}' || '_b[0-9]{4}\$')"
  if [ -z "${KINGRES_BENCH_STAT_CONNSTRS:-}" ]; then
    psql_q "${c}" "${q}"
    return
  fi
  while read -r s; do
    [ -n "${s}" ] || continue
    v="$(psql_q "${s}" "${q}")"
    total=$((total + v))
  done <<<"${KINGRES_BENCH_STAT_CONNSTRS}"
  echo "${total}"
}

# check_rows NAME COUNTED ACTUAL SLACK: the rows-affected check of design 8.0 (H8 for writes). COUNTED is what pgbench reports; a client that is
# inside a transaction when the time ends still finishes it without being counted, so the statistics may show up to SLACK (the clients) more, never
# fewer. A deficit, which is what a statement that matches no row gives, or a larger surplus invalidates the workload on this system.
check_rows() {
  local d=$(( ${3} - ${2} ))
  if [ "${d}" -lt 0 ] || [ "${d}" -gt "${4:?slack}" ]; then
    echo "ROWS-AFFECTED MISMATCH ${1}: pgbench counted ${2}, the statistics show ${3} (allowed surplus ${4}): the workload is invalid on this system" >&2
    return 1
  fi
  echo "rows affected ${1}: ${3} for ${2} transactions" >&2
}

# shellcheck disable=SC2034 # the variables are read by the runners that source this file
# parse_common sets CONNSTR SETUP_CONNSTR OUT CLIENTS SECONDS RATE MODE SCALE ROWS DISTRIBUTED from the options all runners share.
parse_common() {
  CLIENTS=4 SECONDS_RUN=10 RATE="" MODE=prepared SCALE=1 ROWS=100000 DISTRIBUTED=0 OUT="" CONNSTR="" SETUP_CONNSTR="" SAMPLING=""
  while [ $# -gt 0 ]; do
    case "$1" in
      --connstr) CONNSTR="$2"; shift 2 ;;
      --setup-connstr) SETUP_CONNSTR="$2"; shift 2 ;;
      --out) OUT="$2"; shift 2 ;;
      --clients) CLIENTS="$2"; shift 2 ;;
      --seconds) SECONDS_RUN="$2"; shift 2 ;;
      --rate) RATE="$2"; shift 2 ;;
      --mode) MODE="$2"; shift 2 ;;
      --scale) SCALE="$2"; shift 2 ;;
      --rows) ROWS="$2"; shift 2 ;;
      --sampling-rate) SAMPLING="$2"; shift 2 ;;
      --distributed) DISTRIBUTED=1; shift ;;
      *) die "unknown option $1" ;;
    esac
  done
  [ -n "${CONNSTR}" ] || die "--connstr is required"
  # the connection of the set-up (DDL, load, counts, checks): the same as the measured one unless the system needs one primary for it (S3 and S4: the map group)
  [ -n "${SETUP_CONNSTR}" ] || SETUP_CONNSTR="${CONNSTR}"
  [ -n "${OUT}" ] || die "--out is required"
  case "${MODE}" in simple | prepared) ;; *) die "--mode is simple or prepared" ;; esac
  mkdir -p "${OUT}"
  THREADS=$(( CLIENTS / 2 )); [ "${THREADS}" -ge 1 ] || THREADS=1
}

# pgbench_flags prints the flags every run shares: the failures counted by class, progress every 10 s, the per-transaction log, open loop when a rate is set.
pgbench_flags() {
  local prefix="${1:?log prefix}"
  printf '%s\n' -n -M "${MODE}" -c "${CLIENTS}" -j "${THREADS}" -T "${SECONDS_RUN}" -P 10 --failures-detailed -l "--log-prefix=${prefix}"
  [ -z "${RATE}" ] || printf '%s\n' -R "${RATE}"
  [ -z "${SAMPLING}" ] || printf '%s\n' "--sampling-rate=${SAMPLING}"
}

# unattributed OUTFILE prints how many transactions pgbench counted in its total but in no script's own line (zero with one script). With several scripts the
# total of "number of transactions actually processed" was found on 2026-12-13 to run a few tens ahead of the sum of the per-script lines (26041 against
# 23440 + 2548 in one run), and the data of a write script moved by about that surplus: those transactions belong to some script and cannot be told apart, so
# the rows-affected check of a script allows them besides the transactions in flight at the end of the time.
unattributed() {
  local out="${1:?pgbench output}"
  awk '
    /^number of transactions actually processed:/ { total = $NF }
    /^ - [0-9]+ transactions \(/ { sum += $2 }
    END { if (sum > 0 && total > sum) print total - sum; else print 0 }
  ' "${out}"
}
