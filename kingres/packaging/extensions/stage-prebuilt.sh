#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/extensions/stage-prebuilt.sh
#
# Build once, package many (docs/dev/building-extensions.md, "One build for every package"): the files of the bundled extensions are built in the pinned builder image
# only (build-all.sh inside docker/Dockerfile), and every other package of the same platform (the Debian package) is made from THOSE files, not from a build on
# another machine whose compiler could differ by one patch level.  This script
#   1. takes the extracted extension tree of an image (extract-from-image.sh: extensions/, doc/extensions/, bundled-extensions),
#   2. installs it into a staged tree (the files, and the links where PostgreSQL looks for them),
#   3. checks the staged tree against the registry (every listed file there with its SHA-256, nothing else).
#
# Usage:
#   stage-prebuilt.sh --from DIR --stage PREFIX --major N [--doc-out DIR] [--info DIR] [--ext-root DIR] [--gen PATH]
#
#   --from DIR      the tree extracted from the image: DIR/extensions, DIR/doc/extensions, DIR/bundled-extensions
#   --stage PREFIX  the staged installation (/opt/kingres of the package tree)
#   --doc-out DIR   receives extensions/<project>/ documents (default: not written)
#   --info DIR      receives bundled-extensions
#   --gen PATH      the extregistry-gen program (default: built with go from kingres/control-plane)
#   --platform P    the platform whose digests of the registry are checked (default KINGRES_PLATFORM, else ubuntu2404-amd64)

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
kingres_dir="$(cd "${here}/../.." && pwd)"
die() { printf 'stage-prebuilt.sh: error: %s\n' "$*" >&2; exit 1; }

from=""; stage=""; major=""; doc_out=""; info=""; ext_root="${kingres_dir}/extensions"; gen="${KINGRES_EXTREGISTRY_GEN:-}"; platform="${KINGRES_PLATFORM:-ubuntu2404-amd64}"
while [ "$#" -gt 0 ]; do
    case "$1" in
        --from) from="$2"; shift 2 ;;
        --stage) stage="$2"; shift 2 ;;
        --major) major="$2"; shift 2 ;;
        --doc-out) doc_out="$2"; shift 2 ;;
        --info) info="$2"; shift 2 ;;
        --ext-root) ext_root="$2"; shift 2 ;;
        --gen) gen="$2"; shift 2 ;;
        --platform) platform="$2"; shift 2 ;;
        *) die "unknown argument '$1'" ;;
    esac
done
[ -d "${from}/extensions" ] && [ -x "${stage}/bin/pg_config" ] && [[ "${major}" =~ ^[0-9]+$ ]] || die "needs --from (with extensions/), --stage (a prefix with bin/pg_config) and --major"
if [ -z "${gen}" ]; then
    command -v go >/dev/null || die "no extregistry-gen: pass --gen or put go on the PATH"
    tmp="$(mktemp -d)"; trap 'rm -rf "${tmp}"' EXIT
    ( cd "${kingres_dir}/control-plane" && GOTOOLCHAIN=local GOFLAGS=-mod=readonly go build -trimpath -o "${tmp}/gen" ./internal/extregistry/gen ) || die "cannot build the check"
    gen="${tmp}/gen"
fi

pg_config="${stage}/bin/pg_config"
prefix="$(cd "$("${pg_config}" --bindir)/.." && pwd)"
rel_lib="$("${pg_config}" --pkglibdir)"; rel_lib="${rel_lib#"${prefix}"/}"
rel_ext="$("${pg_config}" --sharedir)"; rel_ext="${rel_ext#"${prefix}"/}/extension"

rm -rf "${stage}/extensions"
mkdir -p "${stage}/extensions" "${stage}/${rel_lib}" "${stage}/${rel_ext}"
for d in "${from}/extensions"/*/; do
    p="$(basename "${d}")"
    mkdir -p "${stage}/extensions/${p}"
    for f in "${d}"*; do
        [ -f "${f}" ] && [ ! -L "${f}" ] || die "${f} is not a regular file"
        b="$(basename "${f}")"
        install -m "$([ "${b%.so}" != "${b}" ] && echo 0755 || echo 0644)" "${f}" "${stage}/extensions/${p}/${b}"
        case "${b}" in *.so) dir="${stage}/${rel_lib}" ;; *) dir="${stage}/${rel_ext}" ;; esac
        ln -sfn "$(realpath --relative-to="${dir}" -m "${stage}/extensions/${p}/${b}")" "${dir}/${b}"
    done
done
if [ -n "${doc_out}" ] && [ -d "${from}/doc/extensions" ]; then
    mkdir -p "${doc_out}"; rm -rf "${doc_out}/extensions"; cp -a "${from}/doc/extensions" "${doc_out}/extensions"
fi
if [ -n "${info}" ] && [ -f "${from}/bundled-extensions" ]; then mkdir -p "${info}"; cp "${from}/bundled-extensions" "${info}/bundled-extensions"; fi
"${gen}" -in "${ext_root}/extensions.yaml" -stage "${stage}" -major "${major}" -platform "${platform}" ||
    die "the files taken from the image are not what the registry says for PostgreSQL ${major}"
echo "the extension files of the image are staged and are what the registry says"
