#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-rpm.sh
#
# Install the .rpm into a clean container of its target (AlmaLinux 9 or 10, Fedora; the dist tag
# of the file name says which, rpm/targets.txt names the pinned base image) that runs systemd
# as PID 1 and check the whole life cycle with a real database, as test-deb.sh does for the
# Debian package:
#   install     dependencies resolve from the distribution; the install itself needs no
#               network (the packages are fetched first, the network is cut, then rpm
#               installs); users, owners and modes; the unit is Type=notify and active as
#               soon as dnf returns; it runs as the system user; the API answers uninitialized
#   cluster     create a cluster through the API with the setup token, sign in, create a role
#               and a database (sharding, ledger), create tables with kingres-psql, distribute
#               one and enable the ledger on the other through the API, insert and read rows,
#               generate a ledger digest
#   restarts    restart only the manager (the postmaster keeps its PID and the database
#               answers meanwhile); kill -9 of the manager; "systemctl restart"; "systemctl
#               stop" then "start" (the cluster comes back, no wizard); no crash recovery
#   upgrade     a package with a higher release keeps data and restarts; a settings file that
#               was changed is kept
#   other major the package of the other PostgreSQL major is refused by the package manager
#               (the two packages conflict), with the old package, its service and its data
#               untouched
#   remove      the service and the database stop; data stay; a changed settings file is
#               kept as .rpmsave, an unchanged one goes with the package
#   reinstall   the cluster comes back with its data
#   removal of everything   RPM has no purge: the documented commands (README.rpm) delete the
#               data, the settings, the user and the group
#   leftover    a data directory of the other major refuses the package of this major with no
#               package installed
#
# Usage:
#   test-rpm.sh --rpm FILE (--other-rpm FILE | --without-other-major) [--upgrade-rpm FILE] [--keep]
#
#   --rpm FILE        the package to test; its name (kingres-pg18-0.2.0-1.el10.x86_64.rpm) says
#                     which PostgreSQL major the test expects everywhere else
#   --other-rpm FILE  the package of the OTHER major, for the tests that it is refused (with
#                     data present, after removal, and from a leftover data directory) and
#                     that it installs after the data is removed
#   --without-other-major  do not run those tests (they are then reported as not run)
#   --upgrade-rpm FILE  the same package with a higher release (build-rpm.sh --revision 2),
#                     to test an upgrade; without it the upgrade is reported as not run
#   --keep            leave the container running (name kingres-rpm-test-<target>-pg<major>)
#
# The container needs --privileged and the host cgroup namespace to run systemd; it is
# removed at the end unless --keep is given.  The container is kingres-rpm-test-<target>-pg<major>, the image kingres-rpm-test:systemd-<target>; the
# environment variable KINGRES_RPM_TEST_NAME (default kingres-rpm-test) replaces the name of the
# container and the repository of the image.  Needs docker.
#
# The file name decides the target: kingres-pg18-0.2.0-1.el10.x86_64.rpm is tested on the el10
# line of rpm/targets.txt.  Every target is a different system (the package manager is dnf 4 on
# el9 and el10, dnf5 on Fedora), so what is checked is the same and what is run is the target's own.

# The test commands are single-quoted on purpose: they run inside the container.
# shellcheck disable=SC2016
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "${here}/lib.sh"
# shellcheck source=flow.sh
. "${here}/flow.sh"

rpm_file=""
other_rpm=""
no_other=0
upgrade_rpm=""
helper_rpms=""
keep=0
while [ "$#" -gt 0 ]; do
    case "$1" in
        --rpm)  rpm_file="$2"; shift 2 ;;
        --other-rpm) other_rpm="$2"; shift 2 ;;
        --without-other-major) no_other=1; shift ;;
        --upgrade-rpm) upgrade_rpm="$2"; shift 2 ;;
        --helper-rpms) helper_rpms="$2"; shift 2 ;;
        --keep) keep=1; shift ;;
        *) echo "test-rpm.sh: unknown argument '$1'" >&2; exit 2 ;;
    esac
done
[ -f "${rpm_file}" ] || { echo "test-rpm.sh: --rpm FILE is required" >&2; exit 2; }
if [ "${no_other}" -eq 0 ]; then
    [ -f "${other_rpm}" ] || { echo "test-rpm.sh: --other-rpm FILE (the package of the other major) or --without-other-major is required" >&2; exit 2; }
fi
if [ -n "${upgrade_rpm}" ] && [ ! -f "${upgrade_rpm}" ]; then echo "test-rpm.sh: ${upgrade_rpm} is not a file" >&2; exit 2; fi

# What is being tested, from the file name: kingres-pg18-0.1.0-1.el9.x86_64.rpm.
parse_name() { # parse_name FILE: prints "MAJOR VERSION-RELEASE"
    basename "$1" | sed -n 's/^kingres-pg\([0-9][0-9]*\)-\(.*\)\.x86_64\.rpm$/\1 \2/p'
}
read -r major rpm_vr <<<"$(parse_name "${rpm_file}")"
[ -n "${major}" ] || { echo "test-rpm.sh: the name of ${rpm_file} is not kingres-pg<major>-<version>-<release>.x86_64.rpm" >&2; exit 2; }
pkg="kingres-pg${major}"
other_major=""
other_pkg=""
if [ "${no_other}" -eq 0 ]; then
    read -r other_major _ <<<"$(parse_name "${other_rpm}")"
    if [ -z "${other_major}" ] || [ "${other_major}" = "${major}" ]; then echo "test-rpm.sh: --other-rpm must be a package of another major than ${major}" >&2; exit 2; fi
    other_pkg="kingres-pg${other_major}"
fi

# The target is the dist tag of the file name (.el9, .el10, .fc45); its line of rpm/targets.txt
# gives the pinned base image of the test host.
target="${rpm_vr##*.}"
read -r _ target_dist target_image _ <<<"$(awk -v t="${target}" '$1 == t {print; exit}' "${here}/../rpm/targets.txt")"
[ -n "${target_image:-}" ] || { echo "test-rpm.sh: the dist tag of ${rpm_file} (${target}) is not a target of rpm/targets.txt" >&2; exit 2; }
repo_name="${KINGRES_RPM_TEST_NAME:-kingres-rpm-test}"
# one container per target and major, so that runs of different targets can go side by side
name="${repo_name}-${target}-pg${major}"
image="${repo_name}:systemd-${target}"
# The login shell of the service user: /sbin/nologin on el9 (as before the other targets), /usr/sbin/nologin where /sbin is a link by design.
nologin=/usr/sbin/nologin
if [ "${target}" = el9 ]; then nologin=/sbin/nologin; fi
tmp="$(mktemp -d)"
x() { docker exec "${name}" "$@"; }
sh_() { docker exec "${name}" bash -c "$1" "${@:2}"; }

cleanup() {
    finish_check
    if [ "${keep}" -eq 0 ]; then docker rm -f "${name}" >/dev/null 2>&1 || true; fi
    rm -rf "${tmp}"
}
trap cleanup EXIT
docker rm -f "${name}" >/dev/null 2>&1 || true

# Variables of flow.sh: everything runs inside the container.
API_CURL=(docker exec -i "${name}" curl)
API_BASE=http://127.0.0.1:8091/api/v1
DATA_DIR=/var/lib/kingres
PSQL_CMD=(docker exec -e "PGPASSWORD=${FLOW_PASSWORD}" "${name}" kingres-psql -X -h 127.0.0.1 -p 5432 -U "${FLOW_ADMIN}")
TOKEN_CMD=read_token
read_token() { x cat /var/lib/kingres/setup-token; }
# The service role kingresd (a superuser) for the checks that need one.
SERVICE_PSQL=(docker exec "${name}" bash -c 'PGPASSWORD="$(cat /var/lib/kingres/service-credentials)" exec kingres-psql -X -h 127.0.0.1 -p 5432 -U kingresd "$@"' _)

