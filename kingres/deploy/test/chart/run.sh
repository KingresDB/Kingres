#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# The offline checks of the chart kingres-cluster: helm lint for every set of
# values, the render tests (render_test.go), and kubeconform on the manifests.
# Needs the pinned tools of TOOLS.md (helm, kubeconform) and go; no cluster,
# no network.
#
# Environment: KINGRES_HELM, KINGRES_KUBECONFORM, KINGRES_SCHEMAS (see
# check-schemas.sh), GO (the go command, default go), TMPDIR (a directory of your own).
set -eu
here="$(cd "$(dirname "$0")" && pwd)"
helm="${KINGRES_HELM:-helm}"
go="${GO:-go}"

echo "== helm lint"
for f in "${here}"/values/*.yaml; do
    "${helm}" lint "${here}/../../helm/kingres-cluster" -n db -f "$f" | grep -v 'icon is recommended' | grep -E 'linted|ERROR|WARNING'
done
for f in "${here}"/values-operator/*.yaml; do
    "${helm}" lint "${here}/../../helm/kingres-operator" -n db -f "$f" | grep -v 'icon is recommended' | grep -E 'linted|ERROR|WARNING'
done
echo "== render tests"
(cd "${here}" && "${go}" test -count=1 .)
echo "== kubeconform"
"${here}/check-schemas.sh"
