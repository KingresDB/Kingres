#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/deb/build-deb-target.sh
#
# Build the Debian package of one Debian target (ADR 0076) of the PostgreSQL major of a source tree, in Docker, from a clean snapshot of a commit (the
# Debian twin of rpm/build-rpm.sh): the version, the PostgreSQL version and the major are read from the tree's meson.build (build/source-info.sh), and
# the file is
#
#   kingres_<version>+pg<major>-<revision>+deb12_amd64.deb
#
# for one target of deb/targets.txt of the commit built (deb12 = Debian 12 bookworm, deb13 = Debian 13 trixie; each built in a container of that release, the
# base image pinned by digest in that file; the default is deb12).  It writes the package, dependencies.txt (what dpkg-shlibdeps computed), BUILD-INFO and
# SHA256SUMS (and lintian.txt with LINT=1) into the output directory.  The snapshot is the only input: an uncommitted change is never built.
# The Ubuntu 24.04 package is not made here; it is deb/build-deb.sh without --target.
#
# Usage:
#   build-deb-target.sh --out DIR [--target T] [--rev REV | --context DIR] [--revision N] [--tag IMAGE] [--print-name] [--list-targets]
#
#   --out DIR       where the files are written (must not hold a .deb already)
#   --target T      deb12 (default), deb13 ...: a line of deb/targets.txt of the commit built
#   --list-targets  print the targets of the commit (one per line) and stop
#   --rev REV       commit or branch to snapshot (default HEAD; kingres-18 and kingres-19 are the product branches)
#   --context DIR   build context: a clean source tree made by build/snapshot.sh (instead of --rev)
#   --revision N    the Debian revision (default 1); the file is ...-N+deb12_amd64.deb
#   --tag IMAGE     keep the build image under this name (default: it is not kept)
#   --print-name    print the file name that would be made and stop (needs no Docker)
#
# Needs docker with BuildKit (docker build --output).  Environment: KINGRES_REPO, the git repository that holds the commit of a --context (default: the one
# this script is in); KINGRES_DEB_NO_CACHE=1 builds without the Docker cache; KINGRES_DEB_JOBS=N limits the compile jobs; KINGRES_DEB_LINT=1 runs lintian
# on the package (fails on errors); KINGRES_EXT_ALLOW_UNPINNED=1 is the discovery build of the extension digests of the target (never a release);
# KINGRES_EXT_CACHE and KINGRES_EXT_FETCH as for rpm/build-rpm.sh (the extension sources are fetched and checked on the host before Docker runs).

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
src_info="${here}/../build/source-info.sh"

out=""
rev=HEAD
context=""
revision=1
tag=""
print_name=0
target=deb12
list_targets=0
while [ "$#" -gt 0 ]; do
    case "$1" in
        --out)          out="$2"; shift 2 ;;
        --target)       target="$2"; shift 2 ;;
        --list-targets) list_targets=1; shift ;;
        --rev)          rev="$2"; shift 2 ;;
        --context)      context="$2"; shift 2 ;;
        --revision)     revision="$2"; shift 2 ;;
        --tag)          tag="$2"; shift 2 ;;
        --print-name)   print_name=1; shift ;;
        *) echo "build-deb-target.sh: unknown argument '$1' (see the header of this script)" >&2; exit 2 ;;
    esac
done
case "${revision}" in ''|*[!0-9]*) echo "build-deb-target.sh: --revision must be a number" >&2; exit 2 ;; esac

tmp=""
ext_ctx=""
cleanup() { if [ -n "${ext_ctx}" ]; then rm -rf "${ext_ctx}"; fi; if [ -n "${tmp}" ]; then rm -rf "${tmp}"; fi; }
trap cleanup EXIT
if [ -z "${context}" ]; then
    tmp="$(mktemp -d)"
    context="${tmp}/context"
    "${here}/../build/snapshot.sh" "${context}" --rev "${rev}" >/dev/null
fi
[ -f "${context}/kingres/packaging/deb/Dockerfile" ] || { echo "build-deb-target.sh: ${context} is not a KingresDB source tree with packaging/deb/Dockerfile (a commit from before the Debian targets)" >&2; exit 1; }

version="$("${src_info}" "${context}" kingres_version)"
pg_version="$("${src_info}" "${context}" pg_version)"
pg_major="$("${src_info}" "${context}" pg_major)"
# The target: a line of the commit's own targets.txt (the commit decides what it can be built on).
targets_file="${context}/kingres/packaging/deb/targets.txt"
[ -f "${targets_file}" ] || { echo "build-deb-target.sh: ${context} has no kingres/packaging/deb/targets.txt" >&2; exit 1; }
if [ "${list_targets}" -eq 1 ]; then
    awk '!/^[[:space:]]*(#|$)/ {print $1}' "${targets_file}"
    exit 0
fi
read -r _ dist codename base_image snapshot _ <<<"$(awk -v t="${target}" '$1 == t {print; exit}' "${targets_file}")"
[ -n "${dist:-}" ] && [ -n "${codename:-}" ] && [ -n "${base_image:-}" ] && [ -n "${snapshot:-}" ] ||
    { echo "build-deb-target.sh: target ${target} is not in ${targets_file} (known: $(awk '!/^[[:space:]]*(#|$)/ {printf "%s ", $1}' "${targets_file}"))" >&2; exit 2; }
