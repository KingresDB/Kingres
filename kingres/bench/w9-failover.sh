#!/usr/bin/env bash
#
# kingres/bench/w9-failover.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# One cell of the failover comparison under the transfer workload W9 (issue 119): a fresh S2 (Patroni) or S4 (KingresDB), the wallet clients running, ONE
# fault from outside at a fixed time (the four faults of failover.sh, P1 to P4, the same commands), then
#   - throughput, p50/p95/p99 latency, retries and errors before, during and after (wallet-report),
#   - the time to the first acknowledged transfer started after the fault and the longest gap without one,
#   - the time to restored redundancy: from the fault, and from the repair, to the moment the system reports every node a running standby of its
#     primary again (s2-patroni.sh ready, kingres-cluster.sh ready), read once per second in the background,
#   - the invariants of W9 on the final data (duplicate references, missing acknowledged transfers, wrong individual balances).
# The register workload and the M1 figure of failover.sh stay what they were; this script is the same fault procedure with another load and the
# redundancy measure. A fresh system per cell, as there.
#
# The victim stays down (P1 killed, P2 cut off, P4 stopped) until a NEW PRIMARY is observed by another node (S2: Patroni of another node reports the leader role; S4: the shard
# catalog names another primary for the victim's group) and --repair-delay seconds (default 10) have passed, or until --max-down seconds (default 120, far above the slowest detection of
# either system: S2 defaults about 40 s, S4 at least 30 s) have passed without one; then the victim is started again (P1), reconnected (P2) or continued (P4). That way a
# restart in place cannot pass for a failover. The events are `fault`, `promoted` (the first moment another node was seen as primary; absent if none was), `repair`, and the
# primary before and after is written to primary.txt and cell.json. A cell in which no promotion was seen before the repair says so (failover_observed 0): it is a restart.
# P3 (kill -9 of the postmaster) is repaired by the control process itself (Patroni or kingresd restarts the instance, no promotion expected).
# The clients are serial, one transfer in flight each: the system-wide gap of a partial outage (S4, one of three groups) is short; the disturbed-transfer figures and the
# 90 percent recovery show the affected part.
#
# Usage: w9-failover.sh --system s2|s4 --fault P1|P2|P3|P4 --out DIR [--profile defaults|equal|floor] [--topology 2c|3h] [--seconds 240] [--fault-at 60]
#                       [--max-down 120] [--repair-delay 10] [--redundancy-wait 900] [--failover-timeout 30] [--wallets 1200] [--clients 16]
#                       [--rate-per-client 3] [--buckets 12] [--client multihost|haproxy] [--keep]
# --client (S2 only): multihost (default) is a libpq connection string that names both nodes (target_session_attrs=read-write); haproxy is the way Patroni is commonly
# deployed, through HAProxy checking Patroni's REST endpoint /primary (s2-patroni.sh up --proxy). The set-up and the read-back go to the nodes directly in both.
# Needs KGB_IMAGE, KGB_BENCH_BIN and the owner's go-ahead. Output: DIR/summary.tsv, DIR/cell.json, the raw files of the run (ops.jsonl, events.tsv, ...).
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=rig/go-ahead.sh
. "${here}/rig/go-ahead.sh"
bench_require_go
# shellcheck source=systems/common.sh
. "${here}/systems/common.sh"

system="" fault="" out="" profile=defaults topo=2c seconds=240 fault_at=60 max_down=120 repair_delay=10 rwait=900 ftimeout=30 wallets=1200 clients=16 rpc=3 buckets=12 keep=0 client=multihost
while [ $# -gt 0 ]; do
  case "$1" in
    --system) system="$2"; shift 2 ;;
    --fault) fault="$2"; shift 2 ;;
    --out) out="$2"; shift 2 ;;
    --profile) profile="$2"; shift 2 ;;
    --topology) topo="$2"; shift 2 ;;
    --seconds) seconds="$2"; shift 2 ;;
    --fault-at) fault_at="$2"; shift 2 ;;
    --max-down) max_down="$2"; shift 2 ;;
    --repair-delay) repair_delay="$2"; shift 2 ;;
    --redundancy-wait) rwait="$2"; shift 2 ;;
    --failover-timeout) ftimeout="$2"; shift 2 ;;
    --wallets) wallets="$2"; shift 2 ;;
    --clients) clients="$2"; shift 2 ;;
    --rate-per-client) rpc="$2"; shift 2 ;;
    --buckets) buckets="$2"; shift 2 ;;
    --client) client="$2"; shift 2 ;;
    --keep) keep=1; shift ;;
    *) die "unknown option $1" ;;
  esac
