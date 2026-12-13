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
