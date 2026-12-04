#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres-memory-host.sh: the huge pages of a host, for KingresDB (phase 20, design section 16). Run by an operator as root, never by kingresd.
# It is installed owned by root, mode 0755, in a root-owned directory that the service cannot write.
#
#   kingres-memory-host.sh check                         print the report (needs no root)
#   kingres-memory-host.sh reserve --pages N [--dry-run] [--force]
#                                                        write /etc/sysctl.d/90-kingres-hugepages.conf and apply it
#   kingres-memory-host.sh release                       remove the file and set the value to what is in use, never below
#
# It never touches PostgreSQL, the configuration or the data, and never restarts anything: the instances must be restarted to use new pages
# (huge_pages = try maps them). KINGRES_HOST_ROOT names another root (the tests); with it set the script acts as root and runs no sysctl.
set -euo pipefail

ROOT="${KINGRES_HOST_ROOT:-}"
CONF="${ROOT}/etc/sysctl.d/90-kingres-hugepages.conf"
MEMINFO="${ROOT}/proc/meminfo"
NRHP="${ROOT}/proc/sys/vm/nr_hugepages"

die() { echo "kingres-memory-host: $*" >&2; exit 1; }

meminfo() { awk -v k="$1:" '$1 == k { print $2 }' "${MEMINFO}" 2>/dev/null || true; }

report() {
  local total free rsvd surp size memtotal inuse
  total="$(meminfo HugePages_Total)"; free="$(meminfo HugePages_Free)"; rsvd="$(meminfo HugePages_Rsvd)"
  surp="$(meminfo HugePages_Surp)"; size="$(meminfo Hugepagesize)"; memtotal="$(meminfo MemTotal)"
  echo "HugePages_Total ${total:-unknown}"
  echo "HugePages_Free ${free:-unknown}"
  echo "HugePages_Rsvd ${rsvd:-unknown}"
  echo "HugePages_Surp ${surp:-unknown}"
  echo "Hugepagesize_kB ${size:-unknown}"
  echo "MemTotal_kB ${memtotal:-unknown}"
  if [ -n "${total}" ] && [ -n "${free}" ]; then
    inuse=$((total - free + ${rsvd:-0}))
    echo "in_use_pages ${inuse}"
  fi
  for f in swappiness overcommit_memory overcommit_ratio; do
    [ -r "${ROOT}/proc/sys/vm/${f}" ] && echo "vm.${f} $(cat "${ROOT}/proc/sys/vm/${f}")"
  done
  [ -r "${ROOT}/sys/kernel/mm/transparent_hugepage/enabled" ] && echo "transparent_hugepage.enabled $(cat "${ROOT}/sys/kernel/mm/transparent_hugepage/enabled")"
  true
}

need_root() {
  [ -n "${ROOT}" ] && return 0
  [ "$(id -u)" -eq 0 ] || die "this needs root"
}

in_use() {
  local total free rsvd
  total="$(meminfo HugePages_Total)"; free="$(meminfo HugePages_Free)"; rsvd="$(meminfo HugePages_Rsvd)"
  [ -n "${total}" ] && [ -n "${free}" ] || die "the host does not report its huge pages"
  echo $((total - free + ${rsvd:-0}))
}

# The need of the instances: the page of the console passes it in KINGRES_HOST_NEED_PAGES (the sum of shared_memory_size_in_huge_pages of the running
# instances plus one page each, from the report); without it only the hard limits below are applied.

cmd_reserve() {
  local pages="" dry=0 force=0
  while [ $# -gt 0 ]; do
    case "$1" in
      --pages) pages="${2:-}"; shift 2 ;;
      --dry-run) dry=1; shift ;;
      --force) force=1; shift ;;
      *) die "unknown argument $1" ;;
    esac
  done
  [[ "${pages}" =~ ^[0-9]+$ ]] || die "--pages needs a whole number"
  need_root
  [ -e "${NRHP}" ] || die "this kernel has no nr_hugepages"
  [ -n "${ROOT}" ] || [ -w /proc/sys/vm ] || die "/proc/sys is read-only (a container): the reservation belongs to the host"
  local use size memtotal limit
  use="$(in_use)"
  [ "${pages}" -ge "${use}" ] || die "${pages} pages is below the ${use} pages in use now"
  size="$(meminfo Hugepagesize)"; memtotal="$(meminfo MemTotal)"
  [ -n "${size}" ] && [ -n "${memtotal}" ] || die "the host does not report the page size or its memory"
  limit=$((memtotal * 60 / 100))
  [ $((pages * size)) -le "${limit}" ] || die "${pages} pages of ${size} kB is more than 60 percent of the memory of the host: refused even with --force (the pools of this server stay above the ceiling and run with huge_pages = try)"
  if [ "${force}" -eq 0 ] && [ -n "${KINGRES_HOST_NEED_PAGES:-}" ]; then
    local need="${KINGRES_HOST_NEED_PAGES}"
    [ "${pages}" -le $((need * 125 / 100)) ] || die "${pages} pages is more than 1.25 times the need of ${need} pages; use --force to reserve more"
  fi
  if [ -f "${CONF}" ] && grep -qx "vm.nr_hugepages = ${pages}" "${CONF}" && [ "$(cat "${NRHP}")" = "${pages}" ]; then
    echo "already reserved: ${pages} pages"
    return 0
  fi
  echo "write ${CONF}: vm.nr_hugepages = ${pages}"
  echo "run: sysctl -p ${CONF}"
  echo "note: reserving can take long and can reclaim the page cache under the running instances"
  [ "${dry}" -eq 1 ] && return 0
  mkdir -p "$(dirname "${CONF}")"
  printf 'vm.nr_hugepages = %s\n' "${pages}" > "${CONF}"
  if [ -n "${ROOT}" ]; then printf '%s\n' "${pages}" > "${NRHP}"; else sysctl -p "${CONF}" >/dev/null; fi
  local got
  got="$(cat "${NRHP}")"
  [ "${got}" = "${pages}" ] || echo "shortfall: the host gave ${got} of ${pages} pages (a fragmented host can give fewer)"
  echo "restart the instances to use the new pages"
}

cmd_release() {
  need_root
  local use
  use="$(in_use)"
  rm -f "${CONF}"
  echo "run: sysctl -w vm.nr_hugepages=${use}"
  if [ -n "${ROOT}" ]; then printf '%s\n' "${use}" > "${NRHP}"; else sysctl -w "vm.nr_hugepages=${use}" >/dev/null; fi
  echo "released down to the ${use} pages in use"
}

case "${1:-}" in
  check) report ;;
  reserve) shift; cmd_reserve "$@" ;;
  release) cmd_release ;;
  *) echo "usage: kingres-memory-host.sh check | reserve --pages N [--dry-run] [--force] | release" >&2; exit 2 ;;
esac
