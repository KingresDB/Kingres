#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/deploy/test/upgrade/run-kind.sh
#
# Runs test-upgrade.sh on a kind cluster of its own: three workers, the operator, a cluster of
# three servers on the OLD image, the manual upgrade to the NEW image, and removal of the kind
# cluster. Nothing is pushed or published; the images must exist in the local Docker.
#
# Usage:  run-kind.sh OLD_IMAGE NEW_IMAGE OPERATOR_IMAGE
#   OLD_IMAGE       <repository>:<version>-pg<major>, for example kingres/kingres:0.2.2-pg18
#   NEW_IMAGE       the same major, for example kingres/kingres:0.4.0-pg18
#   OPERATOR_IMAGE  the operator image, for example kingres/operator:0.4.0
#
# Environment (optional): KIND, KUBECTL, HELM (the binaries; default from PATH, the pinned ones are
# in deploy/test/chart/TOOLS.md), KIND_NODE (default kindest/node:v1.37.0 with the digest of
# TOOLS.md), CLUSTER_NAME (default kingres-upgrade), DUMP_DIR, MIN_FREE_GB (default 30).
# Run one at a time with other heavy jobs: it needs about 8 GiB of memory.

set -euo pipefail

OLD_IMAGE="${1:-}"; NEW_IMAGE="${2:-}"; OP_IMAGE="${3:-}"
[ -n "${OLD_IMAGE}" ] && [ -n "${NEW_IMAGE}" ] && [ -n "${OP_IMAGE}" ] || { echo "usage: run-kind.sh OLD_IMAGE NEW_IMAGE OPERATOR_IMAGE" >&2; exit 2; }
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo="$(cd "${here}/../../.." && pwd)"
KIND="${KIND:-kind}"; K="${KUBECTL:-kubectl}"; HELM="${HELM:-helm}"
NAME="${CLUSTER_NAME:-kingres-upgrade}"
NODE="${KIND_NODE:-kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5}"
MIN_FREE_GB="${MIN_FREE_GB:-30}"
export KUBECTL="${K}"

free_gb="$(df -Pk . | awk 'NR==2{print int($4/1048576)}')"
[ "${free_gb}" -ge "${MIN_FREE_GB}" ] || { echo "run-kind.sh: only ${free_gb} GB free (need ${MIN_FREE_GB})" >&2; exit 1; }
if docker ps --format '{{.Names}}' | grep -q "^${NAME}-"; then echo "run-kind.sh: a kind cluster named ${NAME} exists" >&2; exit 1; fi

old_repo="${OLD_IMAGE%:*}"; old_tag="${OLD_IMAGE##*:}"
major="$(printf '%s' "${old_tag}" | sed -n 's/.*-pg\([0-9][0-9]*\)$/\1/p')"
old_version="${old_tag%-pg*}"
[ -n "${major}" ] || { echo "run-kind.sh: the tag of OLD_IMAGE must end in -pg<major>" >&2; exit 2; }
op_repo="${OP_IMAGE%:*}"; op_tag="${OP_IMAGE##*:}"

work="$(mktemp -d)"
cleanup() { "${KIND}" delete cluster --name "${NAME}" >/dev/null 2>&1 || true; rm -rf "${work}"; }
trap cleanup EXIT
export KUBECONFIG="${work}/kubeconfig"

cat > "${work}/kind.yaml" <<EOF
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
  - role: worker
  - role: worker
  - role: worker
EOF
"${KIND}" create cluster --name "${NAME}" --image "${NODE}" --config "${work}/kind.yaml" --wait 240s
"${KIND}" load docker-image "${OLD_IMAGE}" "${NEW_IMAGE}" "${OP_IMAGE}" --name "${NAME}"
"${K}" create ns kingres-system
"${K}" create ns db
"${HELM}" upgrade --install kop "${repo}/deploy/helm/kingres-operator" -n kingres-system \
    --set "image.repository=${op_repo}" --set "image.tag=${op_tag}" --set image.pullPolicy=Never \
    --set 'managedClusters[0].name=kdb' --set 'managedClusters[0].namespace=db'
"${K}" -n kingres-system rollout status deploy/kingres-operator --timeout=120s

cat <<EOF | "${K}" apply -f -
apiVersion: db.kingresdb.com/v1alpha1
kind: KingresCluster
metadata: {name: kdb, namespace: db}
spec:
  servers: 3
  postgresMajor: ${major}
  version: "${old_version}"
  image: {repository: ${old_repo}, pullPolicy: Never}
  resources: {memory: 2Gi, cpu: "1"}
  storage: {size: 2Gi}
  replication: {standbysPerGroup: 1}
  tls: {mode: operator}
EOF
for _ in $(seq 1 100); do
    [ "$("${K}" -n db get kingresclusters kdb -o jsonpath='{.status.phase}' 2>/dev/null)" = Ready ] && break
    sleep 3
done
[ "$("${K}" -n db get kingresclusters kdb -o jsonpath='{.status.phase}')" = Ready ] || { echo "run-kind.sh: the cluster did not become Ready" >&2; exit 1; }
sleep 30

NS=db CLUSTER=kdb bash "${here}/test-upgrade.sh" "${NEW_IMAGE}"
