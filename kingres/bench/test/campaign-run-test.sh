#!/usr/bin/env bash
#
# kingres/bench/test/campaign-run-test.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Tests of the orchestrator campaign-run.sh with a stubbed docker, stubbed cell scripts and a stubbed /proc: what happens when it is started again after a violation
# (no evidence is written over, a violated repetition is never run again, the cell goes on) and when the machine is not fit (the check is repeated, then the
# repetition is invalid and is not run). Nothing is started; everything happens in a scratch directory that the test makes and removes.
#
# Usage: campaign-run-test.sh    (TMPDIR set to a directory of your own)

set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
bench="$(dirname "${here}")"
fail=0
bad() { echo "FAIL: $*" >&2; fail=1; }
scratch="$(mktemp -d "${TMPDIR:?set TMPDIR to a directory of your own}/campaign-test.XXXXXX")"
trap 'rm -rf -- "${scratch:?}"' EXIT

# a bench tree with the real orchestrator and go-ahead gate, and stubs for everything it starts
tree="${scratch}/bench" stubs="${scratch}/stubs" proc="${scratch}/proc" home="${scratch}/home"
mkdir -p "${tree}/rig" "${tree}/systems" "${stubs}" "${proc}" "${home}/bin"
cp "${bench}/campaign-run.sh" "${tree}/"
cp "${bench}/rig/go-ahead.sh" "${tree}/rig/"
printf '#!/bin/sh\necho hostname=secret-host\necho kernel=stub\n' >"${tree}/rig/describe.sh"
printf '#!/bin/sh\necho build_image=stub\n' >"${tree}/rig/describe-run.sh"
cp "${bench}/systems/versions.lock" "${tree}/systems/"
printf 'kgb_client_stop_loads() { :; }\n' >"${tree}/systems/common.sh"
# the cell script: the n-th call behaves as the n-th word of the file "plan_of_calls" (ok, violation, fail)
cat >"${tree}/w9-failover.sh" <<'CELL'
#!/usr/bin/env bash
out=""; while [ $# -gt 0 ]; do case "$1" in --out) out="$2"; shift 2 ;; *) shift ;; esac; done
n=$(($(cat "${STUB_STATE}/calls" 2>/dev/null || echo 0) + 1)); echo "${n}" >"${STUB_STATE}/calls"
what="$(cut -d' ' -f"${n}" "${STUB_STATE}/plan_of_calls")"
mkdir -p "${out}"
case "${what}" in
  violation) printf 'check_violations\t8\tfindings\n' >"${out}/summary.tsv"; echo '{"examples":["call '"${n}"'"]}' >"${out}/check.json"; exit 2 ;;
  ok) printf 'check_violations\t0\tfindings\n' >"${out}/summary.tsv" ;;
  *) exit 2 ;;
