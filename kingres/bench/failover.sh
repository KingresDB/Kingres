#!/usr/bin/env bash
#
# kingres/bench/failover.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# One cell of the failover workload W8 (design 8.1, 12.1, 12.7) on the developer machine: a fresh system (S2 or S4), the register workload of the Go driver
# (kingres-bench failover-run, in the client container), ONE fault injected from outside at a fixed time, the time to recover read from the history
# (kingres-bench m1), the acknowledged writes read back, the failovers that nobody asked for counted, and the system removed. A fresh system for every
# failover keeps the 5-minute cool-down and the counter of S4 (design 12.3) out of the cells, at the price of a start of two minutes.
#
# The four paired faults of design 12.1, as containers allow them (the harness never touches the network or the clock of the WSL machine):
#   P1  power off of the primary's server        docker kill of the container(s) of that server (the page cache is not lost: a container is not a machine)
#   P2  isolation of the primary's server        docker network disconnect for --heal seconds, then connect again
#   P3  kill of the primary's PostgreSQL         kill -9 of the postmaster of the primary, the control process (kingresd or Patroni) alive
#   P4  the control process stops answering      kill -STOP of kingresd (S4) or of Patroni (S2) for --heal seconds, then kill -CONT, PostgreSQL left running.
#                                                The design says "kill"; in the image the entry point stops the instances when kingresd exits and a killed
#                                                Patroni ends its container, so a kill would be P1. The pause is design 12.4 N9, the mechanism F.
# The victim is the server of group 2 on S4 (not the map group) and the leader on S2.
#
# Usage: failover.sh --system s2|s4 --fault P1|P2|P3|P4 --out DIR [--profile defaults|equal|floor] [--topology 2c|3h] [--seconds 150] [--fault-at 30]
#                    [--heal 75] [--failover-timeout 30] [--keep]
# Output: DIR/cell.json (one JSON object), DIR/history.jsonl, DIR/per-second.json, DIR/run.json (failover-run's line), DIR/m1.json.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=rig/go-ahead.sh
. "${here}/rig/go-ahead.sh"
bench_require_go # the owner's go-ahead: no failover run without it
# shellcheck source=systems/common.sh
. "${here}/systems/common.sh"

system="" fault="" out="" profile=defaults topo=2c seconds=150 fault_at=30 heal=75 ftimeout=30 keep=0
while [ $# -gt 0 ]; do
  case "$1" in
    --system) system="$2"; shift 2 ;;
    --fault) fault="$2"; shift 2 ;;
    --out) out="$2"; shift 2 ;;
    --profile) profile="$2"; shift 2 ;;
    --topology) topo="$2"; shift 2 ;;
    --seconds) seconds="$2"; shift 2 ;;
    --fault-at) fault_at="$2"; shift 2 ;;
    --heal) heal="$2"; shift 2 ;;
    --failover-timeout) ftimeout="$2"; shift 2 ;;
    --keep) keep=1; shift ;;
    *) die "unknown option $1" ;;
  esac
done
case "${system}" in s2 | s4) ;; *) die "--system is s2 or s4" ;; esac
case "${fault}" in P1 | P2 | P3 | P4) ;; *) die "--fault is P1, P2, P3 or P4" ;; esac
[ -n "${out}" ] || die "--out is required"
mkdir -p "${out}"
bin="${KGB_BENCH_BIN:-${HOME}/kw-p17bench/kingres-bench}"
[ -x "${bin}" ] || die "kingres-bench is not built at ${bin} (CGO_ENABLED=0 go build ./cmd/kingres-bench)"

cleanup() { if [ "${keep}" = 0 ]; then "${here}/systems/${down_script}" down >/dev/null 2>&1 || true; fi; }
down_script=s2-patroni.sh
[ "${system}" = s4 ] && down_script=kingres-cluster.sh

# 1. a fresh system
"${here}/systems/${down_script}" down >/dev/null 2>&1 || true
trap cleanup EXIT
if [ "${system}" = s2 ]; then
  "${here}/systems/s2-patroni.sh" up --topology "${topo}" --profile "${profile}"
  dsn="$("${here}/systems/s2-patroni.sh" connstr)"
  setup_dsn="${dsn}"
  victim_n="$("${here}/systems/s2-patroni.sh" primary)"
  victim="kgb-pg${victim_n}"
else
  "${here}/systems/kingres-cluster.sh" up --servers 3 --failover-timeout "${ftimeout}"
  dsn="$("${here}/systems/kingres-cluster.sh" connstr)"
  setup_dsn="$("${here}/systems/kingres-cluster.sh" setup-connstr)"
  victim="kgb-k2"
fi
kgb_client_up
docker cp "${bin}" kgb-client:/usr/local/bin/kingres-bench
kgb_client_chmod() { docker exec kgb-client chmod 0755 /usr/local/bin/kingres-bench; }
kgb_client_chmod
dist=()
[ "${system}" = s4 ] && dist=(--distributed)
note "fault ${fault} on ${victim} of ${system}"

