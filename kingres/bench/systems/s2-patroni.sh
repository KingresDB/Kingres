#!/usr/bin/env bash
#
# kingres/bench/systems/s2-patroni.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# S2, the baseline (design 6.2): Patroni with etcd, PostgreSQL of the KingresDB image without any KingresDB extension, one primary and synchronous
# standbys, TLS 1.3 and SCRAM on the clients, on streaming replication (sslmode=verify-full) and on the Patroni REST and etcd traffic, the common settings
# of pg-common.conf in the configuration of the cluster (the DCS). Containers on the benchmark network: kgb-etcd and kgb-pg1 .. kgb-pgN.
#
# Usage: s2-patroni.sh up [--topology 2c|3h] [--profile defaults|equal|floor] [--proxy] | down | status | primary | connstr | kill-etcd-check
#   ready: exit 0 when one leader, every other node a running replica and the synchronous standby named (the redundancy of the cluster is whole)
#   --topology 2c   one primary and ONE synchronous standby (two copies, as S4 with replica count 1); the third host of the design is etcd
#   --topology 3h   one primary and two standbys (three copies); synchronous_node_count stays 1
#   --profile       the failover timers (design 6.2, decision P17-F1): defaults (ttl 30, loop_wait 10, retry_timeout 10), equal (ttl 30 as the effective
#                   30 s of S4, loop_wait 5, retry_timeout 5) and floor (the lowest values the validator of Patroni 4.1.5 accepts: ttl 20, loop_wait 1,
#                   retry_timeout 3; patroni/validator.py lines 1063 to 1065 of the pinned release). The values are recorded in $KGB_DATA/s2/profile.
# "ready" exits 0 when the redundancy is whole: one leader, every other node a running replica and the synchronous standby named.
# The connection string is printed by "connstr": the hosts, target_session_attrs=read-write, sslmode=require (no proxy, design 6.2).
# --proxy adds kgb-haproxy, the way Patroni is commonly deployed (issue 119): HAProxy in TCP mode in front of the nodes, checking Patroni's REST endpoint /primary,
# after the template of Patroni (extras/confd/templates/haproxy.tmpl of 4.1.5: the same timeouts, "option httpchk HEAD /primary" and
# "inter 3s fall 3 rise 2 on-marked-down shutdown-sessions"), the check over TLS because this REST API has TLS. "connstr-proxy" prints the connection string through
# it; TLS and SCRAM stay end to end between the client and PostgreSQL.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=common.sh
# shellcheck source=common.sh
. "${here}/common.sh"

s2="${KGB_DATA}/s2"
super_pw="bench-super-pw"
repl_pw="bench-repl-pw"

nodes_of() { case "$1" in 2c) echo "1 2" ;; 3h) echo "1 2 3" ;; *) die "topology is 2c or 3h" ;; esac; }

profile_values() { # ttl loop retry
  case "$1" in
    defaults) echo "30 10 10" ;;
    equal) echo "30 5 5" ;;
    floor) echo "20 1 3" ;;
    *) die "profile is defaults, equal or floor" ;;
  esac
}

write_conf() { # write_conf N TOPOLOGY PROFILE
  local n="$1" ttl loop retry
  read -r ttl loop retry <<<"$(profile_values "$3")"
  mkdir -p "${s2}/conf${n}"
  cat >"${s2}/conf${n}/patroni.yml" <<YML
scope: kgb
namespace: /kgb/
name: pg${n}
restapi:
  listen: 0.0.0.0:8008
  connect_address: pg${n}:8008
  certfile: /pgdata/pki/pg${n}.crt
  keyfile: /pgdata/pki/pg${n}.key
  cafile: /pgdata/pki/ca.crt
etcd3:
  hosts: etcd:2379
  protocol: https
  cert: /pgdata/pki/pg${n}.crt
  key: /pgdata/pki/pg${n}.key
  cacert: /pgdata/pki/ca.crt
bootstrap:
  dcs:
    ttl: ${ttl}
    loop_wait: ${loop}
    retry_timeout: ${retry}
    maximum_lag_on_failover: 1048576
    synchronous_mode: true
    synchronous_node_count: 1
    postgresql:
      use_pg_rewind: true
      use_slots: true
      parameters:
$(kgb_conf_to_yaml "${here}/pg-common.conf")
        ssl_cert_file: /pgdata/pki/pgnodes.crt
        ssl_key_file: /pgdata/pki/pgnodes.key
        ssl_ca_file: /pgdata/pki/ca.crt
  initdb:
    - encoding: UTF8
    - data-checksums
  pg_hba:
    - local all all trust
    - host all all 127.0.0.1/32 trust
    - hostssl replication replicator all scram-sha-256
    - hostssl all all all scram-sha-256
postgresql:
  listen: 0.0.0.0:5432
  connect_address: pg${n}:5432
  data_dir: /pgdata/data
  bin_dir: /opt/kingres/bin
  pgpass: /pgdata/pgpass
  authentication:
    superuser: { username: postgres, password: ${super_pw}, sslmode: require }
    replication: { username: replicator, password: ${repl_pw}, sslmode: verify-full, sslrootcert: /pgdata/pki/ca.crt }
tags:
  nofailover: false
  noloadbalance: false
  clonefrom: false
  nosync: false
YML
}

