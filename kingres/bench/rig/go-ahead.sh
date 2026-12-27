#!/usr/bin/env bash
#
# kingres/bench/rig/go-ahead.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# The owner's go-ahead (owner decision of 2026-12-13: no benchmark, chaos, trial, self-test, failover or A/A run starts until the owner allows tests again). It is sourced,
# never run. bench_require_go refuses (exit 2) unless the go-ahead file exists and is not empty. The file is made by the owner (or by the main session on the owner's word)
# and holds one line that says who allowed what and when; it is never made by a script of the bench. Its path is KINGRES_BENCH_GO_FILE, by default ~/.kingres-bench-go.
# A dry run, the plan, the offline checks and the draft report never need it.
#
# Every script that starts a system, a cluster, a load or a fault calls it: campaign-run.sh, campaign.sh (trial, selftest, chaos), failover.sh, w7-move.sh,
# single.sh, systems/common.sh (kgb_net_up and kgb_client_up, so every `up`), the `up`, `add-server` and `rebalance` commands of the system scripts,
# workloads/common/lib.sh (every workload runner), rig/systems.sh and rig/launch.sh (not in a dry run), and the `apply` of the chaos scripts through guard_go.
# Scripts that only stop, clean, describe or print (down, status, connstr, clean.sh, describe.sh, budget-fs.sh, `heal`) start nothing and need no go-ahead.
# test/scripts-test.sh fails when a starting script lacks the call.
#
# Limit: this guards against accidents, not against a determined person. Any non-empty file at the path is accepted (KINGRES_BENCH_GO_FILE can name any such
# file), and nothing checks who made it. In the client container the file is mounted read-only at /etc/kingres-bench-go (kgb_client_up) and the runners there
# read it through KINGRES_BENCH_GO_FILE.

set -euo pipefail

bench_go_file() { printf '%s' "${KINGRES_BENCH_GO_FILE:-${HOME}/.kingres-bench-go}"; }

bench_require_go() {
  local f
  f="$(bench_go_file)"
  if [ ! -s "${f}" ]; then
    echo "refused: the owner has not allowed benchmark, chaos or failover runs (no go-ahead file at ${f}, or it is empty)" >&2
    exit 2
  fi
}
