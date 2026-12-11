#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/deploy/test/upgrade/test-upgrade.sh
#
# The manual upgrade procedure of guide/kubernetes.md as a test, for a cluster of pods
# that runs an OLD image (phase 21; 0.3.0 has no console or operator upgrade on Kubernetes):
#
#   1. check that the cluster is healthy and every pod runs the old image;
#   2. change the image of the StatefulSet (its update strategy is OnDelete: nothing restarts);
#   3. delete the pods one at a time, the manager leader's server LAST, and after each one wait
#      until the pod is Ready on the new image, every server is live and every standby streams
#      with a small lag;
#   4. update the extensions (ALTER EXTENSION ... UPDATE) in every database, on every primary
#      instance of every server;
#   5. check the end state: every pod on the new image, no extension below its default version,
#      no alert versionMismatch, every server live.
#
# On any failed check the script writes a dump (cluster status, pods, events, the logs of every
# kingresd and of the operator, and the servers, tasks, alerts and failover of the REST API)
# to DUMP_DIR and goes on to the end of the step it is in, then stops.
#
# Usage:  test-upgrade.sh NEW_IMAGE
#   NEW_IMAGE   full image reference of the new server image, for example kingres/kingres:0.4.0-pg18
#
# Environment (all optional):
#   KUBECONFIG, KUBECTL (default kubectl), CURL (default curl)
#   NS (default db)                the namespace of the cluster
#   CLUSTER (default kdb)          the name of the cluster (the StatefulSet and the pod prefix)
#   OPERATOR_SECRET (default $CLUSTER-operator)  Secret with the account k8s_operator (key password)
#   OPERATOR_NS (default kingres-system)  where the operator runs (its log goes to the dump)
#   PORT (default 18091)           local port for the port-forward to a pod
#   HEALTH_WAIT (default 600)      seconds to wait for health after each pod
#   MAX_LAG_BYTES (default 1048576) the largest replay lag of a standby that counts as in sync
#   DUMP_DIR (default ./upgrade-dump-<time>)
#
# Needs kubectl, curl and a cluster of three or more servers. It starts no cluster and builds no
# image: loading the images into the nodes is the caller's job (run-kind.sh does it on kind).

set -u

NEW_IMAGE="${1:-}"
[ -n "${NEW_IMAGE}" ] || { echo "usage: test-upgrade.sh NEW_IMAGE (see the header of this script)" >&2; exit 2; }
K="${KUBECTL:-kubectl}"
CURL="${CURL:-curl}"
NS="${NS:-db}"
CLUSTER="${CLUSTER:-kdb}"
OPERATOR_SECRET="${OPERATOR_SECRET:-${CLUSTER}-operator}"
OPERATOR_NS="${OPERATOR_NS:-kingres-system}"
PORT="${PORT:-18091}"
HEALTH_WAIT="${HEALTH_WAIT:-600}"
MAX_LAG_BYTES="${MAX_LAG_BYTES:-1048576}"
DUMP_DIR="${DUMP_DIR:-./upgrade-dump-$(date +%H%M%S)}"
SCRATCH="$(mktemp -d)"
trap 'rm -rf "${SCRATCH}"' EXIT

fails=0
ts() { echo "[$(date +%T)] $*"; }
res() { echo "RESULT $1 | $2 | ${3:-}"; if [ "$2" = FAIL ]; then fails=$((fails + 1)); dump "$1"; fi; }