write_proxy() { # write_proxy FILE TOPOLOGY
  local n
  {
    cat <<'CFG'
global
    maxconn 100
    log stdout format raw local0

defaults
    log global
    mode tcp
    retries 2
    timeout client 30m
    timeout connect 4s
    timeout server 30m
    timeout check 5s

listen primary
    bind *:5000
    option httpchk HEAD /primary
    http-check expect status 200
    default-server inter 3s fall 3 rise 2 on-marked-down shutdown-sessions
CFG
    for n in $(nodes_of "$2"); do printf '    server pg%s pg%s:5432 maxconn 100 check port 8008 check-ssl verify required ca-file /pki/ca.crt\n' "${n}" "${n}"; done
  } >"$1"
}

proxy_answers_primary() { # a session through the proxy reaches a server that is not in recovery
  [ "$(docker exec -e PGPASSWORD="${super_pw}" kgb-pg1 psql -X -At "host=haproxy port=5000 user=postgres dbname=postgres sslmode=require connect_timeout=3" -c "select pg_is_in_recovery()")" = f ]
}

start_proxy() { # start_proxy TOPOLOGY
  write_proxy "${s2}/haproxy.cfg" "$1"
  chmod 0644 "${s2}/haproxy.cfg"
  # shellcheck disable=SC2046
  docker run -d --name kgb-haproxy --hostname haproxy --network "${KGB_NET}" --network-alias haproxy $(kgb_cpuset aux) --memory 512m \
    -v "${s2}/haproxy.cfg:/usr/local/etc/haproxy/haproxy.cfg:ro" -v "${s2}/pki/ca.crt:/pki/ca.crt:ro" "${HAPROXY_IMAGE}" >/dev/null
  kgb_wait 60 proxy_answers_primary || die "the proxy does not lead to the primary: docker logs kgb-haproxy"
}

