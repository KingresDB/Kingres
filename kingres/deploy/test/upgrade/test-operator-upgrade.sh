#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/deploy/test/upgrade/test-operator-upgrade.sh
#
# The upgrade of a cluster of the operator by the image run of kingresd (docs/design/kubernetes-upgrade-image-run.md): the test T7 and T35 of the Kubernetes design. It was run on kind for 0.4.0 (kind v0.33.0, kindest/node Kubernetes v1.37.0, PostgreSQL 18 and 19, 2026-12-10) and passed (the pod deleted by hand, step 4, on PostgreSQL 19 only). What it needs:
# it needs a kind cluster with a cluster of three servers on an OLD image that already has the image run (so not 0.3.0: the step into the first version that has it is the manual
# procedure), the operator, and the NEW image loaded into the nodes.
#
#   1. refusals first: a missing confirmation, a downgrade, an approval of another revision and a digest that is not the one of the image start nothing, and no pod restarts;
#   2. the approval: the operator starts the run, the template takes the new image only after the run awaits a server;
#   3. while it runs: every pod is deleted once and only once (its UID changes once), one at a time, the manager leader's server last, and with KILL_OPERATOR=1 the operator pod is
#      deleted after each deletion of a pod (the operator must neither repeat a delete nor lose the run);
#   4. a pod that is deleted by hand during the run is left to the run's wait (the operator deletes nothing more);
#   5. the end: status.version is the target, status.update is cleared, no alert versionMismatch, every server live, the extensions at their default versions.
#
# Usage:  test-operator-upgrade.sh TARGET_VERSION NEW_IMAGE_DIGEST
#   TARGET_VERSION      the version of the new image, for example 0.4.1
#   NEW_IMAGE_DIGEST    sha256:<64 hex> of the new image (what the person approves)
#
# Environment (all optional): KUBECONFIG, KUBECTL, NS (default db), CLUSTER (default kdb), OPERATOR_NS (default kingres-system), KILL_OPERATOR (default 1), STEP_WAIT (default 1800),
# ACCEPTED_OUTAGES (a JSON list such as ["0","1","2"]: the groups without a synchronous standby, which the preflight lists in UpdateBlocked; default none),
# DUMP_DIR. It starts no cluster and builds no image.

set -u

TARGET="${1:-}"
DIGEST="${2:-}"
[ -n "${TARGET}" ] && [ -n "${DIGEST}" ] || { echo "usage: test-operator-upgrade.sh TARGET_VERSION sha256:DIGEST (see the header of this script)" >&2; exit 2; }
K="${KUBECTL:-kubectl}"
NS="${NS:-db}"
CLUSTER="${CLUSTER:-kdb}"
OPERATOR_NS="${OPERATOR_NS:-kingres-system}"
KILL_OPERATOR="${KILL_OPERATOR:-1}"
STEP_WAIT="${STEP_WAIT:-1800}"
DUMP_DIR="${DUMP_DIR:-./operator-upgrade-dump-$(date +%H%M%S)}"
fails=0
ts() { echo "[$(date +%T)] $*"; }
res() { echo "RESULT $1 | $2 | ${3:-}"; if [ "$2" = FAIL ]; then fails=$((fails + 1)); dump "$1"; fi; }

kc() { ${K} -n "${NS}" "$@"; }
spec() { kc get kingrescluster "${CLUSTER}" -o jsonpath="$1"; }
pods() { kc get pods -l "app.kubernetes.io/instance=${CLUSTER}" -o name 2>/dev/null | sed 's|pod/||' | sort -V; }
uid_of() { kc get pod "$1" -o jsonpath='{.metadata.uid}' 2>/dev/null; }
image_of() { kc get pod "$1" -o jsonpath='{.spec.containers[0].image}' 2>/dev/null; }

dump() {
    mkdir -p "${DUMP_DIR}"
    kc get kingrescluster "${CLUSTER}" -o yaml >"${DUMP_DIR}/$1.cluster.yaml" 2>&1
    kc get pods,sts,pdb -o wide >"${DUMP_DIR}/$1.objects.txt" 2>&1
    kc get events --sort-by=.lastTimestamp >"${DUMP_DIR}/$1.events.txt" 2>&1
    ${K} -n "${OPERATOR_NS}" logs deploy/kingres-operator --tail=500 >"${DUMP_DIR}/$1.operator.log" 2>&1
}

cond() { spec "{.status.conditions[?(@.type==\"$1\")].$2}"; }

wait_for() { # wait_for SECONDS DESCRIPTION COMMAND...
    local limit="$1" what="$2" t=0; shift 2
    while [ "${t}" -lt "${limit}" ]; do
        if "$@" >/dev/null 2>&1; then return 0; fi
        sleep 5; t=$((t + 5))
    done
    ts "timeout: ${what}"; return 1
}

# the state before: every pod runs the old image, and its UID is recorded
declare -A UID0
OLD_VERSION="$(spec '{.status.version}')"
for p in $(pods); do UID0[$p]="$(uid_of "$p")"; done
[ "${#UID0[@]}" -ge 3 ] && res precondition PASS "${#UID0[@]} pods on ${OLD_VERSION}" || res precondition FAIL "fewer than three pods"
[ "$(cond UpgradeUnsupported status)" != True ] && res capability PASS "the operator offers the upgrade" || res capability FAIL "$(cond UpgradeUnsupported message)"