esac
CELL
cp "${tree}/w9-failover.sh" "${tree}/w10-rebalance.sh"
printf '#!/bin/sh\ncase "$*" in *Id*) echo sha256:0123456789abcdef0123 ;; esac\nexit 0\n' >"${stubs}/docker"
printf '#!/bin/sh\necho 32\n' >"${stubs}/nproc"
printf '#!/bin/sh\necho "report"\n' >"${stubs}/kingres-bench"
# heavy.sh of the project: one free slot; the n-th call can change the load or the swap of the stubbed /proc
cat >"${home}/bin/heavy.sh" <<'HEAVY'
#!/usr/bin/env bash
n=$(($(cat "${STUB_STATE}/heavy" 2>/dev/null || echo 0) + 1)); echo "${n}" >"${STUB_STATE}/heavy"
[ ! -f "${STUB_STATE}/on_heavy" ] || . "${STUB_STATE}/on_heavy"
echo "slot1: free"
HEAVY
chmod +x "${stubs}"/* "${home}/bin/heavy.sh"
machine() { # machine LOAD SWAP_FREE_KB
  printf '%s 0 0 1/1 1\n' "$1" >"${proc}/loadavg"
  printf 'MemTotal: 33000000 kB\nMemAvailable: 30000000 kB\nSwapTotal: 8000000 kB\nSwapFree: %s kB\n' "$2" >"${proc}/meminfo"
}
printf 'test\n' >"${scratch}/go"

run() { # run NAME PLANLINE CALLS...: a fresh state unless the out directory exists
  local name="$1" line="$2"; shift 2
  state="${scratch}/state-${name}" out="${scratch}/out-${name}"
  mkdir -p "${state}"
  rm -f "${state}/calls" "${state}/heavy"
  printf '%s\n' "$*" >"${state}/plan_of_calls"
  printf '%s\n' "${line}" >"${state}/plan"
  PATH="${stubs}:${PATH}" HOME="${home}" STUB_STATE="${state}" STUB_PROC="${proc}" KGB_PROC="${proc}" KGB_DATA="${scratch}/data" KGB_PIN="${pin:-1}" \
    KINGRES_BENCH_GO_FILE="${scratch}/go" KINGRES_BENCH_BIN="${stubs}/kingres-bench" PRECHECK_WAIT="${wait_s:-0}" PRECHECK_INTERVAL=1 PROOF="${proof:-0}" \
    bash "${tree}/campaign-run.sh" --image stub:1 --out "${out}" "${state}/plan" >"${state}/log" 2>&1 || true
}
calls() { cat "${state}/calls" 2>/dev/null || echo 0; }
cell() { echo "${out}/cells/w9fo__s2__floor-P4"; }
line='fw s2 P4 floor 3 -- --seconds 1'

# B1 and M6: a violation is the result of its repetition and the cell goes on to all its repetitions
machine 0.10 8000000
run b1 "${line}" violation ok violation
[ "$(calls)" = 3 ] || bad "B1: 3 repetitions were to run, $(calls) calls: $(cat "${state}/log")"
[ -f "$(cell)/rep1-failed1/check.json" ] && [ -f "$(cell)/rep3-failed1/check.json" ] && [ -f "$(cell)/rep2/meta.json" ] || bad "B1: the results of the three repetitions are not kept: $(ls "$(cell)")"
first="$(cat "$(cell)/rep1-failed1/check.json" "$(cell)/rep1-failed1/meta.json")"
# started again: nothing runs, nothing changes (the old orchestrator ran the violated repetition again and then deleted its evidence)
run b1 "${line}" fail fail fail
[ "$(calls)" = 0 ] || bad "B1: a restart ran a settled repetition again ($(calls) calls)"
[ "$(cat "$(cell)/rep1-failed1/check.json" "$(cell)/rep1-failed1/meta.json")" = "${first}" ] || bad "B1: the evidence of the violation changed"

# B1: failures before and after a restart get directories of their own
run b1f "${line}" fail fail fail
[ "$(calls)" = 3 ] || bad "B1 failures: three tries, $(calls) calls"
run b1f "${line}" violation ok ok
for d in rep1-failed1 rep1-failed2 rep1-failed3 rep1-failed4; do [ -f "$(cell)/${d}/meta.json" ] || bad "B1 failures: ${d} is missing: $(ls "$(cell)")"; done
grep -q '"kind":"violation"' "$(cell)/rep1-failed4/meta.json" || bad "B1 failures: the violation after the restart is not the fourth directory"
grep -q '"kind":"failure"' "$(cell)/rep1-failed1/meta.json" || bad "B1 failures: the first failure was written over"

# B1: a directory that a stopped orchestrator left with a violation in it is kept as the violation of its repetition, not removed and not run again
mkdir -p "${scratch}/out-b1l/cells/w9fo__s2__floor-P4/rep1"
printf 'check_violations\t2\tfindings\n' >"${scratch}/out-b1l/cells/w9fo__s2__floor-P4/rep1/summary.tsv"
run b1l "${line}" ok ok
[ "$(calls)" = 2 ] || bad "B1 leftover: repetitions 2 and 3 only, $(calls) calls"
grep -q '"kind":"violation"' "$(cell)/rep1-failed1/meta.json" 2>/dev/null || bad "B1 leftover: the violation was not kept: $(ls "$(cell)")"

# B2: a machine that stays unfit: the repetitions are recorded as invalid with the reason and are not run
machine 11.76 8000000
run b2 "${line}" ok ok ok
[ "$(calls)" = 0 ] || bad "B2: a repetition ran on an unfit machine ($(calls) calls)"
for r in 1 2 3; do grep -q '"valid":false,"reason":"load average 11.76 is not below 2"' "$(cell)/rep${r}-invalid1/meta.json" 2>/dev/null || bad "B2: rep${r} is not recorded as invalid with the reason: $(ls "$(cell)")"; done
grep -rq '"valid":true' "${out}/cells" && bad "B2: an unfit machine gave a valid result"
# the same for a rebalance cell
run b2rb 'rb s4 weight 1 -- --before 1' ok
[ "$(calls)" = 0 ] && [ -f "${out}/cells/w10__s4__weight/rep1-invalid1/meta.json" ] || bad "B2: the rebalance cell has no precheck"

# B2: the check is repeated: the load falls while the orchestrator waits
machine 9.00 8000000
mkdir -p "${scratch}/state-b2w"
cat >"${scratch}/state-b2w/on_heavy" <<'HOOK'
[ "$(cat "${STUB_STATE}/heavy")" -lt 2 ] || printf '0.20 0 0 1/1 1\n' >"${STUB_PROC}/loadavg"
HOOK
wait_s=30 run b2w 'fw s2 P4 floor 1 -- --seconds 1' ok
[ "$(calls)" = 1 ] && grep -q '"valid":true' "$(cell)/rep1/meta.json" 2>/dev/null || bad "B2: the precheck was not repeated: $(cat "${state}/log")"

# B2: swap that grows during the run makes the repetition invalid; it is run again, three times in all
machine 0.10 8000000
mkdir -p "${scratch}/state-b2s"
cat >"${scratch}/state-b2s/on_heavy" <<'HOOK'
n="$(cat "${STUB_STATE}/heavy")"
if [ $((n % 2)) = 0 ]; then free=7000000; else free=8000000; fi
sed -i "s/^SwapFree: .*/SwapFree: ${free} kB/" "${STUB_PROC}/meminfo"
HOOK
run b2s 'fw s2 P4 floor 1 -- --seconds 1' ok ok ok
[ "$(calls)" = 3 ] || bad "B2 swap: three tries, $(calls) calls: $(cat "${state}/log")"
grep -q 'swap in use grew by 1000000 kB' "$(cell)/rep1-invalid1/meta.json" 2>/dev/null && [ -f "$(cell)/rep1-invalid3/meta.json" ] || bad "B2 swap: not recorded: $(ls "$(cell)")"
grep -rq '"valid":true' "${out}/cells" && bad "B2 swap: a repetition with swap growth is valid"

