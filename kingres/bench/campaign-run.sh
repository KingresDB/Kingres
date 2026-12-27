#!/usr/bin/env bash
#
# kingres/bench/campaign-run.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# The orchestrator of the comparison campaign on the developer machine (design 22, note of 2026-12-13, ADR 0082). It runs the cells of a plan file in order,
# one system at a time, keeps every repetition below the result directory, marks a repetition invalid when the machine was not exclusive, and writes the
# draft report. It publishes nothing. It can be stopped and started again: a repetition that has a result is not run again, a repetition in which an invariant was
# violated is never run again, and no evidence is deleted (every failed or invalid try gets a directory of its own, rep<k>-failed<n> or rep<k>-invalid<n>).
#
# PROOF=1 runs the orchestrator on a shared machine to prove it end to end: no check of other heavy slots, of the load or of swap, every repetition invalid.
# Usage: campaign-run.sh [--dry-run] --image IMAGE --out DIR [--only REGEX] PLAN
#   IMAGE   the image of the build under test (required, no default; the bench scripts refuse a default)
#   --only  run only the cells whose id matches the regular expression
# Needs: docker, the kingres-bench binary at $KINGRES_BENCH_BIN (default: ./kingres-bench in the result directory), and on a machine that has ~/bin/heavy.sh (the
# project's own) a slot held by the caller under HEAVY_NAME.
# Environment: KGB_PIN (default 1: the containers of every system are pinned to the CPU sets of systems/common.sh, which needs 24 CPUs; 0 leaves the scheduler free),
# LOAD_MAX (2), PRECHECK_WAIT (900 s), PRECHECK_INTERVAL (30 s), SWAP_GROW_MAX_KB (1024), KGB_PROJECT_CAMPAIGN (1 only for the project's own campaign on its own
# WSL2 machine, where it was checked that no watchdog can be had: the report then says so in the note of S2 P4).
#
# The plan, one cell per line (blank lines and # lines are ignored):
#   wl  SYSTEM WORKLOAD TAG REPS -- ARGS...     a workload script on s1, s2, s3 or s4; ARGS are the arguments of the script (--distributed, the connection strings and
#                                               --out are added); TAG names the parameters in the cell id
#   fo  SYSTEM FAULT PROFILE REPS [-- ARGS...]  a failover cell (failover.sh) on s2 or s4; PROFILE is defaults, equal or floor for s2 and the timeout for s4 is in ARGS
#   mv  s4 TAG REPS -- ARGS...                  a bucket-move cell (w7-move.sh)
#   rb  s4 KIND[-TAG] REPS -- ARGS...           the rebalance under the wallet load, KIND weight or addnode (the word before the first dash) (w10-rebalance.sh; issue 119)
#   fw  SYSTEM FAULT PROFILE REPS -- ARGS...    a failover cell under the wallet load (w9-failover.sh; issue 119); the figures go to cells/ like a workload. With
#                                               --client haproxy in ARGS (s2) the clients go through a health-checking proxy and the cell id says so
# Workload names: w1 w2a w3 w4 w5 w6 w9 (w9 is the wallet transfer workload with invariant checks).
#
# A repetition is valid when, before it, no other heavy slot was held, the one-minute load average of the machine was below LOAD_MAX, MemAvailable was at least 24 GB
# and C: (under WSL) held at least 30 GB, and, after it, still no other heavy slot was held and the swap in use had not grown by more than SWAP_GROW_MAX_KB. A machine that
# is not fit before a repetition is checked again every PRECHECK_INTERVAL seconds for at most PRECHECK_WAIT seconds; then the repetition is not run and is recorded as
# invalid with the reason. A repetition that fails the check after its run is invalid and run again, up to two more times. An invariant violation is recorded and counted
# as the result of its repetition and the cell goes on with the next one, on every system alike.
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