# api POD METHOD PATH [BODY]: one REST call to the server of a pod, signed in as k8s_operator.
api() {
    local pod="$1" m="$2" p="$3" body="${4:-}" pw jar csrf pf out
    pw="$(${K} -n "${NS}" get secret "${OPERATOR_SECRET}" -o jsonpath='{.data.password}' | base64 -d)"
    ${K} -n "${NS}" port-forward "pod/${pod}" "${PORT}:8091" >/dev/null 2>&1 & pf=$!
    sleep 2
    jar="${SCRATCH}/jar.$$"
    csrf="$(${CURL} -sk -m 20 -c "${jar}" -X POST "https://localhost:${PORT}/api/v1/auth/login" -H 'content-type: application/json' \
        -d "{\"username\":\"k8s_operator\",\"password\":\"${pw}\"}" | sed 's/.*"csrfToken":"\([^"]*\)".*/\1/')"
    if [ -n "${body}" ]; then
        out="$(${CURL} -sk -m 30 -b "${jar}" -X "${m}" "https://localhost:${PORT}/api/v1${p}" -H "x-csrf-token: ${csrf}" -H 'content-type: application/json' -d "${body}")"
    else
        out="$(${CURL} -sk -m 30 -b "${jar}" -X "${m}" "https://localhost:${PORT}/api/v1${p}" -H "x-csrf-token: ${csrf}")"
    fi
    rm -f "${jar}"; kill "${pf}" 2>/dev/null; wait "${pf}" 2>/dev/null
    printf '%s\n' "${out}"
}

pods() { ${K} -n "${NS}" get pods -l "app.kubernetes.io/instance=${CLUSTER}" -o name 2>/dev/null | sed 's|pod/||' | sort -V; }
anypod() { local p; for p in $(pods); do [ "$(${K} -n "${NS}" get pod "${p}" -o jsonpath='{.status.phase}' 2>/dev/null)" = Running ] && { echo "${p}"; return; }; done; }

# sql POD PORT DB STATEMENT: a statement on one instance of a pod as the service role (tuples only).
sql() {
    ${K} -n "${NS}" exec "$1" -c kingresd -- sh -c "export PATH=/opt/kingres/bin:\$PATH PGPASSWORD=\$(cat /var/lib/kingres/service-credentials); psql -h 127.0.0.1 -p $2 -U kingresd -d $3 -Atc \"\$1\"" _ "$4" 2>&1
}
instances() { echo 5432 6432 6433; }   # the ports the instances of a pod may use (the primary of the server and the standbys of other groups)

dump() {
    local d p ap
    d="${DUMP_DIR}/$(echo "$1" | tr -c 'A-Za-z0-9\n' _ | cut -c1-40)"
    mkdir -p "${d}"
    ${K} -n "${NS}" get pods -o wide > "${d}/pods.txt" 2>&1
    ${K} -n "${NS}" get events --sort-by=.lastTimestamp > "${d}/events.txt" 2>&1
    ${K} -n "${NS}" get sts "${CLUSTER}" -o yaml > "${d}/statefulset.yaml" 2>&1
    ${K} -n "${NS}" get kingresclusters "${CLUSTER}" -o json > "${d}/cluster.json" 2>&1
    for p in $(pods); do ${K} -n "${NS}" logs "${p}" -c kingresd --tail=3000 > "${d}/${p}.log" 2>&1; done
    ${K} -n "${OPERATOR_NS}" logs deploy/kingres-operator --tail=2000 > "${d}/operator.log" 2>&1
    ap="$(anypod)"
    if [ -n "${ap}" ]; then
        api "${ap}" GET /servers > "${d}/servers.json" 2>&1
        api "${ap}" GET /tasks > "${d}/tasks.json" 2>&1
        api "${ap}" GET /alerts > "${d}/alerts.json" 2>&1
        api "${ap}" GET /failover > "${d}/failover.json" 2>&1
    fi
    echo "DUMP $1 -> ${d}"
}

