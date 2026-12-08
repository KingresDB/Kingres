#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-upgrade-deb.sh
#
# The manual upgrade of a real cluster from one release to the next with the Debian packages ("From 0.3.0 to 0.3.1" in guide/upgrade.md): the OLD package is installed in a
# clean ubuntu:24.04 container that runs systemd, a cluster is made through the API and filled with data, the NEW package is installed over it with apt (the service is
# restarted by the package, as in the guide), and the test checks that
#   - the data, the sign-in and the API are as before;
#   - the new library of the preload list (kingres_ldap_password) is in the installation, is in the file of the preload list once kingresd is back, and is loaded
#     (SHOW shared_preload_libraries on the running instance) after the restart of the instances that the guide asks for;
#   - nothing is wrong in the alerts of the cluster that the upgrade could have caused (no versionMismatch, no preloadDiffers once the restart is done);
#   - the order of the guide is possible: the same steps work with the service stopped first.
#
# Usage: test-upgrade-deb.sh --old FILE.deb --new FILE.deb [--keep]
#
# The container needs --privileged and the host cgroup namespace to run systemd; it is removed at the end unless --keep is given. Needs docker.
# shellcheck disable=SC2016
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "${here}/lib.sh"
# shellcheck source=flow.sh
. "${here}/flow.sh"

old="" new="" keep=0
while [ "$#" -gt 0 ]; do
    case "$1" in
        --old) old="$2"; shift 2 ;;
        --new) new="$2"; shift 2 ;;
        --keep) keep=1; shift ;;
        *) echo "test-upgrade-deb.sh: unknown argument '$1'" >&2; exit 2 ;;
    esac
done
[ -f "${old}" ] && [ -f "${new}" ] || { echo "test-upgrade-deb.sh: --old FILE and --new FILE are required" >&2; exit 2; }
old_version="$(dpkg-deb -f "${old}" Version)"
new_version="$(dpkg-deb -f "${new}" Version)"

name="${KINGRES_DEB_TEST_NAME:-kingres-deb-upgrade-test}"
image="${KINGRES_TEST_IMAGE:-kingres-systemd-test}"
x() { docker exec "${name}" "$@"; }
sh_() { docker exec "${name}" bash -c "$1" "${@:2}"; }
cleanup() {
    finish_check
    if [ "${keep}" -eq 0 ]; then docker rm -f "${name}" >/dev/null 2>&1 || true; fi
}
trap cleanup EXIT
docker rm -f "${name}" >/dev/null 2>&1 || true

API_CURL=(docker exec -i "${name}" curl)
API_BASE=http://127.0.0.1:8091/api/v1
DATA_DIR=/var/lib/kingres
PSQL_CMD=(docker exec -e "PGPASSWORD=${FLOW_PASSWORD}" "${name}" kingres-psql -X -h 127.0.0.1 -p 5432 -U "${FLOW_ADMIN}")
TOKEN_CMD=read_token
read_token() { x cat /var/lib/kingres/setup-token; }
SERVICE_PSQL=(docker exec "${name}" bash -c 'PGPASSWORD="$(cat /var/lib/kingres/service-credentials)" exec kingres-psql -X -h 127.0.0.1 -p 5432 -U kingresd "$@"' _)
wait_ready() { wait_for "API answers" 90 x curl -fsS http://127.0.0.1:8091/api/v1/readyz; }
db_up() { psql_run -d postgres -Atc 'select 1' >/dev/null 2>&1; }

note "a clean ubuntu:24.04 with systemd"
docker build --quiet --file "${here}/Dockerfile.systemd" --tag "${image}" "${here}" >/dev/null
docker run --detach --name "${name}" --privileged --cgroupns=host --volume /sys/fs/cgroup:/sys/fs/cgroup:rw --tmpfs /run --tmpfs /run/lock "${image}" >/dev/null
for _ in $(seq 1 60); do
    s="$(docker exec "${name}" systemctl is-system-running 2>/dev/null || true)"
    case "${s}" in running | degraded) break ;; esac
    sleep 1
done
docker cp "${old}" "${name}:/tmp/old.deb"
docker cp "${new}" "${name}:/tmp/new.deb"
x apt-get update -qq >/dev/null