KGB_PROC="${KGB_PROC:-/proc}" # the tests of the orchestrator put a directory of their own here
PRECHECK_WAIT="${PRECHECK_WAIT:-900}" PRECHECK_INTERVAL="${PRECHECK_INTERVAL:-30}" SWAP_GROW_MAX_KB="${SWAP_GROW_MAX_KB:-1024}"
export KGB_PIN="${KGB_PIN:-1}" # the measured campaign pins the CPUs of the containers, the same way for every system (systems/common.sh kgb_cpuset)
KGB_DATA_DIR="${KGB_DATA:-${HOME}/kw-p17bench-data}"

if [ "${dry}" != 1 ]; then
  if [ "${KGB_PIN}" = 1 ] && [ "$(nproc)" -lt 24 ]; then die "the CPU pins of systems/common.sh need 24 CPUs and this machine has $(nproc): set KGB_PIN=0, and say so beside the figures"; fi
  # a proxy image named by a tag only may be other bytes tomorrow: a measured run needs the digest (versions.lock says how to add it)
  if [ "${PROOF}" != 1 ]; then
    # the list is captured first: piped into grep -q it lost the race under pipefail (grep left, the writer died of SIGPIPE and the check never fired)
    cells="$(bash "${here}/campaign-run.sh" --dry-run --image "${image}" --out "${out}" ${only:+--only "${only}"} "${plan}")" || die "the cells of ${plan} cannot be listed"
    case "${cells}" in
      *'--client haproxy'*) grep -Eq '^HAPROXY_IMAGE=[^ ]+@sha256:[0-9a-f]{64}$' "${sys}/versions.lock" || die "HAPROXY_IMAGE in ${sys}/versions.lock has no digest: pin it before a measured run (the step is written in that file)" ;;
    esac
  fi
  # the project's own campaign says so itself (KGB_PROJECT_CAMPAIGN=1): the reason given for the missing watchdog is what was checked on that machine only
  [ "${KGB_PROJECT_CAMPAIGN:-0}" != 1 ] || [ ! -e /dev/watchdog ] || die "KGB_PROJECT_CAMPAIGN=1 but /dev/watchdog exists: the note about the watchdog would be false"
  docker rm -f kgb-client >/dev/null 2>&1 || true # a client left by an earlier run may have other limits or pins: it is made again
fi

foreign_slots() { # the heavy slots held by anybody but us
  if [ -x "${HOME}/bin/heavy.sh" ]; then "${HOME}/bin/heavy.sh" list | grep -v ': free' | grep -vc ": ${HEAVY_NAME} " || true; else echo 0; fi
}
swap_used_kb() { awk '/^SwapTotal:/ {t=$2} /^SwapFree:/ {f=$2} END {print t-f}' "${KGB_PROC}/meminfo"; }
mem_avail_kb() { awk '/^MemAvailable:/ {print $2}' "${KGB_PROC}/meminfo"; }
load_now() { awk '{print $1}' "${KGB_PROC}/loadavg"; }
c_free_kb() { if [ -d /mnt/c ]; then df -Pk /mnt/c | awk 'NR==2 {print $4}'; else echo 999999999; fi; }

# precheck prints the reason the machine is not fit for a repetition, or nothing
precheck() {
  local l mem_need
  l="$(load_now)"
  if [ "${PROOF}" != 1 ]; then
    [ "$(foreign_slots)" = 0 ] || { echo "another heavy slot is held"; return; }
    awk -v l="${l}" -v m="${LOAD_MAX}" 'BEGIN { exit !(l >= m) }' && { echo "load average ${l} is not below ${LOAD_MAX}"; return; }
  fi
  mem_need=24; [ "${PROOF}" != 1 ] || mem_need=8
  [ "$(mem_avail_kb)" -ge $((mem_need * 1024 * 1024)) ] || { echo "MemAvailable is below ${mem_need} GB"; return; }
  [ "$(c_free_kb)" -ge $((30 * 1024 * 1024)) ] || { echo "C: has less than 30 GB free"; return; }
}