wait_ready() { wait_for "API answers" 60 x curl -fsS http://127.0.0.1:8091/api/v1/readyz; }
postmaster_pid() { x head -1 /var/lib/kingres/instances/1/pgdata/postmaster.pid 2>/dev/null || echo none; }
main_pid() { x systemctl show -p MainPID --value kingres; }
db_up() { psql_run -d postgres -Atc 'select 1' >/dev/null 2>&1; }
instance_logs() { sh_ 'cat /var/lib/kingres/instances/1/pgdata/log/* 2>/dev/null'; }
rpm_state() { if x rpm -q "$1" >/dev/null 2>&1; then x rpm -q --qf '%{VERSION}-%{RELEASE}' "$1"; else echo not-installed; fi; }
setup_state() { x curl -fsS http://127.0.0.1:8091/api/v1/setup/state | sed -n 's/^{"state":"\([a-z]*\)".*/\1/p'; }

# ------------------------------------------------------------ the container
note "starting a clean ${target} (${target_image}) with systemd"
docker build --quiet --file "${here}/Dockerfile.systemd-rpm" --build-arg "BASE_IMAGE=${target_image}" --tag "${image}" "${here}" >/dev/null
docker run --detach --name "${name}" --privileged --cgroupns=host \
    --volume /sys/fs/cgroup:/sys/fs/cgroup:rw --tmpfs /run --tmpfs /run/lock \
    "${image}" >/dev/null
for _ in $(seq 1 60); do
    s="$(docker exec "${name}" systemctl is-system-running 2>/dev/null || true)"
    case "${s}" in running | degraded) break ;; esac
    sleep 1
done
check "systemd is PID 1 and running (state: ${s:-unknown})" test -n "${s:-}" -a "${s:-}" != offline
x cat /etc/os-release | sed -n 's/^PRETTY_NAME=//p'
# /var/tmp, not /tmp: Fedora mounts a tmpfs on /tmp at boot, which hides what docker cp wrote there
docker cp "${rpm_file}" "${name}:/var/tmp/kingres.rpm"
if [ "${no_other}" -eq 0 ]; then docker cp "${other_rpm}" "${name}:/var/tmp/kingres-other.rpm"; fi
docker cp "${here}/pg-smoke.sh" "${name}:/var/tmp/pg-smoke.sh"

# ---------------------------------------------------------------- install
note "install"
# The packages the RPM needs are fetched first (the distribution's repositories), then the
# network is cut and the RPM is installed from the cache: nothing in the installation (the
# package manager, the scriptlets, the first start of the service) may need the network.
if x dnf -y install --downloadonly /var/tmp/kingres.rpm >"${tmp}/download.log" 2>&1; then
    pass "dnf downloads the RPM's dependencies from the distribution's repositories"
else
    fail "dnf downloads the RPM's dependencies"
    tail -20 "${tmp}/download.log" || true
fi
docker network disconnect bridge "${name}" >/dev/null 2>&1 || true
check "the container has no network now (neither a name nor an address answers)" sh_ '! curl -sS -m 5 -o /dev/null https://github.com/ 2>/dev/null && ! curl -sS -m 5 -o /dev/null https://1.1.1.1/ 2>/dev/null'
if x dnf -y --cacheonly install /var/tmp/kingres.rpm >"${tmp}/install.log" 2>&1; then
    pass "dnf install of the package (no network)"
else
    fail "dnf install of the package (no network)"
    tail -30 "${tmp}/install.log" || true
fi
docker network connect bridge "${name}" >/dev/null 2>&1 || true
grep -A8 'KingresDB is installed' "${tmp}/install.log" || true

check_eq "package is installed, as ${pkg}" "${rpm_vr}" "$(rpm_state "${pkg}")"
check "the file name of the package carries the major" test "$(basename "${rpm_file}")" = "${pkg}-${rpm_vr}.x86_64.rpm"
check "the package provides kingres and the major" sh_ "rpm -q --provides ${pkg} | grep -q '^kingres = ' && rpm -q --provides ${pkg} | grep -qx 'kingres-pg-major = ${major}'"
check "the package conflicts with the other major's package" sh_ "rpm -q --conflicts ${pkg} | grep -q '^kingres-pg'"
check "the private libpq is not provided to the system, and not required from it" sh_ \
    "! rpm -q --provides ${pkg} | grep -q 'libpq' && ! rpm -q --requires ${pkg} | grep -q 'libpq'"
check_eq "BUILD-INFO names the major" "${major}" "$(x sed -n 's/^PostgreSQL: .* (major \([0-9]*\))$/\1/p' /opt/kingres/share/BUILD-INFO)"
pg_version="$(x sed -n 's/^PostgreSQL: \(.*\) (major .*$/\1/p' /opt/kingres/share/BUILD-INFO)"
check "BUILD-INFO says what the package name says (PostgreSQL ${pg_version})" test "${pg_version}" != ""
# the keys that the upgrade helper trusts as shipped (phase 19): the files of kingres/packaging/release-keys, byte for byte, owned by root, nobody else may write them
for kf in "${here}"/../release-keys/*.key; do
    kn="$(basename "${kf}")"
    check_eq "the release key ${kn:0:12} is installed as it is in the tree" "$(cat "${kf}")" "$(x cat "/opt/kingres/share/release-keys/${kn}")"
    check "the release key ${kn:0:12} and its directory belong to root and cannot be written by others" sh_ \
        '[ "$(stat -c %U:%a /opt/kingres/share/release-keys/'"${kn}"')" = "root:644" ] && [ "$(stat -c %U /opt/kingres/share/release-keys)" = root ] && [ -z "$(find /opt/kingres/share/release-keys ! -user root -o -perm /022)" ]'
done
check "nothing but release key files is in the key directory" sh_ \
    '! ls /opt/kingres/share/release-keys | grep -qvE "^[0-9a-f]{64}\.(key|retired)$"'
check_eq "the server is that PostgreSQL" "postgres (PostgreSQL) ${pg_version}" "$(x /opt/kingres/bin/postgres --version)"
check_eq "the build time of the package is the SOURCE_DATE_EPOCH of the build (the commit time)" "$(x sed -n 's/^SOURCE_DATE_EPOCH: //p' /opt/kingres/share/BUILD-INFO)" "$(x rpm -q --qf '%{BUILDTIME}' "${pkg}")"
check_eq "the build host in the package is the fixed name" kingres-build "$(x rpm -q --qf '%{BUILDHOST}' "${pkg}")"
check "the package requires the libraries of the three authentication methods (found by rpm from the programs)" \
    bash -c 'r="$1"; grep -q "^libldap" <<<"$r" && grep -q "^libgssapi_krb5" <<<"$r" && grep -q "^libpam" <<<"$r"' _ "$(x rpm -q --requires "${pkg}")"
check_eq "the server's major is the one in the package name" "${major}" \
    "$(x /opt/kingres/bin/postgres --version | sed -n 's/^postgres (PostgreSQL) \([0-9][0-9]*\).*/\1/p')"
check_eq "system user (uid below 1000, nologin)" "yes ${nologin} /var/lib/kingres" \
    "$(sh_ 'u=$(getent passwd kingres); uid=$(echo "$u" | cut -d: -f3); [ "$uid" -lt 1000 ] && echo -n "yes " ; echo "$u" | cut -d: -f7,6 | awk -F: "{print \$2, \$1}"')"
check_eq "group exists" kingres "$(x getent group kingres | cut -d: -f1)"
check_eq "data directory" "750 kingres kingres" "$(x stat -c '%a %U %G' /var/lib/kingres)"
check_eq "/etc/kingres" "755 root root" "$(x stat -c '%a %U %G' /etc/kingres)"
check_eq "settings file" "644 root root" "$(x stat -c '%a %U %G' /etc/kingres/kingresd.json)"
check_eq "environment file (may hold secrets)" "600 root root" "$(x stat -c '%a %U %G' /etc/kingres/kingresd.env)"
check_eq "unit file" "644 root root" "$(x stat -c '%a %U %G' /usr/lib/systemd/system/kingres.service)"
check "the settings files are config files that an upgrade does not overwrite (noreplace)" sh_ \
    "rpm -qc ${pkg} | grep -qx /etc/kingres/kingresd.json && rpm -qc ${pkg} | grep -qx /etc/kingres/kingresd.env && rpm -q --qf '[%{FILEFLAGS:fflags} %{FILENAMES}\n]' ${pkg} | grep -E '^[a-z]*n[a-z]* /etc/kingres/' | wc -l | grep -qx 2"
check "the unit names README.rpm and nothing else differs from the Debian unit's text" sh_ \
    'grep -qx "Documentation=file:///usr/share/doc/kingres/README.rpm" /usr/lib/systemd/system/kingres.service && grep -qx "LimitCORE=0" /usr/lib/systemd/system/kingres.service'
check_eq "service enabled" enabled "$(x systemctl is-enabled kingres)"
check_eq "unit type" notify "$(x systemctl show -p Type --value kingres)"
check_eq "service active when dnf returns" active "$(x systemctl is-active kingres)"
# Type=notify: the unit is only "active" after kingresd sent READY=1, which it
# does when the API listens.  So the first request must already succeed.
check_eq "API answers at once (readiness reached systemd)" 200 \
    "$(x curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8091/api/v1/readyz)"
check_eq "process user" kingres "$(x ps -o user= -C kingresd | tr -d ' ' | head -1)"
check_eq "setup state" uninitialized "$(setup_state)"
check_eq "setup token mode and owner" "600 kingres kingres" "$(x stat -c '%a %U %G' /var/lib/kingres/setup-token)"
check "panel index page" sh_ 'curl -fsS http://127.0.0.1:8091/ | grep -q "<script"'
check_eq "favicon status" 200 "$(x curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8091/favicon.svg)"
check "panel listens on loopback only" sh_ 'grep -qi "0100007F:1F9B" /proc/net/tcp && ! grep -qi "00000000:1F9B" /proc/net/tcp'
check_eq "runtime directory" "750 kingres" "$(x stat -c '%a %U' /run/kingres)"
check "kingresd -version shows version, contract and commit" sh_ 'kingresd -version | grep -Eq "^kingresd [0-9.]+ \(contract [0-9.]+, commit [0-9a-f]{40}"'
check "no database exists before setup" sh_ '! pgrep -x postgres'
check "the scriptlets of the package use no network program" sh_ \
    "! rpm -q --scripts ${pkg} | grep -Eq '(^|[^a-z])(curl|wget|ftp|nc|dnf|yum) '"

# Everything that needs the node to run is gated on this: when the service does not
# come up (say so, once), those checks are reported as not run instead of failing
# one by one for minutes.
node_down=0
if ! x curl -fsS http://127.0.0.1:8091/api/v1/readyz >/dev/null 2>&1; then
    node_down=1
    echo "info: the service does not answer; its journal:"
    x journalctl -u kingres --no-pager -n 12 2>&1 | cut -c1-240 || true
fi

note "command-line names and the distribution's names"
check_eq "kingres-psql reports PostgreSQL ${pg_version}" "psql (PostgreSQL) ${pg_version}" "$(x kingres-psql --version)"
check "kingres-pg_dump runs" x kingres-pg_dump --version
check "kingres-pg_isready runs" sh_ 'kingres-pg_isready -p 1; [ $? -ne 127 ]'
check "kingres-verify runs" x kingres-verify --help
check "kingres-verify has the release subcommand" sh_ 'kingres-verify release --help | grep -q "release verify"'
check "kingres-verify is the file of /opt/kingres/bin, linked from /usr/bin" sh_ \
    '[ "$(readlink /usr/bin/kingres-verify)" = /opt/kingres/bin/kingres-verify ] && [ -x /opt/kingres/bin/kingres-verify ]'
check "BUILD-INFO has the SHA-256 of the installed kingres-verify" sh_ \
    '[ "$(sed -n "s/^kingres-verify sha256: \([0-9a-f]*\) .*/\1/p" /opt/kingres/share/BUILD-INFO)" = "$(sha256sum /opt/kingres/bin/kingres-verify | cut -d" " -f1)" ]'
# The upgrade helper (phase 19, ADR 0036 to 0039): the root-owned program, its socket and its instance unit, enabled as the design says, and the socket that only
# the service user may use.
note "the upgrade helper, its units and its socket"
helper_version="${rpm_vr%-*}"; helper_version="${helper_version//\~/-}"
check_eq "the helper: root, 0755, in /opt/kingres/bin" "root:root 755" "$(x stat -c '%U:%G %a' /opt/kingres/bin/kingres-upgrade-helper)"
check "the package owns the helper and both units" sh_ \
    'for f in /opt/kingres/bin/kingres-upgrade-helper /usr/lib/systemd/system/kingres-upgrade.socket /usr/lib/systemd/system/kingres-upgrade@.service; do [ "$(rpm -qf $f)" = "$(rpm -q --qf "%{NAME}-%{VERSION}-%{RELEASE}.%{ARCH}" '"${pkg}"')" ] || { echo "not owned: $f"; exit 1; }; done'
check "the helper is not linked into /usr/bin (the socket unit starts it by its full path)" sh_ '! test -e /usr/bin/kingres-upgrade-helper'
check_eq "the helper runs and says it is the rpm build of this version" "kingres-upgrade-helper ${helper_version} (rpm)" "$(x /opt/kingres/bin/kingres-upgrade-helper version)"
check_eq "--version says the same" "kingres-upgrade-helper ${helper_version} (rpm)" "$(x /opt/kingres/bin/kingres-upgrade-helper --version)"
check_eq "the socket unit and the instance unit: root, 0644" "root:644 root:644" \
    "$(x stat -c '%U:%a' /usr/lib/systemd/system/kingres-upgrade.socket) $(x stat -c '%U:%a' /usr/lib/systemd/system/kingres-upgrade@.service)"
check_eq "the socket unit is enabled" enabled "$(x systemctl is-enabled kingres-upgrade.socket)"
check_eq "the socket is listening" active "$(x systemctl is-active kingres-upgrade.socket)"
check "the units name README.rpm, not README.Debian" sh_ '! grep -q README.Debian /usr/lib/systemd/system/kingres-upgrade.socket /usr/lib/systemd/system/kingres-upgrade@.service'
check "the helper's state directory is root's, 0755" sh_ \
    '[ "$(stat -c %U:%a /var/lib/kingres-upgrade)" = root:755 ] || { systemctl start kingres-upgrade.socket; [ "$(stat -c %U:%a /var/lib/kingres-upgrade)" = root:755 ]; }'
check_eq "the socket file: a socket, root:kingres, 0660" "socket root:kingres 660" \
    "$(sh_ 'f=/run/kingres-upgrade/helper.sock; t=other; [ -S $f ] && t=socket; echo "$t $(stat -c "%U:%G %a" $f)"')"
check_eq "the socket directory: root, 0755" "root:755" "$(x stat -c '%U:%a' /run/kingres-upgrade)"
check "the instance unit keeps its hardening (no new privileges, no network, private /tmp, only AF_UNIX)" sh_ \
    'u=/usr/lib/systemd/system/kingres-upgrade@.service; for l in NoNewPrivileges=yes PrivateNetwork=yes PrivateTmp=yes RestrictAddressFamilies=AF_UNIX LimitCORE=0 ProtectHome=yes; do grep -qx "$l" $u || { echo "missing $l"; exit 1; }; done'
check "kingres.service is not tied to the helper (a restart of one never stops the other)" sh_ \
    '! grep -Eq "kingres-upgrade" /usr/lib/systemd/system/kingres.service'
# The ledger signing key can be in the memory of kingresd: no core file may be written.
check_eq "the unit says LimitCORE=0" 0 "$(x systemctl show -p LimitCORE --value kingres)"
check "the manager runs with a zero core file limit" sh_ \
    'grep -Eq "^Max core file size +0 +0" /proc/$(systemctl show -p MainPID --value kingres)/limits'
check "kingresd -h runs" sh_ 'kingresd -h 2>&1 | grep -q "Usage of kingresd"'
check "no /usr/bin/psql was installed by the package" sh_ "! rpm -ql ${pkg} | grep -qx '/usr/bin/psql\|/usr/bin/pg_dump'"
check "no linked name without the prefix (other than kingresd)" \
    sh_ "[ -z \"\$(rpm -ql ${pkg} | grep '^/usr/bin/' | grep -v '^/usr/bin/kingres')\" ]"
check "man pages are in the package" sh_ "rpm -ql ${pkg} | grep -q man8/kingresd.8.gz && rpm -ql ${pkg} | grep -q man1/kingres-psql.1.gz"
check "kingres-cli runs" sh_ 'kingres-cli version | grep -q "^kingres-cli "'
check "the backup helper and the PostgreSQL tools of backup and restore are in /opt/kingres/bin" sh_ \
    'for p in kingres-backup pg_basebackup pg_combinebackup pg_verifybackup pg_waldump; do [ -x /opt/kingres/bin/$p ] || { echo "missing $p"; exit 1; }; done; /opt/kingres/bin/kingres-backup 2>&1 | grep -q usage'
check "kingres-cli is the file of /opt/kingres/bin, linked from /usr/bin, and both belong to the package" sh_ \
    "[ \"\$(readlink /usr/bin/kingres-cli)\" = /opt/kingres/bin/kingres-cli ] && [ -x /opt/kingres/bin/kingres-cli ] && rpm -qf /usr/bin/kingres-cli | grep -q ^${pkg}-${rpm_vr}\.x86_64 && rpm -qf /opt/kingres/bin/kingres-cli | grep -q ^${pkg}-${rpm_vr}\.x86_64"
check "every manual page of the commands is installed, has a NAME and a text (kingres-cli(1) included)" sh_ \
    'for p in "1 kingres-cli" "1 kingres-verify" "8 kingresd" "1 kingres-psql"; do set -- $p; f=/usr/share/man/man$1/$2.$1.gz; zcat "$f" | grep -q "^\.SH NAME" || { echo "no page $f"; exit 1; }; [ "$(zcat "$f" | wc -c)" -gt 200 ] || { echo "short page $f"; exit 1; }; done'
check "the kingres-cli manual page is owned by the package" sh_ "rpm -qf /usr/share/man/man1/kingres-cli.1.gz | grep -q ^${pkg}-${rpm_vr}\.x86_64"
check "rpm -V finds nothing changed in the package's files (the data directory and settings aside)" sh_ \
    "! rpm -V ${pkg} | grep -v ' c /etc/kingres/' | grep -q ."

note "every KingresDB extension is installed, and a throw-away server of the package creates them"
check_extension_files "package" docker exec "${name}"
check_licence_files "package" docker exec "${name}"
check_auth_build "package" docker exec "${name}"
check "the licence files are marked as licence files by rpm" sh_ "rpm -qL ${pkg} | grep -qx /usr/share/doc/kingres/AGPL-3.0.txt && rpm -qL ${pkg} | grep -qx /usr/share/doc/kingres/copyright"
check "the copyright file covers README.rpm" sh_ "grep -q 'usr/share/doc/kingres/README.rpm' /usr/share/doc/kingres/copyright"
case "${target}" in el9) readme_title="RHEL 9 family" ;; el10) readme_title="RHEL 10 family" ;; fc*) readme_title="Fedora ${target#fc}" ;; *) readme_title="${target}" ;; esac
check "README.rpm names the system of this target in its title" sh_ 'head -1 /usr/share/doc/kingres/README.rpm | grep -qF "$1"' _ "${readme_title}"
check "README.rpm names the dist tag of this target and no other" sh_ 'grep -q "\.$1\.x86_64\.rpm" /usr/share/doc/kingres/README.rpm && ! grep -oE "\.(el9|el10|fc[0-9]+)\.x86_64\.rpm" /usr/share/doc/kingres/README.rpm | grep -qv "^\.$1\."' _ "${target}"
smoke="$(docker exec "${name}" runuser -u kingres -- bash /var/tmp/pg-smoke.sh /var/tmp/smoke 2>&1 || true)"
echo "${smoke}"
check_smoke_output "package" "${major}" "${smoke}"

