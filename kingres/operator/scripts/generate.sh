#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Generates the deepcopy methods and the CRD manifest of the KingresCluster
# resource from the types in api/v1alpha1, and the CRD template of the operator
# chart from the manifest. The generator is controller-gen, pinned as a tool in
# go.mod (a build-time tool, not linked into the operator).
#
#   scripts/generate.sh           regenerate
#   scripts/generate.sh --check   regenerate into a scratch copy and fail when a
#                                 generated file in the tree is out of date
set -eu

cd "$(dirname "$0")/.."

crd=db.kingresdb.com_kingresclusters.yaml
chart_crd=../deploy/helm/kingres-operator/templates/crd.yaml

gen() {
    go tool controller-gen object:headerFile=scripts/boilerplate.go.txt paths=./api/v1alpha1
    go tool controller-gen crd:crdVersions=v1,headerFile=scripts/boilerplate.yaml.txt paths=./api/v1alpha1 output:crd:dir="$1"
}

# wrap writes the CRD as a template of the chart (design 15.4: Helm does not
# upgrade the crds/ directory), guarded by crds.install.
wrap() {
    cat <<'EOF'
{{- /*
SPDX-License-Identifier: AGPL-3.0-only
Copyright (c) 2026, RooyeKhat Media Co

Generated from kingres/operator/config/crd/bases by
kingres/operator/scripts/generate.sh. Do not edit.
*/ -}}
{{- if .Values.crds.install }}
EOF
    cat "$1"
    echo '{{- end }}'
}

if [ "${1:-}" = "--check" ]; then
    tmp="${TMPDIR:?set TMPDIR to a directory of your own}/kingres-operator-gen.$$"
    mkdir -p "${tmp}"
    trap 'rm -rf "${tmp}"' EXIT
    cp api/v1alpha1/zz_generated.deepcopy.go "${tmp}/deepcopy.before"
    gen "${tmp}"
    cmp -s api/v1alpha1/zz_generated.deepcopy.go "${tmp}/deepcopy.before" || { echo "zz_generated.deepcopy.go was out of date (now rewritten)" >&2; exit 1; }
    cmp -s "${tmp}/${crd}" "config/crd/bases/${crd}" || { echo "the CRD in config/crd/bases is out of date" >&2; exit 1; }
    wrap "${tmp}/${crd}" > "${tmp}/chart-crd.yaml"
    cmp -s "${tmp}/chart-crd.yaml" "${chart_crd}" || { echo "the CRD template of the operator chart is out of date" >&2; exit 1; }
    echo "generated files are up to date"
else
    gen config/crd/bases
    wrap "config/crd/bases/${crd}" > "${chart_crd}"
fi
