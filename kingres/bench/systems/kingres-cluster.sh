#!/usr/bin/env bash
#
# kingres/bench/systems/kingres-cluster.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# S3 (one KingresDB server) and S4 (the product's own cluster of three servers, three groups, replica count 1), both from the release image of the product
# as containers of the benchmark network (design 6.2). The cluster is formed through the REST API only, as an operator does (the flow of
# packaging/test/test-compose.sh): initCluster on server 1, addServer for the others with the fingerprint pinned, then the database "bench" with sharding
# (128 buckets, the design's default), automatic failover on (design 6.2: it is off by default and the descriptor records its settings). The server settings
# are the ones the product derives from the memory quota (design F5); they are NOT set to pg-common.conf here. systems/settings-check.sh reads what every instance
# has and compares it with the file, so the report shows what is equal and what is not (systems/settings-differences.txt explains the known differences).
#
# Usage: kingres-cluster.sh up --servers 1|3 [--failover-timeout SECONDS] [--buckets 128] | down | status | connstr | api N METHOD PATH [JSON] | admin-psql N SQL
# "ready" exits 0 when every server has its standby ready (the redundancy of the cluster is whole).
# The scripts s3-kingres-single.sh and s4-kingres-cluster.sh call this with --servers 1 and 3.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=common.sh
# shellcheck source=common.sh
. "${here}/common.sh"

admin=root_admin
admin_pw='Bench-Passw0rd-1'
sdir="${KGB_DATA}/kc"
net_prefix="172.30.0.1" # server n has the address 172.30.0.1n

ip_of() { echo "${net_prefix}$1"; }
rest() { # rest N METHOD PATH [JSON]: the answer body then the HTTP code on its own line
  local n="$1" p="$3" b="${4:-}" a=(-s -X "$2" -w $'\n%{http_code}' -H 'Content-Type: application/json')
  [ ! -s "${sdir}/token${n}" ] || a+=(-H "Authorization: Bearer $(cat "${sdir}/token${n}")")
  [ -z "${b}" ] || a+=(-d "${b}")
  curl "${a[@]}" "http://$(ip_of "${n}"):8091/api/v1${p}" || true
}
code_of() { printf '%s' "${1##*$'\n'}"; }
body_of() { printf '%s' "${1%$'\n'*}"; }
login() { # login N
  local n="$1" out t="" i
  for i in 1 2 3 4 5 6; do
    out="$(rest "${n}" POST /auth/login "{\"username\":\"${admin}\",\"password\":\"${admin_pw}\",\"issueToken\":true}")"
    t="$(body_of "${out}" | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')"
    [ -z "${t}" ] || break
    sleep 2
  done
  [ -n "${t}" ] || die "sign-in on server ${n} failed: $(code_of "${out}")"
  printf '%s' "${t}" >"${sdir}/token${n}"
}
task_wait() { # task_wait N ID SECONDS
  local n="$1" id="$2" s="$3" st="" i
  for ((i = 0; i < s * 2; i++)); do
    st="$(body_of "$(rest "${n}" GET "/tasks/${id}")" | sed -n 's/^{"id":[0-9]*,"kind":"[^"]*","state":"\([a-z]*\)".*/\1/p')"
    case "${st}" in done) return 0 ;; failed | cancelled) die "task ${id} is ${st}: $(body_of "$(rest "${n}" GET "/tasks/${id}")" | cut -c1-400)" ;; esac
    sleep 0.5
  done
  die "task ${id} did not finish in ${s} s (state '${st}')"
}
fp_of() { docker exec "kgb-k$1" cat /var/lib/kingres/pki/bootstrap.crt | sed -n '/-----BEGIN CERTIFICATE-----/,/-----END CERTIFICATE-----/{/-----/d;p}' | base64 -d | sha256sum | cut -d' ' -f1; }

