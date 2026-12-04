#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-memory-host.sh
#
# Tests the root script of the huge pages (packaging/host/kingres-memory-host.sh) against a fake root: the refusals, the idempotence, the
# read-back and the release. It changes nothing outside a directory it makes below $TMPDIR (or the directory given as the first argument).
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
script="${here}/../host/kingres-memory-host.sh"
work="${1:-$(mktemp -d "${TMPDIR:-.}/kmh.XXXXXX")}"
mkdir -p "${work}"
fail=0
ok() { echo "ok: $*"; }
bad() { echo "FAIL: $*"; fail=1; }

fake() { # total free rsvd
  rm -rf "${work}/root"
  mkdir -p "${work}/root/proc/sys/vm" "${work}/root/etc/sysctl.d"
  printf 'MemTotal: 1000000 kB\nHugePages_Total: %s\nHugePages_Free: %s\nHugePages_Rsvd: %s\nHugePages_Surp: 0\nHugepagesize: 2048 kB\n' "$1" "$2" "$3" > "${work}/root/proc/meminfo"
  echo "$1" > "${work}/root/proc/sys/vm/nr_hugepages"
  echo 60 > "${work}/root/proc/sys/vm/swappiness"
}
run() { KINGRES_HOST_ROOT="${work}/root" "${script}" "$@"; }

fake 100 90 5
out="$(run check)"
echo "${out}" | grep -q '^in_use_pages 15$' && ok "check: pages in use are total - free + reserved" || bad "check: ${out}"
echo "${out}" | grep -q '^vm.swappiness 60$' && ok "check: swappiness" || bad "check: swappiness"

if run reserve --pages 10 >/dev/null 2>&1; then bad "a reservation below the pages in use was accepted"; else ok "refused below the pages in use"; fi
if run reserve --pages abc >/dev/null 2>&1; then bad "a text was accepted as pages"; else ok "refused a text"; fi
if run reserve >/dev/null 2>&1; then bad "no --pages was accepted"; else ok "refused without --pages"; fi
# 60 percent of 1000000 kB is 600000 kB: 292 pages of 2048 kB; 293 is refused even with --force.
if run reserve --pages 293 --force >/dev/null 2>&1; then bad "above 60 percent of the memory was accepted with --force"; else ok "refused above 60 percent even with --force"; fi
if KINGRES_HOST_NEED_PAGES=100 run reserve --pages 200 >/dev/null 2>&1; then bad "more than 1.25 times the need was accepted"; else ok "refused above 1.25 times the need"; fi
KINGRES_HOST_NEED_PAGES=100 run reserve --pages 200 --force >/dev/null && ok "--force lifts the need limit" || bad "--force refused"

run reserve --pages 150 --dry-run > "${work}/dry.txt"
[ "$(cat "${work}/root/proc/sys/vm/nr_hugepages")" = "200" ] && [ ! -e "${work}/root/etc/sysctl.d/90-kingres-hugepages.conf.dry" ] && ok "--dry-run changes nothing" || bad "dry run"

fake 100 90 5
run reserve --pages 120 > "${work}/r1.txt"
grep -qx 'vm.nr_hugepages = 120' "${work}/root/etc/sysctl.d/90-kingres-hugepages.conf" && [ "$(cat "${work}/root/proc/sys/vm/nr_hugepages")" = "120" ] && ok "reserve writes the file and the value" || bad "reserve"
grep -q 'restart the instances' "${work}/r1.txt" && ok "reserve says that the instances must be restarted" || bad "no restart note"
run reserve --pages 120 | grep -q 'already reserved' && ok "a second run with the same value does nothing" || bad "not idempotent"

run release > "${work}/rel.txt"
[ ! -e "${work}/root/etc/sysctl.d/90-kingres-hugepages.conf" ] && [ "$(cat "${work}/root/proc/sys/vm/nr_hugepages")" = "15" ] && ok "release removes the file and sets the pages in use, never below" || bad "release"

rm -f "${work}/root/proc/sys/vm/nr_hugepages"
if run reserve --pages 20 >/dev/null 2>&1; then bad "a kernel without nr_hugepages was accepted"; else ok "refused without nr_hugepages"; fi

if [ "$(id -u)" -ne 0 ] && "${script}" reserve --pages 20 >/dev/null 2>&1; then bad "a non-root run reserved"; else ok "a run without root is refused"; fi

rm -rf "${work}/root" "${work}"/*.txt
[ "${fail}" -eq 0 ] && echo "all memory-host checks passed" || { echo "memory-host checks FAILED"; exit 1; }
