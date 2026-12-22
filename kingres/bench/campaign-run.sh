#!/usr/bin/env bash
#
# kingres/bench/campaign-run.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# The orchestrator of the comparison campaign on the developer machine (design 22, note of 2026-12-13, ADR 0082). It runs the cells of a plan file in order,
# one system at a time, keeps every repetition below the result directory, marks a repetition invalid when the machine was not exclusive, and writes the
# draft report. It publishes nothing. It can be stopped and started again: a repetition that has a result is not run again.
#
# PROOF=1 runs the orchestrator on a shared machine to prove it end to end: no exclusivity check, every repetition invalid.
# Usage: campaign-run.sh [--dry-run] --image IMAGE --out DIR [--only REGEX] PLAN
#   IMAGE   the image of the build under test (required, no default; the bench scripts refuse a default)
#   --only  run only the cells whose id matches the regular expression
# Needs: docker, a heavy slot held by the caller under HEAVY_NAME (~/bin/heavy.sh claim), the kingres-bench binary at $KINGRES_BENCH_BIN (default: ./kingres-bench next to this script's results).
#
# The plan, one cell per line (blank lines and # lines are ignored):
#   wl  SYSTEM WORKLOAD TAG REPS -- ARGS...     a workload script on s1, s2, s3 or s4; ARGS are the arguments of the script (--distributed, the connection strings and
#                                               --out are added); TAG names the parameters in the cell id
#   fo  SYSTEM FAULT PROFILE REPS [-- ARGS...]  a failover cell (failover.sh) on s2 or s4; PROFILE is defaults, equal or floor for s2 and the timeout for s4 is in ARGS
#   mv  s4 TAG REPS -- ARGS...                  a bucket-move cell (w7-move.sh)
#   rb  s4 KIND[-TAG] REPS -- ARGS...           the rebalance under the wallet load, KIND weight or addnode (the word before the first dash) (w10-rebalance.sh; issue 119)
#   fw  SYSTEM FAULT PROFILE REPS -- ARGS...    a failover cell under the wallet load (w9-failover.sh; issue 119); the figures go to cells/ like a workload
# Workload names: w1 w2a w3 w4 w5 w6 w9 (w9 is the wallet transfer workload with invariant checks).
#
# A repetition is valid when, before and after it, no other heavy slot was held, the one-minute load average of the machine before it started was below
# LOAD_MAX (2), the swap in use did not grow, MemAvailable was at least 24 GB and C: held at least 30 GB. Otherwise meta.json says why and the repetition is run
# again, up to two more times; the report lists the invalid ones.

set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
dry=0 image="" out="" only="" plan=""
while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) dry=1; shift ;;
    --image) image="$2"; shift 2 ;;
    --out) out="$2"; shift 2 ;;
    --only) only="$2"; shift 2 ;;
    -*) echo "unknown option $1" >&2; exit 2 ;;
    *) plan="$1"; shift ;;
  esac
