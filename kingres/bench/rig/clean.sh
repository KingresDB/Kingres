#!/usr/bin/env bash
#
# kingres/bench/rig/clean.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Removes what a harness run left, and nothing else. It acts only below ROOT and only when ROOT carries the harness marker. It is a dry run unless
# --yes is given, and it prints what it would remove (design 5.3 rule 10).
#
# Usage: clean.sh --root DIR [--yes]

set -euo pipefail
# shellcheck source=common.sh
. "$(dirname "$0")/common.sh"

root=""
yes=0
while [ $# -gt 0 ]; do
  case "$1" in
    --root) root="${2:?}"; shift ;;
    --yes) yes=1 ;;
    *) die "unknown option $1" ;;
  esac
  shift
done
[ -n "${root}" ] || die "usage: clean.sh --root DIR [--yes]"
case "${root}" in /?*) ;; *) die "--root must be an absolute path" ;; esac
[ "${root}" != "/" ] || die "--root may not be /"
[ -e "${root}/.kingres-bench-root" ] || die "${root} carries no harness marker: nothing is removed"

for d in runs install home tmp cache gocache gotmp test; do
  target="${root}/${d}"
  [ -e "${target}" ] || continue
  if [ "${yes}" -eq 1 ]; then
    echo "removing ${target}"
    rm -rf -- "${target:?}"
  else
    echo "would remove ${target} ($(du -sk "${target}" | awk '{print $1}') KB); give --yes to remove it"
  fi
done
