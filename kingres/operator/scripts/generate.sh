#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Generates the deepcopy methods and the CRD manifest of the KingresCluster
# resource from the types in api/v1alpha1. The generator is controller-gen,
# pinned as a tool in go.mod (a build-time tool, not linked into the operator).
#
#   scripts/generate.sh           regenerate
#   scripts/generate.sh --check   regenerate into a scratch copy and fail when a
#                                 generated file in the tree is out of date
set -eu

cd "$(dirname "$0")/.."

gen() {
    go tool controller-gen object:headerFile=scripts/boilerplate.go.txt paths=./api/v1alpha1
    go tool controller-gen crd:crdVersions=v1 paths=./api/v1alpha1 output:crd:dir="$1"
}

if [ "${1:-}" = "--check" ]; then
    tmp="${TMPDIR:?set TMPDIR to a directory of your own}/kingres-operator-gen.$$"
    mkdir -p "${tmp}"
    trap 'rm -rf "${tmp}"' EXIT
    cp api/v1alpha1/zz_generated.deepcopy.go "${tmp}/deepcopy.before"
    gen "${tmp}"
    cmp -s api/v1alpha1/zz_generated.deepcopy.go "${tmp}/deepcopy.before" || { echo "zz_generated.deepcopy.go was out of date (now rewritten)" >&2; exit 1; }
    cmp -s "${tmp}/db.kingresdb.com_kingresclusters.yaml" config/crd/bases/db.kingresdb.com_kingresclusters.yaml || { echo "the CRD in config/crd/bases is out of date" >&2; exit 1; }
    echo "generated files are up to date"
else
    gen config/crd/bases
fi
