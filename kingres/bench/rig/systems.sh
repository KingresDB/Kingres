#!/usr/bin/env bash
#
# kingres/bench/rig/systems.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# The workload smoke of the self-test (design 17.4) against ONE already running system of the Tier 0 rig: S1b (a plain instance with none of the KingresDB
# extensions preloaded), S3 (one KingresDB server) or S4 (the product's own three-server, three-group cluster). It runs W1, W2a and W6 for a few seconds each at
# the Tier 0 size of design 5.3 rule 5 (kv at most 200,000 rows, pgbench scale at most 5, at most 16 clients, at most 200 transactions per second), every one
# through rig/launch.sh (rule 13 to 15), and writes each workload's summary below DIR.
#
# Starting the system is not done here: the connection string comes from whatever formed it (the cluster glue of the campaign, design section 22). The three
# systems never run together (rule 5): the caller runs this script once per system, one after the other.
#
# W4 (the join paths) runs at a smaller size and for 3 seconds a run (seven scripts, each with and without its switch, with 1 and 4 clients), so its step takes a few minutes.
#
# Usage: systems.sh [--dry-run] --system s1b|s3|s4 --connstr STR --root DIR --out DIR [--seconds 30]

set -euo pipefail
# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"
here="$(cd "$(dirname "$0")" && pwd)"
wl="$(dirname "${here}")/workloads"

system="" connstr="" root="" out="" seconds=30
while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) DRY_RUN=1; shift ;;
    --system) system="${2:?}"; shift 2 ;;
    --connstr) connstr="${2:?}"; shift 2 ;;
    --root) root="${2:?}"; shift 2 ;;
    --out) out="${2:?}"; shift 2 ;;
    --seconds) seconds="${2:?}"; shift 2 ;;
    *) die "unknown option $1" ;;
  esac
done
case "${system}" in s1b | s3 | s4) ;; *) die "--system is s1b, s3 or s4 (one system at a time)" ;; esac
{ [ -n "${connstr}" ] && [ -n "${root}" ] && [ -n "${out}" ]; } || die "usage: systems.sh [--dry-run] --system s1b|s3|s4 --connstr STR --root DIR --out DIR [--seconds 30]"
case "${seconds}" in '' | *[!0-9]*) die "--seconds must be a number" ;; esac
{ [ "${seconds}" -ge 1 ] && [ "${seconds}" -le 60 ]; } || die "--seconds is 1 to 60 (per-transaction logs are allowed only for runs of at most 60 seconds, rule 5)"
case "${out}" in "${root}"/*) ;; *) die "--out must be below --root: nothing is written outside the budget" ;; esac
# a ".." component would leave the root although the prefix matches (review L4)
case "/${out}/${root}/" in */../* | */./*) die "--out and --root may not hold . or .. components" ;; esac
# The connection string always asks for TLS where the system has it (design F5); the smoke on a plain local instance of S1b uses a socket, so it is not forced.

[ "${DRY_RUN}" -eq 1 ] || bench_require_go # the owner's go-ahead (a dry run only prints the commands)

dist=()
case "${system}" in s3 | s4) dist=(--distributed) ;; esac
timeout_s=$((seconds * 3 + 120))

step() {
  local name="$1"
  shift
  note "${system}: ${name}"
  run mkdir -p "${out}/${system}"
  run bash "${here}/launch.sh" --root "${root}" --timeout "${timeout_s}" -- bash "$@" --connstr "${connstr}" --out "${out}/${system}/${name}" --seconds "${seconds}"
}
note() { printf '%s\n' "$*" >&2; }

step w1 "${wl}/w01-single-key/run.sh" --rows 100000 --clients 4 --rate 100 --mix 90/10 ${dist[@]+"${dist[@]}"}
step w2a "${wl}/w02a-routed-tpcb/run.sh" --scale 2 --clients 4 --rate 100 ${dist[@]+"${dist[@]}"}
step w6 "${wl}/w06-bulk-load/run.sh" --rows 100000 --streams 4 --multirow-tx 100 ${dist[@]+"${dist[@]}"}

# W4 at the smoke size: the seconds of one pgbench run are 3 (a script runs with and without its switch, with 1 and 4 clients), and the step has its own time limit
seconds=3 timeout_s=900
step w4 "${wl}/w04-joins/run.sh" --rows 40000 --clients 4 ${dist[@]+"${dist[@]}"}