# 2. the load, in the background of the client; its own start time is printed at the end
cdir="/out/failover-$$"
docker exec kgb-client mkdir -p "${cdir}"
docker exec -d kgb-client sh -c "kingres-bench failover-run -dsn '${dsn}' -setup-dsn '${setup_dsn}' ${dist[*]:-} -seconds ${seconds} -history ${cdir}/history.jsonl -per-second ${cdir}/per-second.json > ${cdir}/run.json 2> ${cdir}/run.err"
sleep "${fault_at}"

# 3. the fault, with its wall time taken immediately before the command
case "${fault}" in
  P1)
    fault_ns="$(date +%s%N)"
    docker kill "${victim}" >/dev/null
    ;;
  P2)
    fault_ns="$(date +%s%N)"
    victim_ip="$(kgb_ip_of "${victim}")"; [ -n "${victim_ip}" ] || die "no address of ${victim} on ${KGB_NET}"
    docker network disconnect "${KGB_NET}" "${victim}"
    ;;
  P3)
    # shellcheck disable=SC2016 # the commands run inside the container
    if [ "${system}" = s2 ]; then pidcmd='head -1 /pgdata/data/postmaster.pid'; else pidcmd='for f in /var/lib/kingres/instances/*/pgdata/postmaster.pid; do p=$(sed -n 4p "$f"); if [ "$p" = 5432 ]; then head -1 "$f"; fi; done; true'; fi
    pid="$(docker exec "${victim}" sh -c "${pidcmd}")"
    [ -n "${pid}" ] || die "no postmaster found in ${victim}"
    fault_ns="$(date +%s%N)"
    docker exec "${victim}" kill -9 "${pid}"
    ;;
  P4)
    if [ "${system}" = s2 ]; then pname=patroni; else pname=kingresd; fi
    pid="$(docker exec "${victim}" sh -c "pgrep -f '${pname}' | head -1" || true)"
    [ -n "${pid}" ] || die "no ${pname} process in ${victim}"
    fault_ns="$(date +%s%N)"
    docker exec "${victim}" kill -STOP "${pid}"
    ;;
esac
note "fault applied at ${fault_ns}"
case "${fault}" in
  P2) sleep "${heal}"; kgb_reconnect "${victim}" "${victim_ip}" ;;
  P4) sleep "${heal}"; docker exec "${victim}" kill -CONT "${pid}" || true ;;
esac

# 4. wait for the run to end (its length plus the final read), then fetch the files
for ((i = 0; i < seconds + 150; i++)); do
  if docker exec kgb-client sh -c "[ -s ${cdir}/run.json ] || [ -s ${cdir}/run.err ]"; then break; fi
  sleep 1
done
for f in history.jsonl per-second.json run.json run.err; do docker cp "kgb-client:${cdir}/${f}" "${out}/${f}" >/dev/null 2>&1 || true; done
docker exec kgb-client rm -rf "${cdir}" || true
[ -s "${out}/run.json" ] || die "the run left no result: $(head -3 "${out}/run.err" 2>/dev/null)"
start_ns="$(sed -n 's/.*"start_unix_ns":\([0-9]*\).*/\1/p' "${out}/run.json")"
"${bin}" m1 -history "${out}/history.jsonl" -fault-unix-ns "${fault_ns}" -start-unix-ns "${start_ns}" >"${out}/m1.json"

# 5. what nobody asked for: the number of leader changes (S2: the timeline of the cluster; S4: the failover reports of the cluster)
if [ "${system}" = s2 ]; then
  sleep 5
  tl=0
  for n in 1 2 3; do
    t="$(docker exec "kgb-pg${n}" curl -s --cacert /pgdata/pki/ca.crt "https://pg${n}:8008/" 2>/dev/null | sed -n 's/.*"timeline": *\([0-9]*\).*/\1/p' || true)"
    [ -z "${t}" ] || [ "${t}" -le "${tl}" ] || tl="${t}"
  done
  changes=$((tl - 1))
else
  changes="$({ "${here}/systems/kingres-cluster.sh" api 1 GET /failover/reports || true; } | sed "s/\r//" | sed -n "1p" | { grep -o "\"id\":" || true; } | wc -l)"
fi
{
  printf '{"image":"%s","system":"%s","fault":"%s","victim":"%s","profile":"%s","topology":"%s","seconds":%s,"fault_at_s":%s,"heal_s":%s,"failover_timeout_s":%s,' "${KGB_IMAGE_ID}" "${system}" "${fault}" "${victim}" "${profile}" "${topo}" "${seconds}" "${fault_at}" "${heal}" "${ftimeout}"
  printf '"leader_changes":%s,"run":%s,"m1":%s}\n' "${changes}" "$(cat "${out}/run.json")" "$(cat "${out}/m1.json")"
} >"${out}/cell.json"
cat "${out}/cell.json"
