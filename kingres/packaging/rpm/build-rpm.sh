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
# for one target of rpm/targets.txt of the commit built (el9, el10 on AlmaLinux, fc44, fc45 on Fedora;
# each built in a container of that target, the base image pinned by digest in that file; the default
# is el9).  The dist tag is that of the target (.el9, .el10, .fc45).  It writes the package,
# dependencies.txt (what rpm computed), rpmlint.txt,
# BUILD-INFO and SHA256SUMS into the output directory.  The snapshot is the only input: an
# uncommitted change is never built, and the output does not depend on the machine.
#
# Usage:
#   build-rpm.sh --out DIR [--target T] [--rev REV | --context DIR] [--revision N] [--tag IMAGE] [--print-name]
#
#   --out DIR       where the files are written (must not hold a .rpm already)
#   --target T      el9 (default), el10, fc44, fc45 ...: a line of rpm/targets.txt of the commit
#   --list-targets  print the targets of the commit (one per line) and stop
#   --rev REV       commit or branch to snapshot (default HEAD; kingres-18 and kingres-19 are
#                   the product branches)
#   --context DIR   build context: a clean source tree made by build/snapshot.sh (instead of
#                   --rev)
#   --revision N    the RPM release number (default 1); the file is ...-<version>-N<dist>...
#   --tag IMAGE     keep the build image under this name (default: it is not kept; the layers
#                   stay in the build cache)
#   --print-name    print the file name that would be made and stop
#
# Needs docker with BuildKit (docker build --output).  Environment: KINGRES_REPO, the git
# repository that holds the commit of a --context (default: the one this script is in).  KINGRES_RPM_NO_CACHE=1
# builds without the Docker cache (check-reproducible.sh).  The source archives of the extensions are fetched and checked on the host before Docker runs
# (extensions/fetch-sources.sh; KINGRES_EXT_CACHE is the cache, KINGRES_EXT_FETCH=0 lets the build download them as before).  KINGRES_RPM_UNPINNED_BUILDER=1
# builds in a builder with the packages of the day, for a discovery build when the target has no pin file (rpm/pins/<target>.txt); never a release.

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
src_info="${here}/../build/source-info.sh"

out=""
rev=HEAD
context=""
revision=1
tag=""
print_name=0
target=el9
list_targets=0
while [ "$#" -gt 0 ]; do
    case "$1" in
        --out)        out="$2"; shift 2 ;;
        --target)     target="$2"; shift 2 ;;
        --list-targets) list_targets=1; shift ;;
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
ext_ctx=""
cleanup() { if [ -n "${ext_ctx}" ]; then rm -rf "${ext_ctx}"; fi; if [ -n "${tmp}" ]; then rm -rf "${tmp}"; fi; }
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
# The target: a line of the commit's own targets.txt (the commit decides what it can be built on).
targets_file="${context}/kingres/packaging/rpm/targets.txt"
[ -f "${targets_file}" ] || { echo "build-rpm.sh: ${context} has no kingres/packaging/rpm/targets.txt (a commit from before the other targets were added)" >&2; exit 1; }
if [ "${list_targets}" -eq 1 ]; then
    awk '!/^[[:space:]]*(#|$)/ {print $1}' "${targets_file}"
    exit 0
fi
read -r _ dist base_image _ <<<"$(awk -v t="${target}" '$1 == t {print; exit}' "${targets_file}")"
[ -n "${dist:-}" ] && [ -n "${base_image:-}" ] || { echo "build-rpm.sh: target ${target} is not in ${targets_file} (known: $(awk '!/^[[:space:]]*(#|$)/ {printf "%s ", $1}' "${targets_file}"))" >&2; exit 2; }
case "${base_image}" in *@sha256:*) ;; *) echo "build-rpm.sh: the base image of ${target} is not pinned by digest: ${base_image}" >&2; exit 1 ;; esac
name="kingres-pg${pg_major}-${rpm_version}-${revision}${dist}.x86_64.rpm"
if [ "${print_name}" -eq 1 ]; then
    printf '%s\n' "${name}"
    exit 0
fi
[ -n "${out}" ] || { echo "build-rpm.sh: --out DIR is required" >&2; exit 2; }
# The packages of the builder are pinned (rpm/pins/<target>.txt of the commit built).  A target without a pin file is refused here, before Docker starts, unless
# KINGRES_RPM_UNPINNED_BUILDER=1 asks for a discovery build with the packages of the day (never a release: release.sh refuses the variable).
builder_pins=enforce
pins_file="${context}/kingres/packaging/rpm/pins/${target}.txt"
if [ "${KINGRES_RPM_UNPINNED_BUILDER:-}" = 1 ]; then
    builder_pins=off
    [ -f "${pins_file}" ] || { mkdir -p "$(dirname "${pins_file}")"; : >"${pins_file}"; }
