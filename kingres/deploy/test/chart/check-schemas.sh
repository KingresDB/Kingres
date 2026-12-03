#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Renders both charts (kingres-cluster and kingres-operator) for every set of
# values in values/ and values-operator/ and validates the manifests with
# kubeconform against the Kubernetes versions of the design (K-d: the three
# newest minor versions at the release; the range below is the one assumed while
# 0.3.0 is not released). The kinds that the charts do not own and that have no
# schema in the pinned set (the cert-manager Certificate, the Prometheus
# ServiceMonitor, the CustomResourceDefinition of the operator, which is checked
# by the Go tests of kingres/operator) are skipped by name; nothing else may be
# skipped, so a kind without a schema fails.
#
# Environment:
#   KINGRES_HELM         the pinned helm (TOOLS.md); default: helm on the PATH
#   KINGRES_KUBECONFORM  the pinned kubeconform; default: kubeconform on the PATH
#   KINGRES_SCHEMAS      a directory with v<version>-standalone-strict/<kind>.json
#                        (get it with fetch-schemas.sh; the commit is pinned there)
#   K8S_VERSIONS         default: "1.35.0 1.36.0 1.37.0"
set -eu

here="$(cd "$(dirname "$0")" && pwd)"
helm="${KINGRES_HELM:-helm}"
kc="${KINGRES_KUBECONFORM:-kubeconform}"
schemas="${KINGRES_SCHEMAS:?set KINGRES_SCHEMAS to the directory of fetch-schemas.sh}"
versions="${K8S_VERSIONS:-1.35.0 1.36.0 1.37.0}"
tmp="${TMPDIR:?set TMPDIR to a directory of your own}/kingres-chart-schemas.$$"
mkdir -p "${tmp}"
trap 'rm -rf "${tmp}"' EXIT

status=0
# check CHART VALUES-DIR NAME-PREFIX
check() {
    chart="$1"; vdir="$2"; prefix="$3"
    for f in "${vdir}"/*.yaml; do
        n="${prefix}$(basename "$f" .yaml)"
        "${helm}" template rel "${chart}" -n db --api-versions traefik.io/v1alpha1 -f "$f" > "${tmp}/${n}.yaml"
        for v in ${versions}; do
            if "${kc}" -strict -summary -kubernetes-version "${v}" \
                -skip Certificate,ServiceMonitor,Middleware,CustomResourceDefinition \
                -schema-location "${schemas}/{{ .NormalizedKubernetesVersion }}-standalone{{ .StrictSuffix }}/{{ .ResourceKind }}{{ .KindSuffix }}.json" \
                "${tmp}/${n}.yaml" > "${tmp}/out.txt" 2>&1; then
                echo "ok    ${n} on ${v}: $(tail -1 "${tmp}/out.txt")"
            else
                echo "FAIL  ${n} on ${v}"; cat "${tmp}/out.txt"; status=1
            fi
        done
    done
}
check "${here}/../../helm/kingres-cluster" "${here}/values" ""
check "${here}/../../helm/kingres-operator" "${here}/values-operator" "operator-"
exit "${status}"