note "install the old package (${old_version}) and make a cluster with data"
check "apt-get install of the old package" x apt-get install -y --no-install-recommends /tmp/old.deb
check_eq "installed version" "${old_version}" "$(x dpkg-query -W -f '${Version}' kingres)"
wait_ready
flow_init_cluster "upgrade-test"
flow_login || exit 1
flow_create_data
flow_check_data "before the upgrade"
had_lib="$(x test -e /opt/kingres/lib/postgresql/kingres_ldap_password.so && echo yes || echo no)"
note "the old package has the hook library: ${had_lib}"
old_preload="$(sh_ 'grep -h "^shared_preload_libraries" /var/lib/kingres/instances/1/pgdata/kingres-managed.conf')"
note "the old preload line: ${old_preload}"
pm_before="$(x sed -n 3p /var/lib/kingres/instances/1/pgdata/postmaster.pid)"

note "install the new package (${new_version}) over it with apt: the package restarts the service"
check "apt-get install of the new package over the old one" x apt-get install -y --no-install-recommends -o Dpkg::Options::=--force-confold /tmp/new.deb
check_eq "installed version" "${new_version}" "$(x dpkg-query -W -f '${Version}' kingres)"
check_eq "service active after the upgrade" active "$(x systemctl is-active kingres)"
wait_ready
wait_for "database is back after the upgrade" 120 db_up
flow_login || exit 1
flow_check_api "after the upgrade"
flow_check_data "after the upgrade"
case "${new_version}" in 0.4.*) flow_check_upgrade_040 "after the upgrade" ;; esac
check "the new library is in the installation" x test -e /opt/kingres/lib/postgresql/kingres_ldap_password.so
new_pm="$(x sed -n 3p /var/lib/kingres/instances/1/pgdata/postmaster.pid)"
check "the instance was restarted by the upgrade (a new postmaster: line 3 of postmaster.pid, the start time, differs)" test -n "${new_pm}" -a "${pm_before}" != "${new_pm}"
check "the preload list of the instance has the library after the restart (file)" sh_ 'grep -h "^shared_preload_libraries" /var/lib/kingres/instances/1/pgdata/kingres-managed.conf | grep -q kingres_ldap_password'
# The guide says it: kingresd renders the new list when it is back, and an instance takes it up at its next restart (the package restarted the service before the file was
# brought up to date). So the library is NOT necessarily loaded yet; the restart that the guide asks for loads it.
x systemctl restart kingres
wait_ready
wait_for "database is back after the restart of the instances" 120 db_up
check "the running instance has the library in its preload list after the restart the guide asks for (SHOW)" sh_ 'PGPASSWORD="$(cat /var/lib/kingres/service-credentials)" kingres-psql -X -h 127.0.0.1 -p 5432 -U kingresd -d postgres -Atc "show shared_preload_libraries" | grep -q kingres_ldap_password'
flow_login || exit 1
alerts_out="$(api GET /alerts?state=open\&limit=200)"
check_eq "the list of open alerts answers 200" 200 "$(api_code "${alerts_out}")"
alerts="$(api_body "${alerts_out}")"
case "${alerts}" in *versionMismatch*) fail "an alert versionMismatch is open after the upgrade" ;; *) pass "no alert versionMismatch after the upgrade" ;; esac
case "${alerts}" in *preloadDiffers*) fail "an alert preloadDiffers is open after the upgrade" ;; *) pass "no alert preloadDiffers after the upgrade" ;; esac
# a one-node install reports node_unreachable for its own host name (the catalog holds the host name, which the instance does not listen on); that is the setup, not the
# upgrade, so it is the one finding that is let through; any other finding is a failure, and so is a query that does not run (the output must be the number 0)
check "check_cluster has no finding except node_unreachable of the one node" sh_ 'PGPASSWORD="$(cat /var/lib/kingres/service-credentials)" kingres-psql -X -h 127.0.0.1 -p 5432 -U kingresd -d kingres_system -Atc "select count(*) from kingres.check_cluster() where check_name <> '"'"'node_unreachable'"'"'" | grep -qx 0'

note "stop the service first, then install the same package again (the order of the guide)"
x systemctl stop kingres
check "apt-get install --reinstall with the service stopped" x apt-get install -y --reinstall --no-install-recommends -o Dpkg::Options::=--force-confold /tmp/new.deb
x systemctl start kingres
wait_ready
wait_for "database is back" 120 db_up
flow_login || exit 1
flow_check_data "after the second install"

summary