# standbys_ready N succeeds when the system database lists N standbys and every one is ready
standbys_ready() {
  local n c="" k
  for k in 1 2 3 4; do # the first running server answers: the check is not tied to server 1
    if [ "$(docker inspect -f '{{.State.Running}}' "kgb-k${k}" 2>/dev/null)" = true ]; then c="kgb-k${k}"; break; fi
  done
  [ -n "${c}" ] || return 1
  n="$(docker exec "${c}" sh -c 'PGPASSWORD=$(cat /var/lib/kingres/service-credentials) psql -X -h 127.0.0.1 -U kingresd -d kingres_system -Atc "select count(*) from kingres_cp.standby where state = '"'"'ready'"'"'"')"
  [ "${n}" = "$1" ]
}

# cluster_whole succeeds when every server container of the cluster runs and is healthy and the system database lists one ready standby for every server (the redundancy of
# the cluster is whole). A killed server fails the first condition at once; a failed-over group fails the second until its standby is rebuilt.
cluster_whole() {
  local servers n nets
  read -r servers _ <"${sdir}/shape"
  for n in $(seq 1 "${servers}"); do
    [ "$(docker inspect --format '{{.State.Health.Status}}' "kgb-k${n}" 2>/dev/null)" = healthy ] || return 1
    nets="$(docker inspect --format '{{json .NetworkSettings.Networks}}' "kgb-k${n}" 2>/dev/null)" || return 1
    grep -q "\"${KGB_NET}\"" <<<"${nets}" || return 1 # a server cut off from the network is not whole
  done
  [ "${servers}" = 1 ] || standbys_ready "${servers}"
}

# failover_reports prints the number of failover reports the control plane holds (one more for every failover it carried out), read through the first running server
failover_reports() {
  local k out
  for k in 1 2 3 4; do
    [ "$(docker inspect -f '{{.State.Running}}' "kgb-k${k}" 2>/dev/null)" = true ] || continue
    [ -s "${sdir}/token${k}" ] || login "${k}" 2>/dev/null || continue
    out="$(rest "${k}" GET /failover/reports)"
    [ "$(code_of "${out}")" = 200 ] || continue
    body_of "${out}" | { grep -o '"id":' || true; } | wc -l
    return 0
  done
  return 1
}

# shard_psql SQL runs a catalog query on the first running server (the map group's primary answers on 5432 of server 1; the victims of the cells are never server 1)
shard_psql() {
  local k
  for k in 1 2 3 4; do
    [ "$(docker inspect -f '{{.State.Running}}' "kgb-k${k}" 2>/dev/null)" = true ] || continue
    docker exec -e "PGPASSWORD=$(docker exec "kgb-k${k}" cat /var/lib/kingres/service-credentials)" "kgb-k${k}" psql -X -At -h 127.0.0.1 -p 5432 -U kingresd -d bench -c "$1" && return 0
  done
  return 1
}
# group_of HOST prints the shard group whose primary is on HOST; group_primary GROUP prints host:port of the primary of the group, read from the shard catalog
# (kingres.node), which is what the clients' routing uses, so a promotion shows here when the routing can follow it
group_of() { shard_psql "SELECT group_id FROM kingres.node WHERE host = '$1' AND role = 'primary' LIMIT 1"; }
group_primary() { shard_psql "SELECT host || ':' || port FROM kingres.node WHERE group_id = $1 AND role = 'primary' LIMIT 1"; }