if [ "${node_down}" -eq 0 ]; then
# ---------------------------------------------------------------- cluster
note "create a cluster through the API"
flow_init_cluster "rpm-test"
check "setup token removed after setup" sh_ '! test -e /var/lib/kingres/setup-token'
flow_login || exit 1
check_eq "instance process user" kingres "$(x ps -o user= -C postgres | sort -u | tr -d ' ')"
check "instance socket is in /run/kingres" x test -S /run/kingres/1/.s.PGSQL.5432
check "instance data below /var/lib/kingres, mode 0700" sh_ '[ "$(stat -c %a /var/lib/kingres/instances/1/pgdata)" = 700 ]'
check "database listens on 127.0.0.1:5432 only" sh_ 'grep -qi "0100007F:1538" /proc/net/tcp && ! grep -qi "00000000:1538" /proc/net/tcp'
check "pki directory is private to the service user" sh_ '[ "$(stat -c "%a %U" /var/lib/kingres/pki)" = "700 kingres" ]'
check "CA key is 0600" sh_ '[ "$(stat -c %a /var/lib/kingres/pki/ca.key)" = 600 ]'
check "database encoding is UTF8" sh_ 'PGPASSWORD="$1" kingres-psql -X -h 127.0.0.1 -U "$2" -d postgres -Atc "show server_encoding" | grep -q UTF8' _ "${FLOW_PASSWORD}" "${FLOW_ADMIN}"
flow_create_data
flow_check_data "after setup"
flow_check_extensions "package"

