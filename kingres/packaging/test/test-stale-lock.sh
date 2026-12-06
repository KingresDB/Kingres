#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-stale-lock.sh
#
# Issue 65: after "docker kill --signal KILL" and a start, PostgreSQL could refuse to start because a lock file on the volume
# (postmaster.pid of the data directory, or the lock of the Unix socket) named a process id that the NEW container had given to an
# unrelated process (process ids start again from 1 in a container).  This test makes a one-node cluster in a container and then,
# N times, kills the container hard, optionally puts such a lock file on the volume, starts the container and asks the database for
# SELECT 1.
#
#   --image TAG        the image (required)
#   --iterations N     rounds (default 5)
#   --mode MODE        kill         only kill and start (the lock files are whatever the kill left; reproduces the issue only by chance)
#                      socket       before each start, plant a lock of the socket that names the process id of the entrypoint script of the
#                                   first life (alive again in the new container, and not the postmaster): deterministic
#                      data         the same for postmaster.pid
#                      both         both files
#                      (default: both)
#   --prefix P         name prefix of the container, the volume (default kw3i65)
#   --port PORT        host port of the panel (127.0.0.1; default 46701)
#   --keep             leave the container and the volume
#
# Needs docker and curl on the host.  Nothing but the container and the volume of the prefix is touched.
#
# shellcheck disable=SC2016
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "${here}/lib.sh"
# shellcheck source=flow.sh
. "${here}/flow.sh"

image="" iterations=5 mode=both prefix=kw3i65 port=46701 keep=0
while [ "$#" -gt 0 ]; do
    case "$1" in
        --image) image="$2"; shift 2 ;;
        --iterations) iterations="$2"; shift 2 ;;
        --mode) mode="$2"; shift 2 ;;
        --prefix) prefix="$2"; shift 2 ;;
        --port) port="$2"; shift 2 ;;
        --keep) keep=1; shift ;;
        *) echo "test-stale-lock.sh: unknown argument '$1'" >&2; exit 2 ;;
    esac
done
[ -n "${image}" ] || { echo "test-stale-lock.sh: --image is required" >&2; exit 2; }
case "${mode}" in kill | socket | data | both) ;; *) echo "test-stale-lock.sh: unknown mode '${mode}'" >&2; exit 2 ;; esac

name="${prefix}-n1"
volume="${prefix}-vol"
cleanup() {
    if [ "${keep}" -eq 0 ]; then
        docker rm -f "${name}" >/dev/null 2>&1 || true
        docker volume rm "${volume}" >/dev/null 2>&1 || true
    fi
}
trap cleanup EXIT
docker rm -f "${name}" >/dev/null 2>&1 || true
docker volume rm "${volume}" >/dev/null 2>&1 || true
docker volume create "${volume}" >/dev/null

API_CURL=(curl)
API_BASE="http://127.0.0.1:${port}/api/v1"
TOKEN_CMD=stale_token
DATA_DIR=/var/lib/kingres
stale_token() { docker exec "${name}" cat /var/lib/kingres/setup-token; }
psql_in() { docker exec -e PGPASSWORD="${FLOW_PASSWORD}" "${name}" psql -h 127.0.0.1 -p 5432 -U "${FLOW_ADMIN}" -d postgres -Atc "$1"; }

note "starting the container from ${image}"
docker run --detach --name "${name}" --read-only --tmpfs /tmp --stop-timeout 120 --cap-drop ALL --security-opt no-new-privileges \
    --publish "127.0.0.1:${port}:8091" --volume "${volume}:/var/lib/kingres" "${image}" >/dev/null