elif ! grep -qv -E '^[[:space:]]*(#|$)' "${pins_file}" 2>/dev/null; then
    echo "build-rpm.sh: ${target} has no builder pin file in this commit (kingres/packaging/rpm/pins/${target}.txt missing or empty). Make it with kingres/packaging/rpm/pin-builder.sh --target ${target} and commit it (docs/dev/building-extensions.md, \"Pinning the builder packages\"); KINGRES_RPM_UNPINNED_BUILDER=1 builds with the packages of the day for a discovery build, never for a release." >&2
    exit 1
fi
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

# The source archives of the bundled third-party extensions are fetched here, on the host, once and BEFORE the build (extensions/fetch-sources.sh:
# the URL and the SHA-256 of each come from kingres/extensions/<project>/source.yaml of the context; the cache is KINGRES_EXT_CACHE, default
# ${XDG_CACHE_HOME:-$HOME/.cache}/kingres/ext-sources), checked, and put into the context as .kingres-ext-cache/<sha256>.tar.gz.  The Docker build
# downloads nothing for them (EXT_SOURCES=cache) and checks each again.  KINGRES_EXT_FETCH=0 keeps the old behaviour: the build downloads them.
ext_sources=download
if [ "${KINGRES_EXT_FETCH:-1}" != 0 ]; then
    ext_ctx="${context}/.kingres-ext-cache"
    rm -rf "${ext_ctx}"
    "${here}/../extensions/fetch-sources.sh" --ext-root "${context}/kingres/extensions" --major "${pg_major}" --stage-to "${ext_ctx}" --quiet >/dev/null ||
        { echo "$(basename "$0"): the source archives of the bundled extensions could not be fetched and checked; nothing was built (see the message above; KINGRES_EXT_FETCH=0 lets the Docker build download them)" >&2; exit 1; }
    mkdir -p "${ext_ctx}"
    ext_sources=cache
fi


echo "building ${name}: KingresDB ${version} on PostgreSQL ${pg_version} from ${commit_line}, on ${target} (${base_image})"
args=(--file "${context}/kingres/packaging/rpm/Dockerfile" --target out
    --build-arg "BASE_IMAGE=${base_image}" --build-arg "TARGET=${target}"
    --build-arg "VERSION=${version}" --build-arg "PG_VERSION=${pg_version}" --build-arg "PG_MAJOR=${pg_major}"
    --build-arg "REVISION=${revision}" --build-arg "SOURCE_DATE_EPOCH=${epoch}" --build-arg "EXT_SOURCES=${ext_sources}" --build-arg "BUILDER_PINS=${builder_pins}"
    --output "type=local,dest=${out}")
[ -z "${KINGRES_RPM_NO_CACHE:-}" ] || args+=(--no-cache)
[ -z "${KINGRES_EXT_ALLOW_UNPINNED:-}" ] || args+=(--build-arg "KINGRES_EXT_ALLOW_UNPINNED=${KINGRES_EXT_ALLOW_UNPINNED}")
[ -z "${KINGRES_RPM_JOBS:-}" ] || args+=(--build-arg "JOBS=${KINGRES_RPM_JOBS}")
docker build "${args[@]}" "${context}"
[ -f "${out}/${name}" ] || { echo "build-rpm.sh: the build did not make ${out}/${name}" >&2; exit 1; }
for p in plpython plperl jit devel; do
    [ -f "${out}/kingres-pg${pg_major}-${p}-${rpm_version}-${revision}${dist}.x86_64.rpm" ] || { echo "build-rpm.sh: the build did not make the package kingres-pg${pg_major}-${p}" >&2; exit 1; }
done
if [ -n "${tag}" ]; then
    docker build --file "${context}/kingres/packaging/rpm/Dockerfile" --target build \
        --build-arg "BASE_IMAGE=${base_image}" --build-arg "TARGET=${target}" \
        --build-arg "VERSION=${version}" --build-arg "PG_VERSION=${pg_version}" --build-arg "PG_MAJOR=${pg_major}" \
        --build-arg "REVISION=${revision}" --build-arg "SOURCE_DATE_EPOCH=${epoch}" --build-arg "EXT_SOURCES=${ext_sources}" --build-arg "BUILDER_PINS=${builder_pins}" --tag "${tag}" "${context}"
fi
echo "built ${out}/${name}"