# B3, M4: the label of the result directory, no host name, the pins; B5: the cell of the proxy client has its own id, and a proxy image without a digest is refused
machine 0.10 8000000
run b3 'fw s2 P4 floor 1 -- --client haproxy' ok
if grep -Eq '^HAPROXY_IMAGE=[^ ]+@sha256:' "${tree}/systems/versions.lock"; then :; else
  [ "$(calls)" = 0 ] && grep -q 'has no digest' "${state}/log" || bad "B5: a measured run with an unpinned proxy image was not refused: $(cat "${state}/log")"
fi
proof=1 run b3p 'fw s2 P4 floor 1 -- --client haproxy' ok
[ -f "${out}/cells/w9fo__s2__floor-haproxy-P4/rep1/meta.json" ] || bad "B5: no cell of the proxy client: $(cat "${state}/log")"
label="${out}/label.txt"
grep -Eq '^label: one (developer machine, WSL2|machine, Linux \(not WSL2\)), not a production benchmark$' "${label}" || bad "B3: label.txt has no label: $(head -1 "${label}")"
grep -q 'hostname\|secret-host' "${label}" && bad "B3: label.txt holds the host name"
printf '#!/bin/sh\necho 8\n' >"${stubs}/nproc"
run m4 'fw s2 P4 floor 1 -- --seconds 1' ok
[ "$(calls)" = 0 ] && grep -q 'need 24 CPUs' "${state}/log" || bad "M4: the default pins were not asked for on 8 CPUs: $(cat "${state}/log")"
pin=0 run m4b 'fw s2 P4 floor 1 -- --seconds 1' ok
[ "$(calls)" = 1 ] || bad "M4: KGB_PIN=0 did not run: $(cat "${state}/log")"