wait_api() { for _ in $(seq 1 120); do [ "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:${port}/api/v1/setup/state" || true)" = 200 ] && return 0; sleep 1; done; return 1; }
check "the panel answers" wait_api
flow_init_cluster stale-lock

# The process id of the entrypoint script in this life: tini starts it first in every life, so the same id is alive again after a restart, and it is not a postmaster.
entrypoint_pid() {
    docker exec "${name}" sh -c 'for p in /proc/[0-9]*; do if tr "\0" " " <"$p/cmdline" 2>/dev/null | grep -q "^/bin/sh /usr/local/bin/kingres-entrypoint"; then echo "${p#/proc/}"; exit 0; fi; done' | head -1
}
kpid="$(entrypoint_pid)"
note "the entrypoint has the process id ${kpid}"
check "a process id of the entrypoint was found" test -n "${kpid}"

wait_db() { for _ in $(seq 1 60); do [ "$(psql_in "select 1" 2>/dev/null || true)" = 1 ] && return 0; sleep 1; done; return 1; }
check "the database answers before the first kill" wait_db

# plant KIND: write a lock file of the kind (socket or data) that names the process id kpid, as PostgreSQL does, an hour old, on the stopped volume.
plant() {
    docker run --rm --user 10001:10001 --entrypoint sh --volume "${volume}:/var/lib/kingres" "${image}" -c '
        kpid=$1; kind=$2; now=$(date +%s); old=$((now - 3600))
        data=/var/lib/kingres/instances/1/pgdata; sock=/var/lib/kingres/run/1
        if [ "$kind" = socket ] || [ "$kind" = both ]; then
            mkdir -p "$sock"
            printf "%s\n%s\n%s\n5432\n%s\n" "$kpid" "$data" "$old" "$sock" >"$sock/.s.PGSQL.5432.lock"
            rm -f "$sock/.s.PGSQL.5432"; : >"$sock/.s.PGSQL.5432"
            touch -d "@$old" "$sock/.s.PGSQL.5432.lock"
        fi
        if [ "$kind" = data ] || [ "$kind" = both ]; then
            printf "%s\n%s\n%s\n5432\n%s\n*\n  0 0\nready   \n" "$kpid" "$data" "$old" "$sock" >"$data/postmaster.pid"
            touch -d "@$old" "$data/postmaster.pid"
        fi' _ "${kpid}" "$1"
}

ok=0
for i in $(seq 1 "${iterations}"); do
    docker kill --signal KILL "${name}" >/dev/null
    [ "${mode}" = kill ] || plant "${mode}"
    docker start "${name}" >/dev/null
    up=0
    for _ in $(seq 1 150); do
        if [ "$(psql_in 'select 1' 2>/dev/null || true)" = 1 ]; then up=1; break; fi
        sleep 1
    done
    if [ "${up}" -eq 1 ]; then
        ok=$((ok + 1))
        pass "round ${i}: the database answers after the kill and the start"
    else
        fail "round ${i}: the database does not answer; the log says:"
{ docker logs --tail 400 "${name}" 2>&1; docker exec "${name}" sh -c 'cat /var/lib/kingres/instances/1/pgdata/kingres-startup.log /var/lib/kingres/instances/1/pgdata/log/* 2>/dev/null' 2>&1; } | grep -aiE "FATAL|HINT.*postmaster" | tail -n 8 | cut -c1-300 | sed 's/^/      | /' || true
        # a later round starts from a working node: remove what is in the way as the guide says (the stopped container, the lock files)
        docker stop -t 5 "${name}" >/dev/null 2>&1 || true
        docker run --rm --user 10001:10001 --entrypoint sh --volume "${volume}:/var/lib/kingres" "${image}" -c 'rm -f /var/lib/kingres/run/1/.s.PGSQL.5432 /var/lib/kingres/run/1/.s.PGSQL.5432.lock /var/lib/kingres/instances/1/pgdata/postmaster.pid' || true
        docker start "${name}" >/dev/null
        for _ in $(seq 1 150); do [ "$(psql_in 'select 1' 2>/dev/null || true)" = 1 ] && break; sleep 1; done
    fi
done
echo "rounds that came up: ${ok} of ${iterations} (mode ${mode})"
summary
