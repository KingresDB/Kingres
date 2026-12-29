#!/usr/bin/env bash
#
# kingres/bench/w10-rebalance.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# W10 (issue 119): the cost of a rebalance under a transfer load, with two ways to start one kept apart:
#   --kind weight    the weight of server 1 is raised to 2 (weights 2:1:1), then a rebalance moves the buckets (with 12 buckets: 4/4/4 to 6/3/3)
#   --kind addnode   a fourth, empty server joins the running cluster, then a rebalance moves buckets to it
# A fresh S4 (three servers, three groups, replica count 1, --buckets buckets), the wallet workload W9 running the whole time, the events read from /proc/uptime
# (the clock of the load; the same-kernel requirement of the rerun guide), then the windows before, during and after (kingres-bench wallet-report), the invariants of W9 on the final data, and the placement of the
# buckets before and after. S1 and S2 have no equivalent of a rebalance; their figures for the same load come from W9 in steady state and from the
# failover cells, and the report says "no equivalent" for this workload.
#
# Usage: w10-rebalance.sh --out DIR --kind weight|addnode [--buckets 12] [--wallets 1200] [--clients 16] [--rate-per-client 3] [--before 60] [--after 60]
#                         [--seed 1] [--keep]
# Needs KGB_IMAGE and KGB_BENCH_BIN (see systems/common.sh) and the owner's go-ahead. Writes DIR/summary.tsv (the figures of the three windows, the
# duration of each step, the checks) and the raw files of the run (ops.jsonl, events.tsv, check.json, report.json, placement-*.tsv).
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=rig/go-ahead.sh
. "${here}/rig/go-ahead.sh"
bench_require_go
# shellcheck source=systems/common.sh
. "${here}/systems/common.sh"
cl="${here}/systems/kingres-cluster.sh"
out="" kind="" buckets=12 wallets=1200 clients=16 rpc=3 before=60 after=60 seed=1 keep=0
while [ $# -gt 0 ]; do
  case "$1" in
    --out) out="$2"; shift 2 ;;
    --kind) kind="$2"; shift 2 ;;
    --buckets) buckets="$2"; shift 2 ;;
    --wallets) wallets="$2"; shift 2 ;;
    --clients) clients="$2"; shift 2 ;;
    --rate-per-client) rpc="$2"; shift 2 ;;
    --before) before="$2"; shift 2 ;;
    --after) after="$2"; shift 2 ;;
    --seed) seed="$2"; shift 2 ;;
    --keep) keep=1; shift ;;
    *) die "unknown option $1" ;;
  esac
done
{ [ -n "${out}" ] && [ -n "${kind}" ]; } || die "usage: w10-rebalance.sh --out DIR --kind weight|addnode [--buckets 12] ..."
case "${kind}" in weight | addnode) ;; *) die "--kind is weight or addnode" ;; esac
if [ -z "${KGB_BENCH_BIN:-}" ] || [ ! -x "${KGB_BENCH_BIN}" ]; then die "KGB_BENCH_BIN is not set to the kingres-bench binary"; fi
mkdir -p "${out}"
: >"${out}/summary.tsv"
fig() { printf '%s\t%s\t%s\n' "$1" "$2" "$3" >>"${out}/summary.tsv"; }
# The events are read from /proc/uptime (centiseconds, in nanoseconds), the clock the load runs on: the wall clock of a WSL2 machine is slewed and was found 5 percent
# fast against the monotonic clock in a pilot, so a wall-clock event cannot be placed in the load's own time. Durations between events are differences of this clock too.
now_ns() { local u; u="$(cut -d" " -f1 /proc/uptime)"; printf '%s0000000' "${u//./}"; }
event() { printf '%s\t%s\n' "$1" "$(now_ns)" >>"${out}/events.tsv"; }
loaded=0
# what the load has written is copied out also when the cell stops early: a violation found by the check must never be lost with the client container
keep_load_files() { [ "${loaded}" = 0 ] || docker cp kgb-client:/out/w10/. "${out}/" >/dev/null 2>&1 || true; }
cleanup() { kgb_client_stop_loads; keep_load_files; [ "${keep}" = 1 ] || "${cl}" down >/dev/null 2>&1 || true; }
trap cleanup EXIT
: >"${out}/events.tsv"
kgb_client_stop_loads # a load left by an earlier cell must not write into this system

