#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/docker/build-image.sh
#
# Build the KingresDB image of the PostgreSQL major of a source tree.  The
# version, the PostgreSQL version and the major are read from the tree's
# meson.build (build/source-info.sh), so they are not typed anywhere else, and
# the image is tagged kingres:<version>-pg<major> (kingres:0.1.0-pg18,
# kingres:0.1.0-pg19; releases.md).  There is no tag without the major.
#
# Usage:
#   build-image.sh [--context DIR] [--rev REV] [--tag TAG] [--revision TEXT]
#                  [--print-tag]
#
#   --context DIR   build context: a clean source tree (a snapshot made by
#                   build/snapshot.sh).  Default: a snapshot of REV, so that
#                   uncommitted work is never built.
#   --rev REV       commit or branch the default snapshot is made from
#                   (default HEAD).  kingres-18 and kingres-19 are the product
#                   branches.
#   --tag TAG       full image name instead of kingres:<version>-pg<major>
#   --revision TEXT value of the label org.opencontainers.image.revision
#                   (default: the commit in the context's .kingres-commit)
#   --variant V     plain (default) or full: the image with PL/Python, PL/Perl and JIT, tagged kingres:<version>-pg<major>-full (phase 16, design 3.5)
#   --print-tag     print the tag that would be used and stop
#
# Environment: KINGRES_IMAGE_JOBS=N limits the parallel compile jobs of the build
# (default: every CPU), for a machine that is shared;
# only the number of compile processes changes.
#
# Needs docker.

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
src_info="${here}/../build/source-info.sh"

context=""
rev=HEAD
tag=""
revision=""
print_tag=0
variant=plain
while [ "$#" -gt 0 ]; do
    case "$1" in
        --context)   context="$2"; shift 2 ;;
        --rev)       rev="$2"; shift 2 ;;
        --tag)       tag="$2"; shift 2 ;;
        --revision)  revision="$2"; shift 2 ;;
        --print-tag) print_tag=1; shift ;;
        --variant)   variant="$2"; shift 2 ;;
        *) echo "build-image.sh: unknown argument '$1' (see the header of this script)" >&2; exit 2 ;;
    esac
done

tmp=""
ext_ctx=""
cleanup() { if [ -n "${ext_ctx}" ]; then rm -rf "${ext_ctx}"; fi; if [ -n "${tmp}" ]; then rm -rf "${tmp}"; fi; }
trap cleanup EXIT
if [ -z "${context}" ]; then
    tmp="$(mktemp -d)"
    context="${tmp}/context"
    "${here}/../build/snapshot.sh" "${context}" --rev "${rev}"
fi
[ -f "${context}/kingres/packaging/docker/Dockerfile" ] || { echo "build-image.sh: ${context} is not a KingresDB source tree" >&2; exit 1; }

version="$("${src_info}" "${context}" kingres_version)"
pg_version="$("${src_info}" "${context}" pg_version)"
pg_major="$("${src_info}" "${context}" pg_major)"
case "${variant}" in plain | full) ;; *) echo "build-image.sh: --variant must be plain or full" >&2; exit 2 ;; esac
if [ -z "${tag}" ]; then
    tag="kingres:$("${src_info}" "${context}" image_tag)"
    [ "${variant}" = plain ] || tag="${tag}-full"
fi
[ -n "${revision}" ] || revision="$(cat "${context}/.kingres-commit" 2>/dev/null || echo unknown)"

if [ "${print_tag}" -eq 1 ]; then
    printf '%s\n' "${tag}"
    exit 0
fi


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

echo "building ${tag}: KingresDB ${version} on PostgreSQL ${pg_version} from ${revision}"
# KINGRES_IMAGE_JOBS limits the parallel compile jobs of the build (default: every CPU), as KINGRES_RPM_JOBS does for the RPMs.
jobs_args=()
[ -z "${KINGRES_IMAGE_JOBS:-}" ] || jobs_args=(--build-arg "JOBS=${KINGRES_IMAGE_JOBS}")
docker build --file "${context}/kingres/packaging/docker/Dockerfile" --target "${variant}" \
    --build-arg "VERSION=${version}" --build-arg "PG_VERSION=${pg_version}" \
    --build-arg "PG_MAJOR=${pg_major}" --build-arg "REVISION=${revision}" \
    --build-arg "EXT_SOURCES=${ext_sources}" ${jobs_args[@]+"${jobs_args[@]}"} --tag "${tag}" "${context}"
echo "built ${tag}"