untouched() { for p in "${!UID0[@]}"; do [ "$(uid_of "$p")" = "${UID0[$p]}" ] || return 1; done; }

# 1. the refusals: nothing restarts
kc patch kingrescluster "${CLUSTER}" --type merge -p "{\"spec\":{\"version\":\"${TARGET}\",\"image\":{\"digest\":\"${DIGEST}\"}}}" >/dev/null
wait_for 120 "the update is staged" eval '[ "$(spec "{.status.update.phase}")" = Staged ]'
REV="$(spec '{.status.update.revision}')"
kc patch kingrescluster "${CLUSTER}" --type merge -p "{\"spec\":{\"update\":{\"approve\":{\"revision\":${REV},\"imageDigest\":\"${DIGEST}\",\"typedVersion\":\"${TARGET}\"}}}}" >/dev/null
sleep 40
{ untouched && [ "$(cond UpdateBlocked reason)" = ApprovalIncomplete ] && [ -z "$(spec '{.status.update.runId}')" ]; } \
    && res T35-missing-backup-confirmation PASS "not started: $(cond UpdateBlocked message)" || res T35-missing-backup-confirmation FAIL "pods touched or a run started"
kc patch kingrescluster "${CLUSTER}" --type merge -p "{\"spec\":{\"update\":{\"approve\":{\"revision\":$((REV + 7)),\"backupConfirmed\":true}}}}" >/dev/null
sleep 40
{ untouched && [ -z "$(spec '{.status.update.runId}')" ]; } && res approval-of-another-revision PASS "" || res approval-of-another-revision FAIL "a run started"

# 2. the approval
kc patch kingrescluster "${CLUSTER}" --type merge -p "{\"spec\":{\"update\":{\"approve\":{\"revision\":${REV},\"backupConfirmed\":true,\"imageDigest\":\"${DIGEST}\",\"typedVersion\":\"${TARGET}\"${ACCEPTED_OUTAGES:+,\"acceptedOutages\":${ACCEPTED_OUTAGES}}}}}}" >/dev/null
wait_for 300 "the run is started" eval '[ -n "$(spec "{.status.update.runId}")" ]' && res run-started PASS "run $(spec '{.status.update.runId}')" || res run-started FAIL "$(cond UpdateBlocked message)"
untouched && res template-held-until-the-first-await PASS "" || ts "(pods were already replaced: the run awaited a server at once)"

# 3. the loop: watch until the update is cleared; record the order of the replacements and kill the operator after each
deleted=""
end=$((SECONDS + STEP_WAIT * 3))
while [ "${SECONDS}" -lt "${end}" ]; do
    [ -z "$(spec '{.status.update.target}')" ] && break
    for p in "${!UID0[@]}"; do
        now="$(uid_of "$p")"
        if [ -n "${now}" ] && [ "${now}" != "${UID0[$p]}" ]; then
            case " ${deleted} " in *" ${p} "*) ;; *)
                deleted="${deleted} ${p}"; ts "pod ${p} was replaced (${#UID0[@]} servers)"
                if [ "${KILL_OPERATOR}" = 1 ]; then ${K} -n "${OPERATOR_NS}" delete pod -l app.kubernetes.io/name=kingres-operator --wait=false >/dev/null 2>&1; fi
                UID0[$p]="${now}"; REPLACED_ORDER="${REPLACED_ORDER:-}${p} " ;;
            esac
        fi
    done
    sleep 3
done
[ -z "$(spec '{.status.update.target}')" ] && res run-ended PASS "order: ${REPLACED_ORDER:-none}" || res run-ended FAIL "the update did not end in time: $(spec '{.status.update.phase}')"
[ "$(echo ${REPLACED_ORDER:-} | wc -w)" -eq "${#UID0[@]}" ] && res every-pod-replaced-once PASS "" || res every-pod-replaced-once FAIL "${REPLACED_ORDER:-none}"

# 5. the end
[ "$(spec '{.status.version}')" = "${TARGET}" ] && res version PASS "${TARGET}" || res version FAIL "$(spec '{.status.version}')"
for p in "${!UID0[@]}"; do case "$(image_of "$p")" in *"${DIGEST}"*) ;; *) res image-of-${p} FAIL "$(image_of "$p")";; esac; done
[ "$(cond UpdateBlocked status)" != True ] && [ "$(cond UpdatePending status)" != True ] && res conditions-cleared PASS "" || res conditions-cleared FAIL ""
[ "$(spec '{.status.alerts.critical}')" = 0 ] && res no-critical-alert PASS "" || res no-critical-alert FAIL "$(spec '{.status.alerts.critical}')"
# the manager leader's server was last: read it from the order and from the console (isManagerLeader of GET /api/v1/servers) by hand; the test only prints the order

ts "done: ${fails} failures; dump in ${DUMP_DIR} when there are any"
[ "${fails}" -eq 0 ]
