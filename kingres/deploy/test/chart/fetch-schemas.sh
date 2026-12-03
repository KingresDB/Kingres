#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Fetches the JSON schemas of the Kubernetes API that check-schemas.sh needs
# from yannh/kubernetes-json-schema at a pinned commit, into a new directory.
# The schemas are data, not code. Needs network; run it where there is one and
# copy the directory to where the checks run.
#
# usage: fetch-schemas.sh DIR      (DIR must not exist)
set -eu
dir="${1:?usage: fetch-schemas.sh DIR}"
[ ! -e "${dir}" ] || { echo "${dir} exists: use a new directory" >&2; exit 1; }
commit=e62c03bd5a52fd34ff6ac28d083e2a300e0ae7c1
versions="${K8S_VERSIONS:-1.35.0 1.36.0 1.37.0}"
kinds="statefulset-apps-v1 service-v1 serviceaccount-v1 configmap-v1 secret-v1 poddisruptionbudget-policy-v1 networkpolicy-networking-v1 ingress-networking-v1 job-batch-v1 role-rbac-v1 rolebinding-rbac-v1 deployment-apps-v1 validatingadmissionpolicy-admissionregistration-v1 validatingadmissionpolicybinding-admissionregistration-v1"
for v in ${versions}; do
    mkdir -p "${dir}/v${v}-standalone-strict"
    for k in ${kinds}; do
        curl -sS -f -m 60 -o "${dir}/v${v}-standalone-strict/${k}.json" \
            "https://raw.githubusercontent.com/yannh/kubernetes-json-schema/${commit}/v${v}-standalone-strict/${k}.json"
    done
done
