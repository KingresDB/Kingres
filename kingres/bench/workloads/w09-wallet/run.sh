#!/usr/bin/env bash
#
# kingres/bench/workloads/w09-wallet/run.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# W9, transfers between wallets with invariant checks (issue 119). The Go driver (kingres-bench wallet-run, in the client container) loads --wallets wallets
# of 1000 each, runs --clients clients that each aim at --rate-per-client transfers a second for --seconds with ONE transfer in flight per client (a client that waits for a slow
# transfer starts the next one late: a closed loop per client, paced by a schedule; the report says so), one transaction per
# transfer (two balance updates and one row of `transfers` with a unique reference), a failed attempt is retried up to --attempts times with the same
# reference, and then reads everything back and checks: no duplicate reference, every acknowledged transfer present and unchanged, no refused transfer
# present, nothing present that was not sent, every wallet's balance equal to 1000 plus what the transfers say, and the total. A violation makes the run
# exit 1 and the workload invalid on that system.
#
# Usage: run.sh --connstr STR --out DIR [--setup-connstr STR] [--distributed] [--clients 8] [--seconds 60] [--rate-per-client 20] [--wallets 1200]
#               [--buckets N] [--seed 1] [--attempts 3]
# Writes DIR/summary.tsv (name, value, unit), DIR/ops.jsonl (every transfer, raw), DIR/check.json, DIR/run.json, DIR/run.env.
# The kingres-bench binary must be at /usr/local/bin/kingres-bench (systems/common.sh kgb_client_up puts it there when KGB_BENCH_BIN is set).
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=../common/lib.sh
. "${here}/../common/lib.sh"
WALLETS=1200 BUCKETS=0 SEED=1 ATTEMPTS=3 RPC=20
args=()
while [ $# -gt 0 ]; do
  case "$1" in
    --wallets) WALLETS="$2"; shift 2 ;;
    --buckets) BUCKETS="$2"; shift 2 ;;
    --seed) SEED="$2"; shift 2 ;;
    --attempts) ATTEMPTS="$2"; shift 2 ;;
    --rate-per-client) RPC="$2"; shift 2 ;;
    *) args+=("$1"); shift ;;
  esac
done
parse_common "${args[@]}"
command -v kingres-bench >/dev/null || die "kingres-bench is not in the client container (set KGB_BENCH_BIN)"
dist=(); [ "${DISTRIBUTED}" -eq 0 ] || dist=(-distributed -buckets "${BUCKETS}")
cmd=(kingres-bench wallet-run -dsn "${CONNSTR}" -setup-dsn "${SETUP_CONNSTR}" "${dist[@]}" -wallets "${WALLETS}" -clients "${CLIENTS}" -rate "${RPC}"
  -seconds "${SECONDS_RUN}" -seed "${SEED}" -attempts "${ATTEMPTS}" -out "${OUT}")
printf 'COMMAND=%q ' "${cmd[@]}" >"${OUT}/run.env"
printf '\nSCRIPTS_HASH=%s\n' "$(sha256sum "$0" | cut -d' ' -f1)" >>"${OUT}/run.env"
"${cmd[@]}" >"${OUT}/check.stdout.json" 2>"${OUT}/wallet-run.stderr" || { cat "${OUT}/wallet-run.stderr" >&2; die "wallet-run failed or found a violation, see ${OUT}/check.json"; }
