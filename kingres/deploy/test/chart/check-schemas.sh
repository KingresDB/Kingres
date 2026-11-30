#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Renders the chart for every set of values in values/ and validates the
# manifests with kubeconform against the Kubernetes versions of the design
# (K-d: the three newest minor versions at the release; the range below is the
# one assumed while 0.3.0 is not released). The kinds that the chart does not
# own (the cert-manager Certificate and the Prometheus ServiceMonitor) are
# skipped by name; nothing else may be skipped, so a kind without a schema fails.
#
# Environment:
#   KINGRES_HELM         the pinned helm (TOOLS.md); default: helm on the PATH
#   KINGRES_KUBECONFORM  the pinned kubeconform; default: kubeconform on the PATH
#   KINGRES_SCHEMAS      a directory with v<version>-standalone-strict/<kind>.json
#                        (get it with fetch-schemas.sh; the commit is pinned there)
#   K8S_VERSIONS         default: "1.35.0 1.36.0 1.37.0"
set -eu

here="$(cd "$(dirname "$0")" && pwd)"
chart="${here}/../../helm/kingres-cluster"
helm="${KINGRES_HELM:-helm}"
kc="${KINGRES_KUBECONFORM:-kubeconform}"
schemas="${KINGRES_SCHEMAS:?set KINGRES_SCHEMAS to the directory of fetch-schemas.sh}"
versions="${K8S_VERSIONS:-1.35.0 1.36.0 1.37.0}"
tmp="${TMPDIR:?set TMPDIR to a directory of your own}/kingres-chart-schemas.$$"
mkdir -p "${tmp}"
trap 'rm -rf "${tmp}"' EXIT

status=0
for f in "${here}"/values/*.yaml; do
    n="$(basename "$f" .yaml)"
    "${helm}" template rel "${chart}" -n db -f "$f" > "${tmp}/${n}.yaml"
    for v in ${versions}; do
        if "${kc}" -strict -summary -kubernetes-version "${v}" \
            -skip Certificate,ServiceMonitor \
            -schema-location "${schemas}/{{ .NormalizedKubernetesVersion }}-standalone{{ .StrictSuffix }}/{{ .ResourceKind }}{{ .KindSuffix }}.json" \
            "${tmp}/${n}.yaml" > "${tmp}/out.txt" 2>&1; then
            echo "ok    ${n} on ${v}: $(tail -1 "${tmp}/out.txt")"
        else
            echo "FAIL  ${n} on ${v}"; cat "${tmp}/out.txt"; status=1
        fi
    done
done
exit "${status}"