done
{ [ -n "${image}" ] && [ -n "${out}" ] && [ -n "${plan}" ]; } || { echo "usage: campaign-run.sh [--dry-run] --image IMAGE --out DIR [--only REGEX] PLAN" >&2; exit 2; }
[ -r "${plan}" ] || { echo "no plan file ${plan}" >&2; exit 2; }
export KGB_IMAGE="${image}"
LOAD_MAX="${LOAD_MAX:-2}"
HEAVY_NAME="${HEAVY_NAME:-p17bench2}" # the name under which the caller holds its heavy slot (the slots held by anybody else make a repetition invalid)
PROOF="${PROOF:-0}" # 1: a proof run of the orchestrator on a shared machine: the exclusivity checks are skipped and every repetition is marked invalid, so no figure of it can be read as a result
bin="${KINGRES_BENCH_BIN:-${out}/kingres-bench}"
export KGB_BENCH_BIN="${bin}" # failover.sh runs this binary
sys="${here}/systems"
# cnote, not note: systems/common.sh (sourced below) defines a note of its own, which would replace this one and stop the log
cnote() { printf '%s %s\n' "$(date -u +%T)" "$*" | tee -a "${out}/log.txt" >&2; }
die() { echo "error: $*" >&2; exit 2; }
case "${out}" in /?*) ;; *) die "--out must be an absolute path" ;; esac
case "${out}" in /tmp | /tmp/* | /dev/shm | /dev/shm/* | /run | /run/*) die "--out may not be below /tmp, /dev/shm or /run" ;; esac

# shellcheck source=rig/go-ahead.sh
. "${here}/rig/go-ahead.sh"
[ "${dry}" = 1 ] || bench_require_go # the owner's go-ahead (a dry run only lists the cells)
mkdir -p "${out}/cells" "${out}/failover"
[ "${dry}" = 1 ] || [ -x "${bin}" ] || die "no kingres-bench binary at ${bin} (build it: go build ./cmd/kingres-bench)"

foreign_slots() { # the heavy slots held by anybody but us
  if [ -x "${HOME}/bin/heavy.sh" ]; then "${HOME}/bin/heavy.sh" list | grep -v ': free' | grep -vc ": ${HEAVY_NAME} " || true; else echo 0; fi
}
swap_used_kb() { awk '/^SwapTotal:/ {t=$2} /^SwapFree:/ {f=$2} END {print t-f}' /proc/meminfo; }
mem_avail_kb() { awk '/^MemAvailable:/ {print $2}' /proc/meminfo; }
c_free_kb() { if [ -d /mnt/c ]; then df -Pk /mnt/c | awk 'NR==2 {print $4}'; else echo 999999999; fi; }

# precheck prints the reason the machine is not fit for a repetition, or nothing
precheck() {
  local l
  l="$(awk '{print $1}' /proc/loadavg)"
  if [ "${PROOF}" != 1 ]; then
    [ "$(foreign_slots)" = 0 ] || { echo "another heavy slot is held"; return; }
    awk -v l="${l}" -v m="${LOAD_MAX}" 'BEGIN { exit !(l >= m) }' && { echo "load average ${l} is not below ${LOAD_MAX}"; return; }
  fi
  mem_need=24; [ "${PROOF}" != 1 ] || mem_need=8
  [ "$(mem_avail_kb)" -ge $((mem_need * 1024 * 1024)) ] || { echo "MemAvailable is below ${mem_need} GB"; return; }
  [ "$(c_free_kb)" -ge $((30 * 1024 * 1024)) ] || { echo "C: has less than 30 GB free"; return; }
}

prepare_machine_description() {
  [ -s "${out}/label.txt" ] && return
  {
    echo "label: one developer machine, WSL2, not dedicated hardware"
    echo "image: ${KGB_IMAGE} id $(docker image inspect -f '{{.Id}}' "${KGB_IMAGE}" | cut -c8-19)"
    echo "docker: $(docker version --format '{{.Server.Version}}' 2>/dev/null || echo unknown)"
    grep -E '^(PATRONI_VERSION|PSYCOPG_VERSION|ETCD_IMAGE)=' "${sys}/versions.lock"
    bash "${here}/rig/describe.sh" "${HOME}"
    echo "wsl_memory_total_kb: $(awk '/^MemTotal:/ {print $2}' /proc/meminfo)"
    echo "wsl_swap_total_kb: $(awk '/^SwapTotal:/ {print $2}' /proc/meminfo)"
    bash "${here}/rig/describe-run.sh" "${KGB_IMAGE}" "${sys}" "${bin}"
  } >"${out}/label.txt"
}

# bring a system up (S1, S2, S3, S4)
sys_up() {
  case "$1" in
    s1) "${sys}/s1-postgres.sh" up ;;
    s2) "${sys}/s2-patroni.sh" up --topology "${2:-2c}" --profile "${3:-defaults}" ;;
    s3) "${sys}/kingres-cluster.sh" up --servers 1 ;;
    s4) "${sys}/kingres-cluster.sh" up --servers 3 ;;
  esac
}
sys_down() {
  case "$1" in
    s1) "${sys}/s1-postgres.sh" down ;;
    s2) "${sys}/s2-patroni.sh" down ;;
    s3 | s4) "${sys}/kingres-cluster.sh" down ;;
  esac >/dev/null 2>&1 || true
}
connstrs() { # sets CS, SC, WAL, DIST for the running system
  SC="" WAL="" DIST=""
  case "$1" in
    s1) CS="$("${sys}/s1-postgres.sh" connstr)" ;;
    s2) CS="$("${sys}/s2-patroni.sh" connstr)" ;;
    s3 | s4) CS="$("${sys}/kingres-cluster.sh" connstr)"; SC="$("${sys}/kingres-cluster.sh" setup-connstr)"; WAL="$("${sys}/kingres-cluster.sh" wal-connstrs)"; DIST="--distributed" ;;
  esac
}
script_of() {
  case "$1" in
    w1) echo w01-single-key ;; w2a) echo w02a-routed-tpcb ;; w3) echo w03-remote-share ;; w4) echo w04-joins ;; w5) echo w05-analytics ;; w6) echo w06-bulk-load ;; w9) echo w09-wallet ;;
    *) die "unknown workload $1" ;;
  esac
}

write_meta() { # write_meta DIR VALID REASON LOAD_BEFORE (a proof run is never valid)
  if [ "${PROOF}" = 1 ]; then set -- "$1" false "proof run on a shared machine" "$4"; fi
  printf '{"valid":%s,"reason":"%s","load_before":%s,"load_after":%s,"swap_kb_before":%s,"swap_kb_after":%s,"image":"%s"}\n' \
    "$2" "$3" "$4" "$(awk '{print $1}' /proc/loadavg)" "${SWAP0}" "$(swap_used_kb)" "${KGB_IMAGE}" >"$1/meta.json"
}

# mark_failed DIR TARGET: the repetition failed (a violation of an invariant, an error, a run that did not finish). It is invalid, it stays as evidence under a name that the
# report lists first, and no figure of it enters a median (campaign-report also refuses any repetition without meta.json and every rep*-failed* directory).
# The meta.json has a machine-readable "kind" that the report filters on: "violation" (an invariant of the check was violated: a result of the cell, never retried) or "failure"
# (set-up, infrastructure, a run that did not finish: may be run again).
has_violation() { # has_violation DIR: the summary of the run reports a finding of the invariant check
  [ -s "$1/summary.tsv" ] && awk -F'\t' '$1 ~ /^check_(violations|duplicate_refs|missing_acknowledged|wrong_balances|total_mismatch|read_back_error)$/ && $2 + 0 > 0 { f = 1 } END { exit f ? 0 : 1 }' "$1/summary.tsv"
}
mark_failed() { # mark_failed DIR TARGET: sets LAST_KIND to violation or failure
  if has_violation "$1"; then LAST_KIND=violation; else LAST_KIND=failure; fi
  if [ "${LAST_KIND}" = violation ]; then
    printf '{"valid":false,"kind":"violation","reason":"an invariant of the run was violated: see check.json and summary.tsv"}\n' >"$1/meta.json"
  else
    printf '{"valid":false,"kind":"failure","reason":"the run failed before it could check anything: see stderr.txt"}\n' >"$1/meta.json"
  fi
  rm -rf "$2"; mv "$1" "$2"
}
# gate_failed CELLDIR REASON: a gate before a cell (the system did not come up, the settings or the clock check failed) makes the cell invalid and the campaign goes on
gate_failed() {
  mkdir -p "$1/rep1-failed1"
  printf '{"valid":false,"kind":"failure","reason":"%s"}\n' "$2" >"$1/rep1-failed1/meta.json"
  cnote "${1##*/}: GATE FAILED, the cell is invalid and the campaign goes on: $2"
}

