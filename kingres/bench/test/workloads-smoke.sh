#!/usr/bin/env bash
#
# kingres/bench/test/workloads-smoke.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# A few seconds of the three first workloads (W1, W2a, W6) against ONE private PostgreSQL instance (S1 shape, no cluster), and the mutant check of the
# rows-affected rule of design 8.0: the first draft of W2a drew the teller independently of the branch, so most teller updates matched no row; the same
# script is run here and must be refused.
#
# Usage: workloads-smoke.sh --connstr STR --work DIR [--seconds 3]
#   PATH must find psql and pgbench. DIR is a directory of the caller's own; the script creates DIR/smoke and removes it, and uses no other directory.
# It changes only the tables kv*, pgbench_* and the statistics of the database the string names: use a private instance.

set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
wl="$(dirname "${here}")/workloads"
CONNSTR="" WORK="" SECS=3
while [ $# -gt 0 ]; do
  case "$1" in
    --connstr) CONNSTR="$2"; shift 2 ;;
    --work) WORK="$2"; shift 2 ;;
    --seconds) SECS="$2"; shift 2 ;;
    *) echo "unknown option $1" >&2; exit 2 ;;
  esac
done
{ [ -n "${CONNSTR}" ] && [ -n "${WORK}" ]; } || { echo "usage: $0 --connstr STR --work DIR [--seconds N]" >&2; exit 2; }
out="${WORK}/smoke"
rm -rf -- "${out:?}"
mkdir -p "${out}"
trap 'rm -rf -- "${out:?}"' EXIT
fail=0
bad() { echo "FAIL: $*" >&2; fail=1; }

figure() { awk -F'\t' -v n="$2" '$1 == n { print $2 }' "${out}/$1/summary.tsv"; }

bash "${wl}/w01-single-key/run.sh" --connstr "${CONNSTR}" --out "${out}/w1" --seconds "${SECS}" --rows 20000 --mix 90/10 >/dev/null 2>"${out}/w1.err" || bad "W1: $(tail -2 "${out}/w1.err")"
{ [ "$(figure w1 failed)" = "0" ]; } || bad "W1 had failed transactions"
{ [ -n "$(figure w1 tps)" ] && [ -n "$(figure w1 latency_p99)" ]; } || bad "W1 produced no tps or p99"
grep -q '^SCRIPTS_HASH=[0-9a-f]\{64\}$' "${out}/w1/run.env" || bad "W1 run.env has no script hash"

bash "${wl}/w02a-routed-tpcb/run.sh" --connstr "${CONNSTR}" --out "${out}/w2a" --seconds "${SECS}" --scale 2 >/dev/null 2>"${out}/w2a.err" || bad "W2a: $(tail -2 "${out}/w2a.err")"
{ [ "$(figure w2a failed)" = "0" ]; } || bad "W2a had failed transactions"

bash "${wl}/w06-bulk-load/run.sh" --connstr "${CONNSTR}" --out "${out}/w6" --seconds "${SECS}" --rows 20000 --streams 4 >/dev/null 2>"${out}/w6.err" || bad "W6: $(tail -2 "${out}/w6.err")"
for n in copy_1_stream_rows_per_s copy_n_streams_rows_per_s multirow_rows_per_s insert_select_rows_per_s; do
  [ -n "$(figure w6 "${n}")" ] || bad "W6 has no figure ${n}"
done

# The mutant: the teller of the first draft. The run must be refused by the rows-affected check.
mut="${out}/mutant"
cp -a "${wl}" "${mut}"
sed -i 's/^\\set tid .*/\\set tid random(1, 10 * :scale)/' "${mut}/w02a-routed-tpcb/w2a_routed.sql"
if grep -q 'random(1, 10 \* :scale)' "${mut}/w02a-routed-tpcb/w2a_routed.sql"; then
  if bash "${mut}/w02a-routed-tpcb/run.sh" --connstr "${CONNSTR}" --out "${out}/w2a-mutant" --seconds "${SECS}" --scale 2 >/dev/null 2>"${out}/mutant.err"; then
    bad "the rows-affected check accepted a teller that matches no row"
  elif ! grep -q 'ROWS-AFFECTED MISMATCH: the sums moved by accounts' "${out}/mutant.err"; then
    bad "the mutant failed for another reason: $(tail -2 "${out}/mutant.err")"
  fi
else
  bad "the mutant was not made (the script changed)"
fi

[ "${fail}" -eq 0 ] && echo "workloads-smoke: all checks passed"
exit "${fail}"