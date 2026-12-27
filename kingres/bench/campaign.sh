#!/usr/bin/env bash
#
# kingres/bench/campaign.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# The single entry point of the correctness chaos campaign of release 0.4.0 on one developer machine (design, section 22: "The correctness campaign of
# 0.4.0"). One command per step; each step writes its log below the campaign directory and prints its verdict. It publishes no figure.
#
# Usage: campaign.sh [--dry-run] STEP [ARGS]
#   plan                 print the steps, their commands and their expected wall time; run nothing
#   preflight            free space of / and C:, tools, memory, a build of kingres-bench into the campaign directory
#   offline              the tests that need no cluster: Go tests of the harness, scripts-test.sh (with shellcheck), the dry-run self-test
#   trial                the WSL2 trial of the safety contract (design step 3): budget file system, core probe, fill-on-purpose test
#   selftest 18|19       the in-process self-test of one major (S1b, S3, S4 at the Tier 0 size, a chaos run, then the mutant)
#   chaos 18|19 [N]      N chaos runs (default 6) of 15 minutes with distinct seeds on one major, each checked
#   finish               compare the free space of / and C: with the start and print the verdict file; it removes nothing (the campaign directory is kept)
#
# Environment: KINGRES_BENCH_CAMPAIGN_DIR (default $HOME/kw-p17camp) is the campaign directory; everything the campaign writes is below it.
# KINGRES_BENCH_SEED_BASE (default 4001) is the base of the seeds: the run k (1, 2, ...) of major M uses base + 100 * (M - 17) + k - 1, so the runs of one major are base+0, base+1, ... on 18 and base+100, base+101, ... on 19, and no two runs share a seed.
#
# The steps trial, selftest and chaos run the real forms of the kingres-bench commands (the cluster glue, design section 22: items G1 to G4, is built). They
# need KINGRESD_BIN (the product's server binary) and KINGRES_PG18 or KINGRES_PG19 in the environment; a command that exits with code 3 means that one of
# these is missing, and this script then says so and exits with 3. They never pretend. Exit codes: 0 ok, 1 a finding or a failed check, 2 usage or refusal,
# 3 a step that cannot run here (KINGRESD_BIN or the PostgreSQL installation is not set).

set -euo pipefail
# shellcheck source=rig/common.sh
. "$(dirname "$0")/rig/common.sh"
# shellcheck source=rig/go-ahead.sh
. "$(dirname "$0")/rig/go-ahead.sh"

here="$(cd "$(dirname "$0")" && pwd)"
cp_dir="$(cd "${here}/../control-plane" && pwd)"
camp="${KINGRES_BENCH_CAMPAIGN_DIR:-${HOME}/kw-p17camp}"
seed_base="${KINGRES_BENCH_SEED_BASE:-4001}"
c_min_free_kb=$((40 * 1024 * 1024))
root_min_free_kb=$((20 * 1024 * 1024))
mem_min_kb=$((6 * 1024 * 1024))

args=()
for a in "$@"; do
  if [ "$a" = "--dry-run" ]; then DRY_RUN=1; else args+=("$a"); fi
done
set -- ${args[@]+"${args[@]}"}
step="${1:-}"
[ -n "${step}" ] || die "usage: campaign.sh [--dry-run] plan|preflight|offline|trial|selftest|chaos|finish [ARGS]"
shift

