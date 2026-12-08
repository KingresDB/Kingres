#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-upgrade-image.sh
#
# The upgrade of a node that runs from the container image ("From 0.3.0 to 0.3.1" in guide/upgrade.md): a container of the OLD image runs a one-node cluster with data on a
# volume, it is stopped and removed, a container of the NEW image is started on the same volume, and the test checks that
#   - the data, the sign-in and the API are as before;
#   - the new library of the preload list (kingres_ldap_password) is in the new image, is in the file of the preload list once kingresd is up, and is loaded
#     (SHOW shared_preload_libraries on the running instance) after the restart of the container that the guide asks for;
#   - no alert versionMismatch and no alert preloadDiffers is open.
#
# Usage: test-upgrade-image.sh --old IMAGE --new IMAGE [--prefix P] [--port PORT] [--keep]
#
# Nothing but the container and the volume of the prefix is touched. Needs docker and curl on the host.
# shellcheck disable=SC2016
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "${here}/lib.sh"
# shellcheck source=flow.sh
. "${here}/flow.sh"

old="" new="" prefix=kw3upg port=46801 keep=0
while [ "$#" -gt 0 ]; do
    case "$1" in
        --old) old="$2"; shift 2 ;;
        --new) new="$2"; shift 2 ;;
        --prefix) prefix="$2"; shift 2 ;;
        --port) port="$2"; shift 2 ;;
        --keep) keep=1; shift ;;
        *) echo "test-upgrade-image.sh: unknown argument '$1'" >&2; exit 2 ;;
    esac
done
[ -n "${old}" ] && [ -n "${new}" ] || { echo "test-upgrade-image.sh: --old IMAGE and --new IMAGE are required" >&2; exit 2; }

old_tag="${old##*:}"; new_tag="${new##*:}"
old_version="${old_tag%-pg*}"; new_version="${new_tag%-pg*}"
case "${prefix}" in kw*) ;; *) echo "test-upgrade-image.sh: --prefix must start with kw (the test removes the container and the volume of that name)" >&2; exit 2 ;; esac
name="${prefix}-n1"
volume="${prefix}-vol"
cleanup() {
    finish_check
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
TOKEN_CMD=upg_token
DATA_DIR=/var/lib/kingres
upg_token() { docker exec "${name}" cat /var/lib/kingres/setup-token; }
PSQL_CMD=(docker exec -e "PGPASSWORD=${FLOW_PASSWORD}" "${name}" psql -X -h 127.0.0.1 -p 5432 -U "${FLOW_ADMIN}")
SERVICE_PSQL=(docker exec "${name}" sh -c 'PGPASSWORD="$(cat /var/lib/kingres/service-credentials)" exec psql -X -h 127.0.0.1 -p 5432 -U kingresd "$@"' _)
psql_in() { docker exec -e PGPASSWORD="${FLOW_PASSWORD}" "${name}" psql -h 127.0.0.1 -p 5432 -U "${FLOW_ADMIN}" -d postgres -Atc "$1"; }
wait_api() { for _ in $(seq 1 120); do [ "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:${port}/api/v1/readyz" || true)" = 200 ] && return 0; sleep 1; done; return 1; }
wait_db() { for _ in $(seq 1 120); do [ "$(psql_in "select 1" 2>/dev/null || true)" = 1 ] && return 0; sleep 1; done; return 1; }
run_container() { # run_container IMAGE
    docker run --detach --name "${name}" --read-only --tmpfs /tmp --stop-timeout 120 --cap-drop ALL --security-opt no-new-privileges \
        --publish "127.0.0.1:${port}:8091" --volume "${volume}:/var/lib/kingres" "$1" >/dev/null
}
managed_conf() { docker exec "${name}" sh -c 'grep -h "^shared_preload_libraries" /var/lib/kingres/instances/1/pgdata/kingres-managed.conf'; }

note "a container of the old image (${old}) with a cluster and data"
run_container "${old}"
check "the panel answers" wait_api
flow_init_cluster upgrade-test
flow_login || exit 1
check "the database answers" wait_db
flow_create_data
flow_check_data "before the upgrade"
note "the old preload line: $(managed_conf)"
old_lib="$(docker run --rm --entrypoint sh "${old}" -c 'if test -e /opt/kingres/lib/postgresql/kingres_ldap_password.so; then echo present; else echo absent; fi' || echo "docker failed")"
# the library came with 0.3.1: an older image has none, 0.3.1 and later have it already
case "${old_version}" in
    0.3.1 | 0.[4-9].* | [1-9].*) check_eq "the old image (${old_version}) already has the kingres_ldap_password library" present "${old_lib}" ;;
    *) check_eq "the old image has no kingres_ldap_password library" absent "${old_lib}" ;;
esac

note "stop the old container, start a container of the new image (${new}) on the same volume"
docker stop "${name}" >/dev/null
docker rm "${name}" >/dev/null
run_container "${new}"
check "the panel answers after the upgrade" wait_api
check "the database answers after the upgrade" wait_db
flow_login || exit 1
flow_check_api "after the upgrade"
flow_check_data "after the upgrade"
case "${new_version}" in 0.4.*) flow_check_upgrade_040 "after the upgrade" ;; esac
check "the new image has the library" docker exec "${name}" test -e /opt/kingres/lib/postgresql/kingres_ldap_password.so
check "the preload list of the instance has the library (file)" sh -c 'docker exec "$1" sh -c "grep -h ^shared_preload_libraries /var/lib/kingres/instances/1/pgdata/kingres-managed.conf" | grep -q kingres_ldap_password' _ "${name}"

# The guide says it: an instance takes the new list up at its next restart. A restart of the container is that restart.
note "restart the container (the restart of the instances that the guide asks for)"
docker restart "${name}" >/dev/null
check "the panel answers after the restart" wait_api
check "the database answers after the restart" wait_db
# the service role (a superuser) reads the setting; the administrator of the cluster does not have pg_read_all_settings
check "the running instance has the library in its preload list (SHOW)" sh -c 'docker exec "$1" sh -c "PGPASSWORD=\"\$(cat /var/lib/kingres/service-credentials)\" psql -X -h 127.0.0.1 -p 5432 -U kingresd -d postgres -Atc \"show shared_preload_libraries\"" | grep -q kingres_ldap_password' _ "${name}"
flow_login || exit 1
flow_check_data "after the restart"
alerts_out="$(api GET /alerts?state=open\&limit=200)"
check_eq "the list of open alerts answers 200" 200 "$(api_code "${alerts_out}")"
alerts="$(api_body "${alerts_out}")"
case "${alerts}" in *versionMismatch*) fail "an alert versionMismatch is open after the upgrade" ;; *) pass "no alert versionMismatch after the upgrade" ;; esac
case "${alerts}" in *preloadDiffers*) fail "an alert preloadDiffers is open after the upgrade" ;; *) pass "no alert preloadDiffers after the upgrade" ;; esac

summary