# N1: the refusal of a proxy image without a digest holds with the real plan of the campaign, and with a line after the proxy line (the first version piped the list
# into grep -q and never refused unless the proxy line was the last one)
printf '#!/bin/sh\necho 32\n' >"${stubs}/nproc"
machine 0.10 8000000
sed -i 's|^HAPROXY_IMAGE=.*|HAPROXY_IMAGE=docker.io/library/haproxy:3.0|' "${tree}/systems/versions.lock"
refused() { # refused NAME PLANFILE
  local name="$1"
  state="${scratch}/state-${name}" out="${scratch}/out-${name}"
  mkdir -p "${state}"
  rc=0
  PATH="${stubs}:${PATH}" HOME="${home}" STUB_STATE="${state}" KGB_PROC="${proc}" KINGRES_BENCH_GO_FILE="${scratch}/go" KINGRES_BENCH_BIN="${stubs}/kingres-bench" \
    PRECHECK_WAIT=0 PROOF=0 bash "${tree}/campaign-run.sh" --image stub:1 --out "${out}" "$2" >"${state}/log" 2>&1 || rc=$?
  [ "${rc}" = 2 ] && grep -q 'has no digest' "${state}/log" && [ ! -e "${out}/label.txt" ] || bad "N1 ${name}: not refused (exit ${rc}): $(sed -n 1,5p "${state}/log")"
}
for i in 1 2 3 4 5; do refused "n1real${i}" "${bench}/campaigns/issue119.plan"; done
{ echo "fw s2 P4 floor 1 -- --client haproxy"; for i in $(seq 1 400); do echo "rb s4 weight-${i} 1 -- --before 1"; done; } >"${scratch}/long.plan"
refused n1after "${scratch}/long.plan"
sed -i "s|^HAPROXY_IMAGE=.*|HAPROXY_IMAGE=docker.io/library/haproxy:3.0@sha256:$(printf '0%.0s' $(seq 1 64))|" "${tree}/systems/versions.lock"
run n1pin 'fw s2 P4 floor 1 -- --client haproxy' ok
[ "$(calls)" = 1 ] || bad "N1: a pinned proxy image was refused: $(cat "${state}/log")"
grep -q '^project_campaign=yes$' "${out}/label.txt" && bad "N2: a run that did not say it is the project's campaign is marked as it"
KGB_PROJECT_CAMPAIGN=1 run n2 'fw s2 P4 floor 1 -- --seconds 1' ok
if [ -e /dev/watchdog ]; then [ "$(calls)" = 0 ] || bad "N2: the campaign ran with a watchdog device present"
else grep -q '^project_campaign=yes$' "${out}/label.txt" || bad "N2: the project's campaign is not marked in label.txt: $(cat "${state}/log")"; fi

if [ "${fail}" -ne 0 ]; then echo "campaign-run-test: FAILED" >&2; exit 1; fi
echo "campaign-run-test: ok"