# run_script_rep CELLDIR REP SCRIPT ARGS...: a repetition of a cell that has a script of its own (rb, fw); a failed one is marked and the repetition is run again, up to three tries
run_script_rep() {
  local d="$1" r="$2" script="$3" try l0; shift 3
  [ ! -s "${d}/rep${r}/summary.tsv" ] || return 0
  for try in 1 2 3; do
    rm -rf "${d}/rep${r}"
    if [ "${kind}" = fw ]; then why="$(precheck)"; [ -z "${why}" ] || { cnote "${d##*/} rep${r}: not fit: ${why}"; sleep 60; }; fi
    SWAP0="$(swap_used_kb)"; l0="$(awk '{print $1}' /proc/loadavg)"
    cnote "${d##*/} rep${r} start (try ${try})"
    if bash "${here}/${script}" --out "${d}/rep${r}" "$@" >"${d}/rep${r}.log" 2>&1; then
      write_meta "${d}/rep${r}" true "" "${l0}"
      return 0
    fi
    cnote "${d##*/} rep${r} FAILED: $(tail -2 "${d}/rep${r}.log" | tr '\n' ' ')"
    mkdir -p "${d}/rep${r}"
    cp "${d}/rep${r}.log" "${d}/rep${r}/stderr.txt" 2>/dev/null || true
    mark_failed "${d}/rep${r}" "${d}/rep${r}-failed${try}"
    # a violation is a finding about the system: it is never run again, and it stops the cell
    if [ "${LAST_KIND}" = violation ]; then cnote "${d##*/} rep${r}: INVARIANT VIOLATION kept as a finding, not repeated"; return 1; fi
  done
  return 1
}