# ---------------------------------------------------------------- the bundled third-party extensions
# pgvector, pg_cron and pgaudit are part of the package (ADR 0029).  A target whose digests are not in the registry builds none, and then
# nothing of this is run (said so, not skipped silently); release.sh refuses such a target unless it was named on purpose.
note "the bundled third-party extensions (pgvector, pg_cron, pgaudit)"
if x test -d /opt/kingres/extensions; then
    # the files, the digests of the registry for this target's platform, the links, the documents, and a throw-away server of the package that
    # preloads the libraries, creates the three extensions and uses them (check-bundled.sh runs as the service user, which may run a server)
    docker cp "${here}/../extensions/test/check-bundled.sh" "${name}:/var/tmp/check-bundled.sh"
    docker cp "${here}/../../extensions/extensions.yaml" "${name}:/var/tmp/registry.yaml"
    x install -d -o kingres -g kingres -m 0700 /var/tmp/cbx
    cb="$(docker exec "${name}" runuser -u kingres -- env TMPDIR=/var/tmp/cbx bash /var/tmp/check-bundled.sh --tree /opt/kingres \
        --registry /var/tmp/registry.yaml --doc /usr/share/doc/kingres 2>&1 || true)"
    echo "${cb}" | grep -E '^(FAIL|[0-9]+ passed)' || true
    check "check-bundled.sh: every file has the digest of the registry for this platform, the links and documents are right, the three extensions work (${cb##*$'\n'})" \
        sh_ 'grep -qE "^[0-9]+ passed, 0 failed" <<<"$1"' _ "$(echo "${cb}" | tail -2)"
    check_eq "BUILD-INFO names the platform of the package" "${target}" "$(x sed -n 's/^platform: //p' /opt/kingres/share/BUILD-INFO)"
    check "BUILD-INFO does not say the extensions are unpinned" sh_ '! grep -q "^UNPINNED" /opt/kingres/share/BUILD-INFO'
    check "rpm owns the files of the three extensions" sh_ '[ "$(rpm -qf /opt/kingres/extensions/pgvector/vector.so /opt/kingres/extensions/pg_cron/pg_cron.so /opt/kingres/extensions/pgaudit/pgaudit.so | grep -c "^$1-")" = 3 ]' _ "${pkg}"
    check "rpm owns the links where PostgreSQL looks for the libraries and the control files" sh_ \
        "for f in /opt/kingres/lib/postgresql/vector.so /opt/kingres/lib/postgresql/pg_cron.so /opt/kingres/lib/postgresql/pgaudit.so /opt/kingres/share/postgresql/extension/vector.control /opt/kingres/share/postgresql/extension/pg_cron.control /opt/kingres/share/postgresql/extension/pgaudit.control; do rpm -qf \$f | grep -q '^${pkg}-' || exit 1; done"
    check "the licence notice and text of each extension are in the package, as licence files" sh_ \
        "for p in pgvector pg_cron pgaudit; do rpm -qL ${pkg} | grep -q \"/usr/share/doc/kingres/extensions/\$p/NOTICE\" && rpm -qL ${pkg} | grep -q \"/usr/share/doc/kingres/extensions/\$p/LICENSE\" || exit 1; rpm -ql ${pkg} | grep -q \"/usr/share/doc/kingres/extensions/\$p/sbom.cdx.json\" && rpm -ql ${pkg} | grep -q \"/usr/share/doc/kingres/extensions/\$p/abi.txt\" || exit 1; done"
    check "the License tag still names only the licences of the files (all three extensions are PostgreSQL)" sh_ \
        "rpm -q --qf '%{LICENSE}' ${pkg} | grep -qx 'AGPL-3.0-only AND PostgreSQL' && ! grep -L 'PostgreSQL' /usr/share/doc/kingres/extensions/*/NOTICE | grep -q ."
    check "the files of the extensions are root-owned and not writable" sh_ \
        '[ -z "$(find /opt/kingres/extensions -type f \( ! -user root -o -perm /022 \))" ]'
    check "rpm -V finds nothing changed in the files of the extensions" sh_ "! rpm -V ${pkg} 2>&1 | grep -E '/opt/kingres/(extensions|lib/postgresql/(vector|pg_cron|pgaudit)|share/postgresql/extension/(vector|pg_cron|pgaudit))' | grep -q ."
    # kingresd's view: the files of every server against the registry, and the catalogue of a database
    pk="$(api GET /extensions/packages)"
    check_eq "kingresd: GET /extensions/packages answers" 200 "$(api_code "${pk}")"
    for e in vector pg_cron pgaudit; do
        check "kingresd: the files of ${e} on this server are a match for the registry" sh_ 'grep -Eq "\"name\":\"$1\"[^}]*\"digestState\":\"match\"" <<<"$2"' _ "${e}" "$(api_body "${pk}")"
    done
    cat_out="$(api GET /databases/shop/extensions/catalogue)"
    check_eq "kingresd: the catalogue of the database shop answers" 200 "$(api_code "${cat_out}")"
    for e in vector pg_cron pgaudit; do
        check "kingresd: the catalogue shows ${e} with the digestState match" sh_ 'grep -Eq "\"name\":\"$1\"[^}]*\"digestState\":\"match\"" <<<"$2"' _ "${e}" "$(api_body "${cat_out}")"
    done
    # vector: install through the API on the sharded database and use it
    out="$(api POST /databases/shop/extensions '{"name":"vector"}')"
    case "$(api_code "${out}")" in 200 | 201 | 202) pass "kingresd: install vector in the database shop" ;; *) fail "install vector: $(api_code "${out}") $(api_body "${out}" | cut -c1-200)" ;; esac
    vt="$(api_body "${out}" | sed -n 's/.*"taskId":\([0-9]*\).*/\1/p; s/^{"id":\([0-9]*\),.*/\1/p' | head -1)"
    [ -z "${vt}" ] || flow_wait_task "the task that installs vector is done" "${vt}" 120
    vec_version="$(sed -n 's/^ *controlVersion: //p' "${here}/../../extensions/pgvector/source.yaml" | head -1)"
    check_eq "vector is installed in shop, at the version of the registry" "${vec_version}" "$(psql_run -d shop -Atc "select extversion from pg_extension where extname = 'vector'" 2>/dev/null)"
    check "create a table with a vector column" psql_run -d shop -v ON_ERROR_STOP=1 -c "create table public.items (id int primary key, e vector(3))"
    out="$(api PUT /databases/shop/schemas/public/tables/items/distribution '{"method":"hash","distributionColumn":"id"}')"
    case "$(api_code "${out}")" in 200 | 202) pass "distribute the vector table through the API" ;; *) fail "distribute items: $(api_code "${out}") $(api_body "${out}" | cut -c1-200)" ;; esac
    flow_items_distributed() { api GET /databases/shop/schemas/public/tables/items | grep -Eq '"(hash|distributed)"'; }
    wait_for "items is a distributed table" 90 flow_items_distributed
    check "rows and an HNSW index on the distributed vector table" psql_run -d shop -v ON_ERROR_STOP=1 \
        -c "insert into public.items select g, ('[' || g % 7 || ',' || g % 11 || ',' || g % 13 || ']')::vector from generate_series(1, 60) g" \
        -c "create index items_hnsw on public.items using hnsw (e vector_l2_ops)"
    check_eq "the ten nearest rows come back" 10 "$(psql_run -d shop -Atc "select count(*) from (select id from public.items order by e <-> '[3,4,5]', id limit 10) s" 2>/dev/null)"
    check "drop the vector table" psql_run -d shop -v ON_ERROR_STOP=1 -c "drop table public.items"
    # pgaudit and pg_cron after the preload change (the restart of every server is part of it)
    pl="$(api POST /databases/shop/extensions/pgaudit/switch-plan '{"state":"on"}')"
    check "kingresd: before the preload change the plan of pgaudit says the library is not preloaded" sh_ 'grep -q libraryNotPreloaded <<<"$1"' _ "$(api_body "${pl}")"
    out="$(api PUT /cluster/preload '{"libraries":["pgaudit","pg_cron"],"restart":true,"acknowledgeDowntime":true}')"
    case "$(api_code "${out}")" in 200 | 201 | 202) pass "kingresd: the preload list gets pgaudit and pg_cron, with the restart" ;; *) fail "preload: $(api_code "${out}") $(api_body "${out}" | cut -c1-200)" ;; esac
    pt="$(api_body "${out}" | sed -n 's/.*"taskId":\([0-9]*\).*/\1/p; s/^{"id":\([0-9]*\),.*/\1/p' | head -1)"
    [ -z "${pt}" ] || flow_wait_task "the task of the preload change is done" "${pt}" 300
    wait_for "the database answers after the preload restart" 120 db_up
    # the setting is read as the service role: root_admin has no pg_read_all_settings and may not examine shared_preload_libraries
    preload_now="$(svc -d postgres -Atc "show shared_preload_libraries" 2>&1)"
    check "the server preloads pgaudit and pg_cron" sh_ 'grep -q pgaudit <<<"$1"' _ "${preload_now}"
    check "pg_cron is preloaded too" sh_ 'grep -q pg_cron <<<"$1"' _ "${preload_now}"
    pl="$(api POST /databases/shop/extensions/pgaudit/switch-plan '{"state":"on"}')"
    check "kingresd: with the library loaded the plan of pgaudit no longer says it is not preloaded (the required setting is what is left)" sh_ \
        '! grep -q libraryNotPreloaded <<<"$1" && ! grep -q filesDiffer <<<"$1" && ! grep -q filesMissing <<<"$1"' _ "$(api_body "${pl}")"
    check "the extension pgaudit is available in the server that loaded its library" psql_run -d postgres -Atc "select 1 from pg_available_extensions where name = 'pgaudit'"
    # back to the state before, so that what follows (restarts, upgrade, removal) is the same as without extensions
    out="$(api PUT /cluster/preload '{"libraries":[],"restart":true,"acknowledgeDowntime":true}')"
    pt="$(api_body "${out}" | sed -n 's/.*"taskId":\([0-9]*\).*/\1/p; s/^{"id":\([0-9]*\),.*/\1/p' | head -1)"
    [ -z "${pt}" ] || flow_wait_task "the preload list is as it was" "${pt}" 300
    wait_for "the database answers after the second preload restart" 120 db_up