cmd_up() {
  bench_require_go # the owner's go-ahead: no system starts without it
  local topo=2c prof=defaults proxy=0
  while [ $# -gt 0 ]; do
    case "$1" in --topology) topo="$2"; shift 2 ;; --profile) prof="$2"; shift 2 ;; --proxy) proxy=1; shift ;; *) die "unknown option $1" ;; esac
  done
  [ -z "$(kgb_names 'kgb-(etcd|haproxy|pg|k[0-9]|s1)')" ] || [ -n "${KGB_ALLOW_OTHERS:-}" ] || die "kgb-* containers exist: bring the other system down first (one system at a time)"
  docker image inspect "${KGB_PATRONI_IMAGE}" >/dev/null 2>&1 || die "image ${KGB_PATRONI_IMAGE} is missing: run common build step (s2-patroni.sh build)"
  docker image inspect "${ETCD_IMAGE}" >/dev/null 2>&1 || docker pull -q "${ETCD_IMAGE}" >/dev/null
  [ "${proxy}" = 0 ] || docker image inspect "${HAPROXY_IMAGE}" >/dev/null 2>&1 || docker pull -q "${HAPROXY_IMAGE}" >/dev/null
  kgb_net_up
  rm -rf "${s2}"
  mkdir -p "${s2}/pki"
  local n names=(etcd) nodes
  nodes="$(nodes_of "${topo}")"
  for n in ${nodes}; do names+=("pg${n}"); done
  kgb_pki "${s2}/pki" "${names[@]}"
  # Patroni gives the PostgreSQL parameters of the DCS (ssl_cert_file among them) to every node. One certificate that names every node, or a promoted node would present
  # the certificate of node 1 and replication with sslmode=verify-full would fail after a failover (found in the pilot of 2026-12-22: the old primary came back as a
  # replica that never attached). The Patroni REST and etcd certificates stay one per node.
  local sans="DNS:localhost,IP:127.0.0.1"
  for n in ${nodes}; do sans="${sans},DNS:pg${n}"; done
  openssl req -newkey rsa:2048 -nodes -subj "/CN=pgnodes" -keyout "${s2}/pki/pgnodes.key" -out "${s2}/pki/pgnodes.csr" 2>/dev/null
  printf 'subjectAltName=%s\nextendedKeyUsage=serverAuth,clientAuth\n' "${sans}" >"${s2}/pki/pgnodes.ext"
  openssl x509 -req -in "${s2}/pki/pgnodes.csr" -CA "${s2}/pki/ca.crt" -CAkey "${s2}/pki/ca.key" -CAcreateserial -days 30 -extfile "${s2}/pki/pgnodes.ext" -out "${s2}/pki/pgnodes.crt" 2>/dev/null
  chmod 0644 "${s2}"/pki/pgnodes.crt "${s2}"/pki/pgnodes.key
  echo "${topo} ${prof} $(profile_values "${prof}")" >"${s2}/profile"
  # etcd: one member, TLS on the client port, the data in a volume of its own (design 6.2: its disk is a confounder; one member is what the one-host
  # etcd of the design is; a member that fails is not part of the faults of the dev campaign).
  # shellcheck disable=SC2046
  docker run -d --name kgb-etcd --hostname etcd --network "${KGB_NET}" --network-alias etcd $(kgb_cpuset aux) --memory 1g \
    -v "${s2}/pki:/pki:ro" -v kgb-etcd-data:/data "${ETCD_IMAGE}" /usr/local/bin/etcd --name etcd --data-dir /data \
    --listen-client-urls https://0.0.0.0:2379 --advertise-client-urls https://etcd:2379 \
    --cert-file /pki/etcd.crt --key-file /pki/etcd.key --trusted-ca-file /pki/ca.crt >/dev/null
  for n in ${nodes}; do
    write_conf "${n}" "${topo}" "${prof}"
    docker volume create "kgb-pg${n}-data" >/dev/null
    # the keys must belong to the user of the server with mode 0600 (PostgreSQL refuses others): one-off copy into the volume as root
    docker run --rm --user root --entrypoint sh -v "kgb-pg${n}-data:/pgdata" -v "${s2}/pki:/pkisrc:ro" "${KGB_BASE_IMAGE}" -c \
      'mkdir -p /pgdata/pki && cp /pkisrc/* /pgdata/pki/ && chmod 0600 /pgdata/pki/*.key && chown -R 10001:10001 /pgdata && chmod 0700 /pgdata'
    # shellcheck disable=SC2046
    docker run -d --name "kgb-pg${n}" --hostname "pg${n}" --network "${KGB_NET}" --network-alias "pg${n}" \
      --memory "${KGB_SERVER_MEM}" --shm-size 1g --cpus "${KGB_SERVER_CPUS}" $(kgb_cpuset "server${n}") --stop-timeout 60 --no-healthcheck \
      -v "kgb-pg${n}-data:/pgdata" -v "${s2}/conf${n}:/conf:ro" "${KGB_PATRONI_IMAGE}" >/dev/null
    # the first node must be the leader (and finish the bootstrap) before the next starts
    if [ "${n}" = 1 ]; then kgb_wait 120 role_is 1 "master|primary" || die "pg1 did not become the leader: docker logs kgb-pg1"; fi
  done
  kgb_wait 180 cluster_ready "${topo}" || die "the cluster did not become ready (one leader, the standbys streaming): docker exec kgb-pg1 patronictl"
  [ "${proxy}" = 0 ] || start_proxy "${topo}"
  note "S2 up: topology ${topo}, profile ${prof} ($(cat "${s2}/profile"))"
}