run_wl_rep() { # run_wl_rep SYSTEM WORKLOAD CELLDIR REP ARGS...
  local s="$1" w="$2" d="$3" r="$4" ad; shift 4
  [ ! -s "${d}/rep${r}/summary.tsv" ] || { cnote "skip ${d##*/} rep${r}: has a result"; return 0; }
  local try why l0
  for try in 1 2 3; do
    [ "${w}" != w9 ] || kgb_client_stop_loads # a wallet load left in the client container by an earlier cell must not write into this system
    why="$(precheck)"
    if [ -n "${why}" ]; then cnote "${d##*/} rep${r}: not fit: ${why}"; mkdir -p "${d}/rep${r}-invalid${try}"; printf '{"valid":false,"reason":"%s"}\n' "${why}" >"${d}/rep${r}-invalid${try}/meta.json"; sleep 60; continue; fi
    ad="${d}/rep${r}"; rm -rf "${ad}"; mkdir -p "${ad}"
    l0="$(awk '{print $1}' /proc/loadavg)"; SWAP0="$(swap_used_kb)"
    cnote "${d##*/} rep${r} start"
    # shellcheck disable=SC2086
    if docker exec -e KINGRES_BENCH_WAL_CONNSTRS="${WAL}" kgb-client bash "/bench/workloads/$(script_of "${w}")/run.sh" --connstr "${CS}" ${SC:+--setup-connstr "${SC}"} --out "/out/cell" ${DIST} "$@" >"${ad}/stdout.txt" 2>"${ad}/stderr.txt"; then
      docker cp kgb-client:/out/cell/. "${ad}/" >/dev/null 2>&1 || true
      docker exec kgb-client rm -rf /out/cell || true
      if [ "${PROOF}" != 1 ] && [ "$(foreign_slots)" != 0 ]; then why="another heavy slot appeared during the run"; else why=""; fi
      if [ -n "${why}" ]; then write_meta "${ad}" false "${why}" "${l0}"; mv "${ad}" "${d}/rep${r}-invalid${try}"; continue; fi
      write_meta "${ad}" true "" "${l0}"
      return 0
    fi
    cnote "${d##*/} rep${r} FAILED: $(tail -2 "${ad}/stderr.txt" | tr '\n' ' ')"
    docker cp kgb-client:/out/cell/. "${ad}/" >/dev/null 2>&1 || true # what the run wrote before it failed (ops, check.json) stays as evidence
    docker exec kgb-client rm -rf /out/cell || true
    mark_failed "${ad}" "${d}/rep${r}-failed${try}"
    if [ "${LAST_KIND}" = violation ]; then cnote "${d##*/} rep${r}: INVARIANT VIOLATION kept as a finding, not repeated"; return 1; fi
  done
  return 1
}

# the cells, grouped as in the plan (a system is brought up when the system of the line changes)
cur_sys="" cur_key=""
cleanup() { [ -z "${cur_sys}" ] || sys_down "${cur_sys}"; }
trap cleanup EXIT