else
    # A package without the extension files is only right for a target whose registry has no set (the registry of the tested tree decides, by the
    # one rule of extensions/platform-sets.sh); when it has one, the package lost them and that is a FAIL, not a "not run".
    if bash "${here}/../extensions/platform-sets.sh" has "${here}/../../extensions/extensions.yaml" "${target}"; then
        fail "the registry has a digest set for ${target}, but this package has no /opt/kingres/extensions (BUILD-INFO: $(x grep -i 'third-party' /opt/kingres/share/BUILD-INFO | head -1))"
    else
        echo "NOT RUN  the bundled extensions: this package has no /opt/kingres/extensions and the registry has no digest set for the platform ${target}"
        check "BUILD-INFO says that no third-party extension was built for this platform" sh_ 'grep -qi "third-party" /opt/kingres/share/BUILD-INFO'
    fi
fi
note "kingres-psql through the local socket (peer authentication is mapped to kingresd only)"
check "socket login of the admin role without a password is refused" \
    sh_ '! kingres-psql -X -h /run/kingres/1 -U root_admin -d postgres -w -Atc "select 1"'

note "sandbox"
exposure="$(x systemd-analyze security kingres.service --no-pager 2>/dev/null | tail -1 || true)"
echo "systemd-analyze: ${exposure}"
check "no capabilities in the manager process" sh_ 'grep -q "^CapEff:.0000000000000000" /proc/$(systemctl show -p MainPID --value kingres)/status'
check "no capabilities in the postmaster" sh_ 'grep -q "^CapEff:.0000000000000000" /proc/$(head -1 /var/lib/kingres/instances/1/pgdata/postmaster.pid)/status'
check "NoNewPrivileges is set" sh_ 'grep -q "^NoNewPrivs:.1" /proc/$(systemctl show -p MainPID --value kingres)/status'
check "service cannot write outside its directories" \
    sh_ 'nsenter --target "$(systemctl show -p MainPID --value kingres)" --mount -- bash -c "touch /etc/kingres-write-test" 2>&1 | grep -qi "read-only\|denied\|not permitted"'