# apply_common DIR: the settings of pg-common.conf are applied at the cluster level through the product's own configuration path (POST /config/changes/preview, then
# POST /config/changes, then POST /config/restarts for the settings that need a restart), as an operator would. A setting the product refuses or manages (the preview
# says so, with its text) is left out and its refusal is written to DIR/config-refused.tsv: that text is the reason in systems/settings-differences.txt. The cluster is fresh,
# so the restart is no downtime that matters; the cluster is waited for again afterwards.
apply_common() {
  local dir="$1" items body out prev i id
  command -v jq >/dev/null || die "jq is needed to apply the common settings (it builds the configuration request); install it on the host"
  mkdir -p "${dir}"
  : >"${dir}/config-refused.tsv"
  items="$(awk -F= '/^[[:space:]]*#/ || NF < 2 { next } { n = $1; v = $2; gsub(/^[ \t]+|[ \t]+$/, "", n); gsub(/^[ \t]+|[ \t]+$/, "", v); print n "\t" v }' "${here}/pg-common.conf" |
    jq -R -s -c 'split("\n") | map(select(length > 0) | split("\t") | {name: .[0], level: "cluster", value: .[1]})')"
  for i in 1 2 3; do
    body="{\"changes\":${items}}"
    out="$(rest 1 POST /config/changes/preview "${body}")"
    [ "$(code_of "${out}")" = 200 ] || die "config preview answered $(code_of "${out}"): $(body_of "${out}" | cut -c1-300)"
    prev="$(body_of "${out}")"
    [ "$(printf '%s' "${prev}" | jq -r .valid)" != true ] || break
    printf '%s' "${prev}" | jq -r --argjson it "${items}" '.problems[] | [($it[.index].name), .code, .message] | @tsv' >>"${dir}/config-refused.tsv"
    items="$(printf '%s' "${prev}" | jq -c --argjson it "${items}" '[.problems[].index] as $bad | [range(0; $it | length) | select(. as $k | $bad | index($k) | not) | $it[.]]')"
  done
  [ "$(printf '%s' "${prev}" | jq -r .valid)" = true ] || die "the configuration preview is still invalid after dropping the refused settings: $(printf '%s' "${prev}" | cut -c1-400)"
  # a task of the control plane that starts by itself after the set-up (found in the smoke of the second review: 409 operation_in_progress right after the cluster
  # was whole) is waited for, up to 5 minutes; any other answer stops the set-up
  for i in $(seq 1 60); do
    out="$(rest 1 POST /config/changes "{\"changes\":${items}}")"
    if [ "$(code_of "${out}")" = 409 ] && grep -q '"code":"operation_in_progress"' <<<"$(body_of "${out}")"; then sleep 5; else break; fi
  done
  [ "$(code_of "${out}")" = 202 ] || die "config apply answered $(code_of "${out}"): $(body_of "${out}" | cut -c1-300)"
  id="$(body_of "${out}" | sed -n 's/^{"id":\([0-9]*\),.*/\1/p')"
  task_wait 1 "${id}" 300
  if [ "$(printf '%s' "${prev}" | jq -r '.restartServerIds | length')" != 0 ]; then
    out="$(rest 1 POST /config/restarts '{"acknowledgeDowntime":true}')"
    case "$(code_of "${out}")" in
      202) task_wait 1 "$(body_of "${out}" | sed -n 's/^{"id":\([0-9]*\),.*/\1/p')" 900 ;;
      409) : ;; # nothing_pending
      *) die "config restart answered $(code_of "${out}"): $(body_of "${out}" | cut -c1-300)" ;;
    esac
  fi
  rest 1 GET /config/summary | head -1 | cut -c1-400 >"${dir}/config-summary.json" || true
  kgb_wait 300 cluster_whole || die "the cluster is not whole after the configuration change"
  # an early failover (a restart that made a group fail over, with the 30 s timeout and the cooldown of 5 minutes per group) would hide in the baseline of the cell and could
  # refuse the cell's own failover: the cluster must have carried out none
  [ "$(failover_reports)" = 0 ] || die "the cluster carried out a failover during set-up or the configuration change ($(failover_reports) reports): the cell would not start from a clean state"
}

# start_server N: the volume and the container of server N (server N has the address 172.30.0.1N)
start_server() {
  local n="$1"
  docker volume create "kgb-k${n}-data" >/dev/null
  # shellcheck disable=SC2046
  docker run -d --name "kgb-k${n}" --hostname "kgb-k${n}" --network "${KGB_NET}" --ip "$(ip_of "${n}")" \
    --memory "${KGB_SERVER_MEM}" --shm-size 1g --cpus "${KGB_SERVER_CPUS}" $(kgb_cpuset "server${n}") --stop-timeout 120 \
    --read-only --tmpfs /tmp --cap-drop ALL --security-opt no-new-privileges:true \
    -e KINGRES_INTERNAL_LISTEN=0.0.0.0:8092 -e "KINGRES_SERVER_HOST=kgb-k${n}" -e KINGRES_LOGIN_RATE_LIMIT=100000 \
    -v "kgb-k${n}-data:/var/lib/kingres" "${KGB_BASE_IMAGE}" >/dev/null
}

