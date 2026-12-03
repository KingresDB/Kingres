#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/extensions/build-all.sh
#
# Build every bundled third-party extension of kingres/extensions for one PostgreSQL major into a staged tree, and check the
# whole staged tree against the registry (kingres/extensions/extensions.yaml): every file that a bundled entry lists is there
# with the SHA-256 of the registry, and no file below extensions/ is there that no entry lists.  build/build.sh calls it after it
# has staged the server and before it prunes the development files (build-extension.sh needs the headers and the PGXS files).
#
# Usage:
#   build-all.sh --pg PREFIX --major N [--stage PREFIX] [--work DIR] [--doc-out DIR] [--info DIR] [--epoch N]
#                [--ext-root DIR] [--cache DIR] [--no-tests] [--extbuild PATH]
#
#   --pg PREFIX     the installation to build against (see build-extension.sh)
#   --stage PREFIX  where the files are installed (default: --pg)
#   --info DIR      writes ext-digests-<project>-pg<N>.yaml (the files of each extension for the registry), bundled-extensions
#                   (one line "<project> <version> <licence>") and ext-check.txt (the result of the check)
#   --jobs N        parallel compile jobs of every extension (default: every CPU, as build-extension.sh)
#   the other options are those of build-extension.sh
#
# Environment:
#   KINGRES_EXT_ALLOW_UNPINNED=1   the check against the registry reports and does not fail: this is how the digests of a new
#                                  version are read from the release build (docs/dev/building-extensions.md, "Pinning the
#                                  digests").  A build with it set is never a release.
#
# Exit status: 0 when every extension was built and the staged tree is what the registry says (or the variable above is set).

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
kingres_dir="$(cd "${here}/../.." && pwd)"

die() { printf 'build-all.sh: error: %s\n' "$*" >&2; exit 1; }

pg=""; major=""; stage=""; work="${HOME}/kingres-ext-work"; doc_out=""; info=""; epoch="${SOURCE_DATE_EPOCH:-1}"
ext_root="${kingres_dir}/extensions"; cache=""; extbuild="${KINGRES_EXTBUILD:-}"; no_tests=(); jobs=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        --pg)        pg="$2"; shift 2 ;;
        --major)     major="$2"; shift 2 ;;
        --stage)     stage="$2"; shift 2 ;;
        --work)      work="$2"; shift 2 ;;
        --doc-out)   doc_out="$2"; shift 2 ;;
        --info)      info="$2"; shift 2 ;;
        --epoch)     epoch="$2"; shift 2 ;;
        --ext-root)  ext_root="$2"; shift 2 ;;
        --cache)     cache="$2"; shift 2 ;;
        --extbuild)  extbuild="$2"; shift 2 ;;
        --no-tests)  no_tests=(--no-tests); shift ;;
        --jobs)      jobs="$2"; shift 2 ;;
        *) die "unknown argument '$1' (see the header of this script)" ;;
    esac
done
[ -n "${pg}" ] && [[ "${major}" =~ ^[0-9]+$ ]] || die "needs --pg and --major"
[ -z "${jobs}" ] || [[ "${jobs}" =~ ^[1-9][0-9]*$ ]] || die "--jobs needs a positive number"
stage="${stage:-${pg}}"
mkdir -p "${work}" "${stage}"
[ -z "${info}" ] || mkdir -p "${info}"

# The helper programs: extbuild (recipes, digests, SBOM, ABI) and gen (the check of a staged tree).
if [ -z "${extbuild}" ]; then
    command -v go >/dev/null || die "no extbuild program: pass --extbuild, set KINGRES_EXTBUILD, or put go on the PATH"
    mkdir -p "${work}/bin"
    ( cd "${kingres_dir}/control-plane" &&
      GOTOOLCHAIN=local GOFLAGS=-mod=readonly go build -trimpath -o "${work}/bin/extbuild" ./internal/extregistry/extbuild &&
      GOTOOLCHAIN=local GOFLAGS=-mod=readonly go build -trimpath -o "${work}/bin/extregistry-gen" ./internal/extregistry/gen ) ||
        die "cannot build the helper programs"
    extbuild="${work}/bin/extbuild"
    gen="${work}/bin/extregistry-gen"
else
    gen="${KINGRES_EXTREGISTRY_GEN:-$(dirname "${extbuild}")/extregistry-gen}"
fi
[ -x "${gen}" ] || die "no extregistry-gen program at ${gen} (set KINGRES_EXTREGISTRY_GEN)"

mapfile -t projects < <(for s in "${ext_root}"/*/source.yaml; do [ -e "${s}" ] && basename "$(dirname "${s}")"; done | sort)
[ "${#projects[@]}" -gt 0 ] || die "no recipe with a source.yaml in ${ext_root}"

[ -z "${info}" ] || : >"${info}/bundled-extensions"
for p in "${projects[@]}"; do
    args=("${p}" --major "${major}" --pg "${pg}" --stage "${stage}" --work "${work}" --epoch "${epoch}" --ext-root "${ext_root}" --extbuild "${extbuild}")
    [ -z "${doc_out}" ] || args+=(--doc-out "${doc_out}/extensions")
    [ -z "${info}" ] || args+=(--digests-out "${info}/ext-digests-${p}-pg${major}.yaml")
    [ -z "${cache}" ] || args+=(--cache "${cache}")
    [ -z "${jobs}" ] || args+=(--jobs "${jobs}")
    args+=("${no_tests[@]}")
    "${here}/build-extension.sh" "${args[@]}"
    if [ -n "${info}" ]; then
        eval "$("${extbuild}" vars -dir "${ext_root}/${p}" -major "${major}")"
        printf '%s %s %s\n' "${p}" "${X_VERSION}" "${X_LICENSE}" >>"${info}/bundled-extensions"
    fi
done

# A build that was allowed to differ from the registry says so, in BUILD-INFO (build.sh), in the SBOM of each extension and in the image label; check-bundled.sh and
# release.sh refuse such a build.
if [ "${KINGRES_EXT_ALLOW_UNPINNED:-}" = 1 ] && [ -n "${info}" ]; then
    cut -d' ' -f1 "${info}/bundled-extensions" | tr '\n' ' ' >"${info}/unpinned-extensions"
fi

# The whole staged tree against the registry.
printf '\n==> checking the staged extensions against the registry\n'
set +e
out="$("${gen}" -in "${ext_root}/extensions.yaml" -stage "${stage}" -major "${major}" -platform "${KINGRES_PLATFORM:-ubuntu2404-amd64}" 2>&1)"
rc=$?
set -e
[ -z "${info}" ] || printf '%s\n' "${out}" >"${info}/ext-check.txt"
if [ "${rc}" -ne 0 ]; then
    printf '%s\n' "${out}" >&2
    if [ "${KINGRES_EXT_ALLOW_UNPINNED:-}" = 1 ]; then
        printf 'build-all.sh: WARNING: the staged extensions differ from the registry; KINGRES_EXT_ALLOW_UNPINNED=1 is set, so this build is not a release\n' >&2
        printf 'the digests of this build are in %s\n' "${info:-the files printed above}" >&2
    else
        die "the staged extensions are not what the registry says (a new compiler or library changes the bytes: see docs/dev/building-extensions.md, \"Pinning the digests\")"
    fi
fi
printf 'the staged extensions are what the registry says\n'
