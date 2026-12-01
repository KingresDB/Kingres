#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/operator/scripts/build-image.sh
#
# Build the operator image for linux/amd64 and linux/arm64 (decision K-f) from a
# snapshot of a commit, so that uncommitted work is never built. The binary is
# built outside docker with the pinned Go (packaging/build/versions.env), pure Go
# (CGO_ENABLED=0), -trimpath, no build id and no VCS stamp, and a file time that
# is the time of the commit (SOURCE_DATE_EPOCH); the image is "FROM scratch" with
# a fixed non-root user (Dockerfile). The version is the KingresDB version of the
# tree (build/source-info.sh); the tags are kingres/operator:<version>-amd64 and
# -arm64, and the multi-architecture tag kingres/operator:<version> is made at
# publication (see "Publishing" below). There is no "latest" tag (design 18).
#
# Usage:
#   build-image.sh [--rev REV] [--context DIR] [--arch LIST] [--out DIR]
#                  [--print-tags] [--dry-run] [--binaries-only]
#
#   --rev REV        commit or branch the snapshot is made from (default HEAD)
#   --context DIR    a clean source tree instead of a snapshot
#   --arch LIST      comma separated: amd64,arm64 (default both)
#   --out DIR        where the binaries are written (default: a new directory
#                    under TMPDIR, kept when --binaries-only)
#   --print-tags     print the tags and stop
#   --dry-run        print what would be run and run nothing
#   --binaries-only  build the binaries and stop (no docker needed)
#
# Needs: the pinned Go on PATH (or KINGRES_GO), git, and docker unless
# --binaries-only, --print-tags or --dry-run. One docker build at a time on the
# machine of the project.
#
# Publishing (by hand, after the release pages exist; the token goes in through
# --password-stdin and is never on a command line):
#   docker push kingres/operator:<version>-amd64
#   docker push kingres/operator:<version>-arm64
#   docker buildx imagetools create -t kingres/operator:<version> \
#       kingres/operator:<version>-amd64 kingres/operator:<version>-arm64

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo_build="${here}/../../packaging/build"

rev=HEAD
context=""
arches="amd64,arm64"
out=""
print_tags=0
dry=0
binaries_only=0
while [ "$#" -gt 0 ]; do
    case "$1" in
        --rev)           rev="$2"; shift 2 ;;
        --context)       context="$2"; shift 2 ;;
        --arch)          arches="$2"; shift 2 ;;
        --out)           out="$2"; shift 2 ;;
        --print-tags)    print_tags=1; shift ;;
        --dry-run)       dry=1; shift ;;
        --binaries-only) binaries_only=1; shift ;;
        *) echo "build-image.sh: unknown argument '$1' (see the header of this script)" >&2; exit 2 ;;
    esac
done

for a in ${arches//,/ }; do
    case "${a}" in amd64|arm64) ;; *) echo "build-image.sh: unsupported architecture '${a}'" >&2; exit 2 ;; esac
done

tmp=""
cleanup() { if [ -n "${tmp}" ]; then rm -rf "${tmp}"; fi; }
trap cleanup EXIT

# The tree: a snapshot of the commit, or the directory given.
if [ -z "${context}" ]; then
    tmp="$(mktemp -d)"
    context="${tmp}/context"
    if [ "${dry}" -eq 1 ] || [ "${print_tags}" -eq 1 ]; then
        "${repo_build}/snapshot.sh" "${context}" --rev "${rev}" >/dev/null
    else
        "${repo_build}/snapshot.sh" "${context}" --rev "${rev}"
    fi
fi
[ -f "${context}/kingres/operator/Dockerfile" ] || { echo "build-image.sh: ${context} is not a KingresDB source tree with the operator" >&2; exit 1; }

version="$("${repo_build}/source-info.sh" "${context}" kingres_version)"
revision="$(cat "${context}/.kingres-commit" 2>/dev/null || echo unknown)"

if [ "${print_tags}" -eq 1 ]; then
    for a in ${arches//,/ }; do printf 'kingres/operator:%s-%s\n' "${version}" "${a}"; done
    printf 'kingres/operator:%s (multi-architecture, made at publication)\n' "${version}"
    exit 0
fi

# The pinned Go.
# shellcheck source=../../packaging/build/versions.env
. "${repo_build}/versions.env"
go_bin="${KINGRES_GO:-go}"
have="$("${go_bin}" env GOVERSION 2>/dev/null || true)"
if [ "${have}" != "go${GO_VERSION}" ]; then
    echo "build-image.sh: the pinned Go is ${GO_VERSION}, ${go_bin} says '${have}' (install it with packaging/build/toolchain.sh and put it on PATH, or set KINGRES_GO)" >&2
    exit 1
fi

# The time of the commit, so that the files of the image do not change with the clock.
if [ -z "${SOURCE_DATE_EPOCH:-}" ]; then
    SOURCE_DATE_EPOCH="$(git -C "${repo_build}/../.." log -1 --format=%ct "${rev}" 2>/dev/null || echo 0)"
fi
export SOURCE_DATE_EPOCH

if [ -z "${out}" ]; then
    out="$(mktemp -d)"
fi
mkdir -p "${out}"

run() {
    if [ "${dry}" -eq 1 ]; then
        printf 'would run:'; printf ' %q' "$@"; printf '\n'
    else
        "$@"
    fi
}

echo "building the operator ${version} from ${revision} for ${arches}"
for a in ${arches//,/ }; do
    bin="${out}/kingres-operator-${a}"
    run env -C "${context}/kingres/operator" CGO_ENABLED=0 GOOS=linux GOARCH="${a}" GOFLAGS=-mod=readonly \
        "${go_bin}" build -trimpath -buildvcs=false \
        -ldflags "-s -w -buildid= -X main.version=${version}" \
        -o "${bin}" ./cmd/kingres-operator
    if [ "${dry}" -eq 0 ]; then
        touch -d "@${SOURCE_DATE_EPOCH}" "${bin}"
    fi
done
if [ "${binaries_only}" -eq 1 ]; then
    echo "binaries in ${out}"
    exit 0
fi

# The build context of docker is the directory of the binaries and the Dockerfile.
if [ "${dry}" -eq 0 ]; then
    cp "${context}/kingres/operator/Dockerfile" "${out}/Dockerfile"
fi
for a in ${arches//,/ }; do
    run docker build --platform "linux/${a}" --file "${out}/Dockerfile" \
        --build-arg "VERSION=${version}" --build-arg "REVISION=${revision}" \
        --tag "kingres/operator:${version}-${a}" "${out}"
done
echo "built the images; the binaries stay in ${out}"
