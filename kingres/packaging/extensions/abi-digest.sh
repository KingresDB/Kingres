#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/extensions/abi-digest.sh
#
# The ABI guard of the bundled extensions (design, "Packaging", "ABI agreement").  A C extension is checked at load only by the
# magic block of PostgreSQL (major version, FUNC_MAX_ARGS, INDEX_MAX_KEYS, NAMEDATALEN, FLOAT8PASSBYVAL), which a build of stock
# PostgreSQL passes as well.  KingresDB has a few small core patches; the guard proves that they did not change the layout of a
# struct that extensions see.  It compiles a probe against the headers of the installation, reads the layout from the debug
# information of the object (extbuild abi) and digests it:
#   - one digest per root struct (PlannerInfo, Query, Plan, EState, TupleTableSlot, RelationData, IndexAmRoutine and eight more),
#     made of the struct and of what it embeds by value, which names the struct that changed;
#   - one digest of everything the roots reach through pointers (the closure);
#   - the combined digest, which build-extension.sh writes into the SBOM.
# The digests are pinned in kingres/packaging/extensions/abi/pg<major>-<profile>.abi, one file per major and per profile (release:
# assertions off, the product; assert: assertions on, the developer builds, where some structs are larger).  A core patch that
# changes a layout fails the guard in the same change, and the pins are changed in that change, reviewed.
#
# Usage:
#   abi-digest.sh [--extbuild PATH] --print PREFIX    print the digests of the installation at PREFIX
#   abi-digest.sh [--extbuild PATH] --check PREFIX    print them and fail when they differ from the pinned ones
#   abi-digest.sh [--extbuild PATH] --pin PREFIX      write the pin of the installation's major and profile (a reviewed change)

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
kingres_dir="$(cd "${here}/../.." && pwd)"
extbuild="${KINGRES_EXTBUILD:-}"
mode=""; prefix=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        --extbuild) extbuild="$2"; shift 2 ;;
        --print|--check|--pin) mode="$1"; prefix="${2:-}"; shift 2 ;;
        *) echo "abi-digest.sh: unknown argument '$1' (see the header of this script)" >&2; exit 2 ;;
    esac
done
[ -n "${mode}" ] && [ -x "${prefix}/bin/pg_config" ] || { echo "abi-digest.sh: needs --print, --check or --pin and an installation with bin/pg_config" >&2; exit 2; }
if [ -z "${extbuild}" ]; then
    command -v go >/dev/null || { echo "abi-digest.sh: no extbuild: pass --extbuild or put go on the PATH" >&2; exit 1; }
    tmp="$(mktemp -d)"; trap 'rm -rf "${tmp}"' EXIT
    ( cd "${kingres_dir}/control-plane" && GOTOOLCHAIN=local GOFLAGS=-mod=readonly go build -trimpath -o "${tmp}/extbuild" ./internal/extregistry/extbuild )
    extbuild="${tmp}/extbuild"
fi
cc="${CC:-gcc}"
case "${mode}" in
    --print) "${extbuild}" abi -cc "${cc}" -pg-config "${prefix}/bin/pg_config" ;;
    --check) "${extbuild}" abi -cc "${cc}" -pg-config "${prefix}/bin/pg_config" -pins "${here}/abi" ;;
    --pin)
        out="$("${extbuild}" abi -cc "${cc}" -pg-config "${prefix}/bin/pg_config")"
        profile="$(printf '%s\n' "${out}" | sed -n 's/^profile //p')"
        major="$(printf '%s\n' "${out}" | sed -n 's/^major //p')"
        mkdir -p "${here}/abi"
        printf '%s\n' "${out}" >"${here}/abi/pg${major}-${profile}.abi"
        echo "pinned ${here}/abi/pg${major}-${profile}.abi"
        ;;
esac
