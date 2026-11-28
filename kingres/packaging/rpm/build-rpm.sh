#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/rpm/build-rpm.sh
#
# Build the RPM of the PostgreSQL major of a source tree, in Docker, from a clean snapshot
# of a commit (the RPM twin of docker/build-image.sh): the version, the PostgreSQL version
# and the major are read from the tree's meson.build (build/source-info.sh), and the file is
#
#   kingres-pg<major>-<version>-<revision>.el9.x86_64.rpm
#
# for the RHEL 9 family (AlmaLinux 9, Rocky Linux 9; built on AlmaLinux 9, pinned by digest in
# rpm/Dockerfile).  It writes the package, dependencies.txt (what rpm computed), rpmlint.txt,
# BUILD-INFO and SHA256SUMS into the output directory.  The snapshot is the only input: an
# uncommitted change is never built, and the output does not depend on the machine.
#
# Usage:
#   build-rpm.sh --out DIR [--rev REV | --context DIR] [--revision N] [--tag IMAGE] [--print-name]
#
#   --out DIR       where the files are written (must not hold a .rpm already)
#   --rev REV       commit or branch to snapshot (default HEAD; kingres-18 and kingres-19 are
#                   the product branches)
#   --context DIR   build context: a clean source tree made by build/snapshot.sh (instead of
#                   --rev)
#   --revision N    the RPM release number (default 1); the file is ...-<version>-N.el9...
#   --tag IMAGE     keep the build image under this name (default: it is not kept; the layers
#                   stay in the build cache)
#   --print-name    print the file name that would be made and stop
#
# Needs docker with BuildKit (docker build --output).  Environment: KINGRES_REPO, the git
# repository that holds the commit of a --context (default: the one this script is in).  KINGRES_RPM_NO_CACHE=1
# builds without the Docker cache (check-reproducible.sh).

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
src_info="${here}/../build/source-info.sh"

out=""
rev=HEAD
context=""
revision=1
tag=""
print_name=0
while [ "$#" -gt 0 ]; do
    case "$1" in
        --out)        out="$2"; shift 2 ;;
        --rev)        rev="$2"; shift 2 ;;
        --context)    context="$2"; shift 2 ;;
        --revision)   revision="$2"; shift 2 ;;
        --tag)        tag="$2"; shift 2 ;;
        --print-name) print_name=1; shift ;;
        *) echo "build-rpm.sh: unknown argument '$1' (see the header of this script)" >&2; exit 2 ;;
    esac
done
case "${revision}" in ''|*[!0-9]*) echo "build-rpm.sh: --revision must be a number" >&2; exit 2 ;; esac

tmp=""
cleanup() { if [ -n "${tmp}" ]; then rm -rf "${tmp}"; fi; }
trap cleanup EXIT
if [ -z "${context}" ]; then
    tmp="$(mktemp -d)"
    context="${tmp}/context"
    "${here}/../build/snapshot.sh" "${context}" --rev "${rev}" >/dev/null
fi
[ -f "${context}/kingres/packaging/rpm/Dockerfile" ] || { echo "build-rpm.sh: ${context} is not a KingresDB source tree with packaging/rpm" >&2; exit 1; }

version="$("${src_info}" "${context}" kingres_version)"
pg_version="$("${src_info}" "${context}" pg_version)"
pg_major="$("${src_info}" "${context}" pg_major)"
rpm_version="${version//-/\~}"
name="kingres-pg${pg_major}-${rpm_version}-${revision}.el9.x86_64.rpm"
if [ "${print_name}" -eq 1 ]; then
    printf '%s\n' "${name}"
    exit 0
fi
[ -n "${out}" ] || { echo "build-rpm.sh: --out DIR is required" >&2; exit 2; }
mkdir -p "${out}"
if ls "${out}"/*.rpm >/dev/null 2>&1; then echo "build-rpm.sh: ${out} holds a package already" >&2; exit 1; fi

commit_line="$(cat "${context}/.kingres-commit" 2>/dev/null || echo unknown)"
commit="${commit_line%%+*}"
# The time of the commit is the time of every file and of the build in the package: the same
# commit gives the same bytes.  The snapshot has no .git, so it is read from the repository
# this script is in.
epoch=""
if [ "${commit}" != unknown ]; then
    epoch="$(git -c safe.directory='*' -C "${KINGRES_REPO:-${here}}" show -s --format=%ct "${commit}" 2>/dev/null || true)"
fi
[ -n "${epoch}" ] || { echo "build-rpm.sh: cannot read the time of commit ${commit} (the context must be a snapshot of a commit of this repository)" >&2; exit 1; }

echo "building ${name}: KingresDB ${version} on PostgreSQL ${pg_version} from ${commit_line}"
args=(--file "${context}/kingres/packaging/rpm/Dockerfile" --target out
    --build-arg "VERSION=${version}" --build-arg "PG_VERSION=${pg_version}" --build-arg "PG_MAJOR=${pg_major}"
    --build-arg "REVISION=${revision}" --build-arg "SOURCE_DATE_EPOCH=${epoch}"
    --output "type=local,dest=${out}")
[ -z "${KINGRES_RPM_NO_CACHE:-}" ] || args+=(--no-cache)
docker build "${args[@]}" "${context}"
[ -f "${out}/${name}" ] || { echo "build-rpm.sh: the build did not make ${out}/${name}" >&2; exit 1; }
if [ -n "${tag}" ]; then
    docker build --file "${context}/kingres/packaging/rpm/Dockerfile" --target build \
        --build-arg "VERSION=${version}" --build-arg "PG_VERSION=${pg_version}" --build-arg "PG_MAJOR=${pg_major}" \
        --build-arg "REVISION=${revision}" --build-arg "SOURCE_DATE_EPOCH=${epoch}" --tag "${tag}" "${context}"
fi
echo "built ${out}/${name}"