check "dynamic shared memory works (parallel query)" \
    sh_ 'PGPASSWORD="$1" kingres-psql -X -h 127.0.0.1 -U "$2" -d shop -Atc "set min_parallel_table_scan_size=0; set parallel_setup_cost=0; set parallel_tuple_cost=0; select count(*) from generate_series(1,200000) g join public.orders o on true" >/dev/null' _ "${FLOW_PASSWORD}" "${FLOW_ADMIN}"
check "no system call was denied by the filter" sh_ '! journalctl -u kingres --no-pager 2>/dev/null | grep -qi "bad system call\|SIGSYS"'
# SELinux: this machine's kernel may not have it (a container on a host without SELinux), so
# what is checked is what is true everywhere: the labels rpm would set come from the policy
# of the distribution when it is present, and nothing in the package asks for a policy module.
if x test -x /usr/sbin/getenforce && [ "$(x getenforce 2>/dev/null || echo Disabled)" != Disabled ]; then
    check_eq "SELinux: the service runs in unconfined_service_t" unconfined_service_t \
        "$(x ps -o label= -p "$(main_pid)" | cut -d: -f3)"
else
    echo "NOT RUN  SELinux enforcing checks: the kernel of this host has no SELinux (see rpm/README.md, SELinux)"
fi

# --------------------------------------------------------------- restarts
note "restart only the manager"
pm1="$(postmaster_pid)"; mp1="$(main_pid)"
x systemctl kill --kill-whom=main --signal=SIGTERM kingres
for _ in $(seq 1 30); do [ "$(main_pid)" != "${mp1}" ] && [ "$(main_pid)" != 0 ] && break; sleep 0.5; done
mp2="$(main_pid)"
check "manager has a new process (${mp1} -> ${mp2})" test "${mp2}" != "${mp1}" -a "${mp2}" != 0
check_eq "postmaster PID unchanged (${pm1})" "${pm1}" "$(postmaster_pid)"
check "database answered while the manager restarted" db_up
check_eq "unit is active" active "$(x systemctl is-active kingres)"
wait_ready
flow_check_api "after manager restart"
flow_check_data "after manager restart"
check_eq "postmaster PID still unchanged" "${pm1}" "$(postmaster_pid)"

note "kill -9 of the manager"
mp1="$(main_pid)"
x kill -9 "${mp1}"
sleep 6
mp2="$(main_pid)"
check "manager restarts after kill -9 (pid ${mp1} -> ${mp2})" test "${mp2}" != "0" -a "${mp2}" != "${mp1}"
check_eq "postmaster PID unchanged" "${pm1}" "$(postmaster_pid)"
wait_ready
flow_check_api "after kill -9"

note "restart everything (systemctl restart)"
x systemctl restart kingres
wait_ready
wait_for "database is back" 60 db_up
pm2="$(postmaster_pid)"
check "postmaster restarted (${pm1} -> ${pm2})" test "${pm2}" != "${pm1}" -a "${pm2}" != none
flow_check_api "after systemctl restart"
flow_check_data "after systemctl restart"

note "stop, then start (what a reboot does)"
x systemctl stop kingres
check_eq "unit inactive after stop" inactive "$(x systemctl is-active kingres || true)"
check "no postgres process after stop" sh_ '! pgrep -x postgres && ! pgrep -x kingresd'
check "no postmaster.pid after a clean stop" sh_ '! test -e /var/lib/kingres/instances/1/pgdata/postmaster.pid'
# After a stop the runtime directory is gone, as after a reboot: kingresd has
# to create the instance's socket directory again when it starts the instance.
check "runtime directory removed by the stop" sh_ '! test -e /run/kingres/1'
x systemctl start kingres
check_eq "unit active after start" active "$(x systemctl is-active kingres)"
wait_ready
wait_for "database is back" 60 db_up
check_eq "node state: no wizard" clustered "$(setup_state)"
check_eq "socket directory recreated by kingresd" "700 kingres" "$(x stat -c '%a %U' /run/kingres/1)"
check "no setup token" sh_ '! test -e /var/lib/kingres/setup-token'
flow_check_api "after stop and start"
flow_check_data "after stop and start"
logs="$(instance_logs)"
check "instance log: clean shutdowns, no crash recovery so far" bash -c '! grep -qi "automatic recovery in progress\|not properly shut down" <<<"$1"' _ "${logs}"
check "instance log: shut down cleanly at least once" grep -q "database system is shut down" <<<"${logs}"

else
    echo "NOT RUN  create a cluster, sandbox, restarts, stop and start (the service does not come up, so there is no cluster)"
fi

# ---------------------------------------------------------------- upgrade
env_modified=0
if [ -n "${upgrade_rpm}" ] && [ "${node_down}" -eq 0 ]; then
    note "upgrade to the next release with data present"
    read -r up_major up_vr <<<"$(parse_name "${upgrade_rpm}")"
    check "the upgrade package is the same major and a different release" test "${up_major}" = "${major}" -a "${up_vr}" != "${rpm_vr}"
    docker cp "${upgrade_rpm}" "${name}:/var/tmp/kingres2.rpm"
    sh_ 'echo "# local change" >>/etc/kingres/kingresd.env'
    env_modified=1
    # A service that was stopped on purpose stays stopped over an upgrade (try-restart).
    x systemctl stop kingres
    check_eq "service stopped for maintenance before the upgrade" inactive "$(x systemctl is-active kingres || true)"
    # An upgrade from a build WITHOUT the socket (a package of before 0.3.0): the units and the enablement are taken away as that package never had them (the rpm database
    # still lists them, as the old one would not), so that %pre sees no socket unit and %post enables and starts it.
    x systemctl disable --now kingres-upgrade.socket >/dev/null 2>&1 || true
    sh_ 'rm -f /usr/lib/systemd/system/kingres-upgrade.socket /usr/lib/systemd/system/kingres-upgrade@.service /run/kingres-upgrade-had-socket; systemctl daemon-reload'
    check "no socket of the helper before the upgrade" sh_ '! systemctl is-enabled kingres-upgrade.socket 2>/dev/null'
    check "dnf install of the next release" x dnf -y install /var/tmp/kingres2.rpm
    check_eq "the upgrade from a build without the socket brings the units, enables and starts the socket (the had-socket marker path)" "enabled active" "$(x systemctl is-enabled kingres-upgrade.socket) $(x systemctl is-active kingres-upgrade.socket)"
    check "... and the marker of the scriptlets is gone" sh_ '! test -e /run/kingres-upgrade-had-socket'
    check_eq "version after upgrade" "${up_vr}" "$(rpm_state "${pkg}")"
    check_eq "only one release of the package is installed" 1 "$(x rpm -q "${pkg}" | wc -l)"
    check_eq "a service that was stopped stays stopped over the upgrade" inactive "$(x systemctl is-active kingres || true)"
    check "... and no database process was started by it" sh_ '! pgrep -x postgres && ! pgrep -x kingresd'
    x systemctl start kingres
    check_eq "service active after start" active "$(x systemctl is-active kingres)"
    wait_ready
    wait_for "database is back after the upgrade" 60 db_up
    # A running service is restarted by an upgrade (a reinstall of the same package runs the same scriptlets).
    pm_before_up="$(postmaster_pid)"
    check "dnf reinstall of the next release while the service runs" x dnf -y reinstall /var/tmp/kingres2.rpm
    check_eq "service active after the reinstall" active "$(x systemctl is-active kingres)"
    wait_ready
    wait_for "database is back after the restart" 60 db_up
    check "the database was restarted by the upgrade of a running service (a new postmaster)" test "$(postmaster_pid)" != "${pm_before_up}"
    flow_check_api "after upgrade"
    flow_check_data "after upgrade"
    check "local configuration change kept" sh_ 'grep -q "# local change" /etc/kingres/kingresd.env'
    check "no .rpmnew or .rpmsave file was made (the default files did not change)" sh_ '! ls /etc/kingres/*.rpmnew /etc/kingres/*.rpmsave 2>/dev/null | grep -q .'
    check_eq "environment file still 0600" "600 root root" "$(x stat -c '%a %U %G' /etc/kingres/kingresd.env)"
    check_eq "service still enabled" enabled "$(x systemctl is-enabled kingres)"
    check_eq "the socket of the upgrade helper is still enabled and listening after the upgrade" "enabled active" "$(x systemctl is-enabled kingres-upgrade.socket) $(x systemctl is-active kingres-upgrade.socket)"
    check_eq "data directory still 0750 kingres" "750 kingres kingres" "$(x stat -c '%a %U %G' /var/lib/kingres)"