"${cl}" down >/dev/null 2>&1 || true
"${cl}" up --servers 3 --buckets "${buckets}"
kgb_bench_sync
kgb_client_up
kgb_clock_check || die "the clock of the shell and of kgb-client (/proc/uptime) differ by more than 0.5 s: the events cannot be placed in the load"
mkdir -p "${out}/settings"
"${here}/systems/settings-check.sh" s4 "${out}/settings" # what every instance really has, compared with pg-common.conf
sc="$("${cl}" setup-connstr)"
hosts="$("${cl}" connstr)"
P() { docker exec kgb-client psql -X -At -v ON_ERROR_STOP=1 "${sc}" -c "$1"; }
placement() { # placement FILE: buckets per group of the wallets table
  P "SELECT group_id, count(*) FROM kingres.buckets WHERE table_name = 'wallets'::regclass GROUP BY group_id ORDER BY group_id" | tr '|' '\t' >"$1"
}
task_state() { "${cl}" api 1 GET "/tasks/$1" | sed -n 's/^{"id":[0-9]*,"kind":"[^"]*","state":"\([a-z]*\)".*/\1/p'; }
wait_task() { # wait_task ID SECONDS: sets TASK_STATE; a failed or cancelled task is a result of the cell (the load goes on and the figures are taken), a task that does not end is not
  local i
  TASK_STATE=""
  for ((i = 0; i < $2 * 2; i++)); do
    TASK_STATE="$(task_state "$1")"
    case "${TASK_STATE}" in done | failed | cancelled) return 0 ;; esac
    sleep 0.5
  done
  die "task $1 did not finish in $2 s"
}

# the load: the whole run in the client container, ended by a stop file (the longest it may run is a generous bound)
docker exec kgb-client sh -c 'rm -rf /out/w10 /out/w10.stop; mkdir -p /out/w10'
maxs=$((before + after + 1800))
docker exec -d kgb-client sh -c "kingres-bench wallet-run -dsn '${hosts}' -setup-dsn '${sc}' -distributed -buckets ${buckets} -wallets ${wallets} -clients ${clients} -rate ${rpc} -seconds ${maxs} -seed ${seed} -stop-file /out/w10.stop -out /out/w10 > /out/w10/check.stdout.json 2> /out/w10/wallet-run.stderr"
for _ in $(seq 1 600); do docker exec kgb-client test -s /out/w10/start.json 2>/dev/null && break; sleep 1; done
docker exec kgb-client test -s /out/w10/start.json || die "the wallet load did not start: $(docker exec kgb-client cat /out/w10/wallet-run.stderr 2>/dev/null | head -3)"
loaded=1
event load_start
placement "${out}/placement-before.tsv"
sleep $((10 + before))

if [ "${kind}" = weight ]; then
  sid="$("${cl}" api 1 GET /servers | sed 's/},{/}\n{/g' | grep -E 'kgb-k1[":]' | sed -n 's/.*"id":"\([^"]*\)".*/\1/p' | head -1)"
  [ -n "${sid}" ] || die "server 1 was not found in GET /servers"
  event change_begin
  out_w="$("${cl}" api 1 PATCH "/servers/${sid}" '{"weight":2}')"
  [ "$(printf '%s' "${out_w##*$'\n'}")" = 200 ] || die "the weight change answered: ${out_w}"
  event weight_set
else
  event change_begin
  "${cl}" add-server 4
  event join_done
  event rebalance_begin
fi
[ "${kind}" = weight ] && event rebalance_begin
tid="$("${cl}" rebalance)"
wait_task "${tid}" 3600
event change_end
rb_done=0; [ "${TASK_STATE}" != "done" ] || rb_done=1
placement "${out}/placement-after.tsv"
sleep $((10 + after))
docker exec kgb-client touch /out/w10.stop
for _ in $(seq 1 300); do docker exec kgb-client test -s /out/w10/run.json 2>/dev/null && break; sleep 1; done
docker exec kgb-client test -s /out/w10/run.json || die "the wallet load did not finish"
docker cp "${out}/events.tsv" kgb-client:/out/w10/events.tsv >/dev/null
docker exec kgb-client kingres-bench wallet-report -dir /out/w10 -events /out/w10/events.tsv -begin change_begin -end change_end -warmup 10 -settle 5 >/dev/null
if [ "${kind}" = addnode ]; then # the join and the rebalance cut apart
  docker exec kgb-client kingres-bench wallet-report -dir /out/w10 -events /out/w10/events.tsv -begin change_begin -end rebalance_begin -warmup 10 -settle 0 -tag -join >/dev/null || true
fi
docker cp kgb-client:/out/w10/. "${out}/" >/dev/null
docker exec kgb-client rm -rf /out/w10 /out/w10.stop
loaded=0
{ cat "${out}/summary-phases.tsv"; [ ! -s "${out}/summary-phases-join.tsv" ] || sed 's/^/join_cut_/' "${out}/summary-phases-join.tsv" | grep -E '^join_cut_(during|first_ok|longest|rate_)'; } >>"${out}/summary.tsv" 2>/dev/null || true
fig rebalance_state_is_done "${rb_done}" bool
fig buckets_group_before "$(tr '\t' ':' <"${out}/placement-before.tsv" | tr '\n' ' ')" text
fig buckets_group_after "$(tr '\t' ':' <"${out}/placement-after.tsv" | tr '\n' ' ')" text
echo "wallet check: $(cat "${out}/check.json")" >&2
if [ "$(sed -n 's/^check_violations\t\([0-9]*\).*/\1/p' "${out}/summary.tsv" | head -1)" != 0 ]; then die "the invariants of W9 found a violation: see ${out}/check.json"; fi
cat "${out}/summary.tsv"