cmd_up() {
  bench_require_go # the owner's go-ahead: no system starts without it
  local servers=1 ftimeout=30 buckets=128 n
  while [ $# -gt 0 ]; do
    case "$1" in
      --servers) servers="$2"; shift 2 ;;
      --failover-timeout) ftimeout="$2"; shift 2 ;;
      --buckets) buckets="$2"; shift 2 ;;
      *) die "unknown option $1" ;;
    esac
  done
  case "${servers}" in 1 | 3) ;; *) die "--servers is 1 (S3) or 3 (S4)" ;; esac
  [ -z "$(kgb_names 'kgb-(etcd|haproxy|pg|k[0-9]|s1)')" ] || [ -n "${KGB_ALLOW_OTHERS:-}" ] || die "kgb-* containers exist: bring the other system down first (one system at a time)"
  docker image inspect "${KGB_BASE_IMAGE}" >/dev/null 2>&1 || die "image ${KGB_BASE_IMAGE} is missing"
  kgb_net_up
  rm -rf "${sdir}"
  mkdir -p "${sdir}"
  echo "${servers} ${ftimeout} ${buckets}" >"${sdir}/shape"
  for n in $(seq 1 "${servers}"); do
    start_server "${n}"
  done
  for n in $(seq 1 "${servers}"); do
    kgb_wait 120 bash -c "[ \"\$(docker inspect --format '{{.State.Health.Status}}' kgb-k${n})\" = healthy ]" || die "kgb-k${n} did not become healthy: docker logs kgb-k${n}"
  done
  local token mem=$((${KGB_SERVER_MEM%g} * 1024)) out
  token="$(docker exec kgb-k1 cat /var/lib/kingres/setup-token)"
  out="$(curl -s -X POST -w $'\n%{http_code}' -H 'Content-Type: application/json' -H "X-Setup-Token: ${token}" \
    -d "{\"clusterName\":\"kgb\",\"admin\":{\"username\":\"${admin}\",\"password\":\"${admin_pw}\"},\"dataPaths\":{\"dataDirectory\":\"/var/lib/kingres\"},\"memoryQuota\":{\"totalMegabytes\":${mem}}}" \
    "http://$(ip_of 1):8091/api/v1/setup/init-cluster")"
  [ "$(code_of "${out}")" = 202 ] || die "init-cluster answered $(code_of "${out}")"
  kgb_wait 240 bash -c "curl -s http://$(ip_of 1):8091/api/v1/setup/state | grep -q '\"state\":\"clustered\"'" || die "server 1 did not become clustered"
  login 1
  for n in $(seq 2 "${servers}"); do
    token="$(docker exec "kgb-k${n}" cat /var/lib/kingres/setup-token)"
    out="$(rest 1 POST /servers "{\"address\":\"kgb-k${n}:8091\",\"setupToken\":\"${token}\",\"expectedFingerprint\":\"$(fp_of "${n}")\"}")"
    [ "$(code_of "${out}")" = 202 ] || die "addServer ${n} answered $(code_of "${out}"): $(body_of "${out}" | cut -c1-300)"
    task_wait 1 "$(body_of "${out}" | sed -n 's/^{"id":\([0-9]*\),"kind":"server.add".*/\1/p')" 300
  done
  # the benchmark network may connect with TLS and SCRAM (the product refuses every client address that no rule names)
  rtype=hostssl; [ "${servers}" != 1 ] || rtype=host # S3 has no TLS for clients (see ssl_mode)
  out="$(rest 1 GET /settings/network-access)"
  rev="$(body_of "${out}" | sed -n 's/^{"revision":\([0-9]*\),.*/\1/p')"
  rules="$(body_of "${out}" | sed -n 's/.*"rules":\(\[.*\]\),"applyStatus".*/\1/p')"
  out="$(rest 1 PUT /settings/network-access "{\"revision\":${rev},\"tlsRequired\":false,\"rules\":${rules%]},{\"type\":\"${rtype}\",\"databases\":[\"all\"],\"users\":[\"all\"],\"address\":\"${KGB_SUBNET}\",\"method\":\"scram-sha-256\",\"comment\":\"benchmark network\"}]}")"
  [ "$(code_of "${out}")" = 202 ] || die "network access answered $(code_of "${out}"): $(body_of "${out}" | cut -c1-300)"
  task_wait 1 "$(body_of "${out}" | sed -n 's/^{"id":\([0-9]*\),.*/\1/p')" 120
  # automatic failover on, at the timeout asked, the counter as high as the contract allows (design 12.3)
  out="$(rest 1 PATCH /settings/cluster "{\"autoFailover\":{\"enabled\":true,\"timeoutSeconds\":${ftimeout},\"maxCount\":100}}")"
  case "$(code_of "${out}")" in 200 | 202) ;; *) die "cluster settings answered $(code_of "${out}"): $(body_of "${out}" | cut -c1-300)" ;; esac
  out="$(rest 1 POST /databases "{\"name\":\"bench\",\"sharding\":{\"enabled\":true,\"bucketCount\":${buckets}}}")"
  case "$(code_of "${out}")" in 200 | 201 | 202) ;; *) die "create database answered $(code_of "${out}"): $(body_of "${out}" | cut -c1-300)" ;; esac
  kgb_wait 120 bash -c "docker exec -e PGPASSWORD='${admin_pw}' kgb-k1 psql -X -h 127.0.0.1 -U ${admin} -d bench -Atc \"select count(*) from pg_extension where extname='kingres_shard'\" | grep -qx 1" || die "the database bench has no kingres_shard"
  # the benchmark connects as the service role of the servers (a superuser: create_distributed_table is for superusers only, and the harness distributes
  # its tables through SQL); each server has its own password, so the client holds a password file with one line per server
  kgb_client_up
  : >"${sdir}/pgpass"
  for n in $(seq 1 "${servers}"); do
    printf "kgb-k%s:5432:*:kingresd:%s\n" "${n}" "$(docker exec "kgb-k${n}" cat /var/lib/kingres/service-credentials)" >>"${sdir}/pgpass"
  done
  docker cp "${sdir}/pgpass" kgb-client:/root/.pgpass
  docker exec kgb-client chmod 0600 /root/.pgpass
  # the standbys are built in the background after the cluster is formed (one to several minutes); the replicas must be streaming before any load or fault,
  # or a failover has no standby to promote ("Group N has no standby to promote", found on 2026-12-13)
  if [ "${servers}" -gt 1 ]; then
    kgb_wait 900 standbys_ready "${servers}" || die "the standbys are not ready after 15 minutes"
  fi
  # the common settings, through the product's own configuration path, as an operator would (the cluster is formed, the standbys are ready)
  apply_common "${sdir}/config"
  note "S$([ "${servers}" = 1 ] && echo 3 || echo 4) up: ${servers} server(s), failover timeout ${ftimeout} s, ${buckets} buckets"
}