# wait_fit NAME: repeats the precheck for at most PRECHECK_WAIT seconds; returns 1 with the last reason in WHY when the machine did not become fit
wait_fit() {
  local start=${SECONDS}
  while :; do
    WHY="$(precheck)"
    [ -n "${WHY}" ] || return 0
    [ $((SECONDS - start)) -lt "${PRECHECK_WAIT}" ] || return 1
    cnote "$1: not fit, checking again in ${PRECHECK_INTERVAL} s: ${WHY}"
    sleep "${PRECHECK_INTERVAL}"
  done
}

# post_check prints why the machine was not fit DURING the repetition (SWAP0 is the swap in use before it), or nothing
post_check() {
  [ "${PROOF}" != 1 ] || return 0
  [ "$(foreign_slots)" = 0 ] || { echo "another heavy slot appeared during the run"; return 0; }
  local grown=$(($(swap_used_kb) - SWAP0))
  [ "${grown}" -le "${SWAP_GROW_MAX_KB}" ] || echo "the swap in use grew by ${grown} kB during the run"
}

# The label of every figure of this result directory: true for the machine it was made on.
machine_label() {
  if grep -qiE 'microsoft|wsl' /proc/version 2>/dev/null; then echo "one developer machine, WSL2, not a production benchmark"
  else echo "one machine, Linux (not WSL2), not a production benchmark"; fi
}

