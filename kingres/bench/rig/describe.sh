#!/usr/bin/env bash
#
# kingres/bench/rig/describe.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Describes the machine in key=value lines, read-only (design 7.2, "rig"). The output is hashed into the run descriptor, so a change of hardware, kernel
# or setting shows as a different rig. It changes nothing.
#
# Usage: describe.sh [DATA_DIR]

set -euo pipefail

data_dir="${1:-/}"

kv() { printf '%s=%s\n' "$1" "$2"; }
first() { [ -r "$1" ] && head -n 1 "$1" || echo "unavailable"; }

kv hostname "$(hostname 2>/dev/null || echo unknown)"
kv kernel "$(uname -sr)"
kv machine "$(uname -m)"
kv cpu_model "$(awk -F': ' '/model name/ {print $2; exit}' /proc/cpuinfo 2>/dev/null || echo unknown)"
kv cpu_count "$(nproc 2>/dev/null || echo unknown)"
kv mem_total_kb "$(awk '/^MemTotal:/ {print $2}' /proc/meminfo 2>/dev/null || echo unknown)"
kv thp "$(first /sys/kernel/mm/transparent_hugepage/enabled)"
kv governor "$(first /sys/devices/system/cpu/cpu0/cpufreq/scaling_governor)"
kv swappiness "$(first /proc/sys/vm/swappiness)"
kv dirty_ratio "$(first /proc/sys/vm/dirty_ratio)"
kv data_dir_fs "$(df -PT "${data_dir}" 2>/dev/null | awk 'NR==2 {print $2}' || echo unknown)"
kv core_pattern "$(first /proc/sys/kernel/core_pattern)"
kv proc_version_wsl "$(grep -qiE 'microsoft|wsl' /proc/version 2>/dev/null && echo yes || echo no)"