done
case "${system}" in s2 | s4) ;; *) die "--system is s2 or s4" ;; esac
case "${fault}" in P1 | P2 | P3 | P4) ;; *) die "--fault is P1, P2, P3 or P4" ;; esac
case "${client}" in multihost) ;; haproxy) [ "${system}" = s2 ] || die "--client haproxy is for --system s2" ;; *) die "--client is multihost or haproxy" ;; esac
[ -n "${out}" ] || die "--out is required"
if [ -z "${KGB_BENCH_BIN:-}" ] || [ ! -x "${KGB_BENCH_BIN}" ]; then die "KGB_BENCH_BIN is not set to the kingres-bench binary"; fi
mkdir -p "${out}"
: >"${out}/events.tsv"
# The events are read from /proc/uptime (centiseconds, in nanoseconds), the clock the load runs on: the wall clock of a WSL2 machine is slewed and was found 5 percent
# fast against the monotonic clock in a pilot, so a wall-clock event cannot be placed in the load's own time. Durations between events are differences of this clock too.
now_ns() { local u; u="$(cut -d" " -f1 /proc/uptime)"; printf '%s0000000' "${u//./}"; }
event() { printf "%s\t%s\n" "$1" "$(now_ns)" >>"${out}/events.tsv"; printf "%s\t%s\n" "$1" "$(date -u +%FT%T.%N)" >>"${out}/events.wall.tsv"; }

down_script=s2-patroni.sh
[ "${system}" = s4 ] && down_script=kingres-cluster.sh
sysctl_="${here}/systems/${down_script}"
save_logs() { local c; mkdir -p "${out}/logs"; for c in $(docker ps -a --format "{{.Names}}" | grep -E "^kgb-((pg|etcd|k)[0-9]*|haproxy)$" || true); do docker logs -t "${c}" >"${out}/logs/${c}.log" 2>&1 || true; done; }
cdir=/out/w9fo loaded=0
# what the load has written is copied out also when the cell stops early: a violation found by the check must never be lost with the client container
keep_load_files() { [ "${loaded}" = 0 ] || docker cp kgb-client:${cdir}/. "${out}/" >/dev/null 2>&1 || true; }
cleanup() { kgb_client_stop_loads; keep_load_files; save_logs; if [ "${keep}" = 0 ]; then "${sysctl_}" down >/dev/null 2>&1 || true; fi; }
"${sysctl_}" down >/dev/null 2>&1 || true
trap cleanup EXIT

# 1. a fresh system
if [ "${system}" = s2 ]; then
  proxy=(); [ "${client}" != haproxy ] || proxy=(--proxy)
  "${sysctl_}" up --topology "${topo}" --profile "${profile}" ${proxy[@]+"${proxy[@]}"}
  setup_dsn="$("${sysctl_}" connstr)"; dsn="${setup_dsn}"
  [ "${client}" != haproxy ] || dsn="$("${sysctl_}" connstr-proxy)"
  victim="kgb-pg$("${sysctl_}" primary)"
  dist=""
else
  "${sysctl_}" up --servers 3 --failover-timeout "${ftimeout}" --buckets "${buckets}"
  dsn="$("${sysctl_}" connstr)"; setup_dsn="$("${sysctl_}" setup-connstr)"
  victim="kgb-k2"
  dist="-distributed -buckets ${buckets}"
