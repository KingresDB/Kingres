#!/usr/bin/env bash
#
# kingres/bench/systems/s1-postgres.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# S1 (on the developer machine, S1b of design 6.1): one plain PostgreSQL instance of the KingresDB image with none of the KingresDB extensions in
# shared_preload_libraries, TLS 1.3, SCRAM, wal_level logical, the common settings of pg-common.conf, no standby. One container, kgb-s1.
#
# Usage: s1-postgres.sh up | down | connstr | status
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=common.sh
# shellcheck source=common.sh
. "${here}/common.sh"
pw="bench-super-pw"
s1="${KGB_DATA}/s1"

case "${1:-}" in
  up)
    bench_require_go # the owner's go-ahead: no system starts without it
    [ -z "$(kgb_names 'kgb-(etcd|haproxy|pg|k[0-9]|s1)')" ] || [ -n "${KGB_ALLOW_OTHERS:-}" ] || die "kgb-* containers exist: bring the other system down first (one system at a time)"
    kgb_net_up
    rm -rf "${s1}"
    mkdir -p "${s1}/pki"
    kgb_pki "${s1}/pki" s1
    docker volume create kgb-s1-data >/dev/null
    docker run --rm --user root --entrypoint sh -v kgb-s1-data:/pgdata -v "${s1}/pki:/pkisrc:ro" "${KGB_BASE_IMAGE}" -c \
      'mkdir -p /pgdata/pki && cp /pkisrc/* /pgdata/pki/ && chmod 0600 /pgdata/pki/*.key && chown -R 10001:10001 /pgdata && chmod 0700 /pgdata'
    { cat "${here}/pg-common.conf"; printf "ssl_cert_file = '/pgdata/pki/s1.crt'\nssl_key_file = '/pgdata/pki/s1.key'\nlisten_addresses = '*'\n"; } >"${s1}/postgresql.bench.conf"
    printf '%s\n' "${pw}" >"${s1}/pw"
    # shellcheck disable=SC2046
    docker run -d --name kgb-s1 --hostname s1 --network "${KGB_NET}" --network-alias s1 --memory "${KGB_SERVER_MEM}" --shm-size 1g --cpus "${KGB_SERVER_CPUS}" $(kgb_cpuset server1) \
      --stop-timeout 60 --no-healthcheck --entrypoint sh -v kgb-s1-data:/pgdata -v "${s1}:/conf:ro" "${KGB_BASE_IMAGE}" -c '
        set -e
        if [ ! -f /pgdata/data/PG_VERSION ]; then
          initdb -D /pgdata/data -U postgres --pwfile=/conf/pw --auth-host=scram-sha-256 --auth-local=trust --data-checksums -E UTF8 >/dev/null
          printf "hostssl all all all scram-sha-256\n" >>/pgdata/data/pg_hba.conf
          printf "include = '"'"'/conf/postgresql.bench.conf'"'"'\n" >>/pgdata/data/postgresql.conf
        fi
        exec postgres -D /pgdata/data' >/dev/null
    kgb_wait 120 docker exec kgb-s1 pg_isready -q -h 127.0.0.1 || die "S1 did not start: docker logs kgb-s1"
    note "S1 up"
    ;;
  down)
    docker rm -f kgb-s1 >/dev/null 2>&1 || true
    docker volume rm kgb-s1-data >/dev/null 2>&1 || true
    rm -rf "${s1}"
    ;;
  connstr) printf 'postgresql://postgres:%s@s1:5432/postgres?sslmode=require' "${pw}" ;;
  status) docker ps --filter name=kgb-s1 --format '{{.Names}} {{.Status}}' ;;
  *) die "usage: s1-postgres.sh up|down|connstr|status" ;;
esac