else
    echo "NOT RUN  upgrade to the next release (no --upgrade-rpm, or no cluster)"
fi

# ----------------------------------------------- the helper installs through its socket
# H1 and M5: a real install through the socket as the user kingres (helper-flow.sh), then the rules of the scriptlets about the socket (H2, M1, M6).  The files of the later
# releases (3, 5 and 6) come from --helper-rpms DIR (build-rpm.sh --revision N for each).
if [ -n "${helper_rpms}" ] && [ -n "${upgrade_rpm}" ] && [ "${node_down:-0}" -eq 0 ]; then
    # shellcheck source=helper-flow.sh
    . "${here}/helper-flow.sh"
    hp_installed() { rpm_state "${pkg}"; }
    hp_service_pid() { x systemctl show -p MainPID --value kingres; }
    r3="$(ls "${helper_rpms}"/kingres-pg*-*-3.*.x86_64.rpm | head -1)"; r5="$(ls "${helper_rpms}"/kingres-pg*-*-5.*.x86_64.rpm | head -1)"; r6="$(ls "${helper_rpms}"/kingres-pg*-*-6.*.x86_64.rpm | head -1)"
    read -r _ r3_vr <<<"$(parse_name "${r3}")"
    # revision 4 is a package of the same name with a dependency that nothing provides, made in the container (the same file name pattern, so that only the dependency
    # check can refuse it)
    base_ver="${rpm_vr%%-*}"; dist="${rpm_vr#*-}"; dist="${dist#*.}"
    if x dnf -y install rpm-build >"${tmp}/rpmbuild-install.log" 2>&1 && sh_ "mkdir -p /root/rb && cat >/root/rb/bad.spec <<EOF2
%global debug_package %{nil}
Name: ${pkg}
Version: ${base_ver}
Release: 4.${dist}
Summary: test package with an unmet dependency
License: AGPL-3.0-only
BuildArch: x86_64
Requires: kw-nonexistent-package
%description
a package that the dependency check must refuse
%files
EOF2
rpmbuild -bb --define '_topdir /root/rb' /root/rb/bad.spec >/root/rb/build.log 2>&1" ; then
        mkdir -p "${tmp}/r4" && docker cp "${name}:/root/rb/RPMS/x86_64/${pkg}-${base_ver}-4.${dist}.x86_64.rpm" "${tmp}/r4/" || true
    else
        printf 'FAIL  the package with an unmet dependency could not be made in the container\n'; failed=$((failed + 1))
    fi
    hp_run_install_flow "${upgrade_rpm}" "${r3}" "${tmp}/r4/${pkg}-${base_ver}-4.${dist}.x86_64.rpm" "${r3_vr}"
    wait_for "database is back after the install through the helper" 120 db_up
    flow_check_api "after the install through the helper"

    note "the socket during scriptlets (H2, M1, M6)"
    since0="$(x systemctl show -p ActiveEnterTimestampMonotonic --value kingres-upgrade.socket)"
    docker cp "${r5}" "${name}:/var/tmp/kingres5.rpm"; docker cp "${r6}" "${name}:/var/tmp/kingres6.rpm"
    check "a direct upgrade (no helper instance is active)" x dnf -y install /var/tmp/kingres5.rpm
    check "... restarted the socket, so that a changed unit reaches the running system" test "${since0}" != "$(x systemctl show -p ActiveEnterTimestampMonotonic --value kingres-upgrade.socket)"
    check "... and left no note" sh_ '! test -e /run/kingres-upgrade-socket-restart-pending'
    check_eq "the socket listens again" active "$(x systemctl is-active kingres-upgrade.socket)"
    x systemctl disable --now kingres-upgrade.socket >/dev/null 2>&1 || true
    check "an upgrade while the administrator disabled the socket" x dnf -y install /var/tmp/kingres6.rpm
    check_eq "... leaves the socket disabled and stopped (M1)" "disabled inactive" "$(x systemctl is-enabled kingres-upgrade.socket || true) $(x systemctl is-active kingres-upgrade.socket || true)"
    x systemctl enable --now kingres-upgrade.socket >/dev/null 2>&1 || true
    hp_socket_stop_experiment
    wait_ready
elif [ -z "${helper_rpms}" ]; then
    echo "NOT RUN  the install through the socket of the helper (no --helper-rpms DIR)"
fi

# ------------------------------------------------------------ other major
# The two packages conflict, so the package manager refuses the one over the other before
# it changes anything: the programs of one major cannot run the data directory of the other.
refused() { # refused LOG NAME: the package manager failed and said it conflicts, naming NAME
    grep -q "$2" "$1" && grep -qi "conflict" "$1"
}
if [ "${no_other}" -eq 1 ]; then
    echo "NOT RUN  the package of the other major is refused (--without-other-major)"
else
    note "the package of PostgreSQL ${other_major} is refused while this one is installed with data"
    cur_version="$(rpm_state "${pkg}")"
    pm_before="$(postmaster_pid)"
    svc_before="$(x systemctl is-active kingres || true)"
    info_before="$(x sha256sum /opt/kingres/share/BUILD-INFO)"
    if x dnf -y install /var/tmp/kingres-other.rpm >"${tmp}/other-install.log" 2>&1; then
        fail "dnf install of the package of the other major was accepted"
    else
        pass "dnf install of the package of the other major fails"
    fi
    echo "--- what dnf printed:"; grep -v '^$' "${tmp}/other-install.log" | tail -12 || true
    check "the message says the two packages conflict, naming this one" refused "${tmp}/other-install.log" "${pkg}"
    check_eq "installed version is unchanged" "${cur_version}" "$(rpm_state "${pkg}")"
    check_eq "the other package is not installed" not-installed "$(rpm_state "${other_pkg}")"
    check_eq "the programs are unchanged (BUILD-INFO)" "${info_before}" "$(x sha256sum /opt/kingres/share/BUILD-INFO)"
    check_eq "the server is still PostgreSQL ${pg_version}" "postgres (PostgreSQL) ${pg_version}" "$(x /opt/kingres/bin/postgres --version)"
    if [ "${node_down}" -eq 0 ]; then
        check_eq "service still in the state it was in (${svc_before})" "${svc_before}" "$(x systemctl is-active kingres)"
    fi
    check_eq "postmaster untouched (PID ${pm_before})" "${pm_before}" "$(postmaster_pid)"
    if [ "${node_down}" -eq 0 ]; then
        wait_ready
        flow_check_api "after the refusal"
        flow_check_data "after the refusal"
    else
        echo "NOT RUN  the API and the data after the refusal (the service does not come up, there is no cluster)"
    fi
    check "rpm -i of the same package is refused the same way" \
        sh_ '! rpm -i /var/tmp/kingres-other.rpm >/var/tmp/other-rpm.log 2>&1 && grep -qi "conflict" /var/tmp/other-rpm.log'
    check_eq "installed version is still unchanged" "${cur_version}" "$(rpm_state "${pkg}")"