fi
kgb_bench_sync
kgb_client_up
kgb_client_stop_loads # a load left by an earlier cell must not write into this system
kgb_clock_check || die "the clock of the shell and the clock of kgb-client (/proc/uptime) differ by more than 0.5 s: the events cannot be placed in the load (Docker must run in the kernel of this shell)"
mkdir -p "${out}/settings"
"${here}/systems/settings-check.sh" "${system}" "${out}/settings" # the settings every instance really has, compared with pg-common.conf (fails on an unexplained difference)
if [ "${system}" = s4 ]; then # nothing may have failed over before the cell's own fault
  [ "$("${sysctl_}" failover-reports 2>/dev/null || echo x)" = 0 ] || die "the cluster has failover reports before the fault of the cell"
fi
note "fault ${fault} on ${victim} of ${system}"

# 2. the load, in the background of the client; the fault clock starts when the load has set up and started
docker exec kgb-client sh -c "rm -rf ${cdir}; mkdir -p ${cdir}"
docker exec -d kgb-client sh -c "kingres-bench wallet-run -dsn '${dsn}' -setup-dsn '${setup_dsn}' ${dist} -wallets ${wallets} -clients ${clients} -rate ${rpc} -seconds ${seconds} -out ${cdir} > ${cdir}/check.stdout.json 2> ${cdir}/wallet-run.stderr"
for _ in $(seq 1 600); do docker exec kgb-client test -s ${cdir}/start.json 2>/dev/null && break; sleep 1; done
docker exec kgb-client test -s ${cdir}/start.json || die "the wallet load did not start: $(docker exec kgb-client cat ${cdir}/wallet-run.stderr 2>/dev/null | head -3)"
loaded=1
event load_start
sleep "${fault_at}"
# who is the primary before the fault (S2: the node number of the leader; S4: the primary of the victim's shard group)
victim_n="${victim#kgb-pg}"; victim_n="${victim_n#kgb-k}"
# S4: the primary of the victim's shard group, read from the shard catalog (kingres.node) that the routing of the clients uses; the failover reports of the control plane are
# recorded too, but a report is written when the failover task ends, which is later than the promotion (the first smoke of the review saw the group serve again 60 s after the
# fault and the report only after the repair)
gid=""
if [ "${system}" = s2 ]; then primary_before="$("${sysctl_}" primary || echo none)"
else gid="$("${sysctl_}" group-of "${victim}")"; primary_before="$("${sysctl_}" group-primary "${gid}")"; [ -n "${primary_before}" ] || die "the primary of the group of ${victim} cannot be read from the shard catalog"; fi
reports_before="$("${sysctl_}" failover-reports 2>/dev/null || echo 0)"
printf 'primary_before\t%s\nvictim\t%s\nvictim_group\t%s\nfailover_reports_before\t%s\n' "${primary_before}" "${victim}" "${gid}" "${reports_before}" >"${out}/primary.txt"
# promoted_now succeeds when another node is the primary: S2 a leader other than the victim, S4 another primary for the victim's group in the shard catalog
promoted_now() {
  if [ "${system}" = s2 ]; then "${sysctl_}" leader-other "${victim_n}" >/dev/null 2>&1
  else local p; p="$("${sysctl_}" group-primary "${gid}" 2>/dev/null || true)"; [ -n "${p}" ] && [ "${p}" != "${primary_before}" ]; fi
}
up_s() { cut -d. -f1 /proc/uptime; } # whole seconds of the monotonic clock
rdone="${out}/.promoted"; rm -f "${rdone}"
poll_promotion() { # writes the event `promoted` once, and the file that the main flow waits for
  local deadline=$(( $(up_s) + max_down + 60 ))
  while [ "$(up_s)" -lt "${deadline}" ]; do
    if promoted_now; then
      event promoted; : >"${rdone}"
      # S4 only: the second instant, the moment the control plane's failover report exists (written when the failover task ends); S2 has no such record
      if [ "${system}" = s4 ]; then
        while [ "$(up_s)" -lt "${deadline}" ]; do
          if [ "$("${sysctl_}" failover-reports 2>/dev/null || echo 0)" -gt "${reports_before}" ]; then event failover_report; break; fi
          sleep 1
        done
      fi
      return 0
    fi
    sleep 0.5
  done
}
# hold_down waits until a promotion was seen and repair_delay seconds have passed, or max_down seconds have passed from the fault
hold_down() {
  local t0; t0="$(up_s)"
  while [ "$(up_s)" -lt $(( t0 + max_down )) ]; do
    if [ -e "${rdone}" ]; then sleep "${repair_delay}"; return 0; fi
    sleep 0.5
  done
  note "no promotion was seen in ${max_down} s: the repair is a restart of the old primary, not a failover"
}

