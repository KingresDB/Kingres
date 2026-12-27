#!/usr/bin/env bash
#
# kingres/bench/test/scripts-test.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Tests of the harness scripts that need no machine change (design 17, item 3): the scripts in dry-run mode print their commands, which are compared with a
# golden file; the Tier 0 scripts hold none of the host-wide commands; every nemesis script calls the guard; every script carries the licence header;
# clean.sh is a dry run unless --yes is given and refuses a root without the marker.
#
# Usage: scripts-test.sh [--update]    (--update rewrites the golden file)
# It runs nothing but dry runs and acts on a scratch directory that it creates and removes.

set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
bench="$(dirname "${here}")"
golden="${here}/golden-dryrun.txt"
fail=0
bad() { echo "FAIL: $*" >&2; fail=1; }

export KINGRES_BENCH_DEADMAN=setsid # the golden file holds the second form of the dead-man timer, whatever the host has
scratch="$(mktemp -d "${TMPDIR:?set TMPDIR to a directory of your own}/bench-test.XXXXXX")"
trap 'rm -rf -- "${scratch:?}"' EXIT

actual="${scratch}/actual.txt"
{
  for c in \
    "chaos/partition.sh apply rig1 10.0.0.2 10.0.0.3 --heal-after 60" \
    "chaos/partition.sh heal rig1 10.0.0.2" \
    "chaos/netem.sh apply rig1 eth0 100 30 2" \
    "chaos/netem.sh heal rig1 eth0" \
    "chaos/ballast.sh apply rig1 /var/lib/kdata" \
    "chaos/ballast.sh heal rig1 /var/lib/kdata" \
    "chaos/clock.sh apply rig1 10" \
    "chaos/clock.sh heal rig1 -10" \
    "chaos/power.sh off rig1" \
    "rig/budget-fs.sh create /mnt/kb /scratch/kb.img 4294967296" \
    "rig/budget-fs.sh mount /mnt/kb /scratch/kb.img" \
    "rig/budget-fs.sh umount /mnt/kb" \
    "rig/launch.sh --root /mnt/kb --timeout 90 -- pgbench -T 30" \
    "rig/systems.sh --system s4 --connstr host=h1 --root /mnt/kb --out /mnt/kb/out --seconds 30" \
    "rig/systems.sh --system s1b --connstr host=h1 --root /mnt/kb --out /mnt/kb/out --seconds 5"; do
    echo "## ${c}"
    # shellcheck disable=SC2086
    (cd "${bench}" && bash ${c%% *} --dry-run ${c#* }) 2>&1 || echo "(exit $?)"
  done
} > "${actual}"
# The launcher's CPU set depends on the machine; mask it. The absolute path of the scripts is removed by string replacement, not a pattern, so that a
# checkout whose path holds a space gives the same output.
sed -i -E -e "s/taskset -c 0-[0-9]+/taskset -c 0-N/" "${actual}"
content="$(cat "${actual}")"
printf '%s\n' "${content//"${bench}/"/}" > "${actual}"

if [ "${1:-}" = "--update" ]; then
  cp "${actual}" "${golden}"
  echo "golden file updated"
elif ! diff -u "${golden}" "${actual}"; then
  bad "dry-run output differs from the golden file"
fi

# campaign-run.sh and the workloads call scripts by their path: a script that git records without the executable bit fails in a clone on Linux ("Permission denied").
if git -C "${bench}" rev-parse --git-dir >/dev/null 2>&1; then
  noexec="$(git -C "${bench}" ls-files -s -- '*.sh' | awk '$1 == "100644" {print $4}')"
  [ -z "${noexec}" ] || bad "not executable in git: ${noexec}"
fi

# Refusals.
for c in "rig/systems.sh --system s2 --connstr x --root /mnt/kb --out /mnt/kb/o" "rig/systems.sh --system s3 --connstr x --root /mnt/kb --out /elsewhere/o" "rig/systems.sh --system s3 --connstr x --root /mnt/kb --out /mnt/kb/../o" "rig/systems.sh --system s3 --connstr x --root /mnt/kb --out /mnt/kb/o --seconds 61" "rig/systems.sh --system s3 --root /mnt/kb --out /mnt/kb/o"; do
  # shellcheck disable=SC2086
  if (cd "${bench}" && bash ${c%% *} --dry-run ${c#* }) >/dev/null 2>&1; then bad "accepted: ${c}"; fi
done
for c in "chaos/clock.sh apply rig1 601" "chaos/netem.sh apply rig1 lo" "rig/budget-fs.sh create /mnt/kb /scratch/kb.img 4294967297" "rig/budget-fs.sh create / /scratch/kb.img"; do
  # shellcheck disable=SC2086
  if (cd "${bench}" && bash ${c%% *} --dry-run ${c#* }) >/dev/null 2>&1; then bad "accepted: ${c}"; fi
done
# The mount refuses a root that holds something (a mount hides it and the chown changes it), and allows an empty one and one with only the marker (M5).
mkdir -p "${scratch}/root-full" "${scratch}/root-empty" "${scratch}/root-marker"
: > "${scratch}/root-full/precious.txt"
: > "${scratch}/root-marker/.kingres-bench-root"
if (cd "${bench}" && bash rig/budget-fs.sh --dry-run mount "${scratch}/root-full" "${scratch}/kb.img") >/dev/null 2>&1; then bad "budget-fs.sh mount accepted a root that is not empty"; fi
for r in root-empty root-marker; do
  (cd "${bench}" && bash rig/budget-fs.sh --dry-run mount "${scratch}/${r}" "${scratch}/kb.img") >/dev/null 2>&1 || bad "budget-fs.sh mount refused ${r}"
done
# The create works under a temporary name and refuses a leftover one (L5).
: > "${scratch}/kb2.img.partial"
if (cd "${bench}" && bash rig/budget-fs.sh --dry-run create "${scratch}/root-empty" "${scratch}/kb2.img") >/dev/null 2>&1; then bad "budget-fs.sh create ignored an interrupted create"; fi
# Without --dry-run the guard refuses a host that is not listed (and this must not change anything).
if (cd "${bench}" && KINGRES_BENCH_RIG_ENV="${scratch}/none.env" bash chaos/power.sh off nowhere) >/dev/null 2>&1; then bad "power.sh ran on an unlisted host"; fi
if (cd "${bench}" && KINGRES_BENCH_RIG_ENV="${scratch}/none.env" bash chaos/partition.sh apply nowhere 10.0.0.2) >/dev/null 2>&1; then bad "partition.sh ran on an unlisted host"; fi

# The guard also refuses a listed host with the marker when it is a WSL machine.
printf 'RIG_ID=t\nRIG_TIER=tier1\nRIG_HOSTS="rig1 rig2"\n' > "${scratch}/rig.env"
touch "${scratch}/marker"
if grep -qiE 'microsoft|wsl' /proc/version 2>/dev/null; then
  if (cd "${bench}" && KINGRES_BENCH_RIG_ENV="${scratch}/rig.env" KINGRES_BENCH_HOST_MARKER="${scratch}/marker" bash chaos/power.sh off rig1) >/dev/null 2>&1; then
    bad "the guard let a WSL machine through"
  fi
fi

# Tier 0 scripts hold none of the host-wide commands (comments are skipped). fallocate is allowed in budget-fs.sh alone: it allocates the file behind the budget
# file system, which is the harness's own file.
for f in "${bench}"/rig/*.sh; do
  pat='\b(iptables|nft|tc|dmsetup|sysrq-trigger|fallocate)\b|date -s'
  [ "$(basename "${f}")" != budget-fs.sh ] || pat='\b(iptables|nft|tc|dmsetup|sysrq-trigger)\b|date -s'
  if grep -vE '^\s*#' "${f}" | grep -nE "${pat}"; then
    bad "$(basename "${f}") holds a host-wide command"
  fi
done

# Every nemesis script calls the guard and every script has the licence header and strict mode.
for f in "${bench}"/chaos/*.sh; do
  grep -q 'guard_destructive' "${f}" || bad "$(basename "${f}") does not call the guard"
done
for f in "${bench}"/campaign.sh "${bench}"/rig/*.sh "${bench}"/chaos/*.sh "${bench}"/test/*.sh; do
  grep -q 'SPDX-License-Identifier: AGPL-3.0-only' "${f}" || bad "$(basename "${f}") has no licence header"
  grep -q 'Copyright (c) 2026, RooyeKhat Media Co' "${f}" || bad "$(basename "${f}") has no copyright line"
  bash -n "${f}" || bad "$(basename "${f}") does not parse"
done
for f in "${bench}"/rig/*.sh "${bench}"/chaos/*.sh; do
  [ "$(basename "${f}")" = common.sh ] && continue
  grep -q '^set -euo pipefail' "${f}" || bad "$(basename "${f}") lacks strict mode"
done

# campaign.sh: the plan prints, the dry run prints the commands and changes nothing, the refusals refuse.
camp_env="KINGRES_BENCH_CAMPAIGN_DIR=${scratch}/camp"
plan="$(env "${camp_env}" bash "${bench}/campaign.sh" plan)"
case "${plan}" in *"selftest    campaign.sh selftest 18"*"within one heavy slot"*) ;; *) bad "campaign.sh plan prints no plan" ;; esac
dry="$(env "${camp_env}" bash "${bench}/campaign.sh" --dry-run chaos 18 2)"
case "${dry}" in *"chaos-run -major 18"*"-seed 4101"*"-seed 4102"*) ;; *) bad "campaign.sh dry run of chaos shows no distinct seeds: ${dry}" ;; esac
[ ! -e "${scratch}/camp" ] || bad "campaign.sh --dry-run created the campaign directory"
for c in "selftest 20" "chaos 18 0" "chaos 18 13" "chaos 18 x" "nope"; do
  # shellcheck disable=SC2086
  if env "${camp_env}" bash "${bench}/campaign.sh" --dry-run ${c} >/dev/null 2>&1; then bad "campaign.sh accepted: ${c}"; fi
done
if env KINGRES_BENCH_CAMPAIGN_DIR=/tmp/x bash "${bench}/campaign.sh" --dry-run plan >/dev/null 2>&1; then bad "campaign.sh accepted a campaign directory below /tmp"; fi

# clean.sh: refuses without the marker, is a dry run without --yes.
mkdir -p "${scratch}/root/tmp"
if bash "${bench}/rig/clean.sh" --root "${scratch}/root" >/dev/null 2>&1; then bad "clean.sh accepted a root without the marker"; fi
touch "${scratch}/root/.kingres-bench-root"
out="$(bash "${bench}/rig/clean.sh" --root "${scratch}/root")"
case "${out}" in *"would remove"*) ;; *) bad "clean.sh without --yes did not say what it would remove" ;; esac
[ -d "${scratch}/root/tmp" ] || bad "clean.sh without --yes removed something"
bash "${bench}/rig/clean.sh" --root "${scratch}/root" --yes >/dev/null
[ ! -e "${scratch}/root/tmp" ] || bad "clean.sh --yes did not remove tmp"
[ -e "${scratch}/root/.kingres-bench-root" ] || bad "clean.sh removed the marker"
if bash "${bench}/rig/clean.sh" --root / >/dev/null 2>&1; then bad "clean.sh accepted /"; fi

# launch.sh refuses without a timeout and without the marker.
# (the go-ahead file of these calls is a scratch file made here; the scripts of the bench never make one)
printf "test\n" >"${scratch}/test-go"
if bash "${bench}/rig/launch.sh" --root "${scratch}/root" -- true >/dev/null 2>&1; then bad "launch.sh ran without a timeout"; fi
rm -f "${scratch}/root/.kingres-bench-root"
if bash "${bench}/rig/launch.sh" --root "${scratch}/root" --timeout 5 -- true >/dev/null 2>&1; then bad "launch.sh ran in a root without the marker"; fi
# An unmounted root with no directories: refused early (every command but the one that mounts the budget), accepted once the directories exist.
touch "${scratch}/root/.kingres-bench-root"
if KINGRES_BENCH_GO_FILE="${scratch}/test-go" bash "${bench}/rig/launch.sh" --root "${scratch}/root" --timeout 5 -- true >/dev/null 2>&1; then bad "launch.sh ran in a root that is not mounted and has no directories"; fi
if ! KINGRES_BENCH_GO_FILE="${scratch}/test-go" bash "${bench}/rig/launch.sh" --root "${scratch}/root" --timeout 5 -- echo selftest >/dev/null 2>&1; then bad "launch.sh refused the command that mounts the budget"; fi
mkdir -p "${scratch}/root"/{home,tmp,cache,gocache,gotmp,test}
if ! KINGRES_BENCH_GO_FILE="${scratch}/test-go" bash "${bench}/rig/launch.sh" --root "${scratch}/root" --timeout 5 -- true >/dev/null 2>&1; then bad "launch.sh refused a root whose directories exist"; fi
rm -f "${scratch}/root/.kingres-bench-root"

# describe.sh changes nothing and prints key=value lines.
desc="$(bash "${bench}/rig/describe.sh")"
case "${desc}" in *kernel=*) ;; *) bad "describe.sh printed no kernel line" ;; esac

# The owner's go-ahead (rig/go-ahead.sh): without the file no script that runs a cluster starts (exit 2 and the message), with an empty file neither, and a dry run of
# the orchestrator and the plan of the campaign never need it.
nogo="${scratch}/no-go-ahead"
for c in "campaign-run.sh --image x --out ${scratch}/out campaigns/proof.plan" "failover.sh --system s4 --fault P1 --out ${scratch}/o" "w7-move.sh --out ${scratch}/o --bucket-mb 8" "campaign.sh trial" "campaign.sh selftest 18" "campaign.sh chaos 18 1"; do
  rc=0
  # shellcheck disable=SC2086
  msg="$(KINGRES_BENCH_GO_FILE="${nogo}" bash "${bench}"/${c} 2>&1)" || rc=$?
  if [ "${rc}" -ne 2 ] || [[ "${msg}" != *"has not allowed"* ]]; then bad "${c%% *} started without the go-ahead file (exit ${rc})"; fi
done
# The other scripts that start a system, a cluster or a load refuse too. The system scripts run against a stub `docker` that records its calls: with no go-ahead
# file the only call allowed is the image check that common.sh makes when it is sourced; any other call means a container, a network or a volume was started.
stubbin="${scratch}/stubbin"
mkdir -p "${stubbin}"
# shellcheck disable=SC2016 # the stub script expands them when it runs
printf '#!/bin/sh\necho "$*" >>"${STUB_DOCKER_LOG:?}"\nexit 0\n' >"${stubbin}/docker"
chmod +x "${stubbin}/docker"
stublog="${scratch}/docker.log"
: >"${stublog}"
for c in "systems/s1-postgres.sh up" "systems/s2-patroni.sh up" "systems/kingres-cluster.sh up --servers 3" "systems/s3-kingres-single.sh up" "systems/s4-kingres-cluster.sh up" "systems/kingres-cluster.sh add-server 4" "systems/kingres-cluster.sh rebalance" \
  "single.sh /nonexistent 55432 ${scratch}/single" "workloads/w01-single-key/run.sh --connstr x --out ${scratch}/w1" "workloads/w02a-routed-tpcb/run.sh --connstr x --out ${scratch}/w2" \
  "workloads/w03-remote-share/run.sh --connstr x --out ${scratch}/w3" "workloads/w04-joins/run.sh --connstr x --out ${scratch}/w4" "workloads/w05-analytics/run.sh --connstr x --out ${scratch}/w5" \
  "workloads/w06-bulk-load/run.sh --connstr x --out ${scratch}/w6" "w10-rebalance.sh --out ${scratch}/w10 --kind weight" "w9-failover.sh --system s2 --fault P1 --out ${scratch}/w9" "workloads/w09-wallet/run.sh --connstr x --out ${scratch}/w9wl" "rig/systems.sh --system s1b --connstr x --root /mnt/kb --out /mnt/kb/o --seconds 5"; do
  rc=0
  # shellcheck disable=SC2086
  msg="$(PATH="${stubbin}:${PATH}" STUB_DOCKER_LOG="${stublog}" KGB_IMAGE=stub:1 KGB_DATA="${scratch}/kgbdata" KINGRES_BENCH_GO_FILE="${nogo}" bash "${bench}"/${c} 2>&1)" || rc=$?
  if [ "${rc}" -ne 2 ] || [[ "${msg}" != *"has not allowed"* ]]; then bad "${c%% *} started without the go-ahead file (exit ${rc}): ${msg}"; fi
done
if [ -n "$(grep -vE '^image inspect' "${stublog}" || true)" ]; then bad "a system script called docker beyond the image check without the go-ahead file: $(grep -vE '^image inspect' "${stublog}" | head -3)"; fi
[ ! -e "${scratch}/kgbdata" ] || bad "a system script made its data directory without the go-ahead file"
# launch.sh refuses without the file too (after the marker and timeout checks, and not in a dry run).
touch "${scratch}/root/.kingres-bench-root"
rc=0
msg="$(KINGRES_BENCH_GO_FILE="${nogo}" bash "${bench}/rig/launch.sh" --root "${scratch}/root" --timeout 5 -- echo x 2>&1)" || rc=$?
if [ "${rc}" -ne 2 ] || [[ "${msg}" != *"has not allowed"* ]]; then bad "launch.sh started a command without the go-ahead file (exit ${rc})"; fi
rm -f "${scratch}/root/.kingres-bench-root"
# Static check: every script under bench that holds a start word must call the gate (bench_require_go or guard_go) or be listed here as a script that only
# stops, cleans, prints, heals or is run inside a container that a gated script started. A new starting script fails this test until it carries the gate.
not_starting=" test/scripts-test.sh test/campaign-run-test.sh test/workloads-smoke.sh rig/go-ahead.sh systems/patroni-entry.sh rig/clean.sh rig/budget-fs.sh rig/describe.sh "
while IFS= read -r f; do
  f="${f#./}"
  case "${not_starting}" in *" ${f} "*) continue ;; esac
  if grep -qE 'initdb|pg_ctl|pgbench|docker (run|compose)|docker exec|kingresd|patroni|fallocate|iptables|tc qdisc|date -s|sysrq|systemd-run|exec "\$' "${bench}/${f}"; then
    grep -qE 'bench_require_go|guard_go|common/lib.sh|rig/launch.sh|exec "\$\{here\}/kingres-cluster.sh"' "${bench}/${f}" || bad "${f} starts something but carries no go-ahead gate"
  fi
done < <(cd "${bench}" && find . -name '*.sh' | sort)
for f in campaign-run.sh campaign.sh failover.sh w7-move.sh single.sh rig/launch.sh rig/systems.sh systems/common.sh systems/s1-postgres.sh systems/s2-patroni.sh systems/kingres-cluster.sh workloads/common/lib.sh chaos/ballast.sh chaos/clock.sh chaos/netem.sh chaos/partition.sh chaos/power.sh; do
  grep -qE '^[^#]*(bench_require_go|guard_go)' "${bench}/${f}" || bad "${f} does not call the go-ahead gate"
done
: >"${nogo}"
if KINGRES_BENCH_GO_FILE="${nogo}" bash "${bench}/campaign.sh" trial >/dev/null 2>&1; then bad "an empty go-ahead file was accepted"; fi
KINGRES_BENCH_GO_FILE="${nogo}" bash "${bench}/campaign-run.sh" --dry-run --image x --out "${scratch}/out" "${bench}/campaigns/proof.plan" >/dev/null || bad "the dry run of the orchestrator needs the go-ahead"
KINGRES_BENCH_GO_FILE="${nogo}" bash "${bench}/campaign.sh" plan >/dev/null || bad "the plan step needs the go-ahead"

# The orchestrator of the comparison campaign: restarts after a violation and the checks of the machine, against stubs (nothing is started).
bash "${here}/campaign-run-test.sh" || bad "campaign-run-test.sh failed"

# Every script is clean under shellcheck, including the workload runners and the entry script. The check is skipped, and says so, where shellcheck is not
# installed.
if command -v shellcheck >/dev/null 2>&1; then
  mapfile -t all_scripts < <(cd "${bench}" && find . -name '*.sh' | sort)
  (cd "${bench}" && shellcheck -x -P SCRIPTDIR -S style "${all_scripts[@]}") || bad "shellcheck reports findings"
else
  echo "scripts-test: shellcheck is not installed, that check is skipped" >&2
fi

if [ "${fail}" -ne 0 ]; then
  echo "scripts-test: FAILED" >&2
  exit 1
fi
echo "scripts-test: ok"