# A cluster of one server does not turn TLS on for its clients (the cluster certificates come when a second server joins; found 2026-12-13, ssl = off on S3),
# so S3 is reached with sslmode=prefer and S4 with require. The campaign report names this difference next to every S3 figure.
ssl_mode() { if docker inspect kgb-k2 >/dev/null 2>&1; then printf require; else printf prefer; fi; }

cmd_connstr() { # the connection string of the clients: every running server, load spread by libpq (design 6.2, P5)
  local hosts="" n c=0
  for n in 1 2 3 4; do docker inspect "kgb-k${n}" >/dev/null 2>&1 && { hosts="${hosts:+${hosts},}kgb-k${n}:5432"; c=$((c + 1)); }; done
  printf 'postgresql://kingresd@%s/bench?sslmode=%s' "${hosts}" "$(ssl_mode)"
  [ "${c}" -le 1 ] || printf '&load_balance_hosts=random'
}

cmd_setup_connstr() { printf 'postgresql://kingresd@kgb-k1:5432/bench?sslmode=%s' "$(ssl_mode)"; } # the map group starts on server 1 (DDL and create_distributed_table go there)
cmd_wal_connstrs() { local n; for n in 1 2 3 4; do if docker inspect "kgb-k${n}" >/dev/null 2>&1; then printf 'postgresql://kingresd@kgb-k%s:5432/bench?sslmode=%s\n' "${n}" "$(ssl_mode)"; fi; done; }