# every read is bounded: a Patroni that is stopped (fault P4) accepts the connection and never answers, and an unbounded read held the whole redundancy poll until the repair
patroni_get() { docker exec "kgb-pg$1" curl -s --connect-timeout 1 --max-time 2 --cacert /pgdata/pki/ca.crt "https://pg$1:8008/$2"; }
# the answers are captured before they are searched: under pipefail a grep -q that leaves early can make its writer fail, and the condition with it
role_is() { local o; o="$(patroni_get "$1" "")" || return 1; grep -Eq "\"role\": *\"($2)\"" <<<"${o}"; }
replica_running() { local o; o="$(patroni_get "$1" "")" || return 1; grep -q '"role": *"replica"' <<<"${o}" && grep -q '"state": *"running"' <<<"${o}"; }
cluster_ready() { # one leader, every other node a running replica, the synchronous standby named
  local topo="$1" n lead=0 repl=0 want
  for n in $(nodes_of "${topo}"); do
    if role_is "${n}" "master|primary"; then lead=$((lead + 1)); elif replica_running "${n}"; then repl=$((repl + 1)); fi
  done
  want=$(($(nodes_of "${topo}" | wc -w) - 1))
  [ "${lead}" = 1 ] && [ "${repl}" = "${want}" ] && sync_named
}
# sync_named: the cluster record, read from the first running node that answers (never tied to one node: the victim may be pg1), names a synchronous standby
sync_named() {
  local n o
  for n in 1 2 3; do
    docker inspect "kgb-pg${n}" >/dev/null 2>&1 || continue
    o="$(patroni_get "${n}" cluster 2>/dev/null)" || continue
    if grep -q '"sync_standby"' <<<"${o}"; then return 0; fi
  done
  return 1
}
cmd_leader_other() { # the number of a node other than $1 that reports itself the leader (a promotion seen from outside the victim)
  local n
  for n in 1 2 3; do
    [ "${n}" != "$1" ] && docker inspect "kgb-pg${n}" >/dev/null 2>&1 && role_is "${n}" "master|primary" && { echo "${n}"; return 0; }
  done
  return 1
}

cmd_status() {
  local n
  for n in 1 2 3; do
    docker inspect "kgb-pg${n}" >/dev/null 2>&1 || continue
    printf 'pg%s: %s\n' "${n}" "$(patroni_get "${n}" "" 2>/dev/null | tr -d '\n ' | cut -c1-160)"
  done
}

cmd_primary() { # the number of the node that is the leader, if any
  local n
  for n in 1 2 3; do docker inspect "kgb-pg${n}" >/dev/null 2>&1 && role_is "${n}" "master|primary" && { echo "${n}"; return 0; }; done
  return 1
}

cmd_connstr() { # the hosts of the running nodes, the user postgres, one database
  local hosts="" n
  for n in 1 2 3; do docker inspect "kgb-pg${n}" >/dev/null 2>&1 && hosts="${hosts:+${hosts},}pg${n}:5432"; done
  printf 'postgresql://postgres:%s@%s/postgres?sslmode=require&target_session_attrs=read-write' "${super_pw}" "${hosts}"
}

cmd_connstr_proxy() {
  docker inspect kgb-haproxy >/dev/null 2>&1 || die "S2 was started without --proxy"
  printf 'postgresql://postgres:%s@haproxy:5000/postgres?sslmode=require' "${super_pw}"
}

cmd_build() {
  # shellcheck disable=SC2154
  docker build -q -f "${here}/Dockerfile.patroni" --build-arg "BASE=${KGB_BASE_IMAGE}" --build-arg "PATRONI_VERSION=${PATRONI_VERSION}" \
    --build-arg "PSYCOPG_VERSION=${PSYCOPG_VERSION}" -t "${KGB_PATRONI_IMAGE}" "${here}"
}

cmd_down() {
  local c
  for c in $(kgb_names "kgb-(etcd|haproxy|pg)"); do docker rm -f "${c}" >/dev/null; done
  for c in $(docker volume ls -q | grep -E '^kgb-(etcd|pg)' || true); do docker volume rm "${c}" >/dev/null; done
  rm -rf "${s2}"
}

sub="${1:-}"
[ -n "${sub}" ] || die "usage: s2-patroni.sh up|down|status|primary|connstr|connstr-proxy|build|ready"
shift
case "${sub}" in
  up) cmd_up "$@" ;;
  down) cmd_down ;;
  status) cmd_status ;;
  primary) cmd_primary ;;
  leader-other) cmd_leader_other "$1" ;;
  connstr) cmd_connstr ;;
  connstr-proxy) cmd_connstr_proxy ;;
  ready) cluster_ready "$(cut -d" " -f1 "${s2}/profile")" ;;
  build) cmd_build ;;
  *) die "unknown command ${sub}" ;;
esac