# servers_live: true when every server of the catalog is live.
servers_live() {
    local ap out
    ap="$(anypod)"; [ -n "${ap}" ] || return 1
    out="$(api "${ap}" GET /servers)"
    [ -n "$(printf '%s' "${out}" | grep -o '"status":"live"')" ] && ! printf '%s' "${out}" | grep -q '"status":"\(dead\|unreachable\|down\)"'
}
# standbys_synced: every primary instance of every pod has its standbys streaming with a small lag.
standbys_synced() {
    local p port out
    for p in $(pods); do
        for port in $(instances); do
            out="$(sql "${p}" "${port}" postgres "select case when pg_is_in_recovery() then 'standby' else (select count(*) filter (where state <> 'streaming')::text || '/' || coalesce(max(pg_wal_lsn_diff(sent_lsn, replay_lsn)),0)::bigint::text from pg_stat_replication) end" 2>/dev/null | head -1)"
            case "${out}" in
                standby | "") ;;                                  # a standby, or no instance on this port
                psql:*) [ "${port}" = 5432 ] || continue; return 1 ;;   # a standby of another server's group refuses this server's service credential and a port without an instance refuses the connection; only the instance on 5432 must answer
                */*) [ "${out%%/*}" = 0 ] && [ "${out##*/}" -le "${MAX_LAG_BYTES}" ] || return 1 ;;
                *) return 1 ;;
            esac
        done
    done
    return 0
}
pod_ready() { [ "$(${K} -n "${NS}" get pod "$1" -o jsonpath='{.status.containerStatuses[?(@.name=="kingresd")].ready}' 2>/dev/null)" = true ]; }
pod_image() { ${K} -n "${NS}" get pod "$1" -o jsonpath='{.spec.containers[?(@.name=="kingresd")].image}' 2>/dev/null; }
healthy() { # healthy MAXSECONDS: every pod Ready, every server live, standbys in sync
    local t0 p ok
    t0=$(date +%s)
    while [ $(( $(date +%s) - t0 )) -lt "$1" ]; do
        ok=1
        for p in $(pods); do pod_ready "${p}" || ok=0; done
        if [ "${ok}" = 1 ] && servers_live && standbys_synced; then return 0; fi
        sleep 5
    done
    return 1
}
manager_leader() {
    local ap out
    ap="$(anypod)"; out="$(api "${ap}" GET /servers | tr '{' '\n' | grep '"isManagerLeader":true' | head -1)"
    printf '%s' "${out}" | sed -n 's/.*"id":"\([^".]*\)\..*/\1/p'
}

ts "== 1. the starting point"
OLD_IMAGE="$(pod_image "$(pods | head -1)")"
n=$(pods | wc -l)
if [ "${n}" -ge 3 ] && healthy 120; then res "start: ${n} pods, healthy" PASS "old image ${OLD_IMAGE}"; else res "start: ${n} pods, healthy" FAIL "needs three or more healthy servers"; exit 1; fi
if [ "${OLD_IMAGE}" = "${NEW_IMAGE}" ]; then res "start: old and new image differ" FAIL "both ${NEW_IMAGE}"; exit 1; fi
for p in $(pods); do [ "$(pod_image "${p}")" = "${OLD_IMAGE}" ] || res "start: ${p} runs the old image" FAIL "$(pod_image "${p}")"; done
LEADER="$(manager_leader)"
[ -n "${LEADER}" ] && res "start: manager leader found" PASS "${LEADER}" || res "start: manager leader found" FAIL "no server with isManagerLeader"
ORDER="$(pods | grep -vx "${LEADER}" | sort -rV) ${LEADER}"
ts "order: ${ORDER}"

ts "== 2. the image of the StatefulSet (nothing restarts)"
${K} -n "${NS}" patch sts "${CLUSTER}" --type strategic -p "{\"spec\":{\"updateStrategy\":{\"type\":\"OnDelete\"}}}" >/dev/null 2>&1
${K} -n "${NS}" set image "sts/${CLUSTER}" "kingresd=${NEW_IMAGE}" >/dev/null 2>&1; rc=$?
sleep 10
still=0; for p in $(pods); do [ "$(pod_image "${p}")" = "${OLD_IMAGE}" ] && pod_ready "${p}" || still=1; done
[ "${rc}" = 0 ] && [ "${still}" = 0 ] && res "image changed, no pod restarted" PASS "" || res "image changed, no pod restarted" FAIL "rc=${rc}"