# add-server N: a new, empty server joins the running cluster (W7: the fourth server; the rebalance is a separate command)
cmd_add_server() {
  bench_require_go # the owner's go-ahead: a new server is a start
  local n="${1:?server number}" token out
  start_server "${n}"
  kgb_wait 120 bash -c "[ \"\$(docker inspect --format '{{.State.Health.Status}}' kgb-k${n})\" = healthy ]" || die "kgb-k${n} did not become healthy"
  token="$(docker exec "kgb-k${n}" cat /var/lib/kingres/setup-token)"
  out="$(rest 1 POST /servers "{\"address\":\"kgb-k${n}:8091\",\"setupToken\":\"${token}\",\"expectedFingerprint\":\"$(fp_of "${n}")\"}")"
  [ "$(code_of "${out}")" = 202 ] || die "addServer ${n} answered $(code_of "${out}"): $(body_of "${out}" | cut -c1-300)"
  task_wait 1 "$(body_of "${out}" | sed -n 's/^{"id":\([0-9]*\),"kind":"server.add".*/\1/p')" 600
  printf "kgb-k%s:5432:*:kingresd:%s\n" "${n}" "$(docker exec "kgb-k${n}" cat /var/lib/kingres/service-credentials)" >>"${sdir}/pgpass"
  docker cp "${sdir}/pgpass" kgb-client:/root/.pgpass
  docker exec kgb-client chmod 0600 /root/.pgpass
  note "server ${n} joined"
}

# rebalance: starts the rebalance of the control plane and prints the id of its task (the caller waits and reads the report)
cmd_rebalance() {
  bench_require_go # the owner's go-ahead: a rebalance is a load on the cluster
  local out
  out="$(rest 1 POST /rebalance '{"maxConcurrentMoves":1}')"
  [ "$(code_of "${out}")" = 202 ] || die "rebalance answered $(code_of "${out}"): $(body_of "${out}" | cut -c1-300)"
  body_of "${out}" | sed -n 's/^{"id":\([0-9]*\),.*/\1/p'
}

cmd_down() {
  local c
  for c in $(kgb_names "kgb-k[0-9]"); do docker rm -f "${c}" >/dev/null; done
  for c in $(docker volume ls -q | grep -E '^kgb-k[0-9]-data' || true); do docker volume rm "${c}" >/dev/null; done
  rm -rf "${sdir}"
}

sub="${1:-}"
[ -n "${sub}" ] || die "usage: kingres-cluster.sh up|down|status|connstr|api"
shift
case "${sub}" in
  up) cmd_up "$@" ;;
  down) cmd_down ;;
  add-server) cmd_add_server "$@" ;;
  rebalance) cmd_rebalance ;;
  connstr) cmd_connstr ;;
  ready) cluster_whole ;;
  failover-reports) failover_reports ;;
  group-of) group_of "$1" ;;
  apply-common) apply_common "$1" ;;
  group-primary) group_primary "$1" ;;
  setup-connstr) cmd_setup_connstr ;;
  wal-connstrs) cmd_wal_connstrs ;;
  api) rest "$@" ;;
  admin-psql) n="$1"; shift; docker exec -e "PGPASSWORD=${admin_pw}" "kgb-k${n}" psql -X -h 127.0.0.1 -U "${admin}" -d bench -Atc "$*" ;;
  status) docker ps --filter name=kgb-k --format '{{.Names}} {{.Status}}' ;;
  *) die "unknown command ${sub}" ;;
esac
