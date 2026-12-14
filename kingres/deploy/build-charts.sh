#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/deploy/build-charts.sh
#
# Check and package the two Helm charts of phase 21 (kingres-cluster and
# kingres-operator) on a developer's machine, with no network and no cluster
# (design section 18).  It
#   1. checks that the version and appVersion of both charts are equal to each
#      other and to the product version of the tree (packaging/build/source-info.sh);
#   2. runs the offline checks of deploy/test/chart/run.sh (helm lint of every
#      set of values, the render and golden tests with the equal-pod-spec test,
#      kubeconform on the rendered files);
#   3. runs `helm package` for both charts into OUTDIR and writes
#      kingres-charts-SHA256SUMS next to them (the files are listed again in
#      the signed kingres-SHA256SUMS-<part> files of a release, releases.md).
#
# Usage:
#   build-charts.sh --out OUTDIR [--planned] [--skip-tests]
#
#   --out OUTDIR   where the packages go; must not exist or be empty
#   --planned      the charts name the version that is PLANNED (the tree is
#                  not at it yet): the check of step 1 then only requires that
#                  the two charts agree and says so.  A release never uses it.
#   --skip-tests   skip step 2 (the packages are made from the charts as they
#                  are; for a quick look only, never for a release)
#
# Environment: KINGRES_HELM (the helm binary, default helm), KINGRES_KUBECONFORM,
# KINGRES_SCHEMAS and GO as in deploy/test/chart/run.sh.  Both pinned tools are
# in deploy/test/chart/TOOLS.md.

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "${here}/../.." && pwd)"
helm="${KINGRES_HELM:-helm}"
out=""
planned=0
tests=1
while [ "$#" -gt 0 ]; do
    case "$1" in
        --out)         out="$2"; shift 2 ;;
        --planned)     planned=1; shift ;;
        --skip-tests)  tests=0; shift ;;
        *) echo "build-charts.sh: unknown argument '$1' (see the header of this script)" >&2; exit 2 ;;
    esac
done
[ -n "${out}" ] || { echo "build-charts.sh: --out OUTDIR is required" >&2; exit 2; }
if [ -e "${out}" ] && [ -n "$(ls -A "${out}" 2>/dev/null)" ]; then
    echo "build-charts.sh: ${out} exists and is not empty" >&2; exit 2
fi
command -v "${helm}" >/dev/null 2>&1 || [ -x "${helm}" ] || { echo "build-charts.sh: helm not found (set KINGRES_HELM; the pinned release is in deploy/test/chart/TOOLS.md)" >&2; exit 1; }

cluster="${here}/helm/kingres-cluster"
operator="${here}/helm/kingres-operator"

field() { # field FILE KEY: the value of a top-level key of a Chart.yaml, quotes removed
    sed -n "s/^$2:[[:space:]]*//p" "$1" | head -n 1 | sed 's/[[:space:]]*#.*$//; s/^"//; s/"$//'
}

echo "== versions"
cv="$(field "${cluster}/Chart.yaml" version)";  ca="$(field "${cluster}/Chart.yaml" appVersion)"
ov="$(field "${operator}/Chart.yaml" version)"; oa="$(field "${operator}/Chart.yaml" appVersion)"
echo "kingres-cluster ${cv} (app ${ca}), kingres-operator ${ov} (app ${oa})"
[ -n "${cv}" ] && [ "${cv}" = "${ca}" ] && [ "${cv}" = "${ov}" ] && [ "${cv}" = "${oa}" ] ||
    { echo "build-charts.sh: the version and appVersion of the two charts are not all equal" >&2; exit 1; }
product=""
if [ -x "${root}/kingres/packaging/build/source-info.sh" ]; then
    product="$("${root}/kingres/packaging/build/source-info.sh" "${root}" kingres_version 2>/dev/null || true)"
fi
if [ -n "${product}" ] && [ "${product}" != "${cv}" ]; then
    if [ "${planned}" -eq 1 ]; then
        echo "note: the charts name ${cv}, the tree is at ${product} (--planned); a release needs them equal"
    else
        echo "build-charts.sh: the charts are ${cv} and the product version of the tree is ${product}" >&2
        echo "  (use --planned while the release is not made yet)" >&2
        exit 1
    fi
fi

if [ "${tests}" -eq 1 ]; then
    echo "== offline checks (deploy/test/chart/run.sh)"
    KINGRES_HELM="${helm}" sh "${here}/test/chart/run.sh"
fi

echo "== helm package"
mkdir -p "${out}"
"${helm}" package "${cluster}"  --destination "${out}" >/dev/null
"${helm}" package "${operator}" --destination "${out}" >/dev/null
(cd "${out}" && sha256sum -- *.tgz > kingres-charts-SHA256SUMS && cat kingres-charts-SHA256SUMS)
echo "done: $(ls "${out}" | wc -l) files in ${out}"
