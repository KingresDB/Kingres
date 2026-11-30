#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/rpm/pin-builder.sh
#
# Makes (or renews) the pin file of the RPM builder of one target: rpm/pins/<target>.txt, the exact name-epoch:version-release.arch of every package of
# the builder.  It runs rpm/builder-packages.sh --record in a fresh container of the target's base image (the digest of rpm/targets.txt), which installs the
# newest packages of the day and lists what is installed, and then proves the file: a second fresh container installs exactly the pinned set and checks that
# the installed packages equal it (what every build of the builder does).  The extension bytes are NOT checked here: renewing a pin file can change them, and
# then the digest sets of the registry are made again (docs/dev/building-extensions.md, "Pinning the builder packages").
#
# Usage:
#   pin-builder.sh --target T [--out FILE] [--no-verify]
#
#   --target T    a line of rpm/targets.txt (el9, el10, fc44, fc45 ...)
#   --out FILE    where to write the pin file (default: rpm/pins/<target>.txt of this checkout); written only when the verification passes
#   --no-verify   skip the second container (never for a commit)
#
# Needs docker and the network.  Uses no directory outside this checkout and the output folder; the scratch folder is a new one beside the output file.

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
target=""; out=""; verify=1
while [ "$#" -gt 0 ]; do
    case "$1" in
        --target)    target="$2"; shift 2 ;;
        --out)       out="$2"; shift 2 ;;
        --no-verify) verify=0; shift ;;
        *) echo "pin-builder.sh: unknown argument '$1' (see the header of this script)" >&2; exit 2 ;;
    esac
done
[ -n "${target}" ] || { echo "pin-builder.sh: --target is required" >&2; exit 2; }
read -r _ _ base_image _ <<<"$(awk -v t="${target}" '$1 == t {print; exit}' "${here}/targets.txt")"
[ -n "${base_image:-}" ] || { echo "pin-builder.sh: target ${target} is not in ${here}/targets.txt" >&2; exit 2; }
case "${base_image}" in *@sha256:*) ;; *) echo "pin-builder.sh: the base image of ${target} is not pinned by digest: ${base_image}" >&2; exit 1 ;; esac
out="${out:-${here}/pins/${target}.txt}"
mkdir -p "$(dirname "${out}")"
scratch="$(mktemp -d "$(dirname "${out}")/.pin-builder.XXXXXX")"
cleanup() { rm -rf "${scratch}"; }
trap cleanup EXIT

echo "recording the packages of ${target} (${base_image})"
docker run --rm -v "${here}:/kingres-rpm:ro" -v "${scratch}:/out" "${base_image}" \
    bash /kingres-rpm/builder-packages.sh "${target}" --record /out/pins.txt
[ -s "${scratch}/pins.txt" ] || { echo "pin-builder.sh: no pin file was made" >&2; exit 1; }
if [ "${verify}" -eq 1 ]; then
    echo "verifying: a fresh container installs exactly the pinned set"
    docker run --rm -v "${here}:/kingres-rpm:ro" -v "${scratch}/pins.txt:/pins.txt:ro" -e KINGRES_BUILDER_PINS=/pins.txt -e BUILDER_PINS=enforce "${base_image}" \
        bash /kingres-rpm/builder-packages.sh "${target}"
fi
cat "${scratch}/pins.txt" >"${out}"
echo "wrote ${out} ($(grep -vc '^#' "${out}") packages)"