while IFS= read -r line || [ -n "${line}" ]; do
  case "${line}" in '' | '#'*) continue ;; esac
  kind="${line%% *}"
  pre="${line%% -- *}"; post=""; [ "${pre}" = "${line}" ] || post="${line#* -- }"
  read -r -a f <<<"${pre}"
  read -r -a extra <<<"${post}"
  case "${kind}" in
    wl) s="${f[1]}" w="${f[2]}" tag="${f[3]}" reps="${f[4]}"; id="${w}__${s}__${tag}"; key="${s}" ;;
    fo) s="${f[1]}" fault="${f[2]}" prof="${f[3]}" reps="${f[4]}"; id="${s}__${prof}__${fault}"; key="fo" ;;
    mv) s="s4" tag="${f[2]}" reps="${f[3]}"; id="w7__s4__${tag}"; key="mv" ;;
    rb) s="s4" tag="${f[2]}" reps="${f[3]}"; id="w10__s4__${tag}"; key="rb" ;;
    fw) s="${f[1]}" fault="${f[2]}" prof="${f[3]}" reps="${f[4]}"; id="w9fo__${s}__${prof}-${fault}"; key="fw" ;;
    *) die "bad plan line: ${line}" ;;
  esac
  [ -z "${only}" ] || [[ "${kind}__${id}" =~ ${only} ]] || continue
  if [ "${dry}" = 1 ]; then echo "${kind} ${id} x${reps} ${extra[*]:-}"; continue; fi
  prepare_machine_description
  case "${kind}" in
    wl)
      d="${out}/cells/${id}"; mkdir -p "${d}"
      if [ "${cur_key}" != "${key}" ]; then
        cleanup; cur_sys=""; cur_key=""
        if ! sys_up "${s}"; then gate_failed "${d}" "the system ${s} did not come up"; cleanup; continue; fi
        cur_sys="${s}"; cur_key="${key}"
      fi
      # shellcheck source=systems/common.sh
      . "${sys}/common.sh"; kgb_bench_sync; kgb_client_up; connstrs "${s}"
      if ! kgb_clock_check; then gate_failed "${d}" "the clock of the shell and of kgb-client differ by more than 0.5 s"; continue; fi
      # what every instance of the system really has; a check that failed is never skipped on a later start (only a passing check writes the marker)
      if [ ! -f "${out}/settings/${s}/ok" ] && ! "${sys}/settings-check.sh" "${s}" "${out}/settings/${s}" 2>"${d}/settings-check.stderr"; then
        gate_failed "${d}" "the settings check of ${s} failed: see settings-check.stderr and the settings directory"; continue
      fi
      for ((r = 1; r <= reps; r++)); do run_wl_rep "${s}" "${w}" "${d}" "${r}" ${extra[@]+"${extra[@]}"} || break; done
      ;;
    fo | mv)
      # failover.sh and w7-move.sh take their events from the wall clock, which a WSL2 machine slews (a pilot found it 5 percent fast against the monotonic clock): their
      # figures cannot be placed in the load's own time. They are refused until they read /proc/uptime as w9-failover.sh and w10-rebalance.sh do.
      die "the plan line kind '${kind}' (failover.sh, w7-move.sh) is refused: those scripts still take their events from the wall clock (see comparison-119/README.md, section 9)"
      ;;
    rb)
      cleanup; cur_sys=""; cur_key=""
      d="${out}/cells/${id}"; mkdir -p "${d}"
      for ((r = 1; r <= reps; r++)); do
        run_script_rep "${d}" "${r}" w10-rebalance.sh --kind "${tag%%-*}" ${extra[@]+"${extra[@]}"} || break
      done
      ;;
    fw)
      cleanup; cur_sys=""; cur_key=""
      d="${out}/cells/${id}"; mkdir -p "${d}"
      for ((r = 1; r <= reps; r++)); do
        run_script_rep "${d}" "${r}" w9-failover.sh --system "${s}" --fault "${fault}" --profile "${prof}" ${extra[@]+"${extra[@]}"} || break
      done
      ;;
  esac
done <"${plan}"
[ "${dry}" = 1 ] || { cleanup; cur_sys=""; "${bin}" campaign-report -dir "${out}" >"${out}/report.md" && cnote "draft report: ${out}/report.md"; }