# redundancy poll: first the moment the system reports itself degraded, then the moment it reports whole again (both read once a second)
poll_redundancy() {
  local deadline=$(( $(date +%s) + rwait )) degraded=0
  while [ "$(date +%s)" -lt "${deadline}" ]; do
    if "${sysctl_}" ready >/dev/null 2>&1; then
      if [ "${degraded}" = 1 ]; then event redundancy_restored; return 0; fi
    elif [ "${degraded}" = 0 ]; then
      degraded=1; event redundancy_degraded
    fi
    sleep 1
  done
  return 0
}

# 3. the fault, with its wall time taken immediately before the command (the same commands as failover.sh)
case "${fault}" in
  P1) event fault; docker kill "${victim}" >/dev/null ;;
  P2) victim_ip="$(kgb_ip_of "${victim}")"; [ -n "${victim_ip}" ] || die "no address of ${victim} on ${KGB_NET}"; event fault; docker network disconnect "${KGB_NET}" "${victim}" ;;
  P3)
    # shellcheck disable=SC2016 # the commands run inside the container
    if [ "${system}" = s2 ]; then pidcmd='head -1 /pgdata/data/postmaster.pid'; else pidcmd='for f in /var/lib/kingres/instances/*/pgdata/postmaster.pid; do p=$(sed -n 4p "$f"); if [ "$p" = 5432 ]; then head -1 "$f"; fi; done; true'; fi
    pid="$(docker exec "${victim}" sh -c "${pidcmd}")"
    [ -n "${pid}" ] || die "no postmaster found in ${victim}"
    event fault; docker exec "${victim}" kill -9 "${pid}"
    ;;
  P4)
    if [ "${system}" = s2 ]; then pname=patroni; else pname=kingresd; fi
    pid="$(docker exec "${victim}" sh -c "pgrep -x '${pname}' | head -1; true" || true)"
    [ -n "${pid}" ] || pid="$(docker exec "${victim}" sh -c "pgrep -f '^[a-z/.0-9]*${pname}( |$)' | head -1; true" || true)"
    [ -n "${pid}" ] || die "no ${pname} process in ${victim}"
    event fault; docker exec "${victim}" kill -STOP "${pid}"
    ;;
esac
poll_redundancy &
poll_pid=$!
poll_promotion &
promo_pid=$!
case "${fault}" in
  P1) hold_down; event repair; docker start "${victim}" >/dev/null ;;
  P2) hold_down; event repair; kgb_reconnect "${victim}" "${victim_ip}" ;;
  P3) event repair ;; # the control process restarts the instance; no promotion is expected, one that comes is recorded by the poll
  P4) hold_down; event repair; docker exec "${victim}" kill -CONT "${pid}" || true ;;
esac

