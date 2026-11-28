#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/extensions/extract-from-image.sh
#
# Take the files of the bundled extensions out of a built image (the one build of them: docs/dev/building-extensions.md, "One build for every package"), for
# stage-prebuilt.sh and build.sh --prebuilt-extensions.
#
# Usage: extract-from-image.sh IMAGE DIR       (DIR must not exist or must be empty)
#
# DIR gets extensions/<project>/<file>, doc/extensions/<project>/ and bundled-extensions (from share/BUILD-INFO of the image).

set -euo pipefail
die() { printf 'extract-from-image.sh: error: %s\n' "$*" >&2; exit 1; }
[ "$#" -eq 2 ] || die "usage: extract-from-image.sh IMAGE DIR"
image="$1"; out="$2"
mkdir -p "${out}"
[ -z "$(ls -A "${out}")" ] || die "${out} is not empty"
command -v docker >/dev/null || die "docker is not available"
c="$(docker create "${image}")"
trap 'docker rm -f "${c}" >/dev/null 2>&1' EXIT
mkdir -p "${out}/doc"
docker cp "${c}:/opt/kingres/extensions" "${out}/extensions"
docker cp "${c}:/usr/share/doc/kingres/extensions" "${out}/doc/extensions"
docker cp "${c}:/opt/kingres/share/BUILD-INFO" "${out}/BUILD-INFO"
grep -q '^UNPINNED extensions:' "${out}/BUILD-INFO" && die "the image has unpinned extensions: it is not a source of extension files"
if grep -rq "kingres:unpinned" "${out}/doc/extensions"; then die "the SBOM of an extension in the image says it was built unpinned: it is not a source of extension files"; fi
# "pgvector 0.8.7 PostgreSQL" per line, from the BUILD-INFO line "bundled third-party extensions: a 1 (L), b 2 (L)"
sed -n 's/^bundled third-party extensions: //p' "${out}/BUILD-INFO" | tr ',' '\n' | sed -E 's/^ *([^ ]+) ([^ ]+) \(([^)]*)\)$/\1 \2 \3/' >"${out}/bundled-extensions"
[ -s "${out}/bundled-extensions" ] || die "the image says nothing about bundled extensions"
echo "extracted the extensions of ${image} into ${out}"