# the steps that run a cluster need the owner's go-ahead (owner decision of 2026-12-13)
case "${step}" in trial | selftest | chaos) [ "${DRY_RUN}" -eq 1 ] || bench_require_go ;; esac
case "${camp}" in /?*) ;; *) die "the campaign directory must be an absolute path" ;; esac
[ "${camp}" != "/" ] || die "the campaign directory may not be /"
case "${camp}" in /tmp | /tmp/* | /dev/shm | /dev/shm/* | /run | /run/*) die "the campaign directory may not be below /tmp, /dev/shm or /run" ;; esac

free_kb() { df -Pk "$1" | awk 'NR==2 {print $4}'; }
mem_kb() { awk '/^MemAvailable:/ {print $2}' /proc/meminfo; }
# The budget file system (design 5.3 rule 1) is mounted on a directory of its own below the campaign directory: a mount on the campaign directory itself
# would hide kingres-bench, the logs and the verdict file from every later step.
broot="${KINGRES_BENCH_BUDGET_ROOT:-${camp}/budget}"
bench="${camp}/kingres-bench"
logs="${camp}/logs"
verdict="${camp}/verdict.txt"

note() { printf '%s %s\n' "$(date -u +%H:%M:%S)" "$*"; }
record() { [ "${DRY_RUN}" -eq 1 ] || printf '%s %s\n' "$1" "$2" >>"${verdict}"; }

need_built() { [ -x "${bench}" ] || [ "${DRY_RUN}" -eq 1 ] || die "kingres-bench is not built: run the step preflight first"; }

# major_arg checks the argument of the steps that run on one major.
major_arg() {
  case "${1:-}" in 18 | 19) ;; *) die "the major is 18 or 19" ;; esac
}

# logged NAME COMMAND...: runs a command with its output in the log NAME; a failure is recorded and stops the campaign with exit 1.
logged() {
  local name="$1"
  shift
  if [ "${DRY_RUN}" -eq 1 ]; then
    run "$@"
    return 0
  fi
  mkdir -p "${logs}"
  if "$@" >"${logs}/${name}.log" 2>&1; then
    record PASS "${name}"
  else
    record FAIL "${name}"
    note "${name}: FAILED, see ${logs}/${name}.log"
    exit 1
  fi
}

# check_run NAME COMMAND...: like logged, but the exit code 4 of the checker (a key whose linearizability search ran out of states: nothing found, nothing ruled out)
# is a listed INCONCLUSIVE result that does not stop the campaign and does not count as a pass.
check_run() {
  local name="$1" rc=0
  shift
  if [ "${DRY_RUN}" -eq 1 ]; then
    run "$@"
    return 0
  fi
  mkdir -p "${logs}"
  "$@" >"${logs}/${name}.log" 2>&1 || rc=$?
  case "${rc}" in
    0) record PASS "${name}" ;;
    4) record INCONCLUSIVE "${name}"; note "${name}: inconclusive (not counted as a pass); see ${logs}/${name}.log" ;;
    *) record FAIL "${name}"; note "${name}: FAILED, see ${logs}/${name}.log"; exit 1 ;;
  esac
}

# snapshot_free records the free space of C: and of / once, when the first step that runs a cluster begins (after the build and the offline step, whose
# caches are not what the 200 MB limit of design 5.3 rule 2 is about).
snapshot_free() {
  [ "${DRY_RUN}" -eq 1 ] || [ -e "${camp}/root-free-at-start.kb" ] || {
    [ ! -d /mnt/c ] || free_kb /mnt/c >"${camp}/c-free-at-start.kb"
    free_kb / >"${camp}/root-free-at-start.kb"
  }
}

# rig_step runs a command that needs the cluster glue, through the launcher of design 5.3 rules 13 to 15 (empty environment, caches inside the root, no core
# dump, low priority, a timeout), and turns its exit code 3 into a plain statement and its exit code 4 (inconclusive) into a listed result that does not stop
# the campaign and does not count as a pass.
rig_step() {
  local name="$1"
  shift
  local rc=0
  if [ "${DRY_RUN}" -eq 1 ]; then
    run bash "${here}/rig/launch.sh" --root "${broot}" --timeout 3600 -- "$@"
    return 0
  fi
  mkdir -p "${logs}"
  run bash "${here}/rig/launch.sh" --root "${broot}" --timeout 3600 -- "$@" >"${logs}/${name}.log" 2>&1 || rc=$?
  case "${rc}" in
    0) record PASS "${name}"; note "${name}: pass" ;;
    3) record NOTAVAILABLE "${name}"; note "${name}: cannot run here (KINGRESD_BIN or the PostgreSQL installation of the major is not set); see ${logs}/${name}.log"; exit 3 ;;
    4) record INCONCLUSIVE "${name}"; note "${name}: inconclusive (not counted as a pass); see ${logs}/${name}.log" ;;
    *) record FAIL "${name} (exit ${rc})"; note "${name}: FAILED (exit ${rc}); see ${logs}/${name}.log"; exit 1 ;;
  esac
}

case "${step}" in
  plan)
    cat <<EOF
Step        Command                              Expected wall time
preflight   campaign.sh preflight                about 5 min, once
offline     campaign.sh offline                  about 10 min, once
trial       campaign.sh trial                    about 30 min, once
selftest    campaign.sh selftest 18              about 30 min per major
chaos       campaign.sh chaos 18 6               6 runs of 15 min with set-up and checks, about 110 min
selftest    campaign.sh selftest 19              about 30 min
chaos       campaign.sh chaos 19 6               about 110 min
finish      campaign.sh finish                   about 5 min
Total       both majors: about 5 h 30 min, within one heavy slot of at most 6 h
EOF
    ;;

  preflight)
    run mkdir -p "${camp}" "${logs}" "${camp}/gocache" "${camp}/gotmp" "${camp}/tmp" "${broot}"
    [ "${DRY_RUN}" -eq 1 ] || touch "${camp}/.kingres-bench-root" "${broot}/.kingres-bench-root" # the harness marker that launch.sh and clean.sh require
    [ "${DRY_RUN}" -eq 1 ] || : >>"${verdict}"
    [ "$(free_kb /)" -ge "${root_min_free_kb}" ] || die "free space of / is below 20 GB"
    if [ -d /mnt/c ]; then
      [ "$(free_kb /mnt/c)" -ge "${c_min_free_kb}" ] || die "free space of C: is below 40 GB"
    fi
    [ "$(mem_kb)" -ge "${mem_min_kb}" ] || die "MemAvailable is below 6 GiB"
    command -v go >/dev/null 2>&1 || die "go is not on PATH (export PATH=\"\$HOME/kw-pkg/tools/go/bin:\$PATH\")"
    note "building kingres-bench"
    (cd "${cp_dir}" && run env GOCACHE="${camp}/gocache" GOTMPDIR="${camp}/gotmp" go build -o "${bench}" ./cmd/kingres-bench)
    run "${bench}" envcheck -root "${camp}" || note "envcheck: the environment is not yet inside the campaign directory (the launcher sets it for the real steps)"
    record PASS preflight
    note "preflight: pass"
    ;;

  offline)
    need_built
    run mkdir -p "${logs}" "${camp}/gotmp" "${camp}/tmp"
    export GOCACHE="${camp}/gocache" GOTMPDIR="${camp}/gotmp" TMPDIR="${camp}/tmp"
    note "go tests of the harness"
    cd "${cp_dir}"
    logged offline-go go test -count=1 -race ./internal/bench ./internal/chaos ./cmd/kingres-bench
    note "scripts-test.sh"
    logged offline-scripts bash "${here}/test/scripts-test.sh"
    note "dry-run self-test"
    logged offline-selftest "${bench}" selftest -dry-run -seed "${seed_base}"
    record PASS offline
    note "offline: pass"
    ;;

  trial)
    need_built
    snapshot_free
    rig_step trial "${bench}" selftest -trial -root "${broot}"
    ;;

  selftest)
    need_built
    snapshot_free
    major_arg "${1:-}"
    rig_step "selftest-pg${1}" "${bench}" selftest -major "${1}" -root "${broot}" -seed "${seed_base}"
    ;;

  chaos)
    need_built
    snapshot_free
    major_arg "${1:-}"
    n="${2:-6}"
    case "${n}" in '' | *[!0-9]*) die "N is a number" ;; esac
    { [ "${n}" -ge 1 ] && [ "${n}" -le 12 ]; } || die "N is 1 to 12 (the budget of one heavy slot)"
    base=$((seed_base + 100 * (${1} - 17)))
    for ((k = 1; k <= n; k++)); do
      seed=$((base + k - 1))
      rig_step "chaos-pg${1}-seed${seed}" "${bench}" chaos-run -major "${1}" -root "${broot}" -seed "${seed}" -minutes 15 -history "${camp}/hist-pg${1}-${seed}.jsonl" -schedule "${camp}/sched-pg${1}-${seed}.json"
      check_run "check-pg${1}-${seed}" "${bench}" check -history "${camp}/hist-pg${1}-${seed}.jsonl" -linearizable
    done
    ;;

  finish)
    if [ -r "${camp}/c-free-at-start.kb" ] && [ -d /mnt/c ]; then
      moved=$(($(cat "${camp}/c-free-at-start.kb") - $(free_kb /mnt/c)))
      note "free space of C: moved by ${moved} KB since the start (the limit is 204800 KB)"
      [ "${moved}" -le 204800 ] || { record WARN "C: moved by ${moved} KB: other work on this machine also writes to C:, so this is a hint to look, not a verdict (the in-run watcher of design 5.3 rule 2 is the control)"; note "WARNING: C: moved by more than 200 MB; read the in-run records before trusting this"; }
    fi
    if [ -r "${camp}/root-free-at-start.kb" ]; then
      moved=$(($(cat "${camp}/root-free-at-start.kb") - $(free_kb /)))
      note "free space of / moved by ${moved} KB since the start (advisory on a shared machine: the in-run watcher attributes writes to the run, design 5.3 rule 2, decision P17-W1)"
    fi
    [ -r "${verdict}" ] && cat "${verdict}"
    note "the campaign directory ${camp} is kept for the log; remove that one directory by name when the results are copied out"
    ;;

  *)
    die "unknown step ${step}"
    ;;
esac
