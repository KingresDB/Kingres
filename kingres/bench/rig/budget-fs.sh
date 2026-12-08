#!/usr/bin/env bash
#
# kingres/bench/rig/budget-fs.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# The size-limited file system of a Tier 0 run (design 5.3 rule 1): a sparse file of a fixed size formatted once as ext4 and loop-mounted at the
# harness root, reused by every run and never re-created or grown. It is the hard disk budget: everything a run writes lives inside it.
#
# Usage: budget-fs.sh [--dry-run] create|mount|umount|status ROOT FILE [SIZE_BYTES]
#   create  makes FILE (once; refuses if it exists) and formats it
#   mount   loop-mounts FILE at ROOT and writes the harness marker
#   umount  unmounts ROOT
#   status  prints the use of ROOT
# SIZE_BYTES defaults to 4 GiB and may not exceed it: a larger budget needs a decision of the project owner.
#
# It must run inside the WSL machine, as root for mount and umount. It never touches C: except to read its free space.

set -euo pipefail
# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"

# mkfs.ext4, mount and umount live in the sbin directories, which the empty environment of the launcher (PATH=/usr/local/bin:/usr/bin:/bin) does not list
PATH="${PATH}:/usr/sbin:/sbin"
export PATH

MAX_BYTES=4294967296
C_MIN_FREE_KB=$((40 * 1024 * 1024))
ROOT_MIN_FREE_KB=$((20 * 1024 * 1024))

args=()
for a in "$@"; do
  if [ "$a" = "--dry-run" ]; then DRY_RUN=1; else args+=("$a"); fi
done
set -- ${args[@]+"${args[@]}"}

action="${1:-}"
root="${2:-}"
file="${3:-}"
size="${4:-${MAX_BYTES}}"
{ [ -n "${action}" ] && [ -n "${root}" ]; } || die "usage: budget-fs.sh [--dry-run] create|mount|umount|status ROOT FILE [SIZE_BYTES]"
case "${size}" in
  '' | *[!0-9]*) die "SIZE_BYTES must be a number" ;;
esac
{ [ "${size}" -gt 0 ] && [ "${size}" -le "${MAX_BYTES}" ]; } || die "SIZE_BYTES ${size} is outside 1..${MAX_BYTES}"
case "${root}" in /?*) ;; *) die "ROOT must be an absolute path" ;; esac
{ [ "${root}" != "/" ]; } || die "ROOT may not be /"

free_kb() { df -Pk "$1" | awk 'NR==2 {print $4}'; }

case "${action}" in create | mount) [ -n "${file}" ] || die "FILE is required for ${action}" ;; esac

case "${action}" in
  create)
    [ ! -e "${file}" ] || die "${file} exists: the budget file system is created once and never re-created or grown"
    if [ "${DRY_RUN}" -eq 0 ]; then
      [ "$(free_kb /)" -ge "${ROOT_MIN_FREE_KB}" ] || die "free space of / is below the floor"
      if [ -d /mnt/c ]; then
        [ "$(free_kb /mnt/c)" -ge "${C_MIN_FREE_KB}" ] || die "free space of C: is below 40 GB"
      fi
    fi
    run truncate -s "${size}" "${file}"
    run mkfs.ext4 -F -q "${file}"
    # every block of the file is allocated now: a run that writes into untouched parts of the file system then does not grow the file, and so does
    # not move the free space of / that the watcher of design 5.3 rule 2 reads as a write outside the budget
    run fallocate -l "${size}" "${file}"
    ;;
  mount)
    [ -e "${file}" ] || [ "${DRY_RUN}" -eq 1 ] || die "${file} does not exist: run create first"
    run mkdir -p "${root}"
    run mount -o loop,nodev,nosuid "${file}" "${root}"
    run touch "${root}/.kingres-bench-root"
    # the mount runs as root, the harness does not: the file system belongs to the owner of the file behind it
    run chown --reference="${file}" "${root}" "${root}/.kingres-bench-root"
    ;;
  umount)
    run umount "${root}"
    ;;
  status)
    df -Pk "${root}"
    ;;
  *)
    die "unknown action ${action}"
    ;;
esac