case "${base_image}" in *@sha256:*) ;; *) echo "build-deb-target.sh: the base image of ${target} is not pinned by digest: ${base_image}" >&2; exit 1 ;; esac
case "${snapshot}" in [0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]T[0-9][0-9][0-9][0-9][0-9][0-9]Z) ;; *) echo "build-deb-target.sh: the snapshot of ${target} is not YYYYMMDDTHHMMSSZ: ${snapshot}" >&2; exit 1 ;; esac
name="kingres_${version}+pg${pg_major}-${revision}${dist}_amd64.deb"
if [ "${print_name}" -eq 1 ]; then
    printf '%s\n' "${name}"
    exit 0
fi
[ -n "${out}" ] || { echo "build-deb-target.sh: --out DIR is required" >&2; exit 2; }
mkdir -p "${out}"
if ls "${out}"/*.deb >/dev/null 2>&1; then echo "build-deb-target.sh: ${out} holds a package already" >&2; exit 1; fi

commit_line="$(cat "${context}/.kingres-commit" 2>/dev/null || echo unknown)"
commit="${commit_line%%+*}"
# The time of the commit is the time of every file and of the build in the package: the same commit gives the same bytes.  The snapshot has no .git, so it is
# read from the repository this script is in.
epoch=""
if [ "${commit}" != unknown ]; then
    epoch="$(git -c safe.directory='*' -C "${KINGRES_REPO:-${here}}" show -s --format=%ct "${commit}" 2>/dev/null || true)"
fi
[ -n "${epoch}" ] || { echo "build-deb-target.sh: cannot read the time of commit ${commit} (the context must be a snapshot of a commit of this repository)" >&2; exit 1; }

# The source archives of the bundled third-party extensions are fetched and checked on the host, once, BEFORE the build (extensions/fetch-sources.sh), and put into
# the context as .kingres-ext-cache/<sha256>.tar.gz; the Docker build downloads nothing for them (EXT_SOURCES=cache) and checks each again.
ext_sources=download
if [ "${KINGRES_EXT_FETCH:-1}" != 0 ]; then
    ext_ctx="${context}/.kingres-ext-cache"
    rm -rf "${ext_ctx}"
    "${here}/../extensions/fetch-sources.sh" --ext-root "${context}/kingres/extensions" --major "${pg_major}" --stage-to "${ext_ctx}" --quiet >/dev/null ||
        { echo "$(basename "$0"): the source archives of the bundled extensions could not be fetched and checked; nothing was built (see the message above; KINGRES_EXT_FETCH=0 lets the Docker build download them)" >&2; exit 1; }
    mkdir -p "${ext_ctx}"
    ext_sources=cache
fi

lint=0
[ "${KINGRES_DEB_LINT:-}" != 1 ] || lint=1
echo "building ${name}: KingresDB ${version} on PostgreSQL ${pg_version} from ${commit_line}, on ${target} (${base_image}, snapshot ${snapshot})"
args=(--file "${context}/kingres/packaging/deb/Dockerfile" --target out
    --build-arg "BASE_IMAGE=${base_image}" --build-arg "TARGET=${target}" --build-arg "CODENAME=${codename}" --build-arg "SNAPSHOT=${snapshot}"
    --build-arg "VERSION=${version}" --build-arg "PG_VERSION=${pg_version}" --build-arg "PG_MAJOR=${pg_major}"
    --build-arg "REVISION=${revision}" --build-arg "SOURCE_DATE_EPOCH=${epoch}" --build-arg "EXT_SOURCES=${ext_sources}" --build-arg "LINT=${lint}"
    --output "type=local,dest=${out}")
[ -z "${KINGRES_DEB_NO_CACHE:-}" ] || args+=(--no-cache)
[ -z "${KINGRES_EXT_ALLOW_UNPINNED:-}" ] || args+=(--build-arg "KINGRES_EXT_ALLOW_UNPINNED=${KINGRES_EXT_ALLOW_UNPINNED}")
[ -z "${KINGRES_DEB_JOBS:-}" ] || args+=(--build-arg "JOBS=${KINGRES_DEB_JOBS}")
docker build "${args[@]}" "${context}"
[ -f "${out}/${name}" ] || { echo "build-deb-target.sh: the build did not make ${out}/${name}" >&2; exit 1; }
for p in plpython plperl jit dev; do
    [ -f "${out}/kingres-${p}_${version}+pg${pg_major}-${revision}${dist}_amd64.deb" ] || { echo "build-deb-target.sh: the build did not make the package kingres-${p}" >&2; exit 1; }
done
if [ -n "${tag}" ]; then
    docker build --file "${context}/kingres/packaging/deb/Dockerfile" --target build \
        --build-arg "BASE_IMAGE=${base_image}" --build-arg "TARGET=${target}" --build-arg "CODENAME=${codename}" --build-arg "SNAPSHOT=${snapshot}" \
        --build-arg "VERSION=${version}" --build-arg "PG_VERSION=${pg_version}" --build-arg "PG_MAJOR=${pg_major}" \
        --build-arg "REVISION=${revision}" --build-arg "SOURCE_DATE_EPOCH=${epoch}" --build-arg "EXT_SOURCES=${ext_sources}" --build-arg "LINT=${lint}" --tag "${tag}" "${context}"
fi
echo "built ${out}/${name}"