ts "== 3. the pods, one at a time, the manager leader last"
for p in ${ORDER}; do
    t0=$(date +%s)
    uid="$(${K} -n "${NS}" get pod "${p}" -o jsonpath='{.metadata.uid}')"
    ${K} -n "${NS}" delete pod "${p}" --wait=true --timeout=240s >/dev/null 2>&1
    for _ in $(seq 1 60); do
        nuid="$(${K} -n "${NS}" get pod "${p}" -o jsonpath='{.metadata.uid}' 2>/dev/null)"
        [ -n "${nuid}" ] && [ "${nuid}" != "${uid}" ] && break; sleep 2
    done
    if healthy "${HEALTH_WAIT}" && [ "$(pod_image "${p}")" = "${NEW_IMAGE}" ]; then
        res "pod ${p} on the new image, cluster healthy" PASS "$(( $(date +%s) - t0 ))s"
    else
        res "pod ${p} on the new image, cluster healthy" FAIL "image $(pod_image "${p}") after $(( $(date +%s) - t0 ))s"
        echo "stopping: the next pod is not deleted while the cluster is not healthy"; echo "FAILS ${fails}"; exit 1
    fi
done

ts "== 4. the extensions, in every database, on every primary instance of every server"
EXTS="kingres_shard kingres_ledger kingres_columnar kingres_timepart kingres_sketch"
for p in $(pods); do
    for port in $(instances); do
        rec="$(sql "${p}" "${port}" postgres "select pg_is_in_recovery()" 2>/dev/null | head -1)"
        [ "${rec}" = f ] || continue
        for db in $(sql "${p}" "${port}" postgres "select datname from pg_database where datallowconn and not datistemplate order by 1"); do
            for e in ${EXTS}; do
                have="$(sql "${p}" "${port}" "${db}" "select extversion from pg_extension where extname='${e}'" | head -1)"
                [ -n "${have}" ] || continue
                out="$(sql "${p}" "${port}" "${db}" "alter extension ${e} update")"
                echo "${p}:${port} ${db} ${e} ${have} -> $(sql "${p}" "${port}" "${db}" "select extversion from pg_extension where extname='${e}'" | head -1) ${out}" | cut -c1-160
            done
        done
    done
done

ts "== 5. the end state"
bad=""
for p in $(pods); do
    [ "$(pod_image "${p}")" = "${NEW_IMAGE}" ] || bad="${bad} ${p}(image)"
    for port in $(instances); do
        rec="$(sql "${p}" "${port}" postgres "select pg_is_in_recovery()" 2>/dev/null | head -1)"
        [ "${rec}" = f ] || continue
        for db in $(sql "${p}" "${port}" postgres "select datname from pg_database where datallowconn and not datistemplate order by 1"); do
            old="$(sql "${p}" "${port}" "${db}" "select string_agg(e.extname||' '||e.extversion||'<'||a.default_version, ',') from pg_extension e join pg_available_extensions a on a.name=e.extname where e.extname like 'kingres\_%' and e.extversion <> a.default_version" | head -1)"
            [ -z "${old}" ] || bad="${bad} ${p}:${port}/${db}[${old}]"
        done
    done
done
[ -z "${bad}" ] && res "every pod on the new image, no extension below its default version" PASS "" || res "every pod on the new image, no extension below its default version" FAIL "${bad}"
ap="$(anypod)"
# The list of alerts keeps resolved alerts, so only an OPEN versionMismatch counts; the alert is cleared by the next version check of the manager leader, which can come a little
# after the last extension update: wait up to 180 seconds for it.
vm_open() { api "${ap}" GET /alerts | grep -q '"kind":"versionMismatch","severity":"[a-z]*","state":"open"'; }
vm_t=0; while vm_open && [ "${vm_t}" -lt 180 ]; do sleep 10; vm_t=$((vm_t + 10)); done
if vm_open; then res "no alert versionMismatch" FAIL "still open after ${vm_t}s"; else res "no alert versionMismatch" PASS "cleared after ${vm_t}s"; fi
healthy 120 && res "end: every server live, standbys in sync" PASS "" || res "end: every server live, standbys in sync" FAIL ""
echo "FAILS ${fails}"
[ "${fails}" = 0 ]
