#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/rpm/check-reproducible.sh
#
# Builds the RPM of one commit twice, each time from nothing (no Docker cache, so the whole
# build runs again: the toolchain, PostgreSQL, the panel, the Go programs and rpmbuild), and
# compares the two packages with cmp.  It shows that the same commit gives the same package for
# the state of the builder image and of the dnf repositories of that day (the dnf packages are
# not pinned; see README.md, "Building").  It also shows that SOURCE_DATE_EPOCH is honoured:
# the build time of the package is the time of the commit.
#
# Usage:
#   check-reproducible.sh [--target T] [--rev REV] [--work DIR]
#
#   --target T  the target of rpm/targets.txt to build (default el9)
#   --rev REV   commit or branch to build (default HEAD)
#   --work DIR  where the two builds are written (default: a temporary directory, removed)
#
# Takes about twice the time of one build.  Exit status 0 when the two packages are identical.

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
rev=HEAD
target=el9
work=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        --rev)  rev="$2"; shift 2 ;;
        --target) target="$2"; shift 2 ;;
        --work) work="$2"; shift 2 ;;
        *) echo "check-reproducible.sh: unknown argument '$1'" >&2; exit 2 ;;
    esac
done
tmp=""
if [ -z "${work}" ]; then tmp="$(mktemp -d)"; work="${tmp}"; fi
# shellcheck disable=SC2317  # run by the EXIT trap
cleanup() { if [ -n "${tmp}" ]; then rm -rf "${tmp}"; fi; }
trap cleanup EXIT
mkdir -p "${work}"

commit="$(git -c safe.directory='*' -C "${here}" rev-parse --verify "${rev}^{commit}")"
want_epoch="$(git -c safe.directory='*' -C "${here}" show -s --format=%ct "${commit}")"
for n in 1 2; do
    rm -rf "${work}/build${n}"
    KINGRES_RPM_NO_CACHE=1 "${here}/build-rpm.sh" --target "${target}" --rev "${commit}" --out "${work}/build${n}" >"${work}/build${n}.log" 2>&1 ||
        { tail -20 "${work}/build${n}.log"; echo "check-reproducible.sh: build ${n} failed" >&2; exit 1; }
done
a="$(find "${work}/build1" -maxdepth 1 -name '*.rpm')"
b="$(find "${work}/build2" -maxdepth 1 -name '*.rpm')"
if [ ! -f "${a}" ] || [ ! -f "${b}" ]; then echo "check-reproducible.sh: a build made no package" >&2; exit 1; fi
sha256sum "${a}" "${b}"
if cmp "${a}" "${b}"; then
    echo "IDENTICAL: the two builds of ${commit:0:12} are the same package"
else
    echo "DIFFERENT: the two builds of ${commit:0:12} differ" >&2
    exit 1
fi
# The build time of the package is read with rpm: the host's, or the one of the pinned image of the target
# (rpm/targets.txt; nothing is installed there).
got=""
if command -v rpm >/dev/null; then
    got="$(rpm -qp --qf '%{BUILDTIME}' "${a}")"
elif command -v docker >/dev/null; then
    image="$(awk -v t="${target}" '$1 == t {print $3; exit}' "${here}/targets.txt")"
    got="$(docker run --rm -v "$(dirname "${a}"):/pkg:ro" "${image}" rpm -qp --qf '%{BUILDTIME}' "/pkg/$(basename "${a}")")" || got=""
fi
if [ -z "${got}" ]; then
    echo "SKIPPED: the BUILDTIME check (neither rpm nor docker could read the package); test-rpm.sh checks it on the installed package"
elif [ "${got}" = "${want_epoch}" ]; then
    echo "BUILDTIME is the commit time (${want_epoch}): SOURCE_DATE_EPOCH is honoured"
else
    echo "BUILDTIME ${got} is not the commit time ${want_epoch}" >&2
    exit 1
fi