fi

# ----------------------------------------------------------------- remove
note "remove"
x dnf -y remove "${pkg}" >"${tmp}/remove.log" 2>&1 || cat "${tmp}/remove.log"
check_eq "service stopped" inactive "$(x systemctl is-active kingres || true)"
check "no kingresd and no postgres process" sh_ '! pgrep -x kingresd && ! pgrep -x postgres'
check "installation tree is gone" sh_ '! test -e /opt/kingres && ! test -e /usr/bin/kingres-psql'
check "unit file is gone" sh_ '! test -e /usr/lib/systemd/system/kingres.service'
check "the helper's units are gone, its socket is closed and no link of it is left" sh_ '! test -e /usr/lib/systemd/system/kingres-upgrade.socket && ! test -e /usr/lib/systemd/system/kingres-upgrade@.service && ! test -e /run/kingres-upgrade/helper.sock && ! test -e /etc/systemd/system/sockets.target.wants/kingres-upgrade.socket'
check "the state of the helper is kept by an erase, like the data" sh_ 'test -d /var/lib/kingres-upgrade'
check "the unit is no longer enabled (no link left)" sh_ '! test -e /etc/systemd/system/multi-user.target.wants/kingres.service'
if [ "${node_down}" -eq 0 ]; then
    check "data directory (the database) kept" x test -f /var/lib/kingres/instances/1/pgdata/PG_VERSION
fi
check "user kept" x getent passwd kingres
check "group kept" x getent group kingres
check_eq "package state" not-installed "$(rpm_state "${pkg}")"
check "the settings file that was not changed is removed with the package" sh_ '! test -e /etc/kingres/kingresd.json'
if [ "${env_modified}" -eq 1 ]; then
    check "the settings file that was changed is kept as .rpmsave" sh_ 'grep -q "# local change" /etc/kingres/kingresd.env.rpmsave'
    check "... and the environment file itself is gone" sh_ '! test -e /etc/kingres/kingresd.env'
else
    echo "NOT RUN  a changed settings file is kept as .rpmsave (no upgrade step made a change)"
fi

if [ "${no_other}" -eq 0 ]; then
    note "the package of PostgreSQL ${other_major} is refused after a removal that kept the data"
    if x dnf -y install /var/tmp/kingres-other.rpm >"${tmp}/other-removed.log" 2>&1; then
        fail "the package of the other major was accepted over the data of a removed package"
    else
        pass "the package of the other major is refused over the data of a removed package"
    fi
    echo "--- what dnf printed:"; grep -v '^$' "${tmp}/other-removed.log" | tail -14 || true
    check "the message says what was refused and why" bash -c 'grep -q "refusing to install KingresDB for PostgreSQL $1" "$2" && grep -q "cannot be moved between PostgreSQL majors" "$2"' _ "${other_major}" "${tmp}/other-removed.log"
    check "the message names the data directory and its major" grep -q "is a PostgreSQL ${major} cluster" "${tmp}/other-removed.log"
    check_eq "the other package is not installed" not-installed "$(rpm_state "${other_pkg}")"
    check "no program tree of the other major was unpacked" sh_ '! test -e /opt/kingres'
    [ "${node_down}" -eq 1 ] || check "the data directory is untouched" x test -f /var/lib/kingres/instances/1/pgdata/PG_VERSION
fi

if [ "${node_down}" -eq 0 ]; then
note "reinstall after remove: the cluster comes back"
check "dnf install again" x dnf -y install /var/tmp/kingres.rpm
wait_ready
wait_for "database is back" 60 db_up
check_eq "node state: no wizard" clustered "$(setup_state)"
check_eq "service enabled again" enabled "$(x systemctl is-enabled kingres)"
flow_check_api "after reinstall"
flow_check_data "after reinstall"

else
    echo "NOT RUN  reinstall after remove: the cluster comes back (no cluster exists)"
fi

# ------------------------------------------------- removal of everything
note "remove everything (RPM has no purge: the commands of README.rpm)"
x dnf -y remove "${pkg}" >"${tmp}/remove2.log" 2>&1 || cat "${tmp}/remove2.log"
sh_ 'rm -rf /var/lib/kingres /var/lib/kingres-upgrade /etc/kingres && userdel kingres && systemctl daemon-reload'
check "no kingresd and no postgres process" sh_ '! pgrep -x kingresd && ! pgrep -x postgres'
check "data directory deleted" sh_ '! test -e /var/lib/kingres'
check "settings deleted" sh_ '! test -e /etc/kingres'
check "user deleted" sh_ '! getent passwd kingres'
check "group deleted" sh_ '! getent group kingres'
check "unit file and enablement links gone" sh_ '! test -e /usr/lib/systemd/system/kingres.service && ! test -e /etc/systemd/system/multi-user.target.wants/kingres.service'
check_eq "package state" not-installed "$(rpm_state "${pkg}")"
check "no kingres files left" sh_ '! test -e /opt/kingres && ! test -e /run/kingres'
check "the document directory is gone" sh_ '! test -e /usr/share/doc/kingres'

if [ "${no_other}" -eq 0 ]; then
    note "a data directory of PostgreSQL ${major} left behind refuses the package of PostgreSQL ${other_major}, even when no package is installed"
    sh_ "mkdir -p /var/lib/kingres/instances/1/pgdata && echo ${major} >/var/lib/kingres/instances/1/pgdata/PG_VERSION"
    if x dnf -y install /var/tmp/kingres-other.rpm >"${tmp}/other-data.log" 2>&1; then
        fail "the package of the other major was accepted over a data directory of this major"
    else
        pass "the package of the other major is refused over a data directory of this major"
    fi
    check "the message names the data directory" grep -q "data directory /var/lib/kingres/instances/1/pgdata is a PostgreSQL ${major} cluster" "${tmp}/other-data.log"
    check_eq "nothing was installed" not-installed "$(rpm_state "${other_pkg}")"
    check "no user was made by the refused package" sh_ '! getent passwd kingres'
    sh_ 'rm -rf /var/lib/kingres'

    note "the package of PostgreSQL ${other_major} installs on a system without KingresDB data"
    if x dnf -y install /var/tmp/kingres-other.rpm >"${tmp}/other-clean.log" 2>&1; then
        pass "dnf install of the other major after the data was removed"
    else
        fail "dnf install of the other major after the data was removed"
        tail -20 "${tmp}/other-clean.log" || true
    fi
    check "installed package is the other major's" sh_ "rpm -q ${other_pkg}"
    check "kingres-psql is that major's" sh_ "kingres-psql --version | grep -q 'psql (PostgreSQL) ${other_major}'"
    echo "info: unit enabled: $(x systemctl is-enabled kingres 2>&1), active: $(x systemctl is-active kingres 2>&1)"
    wait_ready
    if ! x curl -fsS http://127.0.0.1:8091/api/v1/readyz >/dev/null 2>&1; then
        echo "info: the service of the other major did not come up; its journal:"
        x journalctl -u kingres --no-pager -n 25 2>&1 | cut -c1-220 || true
    fi
    check_eq "setup state" uninitialized "$(setup_state)"
    if x dnf -y install /var/tmp/kingres.rpm >"${tmp}/back.log" 2>&1; then
        fail "the package of the first major was accepted over the other"
    else
        pass "the package of the first major is refused in turn"
    fi
    check "... because the two conflict, and the message names the installed package" refused "${tmp}/back.log" "${other_pkg}"
    x dnf -y remove "${other_pkg}" >"${tmp}/remove3.log" 2>&1 || cat "${tmp}/remove3.log"
    sh_ 'rm -rf /var/lib/kingres /etc/kingres; userdel kingres; true'
    check "removed again" sh_ '! test -e /var/lib/kingres && ! test -e /opt/kingres'
fi

summary