prepare_machine_description() {
  [ -s "${out}/label.txt" ] && return
  {
    echo "label: $(machine_label)"
    [ "${KGB_PROJECT_CAMPAIGN:-0}" != 1 ] || echo "project_campaign=yes"
    echo "image: ${KGB_IMAGE} id $(docker image inspect -f '{{.Id}}' "${KGB_IMAGE}" | cut -c8-19)"
    echo "docker: $(docker version --format '{{.Server.Version}}' 2>/dev/null || echo unknown)"
    grep -E '^(PATRONI_VERSION|PSYCOPG_VERSION|ETCD_IMAGE|HAPROXY_IMAGE)=' "${sys}/versions.lock"
    bash "${here}/rig/describe.sh" "${HOME}" | grep -v '^hostname=' # a result directory is published: no host name in it
    echo "wsl_memory_total_kb: $(awk '/^MemTotal:/ {print $2}' "${KGB_PROC}/meminfo")"
    echo "wsl_swap_total_kb: $(awk '/^SwapTotal:/ {print $2}' "${KGB_PROC}/meminfo")"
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
    "$2" "$3" "$4" "$(load_now)" "${SWAP0}" "$(swap_used_kb)" "${KGB_IMAGE}" >"$1/meta.json"
}

# next_free PREFIX prints PREFIX<n> for the first n that is not taken: a directory of evidence is never written over
next_free() {
  local n=1
  while [ -e "$1${n}" ]; do n=$((n + 1)); done
  printf '%s%s' "$1" "${n}"
}

# mark_failed DIR TARGET: the repetition failed (a violation of an invariant, an error, a run that did not finish). It is invalid, it stays as evidence under a name that the
# report lists first, and no figure of it enters a median (campaign-report also refuses any repetition without meta.json and every rep*-failed* directory).
# The meta.json has a machine-readable "kind" that the report filters on: "violation" (an invariant of the check was violated: a result of the repetition, never run again)
# or "failure" (set-up, infrastructure, a run that did not finish, a read-back that did not work: may be run again).
has_violation() { # has_violation DIR: the summary of the run reports a finding of the invariant check
  [ -s "$1/summary.tsv" ] && awk -F'\t' '$1 ~ /^check_(violations|duplicate_refs|missing_acknowledged|missing_acknowledged_direct|missing_acknowledged_inferred|wrong_balances|total_mismatch)$/ && $2 + 0 > 0 { f = 1 } END { exit f ? 0 : 1 }' "$1/summary.tsv"
}
mark_failed() { # mark_failed DIR TARGET: sets LAST_KIND to violation or failure; TARGET must not exist
  local reason="the run failed before it could check anything: see stderr.txt"
  if has_violation "$1"; then LAST_KIND=violation; else LAST_KIND=failure; fi
  if grep -q '^check_read_back_error' "$1/summary.tsv" 2>/dev/null; then reason="the read-back failed: the invariants were not checked: see stderr.txt"; fi
  if [ "${LAST_KIND}" = violation ]; then
    printf '{"valid":false,"kind":"violation","reason":"an invariant of the run was violated: see check.json and summary.tsv"}\n' >"$1/meta.json"
  else
    printf '{"valid":false,"kind":"failure","reason":"%s"}\n' "${reason}" >"$1/meta.json"
  fi
  [ ! -e "$2" ] || die "$2 exists: evidence is never written over"
  mv "$1" "$2"
}
# rep_settled CELLDIR REP: the repetition has its outcome and is not run again: a result with its meta.json, or a try in which an invariant was violated
rep_settled() {
  local f
  if [ -s "$1/rep$2/summary.tsv" ] && [ -s "$1/rep$2/meta.json" ] && ! has_violation "$1/rep$2"; then return 0; fi
  for f in "$1/rep$2-failed"*; do
    [ -d "${f}" ] || continue
    if has_violation "${f}" || grep -q '"kind":"violation"' "${f}/meta.json" 2>/dev/null; then return 0; fi
  done
  return 1
}
# keep_leftover CELLDIR REP: a directory that a stopped orchestrator left is moved aside as evidence; returns 1 when it holds a violation (the repetition is then settled)
keep_leftover() {
  [ -d "$1/rep$2" ] || return 0
  [ -n "$(ls -A "$1/rep$2")" ] || { rmdir "$1/rep$2"; return 0; }
  mark_failed "$1/rep$2" "$(next_free "$1/rep$2-failed")"
  [ "${LAST_KIND}" != violation ]
}
# record_invalid CELLDIR REP REASON: a repetition that was not run, or whose machine was not fit
record_invalid() {
  local t; t="$(next_free "$1/rep$2-invalid")"
  mkdir -p "${t}"
  printf '{"valid":false,"reason":"%s","load_before":%s}\n' "$3" "$(load_now)" >"${t}/meta.json"
  cnote "${1##*/} rep$2: INVALID, not run: $3"
}
# gate_failed CELLDIR REASON: a gate before a cell (the system did not come up, the settings or the clock check failed) makes the cell invalid and the campaign goes on
gate_failed() {
  local t; t="$(next_free "$1/rep1-failed")"
  mkdir -p "${t}"
  printf '{"valid":false,"kind":"failure","reason":"%s"}\n' "$2" >"${t}/meta.json"
  cnote "${1##*/}: GATE FAILED, the cell is invalid and the campaign goes on: $2"
}

# run_script_rep CELLDIR REP SCRIPT ARGS...: a repetition of a cell that has a script of its own (rb, fw). Returns 1 only when the run failed three times (the cell stops).
run_script_rep() {
  local d="$1" r="$2" script="$3" try l0 why last=failure; shift 3
  ! rep_settled "${d}" "${r}" || { cnote "skip ${d##*/} rep${r}: has its result"; return 0; }
  for try in 1 2 3; do
    keep_leftover "${d}" "${r}" || return 0
    if ! wait_fit "${d##*/} rep${r}"; then record_invalid "${d}" "${r}" "${WHY}"; return 0; fi
    SWAP0="$(swap_used_kb)"; l0="$(load_now)"
    cnote "${d##*/} rep${r} start (try ${try})"
    if bash "${here}/${script}" --out "${d}/rep${r}" "$@" >"${d}/rep${r}.log" 2>&1; then
      why="$(post_check)"
      [ -n "${why}" ] || { write_meta "${d}/rep${r}" true "" "${l0}"; return 0; }
      cnote "${d##*/} rep${r}: invalid: ${why}"
      write_meta "${d}/rep${r}" false "${why}" "${l0}"; mv "${d}/rep${r}" "$(next_free "${d}/rep${r}-invalid")"; last=invalid
      continue
    fi
    cnote "${d##*/} rep${r} FAILED: $(tail -2 "${d}/rep${r}.log" | tr '\n' ' ')"
    mkdir -p "${d}/rep${r}"
    cp "${d}/rep${r}.log" "${d}/rep${r}/stderr.txt" 2>/dev/null || true
    mark_failed "${d}/rep${r}" "$(next_free "${d}/rep${r}-failed")"
    # a violation is a finding about the system: it is the result of this repetition, never run again, and the cell goes on with the next repetition
    if [ "${LAST_KIND}" = violation ]; then cnote "${d##*/} rep${r}: INVARIANT VIOLATION recorded as the result of this repetition"; return 0; fi
    last=failure
  done
  [ "${last}" = invalid ]
}

run_wl_rep() { # run_wl_rep SYSTEM WORKLOAD CELLDIR REP ARGS...
  local s="$1" w="$2" d="$3" r="$4" ad; shift 4
  ! rep_settled "${d}" "${r}" || { cnote "skip ${d##*/} rep${r}: has its result"; return 0; }
  local try why l0 last=failure
  for try in 1 2 3; do
    [ "${w}" != w9 ] || kgb_client_stop_loads # a wallet load left in the client container by an earlier cell must not write into this system
    keep_leftover "${d}" "${r}" || return 0
    if ! wait_fit "${d##*/} rep${r}"; then record_invalid "${d}" "${r}" "${WHY}"; return 0; fi
    ad="${d}/rep${r}"; mkdir -p "${ad}"
    docker exec kgb-client rm -rf /out/cell >/dev/null 2>&1 || true
    l0="$(load_now)"; SWAP0="$(swap_used_kb)"
    cnote "${d##*/} rep${r} start (try ${try})"
    cur_ad="${ad}" # where the exit trap copies what the run has written, when the orchestrator is stopped
    # shellcheck disable=SC2086
    if docker exec -e KINGRES_BENCH_WAL_CONNSTRS="${WAL}" kgb-client bash "/bench/workloads/$(script_of "${w}")/run.sh" --connstr "${CS}" ${SC:+--setup-connstr "${SC}"} --out "/out/cell" ${DIST} "$@" >"${ad}/stdout.txt" 2>"${ad}/stderr.txt"; then
      cur_ad=""
      docker cp kgb-client:/out/cell/. "${ad}/" >/dev/null 2>&1 || true
      docker exec kgb-client rm -rf /out/cell || true
      why="$(post_check)"
      [ -n "${why}" ] || { write_meta "${ad}" true "" "${l0}"; return 0; }
      cnote "${d##*/} rep${r}: invalid: ${why}"
      write_meta "${ad}" false "${why}" "${l0}"; mv "${ad}" "$(next_free "${d}/rep${r}-invalid")"; last=invalid
      continue
    fi
    cur_ad=""
    cnote "${d##*/} rep${r} FAILED: $(tail -2 "${ad}/stderr.txt" | tr '\n' ' ')"
    docker cp kgb-client:/out/cell/. "${ad}/" >/dev/null 2>&1 || true # what the run wrote before it failed (ops, check.json) stays as evidence
    docker exec kgb-client rm -rf /out/cell || true
    mark_failed "${ad}" "$(next_free "${d}/rep${r}-failed")"
    if [ "${LAST_KIND}" = violation ]; then cnote "${d##*/} rep${r}: INVARIANT VIOLATION recorded as the result of this repetition"; return 0; fi
    last=failure
  done
  [ "${last}" = invalid ]
}

# the cells, grouped as in the plan (a system is brought up when the system of the line changes)
cur_sys="" cur_key="" cur_ad=""
cleanup() {
  [ -z "${cur_ad}" ] || { docker cp kgb-client:/out/cell/. "${cur_ad}/" >/dev/null 2>&1 || true; cur_ad=""; }
  [ -z "${cur_sys}" ] || sys_down "${cur_sys}"
}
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
    fw) s="${f[1]}" fault="${f[2]}" prof="${f[3]}" reps="${f[4]}"; key="fw"
      client=""; [[ " ${extra[*]:-} " != *" --client haproxy "* ]] || client="-haproxy"
      id="w9fo__${s}__${prof}${client}-${fault}" ;;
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