# 4. the end of the load, the redundancy poll, the files
for _ in $(seq 1 $((seconds + 300))); do docker exec kgb-client test -s ${cdir}/run.json 2>/dev/null && break; sleep 1; done
docker exec kgb-client test -s ${cdir}/run.json || die "the wallet load left no result: $(docker exec kgb-client head -3 ${cdir}/wallet-run.stderr 2>/dev/null)"
wait "${poll_pid}" || true
kill "${promo_pid}" 2>/dev/null || true; wait "${promo_pid}" 2>/dev/null || true
rm -f "${rdone}"
if [ "${system}" = s2 ]; then primary_after="$("${sysctl_}" primary || echo none)"; else primary_after="$("${sysctl_}" group-primary "${gid}" || echo unknown)"; fi
printf 'primary_after\t%s\nfailover_reports_after\t%s\n' "${primary_after}" "$("${sysctl_}" failover-reports 2>/dev/null || echo 0)" >>"${out}/primary.txt"
docker cp "${out}/events.tsv" kgb-client:${cdir}/events.tsv >/dev/null
docker exec kgb-client kingres-bench wallet-report -dir ${cdir} -events ${cdir}/events.tsv -begin fault -end fault -warmup 10 -settle 15 >/dev/null
docker cp kgb-client:${cdir}/. "${out}/" >/dev/null
docker exec kgb-client rm -rf ${cdir}
loaded=0

# redundancy figures: seconds from the fault and from the repair (an event that never came is reported as not restored)
ev() { awk -F'\t' -v n="$1" '$1 == n { print $2 }' "${out}/events.tsv" | tail -1; }
f_ns="$(ev fault)"; d_ns="$(ev redundancy_degraded)"; r_ns="$(ev redundancy_restored)"; rep_ns="$(ev repair)"; p_ns="$(ev promoted)"
grep -v '^$' "${out}/summary.tsv" >"${out}/summary.whole.tsv" || true
{
  cat "${out}/summary.whole.tsv"
  cat "${out}/summary-phases.tsv"
  if [ -n "${d_ns}" ]; then printf 'redundancy_lost_after\t%s\ts\n' "$(awk -v a="${d_ns}" -v b="${f_ns}" 'BEGIN { printf "%.1f", (a - b) / 1e9 }')"; else printf 'redundancy_never_degraded\t1\tbool\n'; fi
  if [ -n "${r_ns}" ]; then
    printf 'redundancy_restored_after_fault\t%s\ts\n' "$(awk -v a="${r_ns}" -v b="${f_ns}" 'BEGIN { printf "%.1f", (a - b) / 1e9 }')"
    # the time from the repair is compared between systems only when a promotion was seen before the repair: otherwise the repair is a restart in place
    if [ -n "${rep_ns}" ] && [ -n "${p_ns}" ] && [ "${p_ns}" -lt "${rep_ns}" ]; then printf 'redundancy_restored_after_repair\t%s\ts\n' "$(awk -v a="${r_ns}" -v b="${rep_ns}" 'BEGIN { printf "%.1f", (a - b) / 1e9 }')"; fi
    printf 'redundancy_not_restored\t0\tbool\n'
  elif [ -n "${d_ns}" ]; then
    printf 'redundancy_not_restored\t1\tbool\n'
  fi
} >"${out}/summary.tsv"
rm -f "${out}/summary.whole.tsv"
{
  printf '{"image":"%s","system":"%s","fault":"%s","victim":"%s","profile":"%s","client":"%s","topology":"%s","seconds":%s,"fault_at_s":%s,"max_down_s":%s,"repair_delay_s":%s,"primary_before":"%s","primary_after":"%s","failover_observed":%s,' "${KGB_IMAGE_ID}" "${system}" "${fault}" "${victim}" "${profile}" "${client}" "${topo}" "${seconds}" "${fault_at}" "${max_down}" "${repair_delay}" "${primary_before}" "${primary_after}" "$([ -n "${p_ns}" ] && echo true || echo false)"
  printf '"check":%s,"report":%s}\n' "$([ -s "${out}/check.json" ] && cat "${out}/check.json" || echo null)" "$(cat "${out}/report.json")"
} >"${out}/cell.json"
cat "${out}/summary.tsv"
if [ "$(sed -n 's/^check_violations\t\([0-9]*\).*/\1/p' "${out}/summary.tsv" | head -1)" != 0 ]; then die "the invariants of W9 found a violation: see ${out}/check.json"; fi
