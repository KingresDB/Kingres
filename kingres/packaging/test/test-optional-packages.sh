#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-optional-packages.sh
#
# The package set of phase 16 (design 1.1, 3.2, 3.3 and 7.3), on a clean system with systemd: the main package, the optional packages plpython, plperl and jit,
# and kingres-dev (kingres-pg<M>-devel on the RPM targets). It does not repeat test-deb.sh and test-rpm.sh (the life cycle of the main package): it checks only what
# the split adds, with a throw-away PostgreSQL cluster of the installed server (no kingresd, no preload library) on its own port.
#
#   main alone   the main package depends on no interpreter and no LLVM; BUILD-OPTIONS says the six options are on; there is no language, and a server without
#                the jit package runs a query with jit_above_cost = 0 without a JIT line and without an error
#   set          the optional packages install without a restart of the service; share/packages/<name>.json lists their files with the digests of the
#                files on disk; every optional package depends on the exact version of the main package
#   languages    CREATE EXTENSION plpython3u, plperlu and plperl; a function that uses the standard library and SPI in each; the transform modules; a role that is
#                not a superuser cannot create a function in an untrusted language; PUBLIC has USAGE on plperl (the console revokes it)
#   jit          jit = on and jit_above_cost = 0: EXPLAIN (ANALYZE) shows "JIT:" and its functions
#   dev          a small extension is built against the package with only a compiler installed, created and used
#   set rules    the upgrade by the whole set passes (the language still works); the main file alone is refused (Debian: --no-remove; RPM: the exact Requires); an
#                optional package of another revision is refused; an older main package over a newer optional package is refused (Debian: Breaks)
#   removal      removing an optional package does not restart or stop the service
#
# Usage:
#   test-optional-packages.sh --kind deb|rpm --dir DIR --dir2 DIR2 [--target T] [--keep]
#     DIR   the five packages of one build (revision 1); DIR2 the same five with revision 2 (build-deb.sh / make-rpm.sh --revision 2 on the same staged tree)
#     --target T   deb12, deb13, el9, el10, fc44, fc45 (default: Ubuntu 24.04 for deb, el9 for rpm); it names the base image of the clean system
#
# Needs docker and --privileged containers (systemd as PID 1). The container is removed at the end unless --keep is given.

set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "${here}/lib.sh"

kind="" dir="" dir2="" target="" keep=0
while [ "$#" -gt 0 ]; do
    case "$1" in
        --kind) kind="$2"; shift 2 ;;
        --dir) dir="$2"; shift 2 ;;
        --dir2) dir2="$2"; shift 2 ;;
        --target) target="$2"; shift 2 ;;
        --keep) keep=1; shift ;;
        *) echo "test-optional-packages.sh: unknown argument '$1'" >&2; exit 2 ;;
    esac
done
case "${kind}" in deb | rpm) ;; *) echo "test-optional-packages.sh: --kind must be deb or rpm" >&2; exit 2 ;; esac
[ -d "${dir}" ] && [ -d "${dir2}" ] || { echo "test-optional-packages.sh: --dir and --dir2 are required" >&2; exit 2; }

# The file of one package of a build: pkgfile DIR NAME (NAME: main, plpython, plperl, jit, dev).
pkgfile() {
    local d="$1" n="$2" f
    if [ "${kind}" = deb ]; then
        case "${n}" in main) f="$(ls "${d}"/kingres_*_amd64.deb 2>/dev/null | head -n1)" ;; *) f="$(ls "${d}/kingres-${n}_"*_amd64.deb 2>/dev/null | head -n1)" ;; esac
    else
        case "${n}" in
            main) f="$(ls "${d}"/kingres-pg[0-9][0-9]-[0-9]*.rpm 2>/dev/null | head -n1)" ;;
            dev) f="$(ls "${d}"/kingres-pg[0-9][0-9]-devel-*.rpm 2>/dev/null | head -n1)" ;;
            *) f="$(ls "${d}/"kingres-pg[0-9][0-9]-"${n}"-[0-9]*.rpm 2>/dev/null | head -n1)" ;;
        esac
    fi
    [ -n "${f}" ] || { echo "test-optional-packages.sh: no package ${n} in ${d}" >&2; exit 2; }
    printf '%s' "${f}"
}
names=(main plpython plperl jit dev)
for n in "${names[@]}"; do pkgfile "${dir}" "${n}" >/dev/null; pkgfile "${dir2}" "${n}" >/dev/null; done

# ------------------------------------------------------------------ the container
if [ "${kind}" = deb ]; then
    target_image=""
    if [ -n "${target}" ]; then read -r _ _ _ target_image _ <<<"$(awk -v t="${target}" '$1 == t {print; exit}' "${here}/../deb/targets.txt")"; fi
    dockerfile="${here}/Dockerfile.systemd"
else
    target="${target:-el9}"
    read -r _ _ target_image _ <<<"$(awk -v t="${target}" '$1 == t {print; exit}' "${here}/../rpm/targets.txt")"
    dockerfile="${here}/Dockerfile.systemd-rpm"
fi
name="kingres-p16-${kind}${target:+-${target}}"
image="kingres-p16-systemd-${kind}${target:+-${target}}"
x() { docker exec "${name}" "$@"; }
sh_() { docker exec "${name}" bash -c "$1" _ "${@:2}"; }
cleanup() {
    finish_check
    if [ "${keep}" -eq 0 ]; then docker rm -f "${name}" >/dev/null 2>&1 || true; docker rmi -f "${image}" >/dev/null 2>&1 || true; fi
}
trap cleanup EXIT
docker rm -f "${name}" >/dev/null 2>&1 || true

note "a clean ${target_image:-ubuntu:24.04} with systemd"
docker build --quiet --file "${dockerfile}" ${target_image:+--build-arg "BASE_IMAGE=${target_image}"} --tag "${image}" "${here}" >/dev/null
docker run --detach --name "${name}" --privileged --cgroupns=host --volume /sys/fs/cgroup:/sys/fs/cgroup:rw --tmpfs /run --tmpfs /run/lock "${image}" >/dev/null
for _ in $(seq 1 60); do
    s="$(docker exec "${name}" systemctl is-system-running 2>/dev/null || true)"
    case "${s}" in running | degraded) break ;; esac
    sleep 1
done
docker exec "${name}" mkdir -p /var/tmp/p1 /var/tmp/p2
for n in "${names[@]}"; do
    docker cp "$(pkgfile "${dir}" "${n}")" "${name}:/var/tmp/p1/"
    docker cp "$(pkgfile "${dir2}" "${n}")" "${name}:/var/tmp/p2/"
done
# the file names inside the container, by package
cname() { docker exec "${name}" bash -c "ls $1/$2 | head -n1"; }
if [ "${kind}" = deb ]; then
    pat_main='kingres_*.deb'; pat_plpython='kingres-plpython_*.deb'; pat_plperl='kingres-plperl_*.deb'; pat_jit='kingres-jit_*.deb'; pat_dev='kingres-dev_*.deb'
    x apt-get update -qq >/dev/null
else
    pat_main='kingres-pg[0-9][0-9]-[0-9]*.rpm'; pat_plpython='kingres-pg*-plpython-*.rpm'; pat_plperl='kingres-pg*-plperl-*.rpm'; pat_jit='kingres-pg*-jit-*.rpm'; pat_dev='kingres-pg*-devel-*.rpm'
fi
f1() { cname /var/tmp/p1 "$(eval echo "\${pat_$1}")"; }
f2() { cname /var/tmp/p2 "$(eval echo "\${pat_$1}")"; }
# pm_install FILE...: install local files the way an administrator does, refusing to remove anything (Debian: --no-remove, which the set command of the guide has)
pm_install() {
    if [ "${kind}" = deb ]; then x apt-get install -y --no-install-recommends --no-remove "$@"; else x dnf -y --setopt=install_weak_deps=False install "$@"; fi
}
pm_remove() { if [ "${kind}" = deb ]; then x apt-get remove -y "$@"; else x dnf -y remove "$@"; fi; }
installed_version() { # the installed version of a package, "none" when it is not installed
    if [ "${kind}" = deb ]; then x dpkg-query -W -f '${Version}' "$1" 2>/dev/null || echo none; else x rpm -q --qf '%{VERSION}-%{RELEASE}' "$1" 2>/dev/null || echo none; fi
}
main_name() { if [ "${kind}" = deb ]; then echo kingres; else x bash -c 'rpm -qa --qf "%{NAME}\n" | grep -E "^kingres-pg[0-9]+$"' ; fi; }
opt_name() { if [ "${kind}" = deb ]; then echo "kingres-$1"; else echo "$(main_name)-${1/dev/devel}"; fi; }

# ------------------------------------------------------------------ main alone
note "the main package alone"
if pm_install "$(f1 main)" >/var/tmp/p16-install.log 2>&1 || pm_install "$(f1 main)" >>/var/tmp/p16-install.log 2>&1; then pass "the main package installs"; else fail "the main package installs"; tail -20 /var/tmp/p16-install.log || true; fi
main="$(main_name)"
deps="$(if [ "${kind}" = deb ]; then x dpkg-query -W -f '${Depends}' kingres; else x rpm -q --requires "${main}"; fi)"
check "the main package depends on no interpreter and no LLVM library" bash -c '! grep -Eqi "python|perl|llvm" <<<"$1"' _ "${deps}"
check "the main package depends on the libraries of the three methods" bash -c 'grep -Eqi "ldap" <<<"$1" && grep -Eqi "gssapi|krb5" <<<"$1" && grep -Eqi "libpam|pam" <<<"$1"' _ "${deps}"
bo="$(x cat /opt/kingres/share/BUILD-OPTIONS)"
for k in gssapi ldap pam plpython plperl llvm; do check "BUILD-OPTIONS: ${k} is enabled" grep -qx "${k}=enabled" <<<"${bo}"; done
check "no optional package is listed (share/packages is empty or absent)" bash -c '[ -z "$(docker exec "$1" sh -c "ls /opt/kingres/share/packages 2>/dev/null")" ]' _ "${name}"
check "no file of an optional package is in the main package" bash -c '! docker exec "$1" sh -c "ls /opt/kingres/lib/postgresql/plpython3.so /opt/kingres/lib/postgresql/plperl.so /opt/kingres/lib/postgresql/llvmjit.so /opt/kingres/include 2>/dev/null" | grep -q .' _ "${name}"
check "no main file links libpython, libperl or libLLVM" bash -c '! docker exec "$1" sh -c "for f in /opt/kingres/bin/postgres /opt/kingres/lib/*.so* /opt/kingres/lib/postgresql/*.so; do readelf -d \$f 2>/dev/null; done" | grep -Eq "NEEDED.*(libpython|libperl|libLLVM)"' _ "${name}"
check_eq "the service is active" active "$(x systemctl is-active kingres.service || true)"

# ---------------------------------------------------- a throw-away cluster of the installed server
note "a throw-away cluster of the installed server"
P=/opt/kingres/bin
as_pg() { docker exec -u kingres "${name}" "$@"; }
as_pg bash -c "rm -rf /var/tmp/t16 && ${P}/initdb -D /var/tmp/t16 -U postgres -A trust -E UTF8 --locale=C.UTF-8 >/dev/null && ${P}/pg_ctl -D /var/tmp/t16 -o '-p 55432 -k /var/tmp -c listen_addresses=' -l /var/tmp/t16.log -w start >/dev/null" \
    && pass "a cluster starts" || { fail "a cluster starts"; x cat /var/tmp/t16.log || true; }
q() { as_pg "${P}/psql" -X -p 55432 -h /var/tmp -U postgres -d postgres -Atq -v ON_ERROR_STOP=1 "$@"; }
qe() { q -c "$1" 2>&1; } # the output with errors
check "CREATE EXTENSION plpython3u fails without the package" bash -c '! docker exec -u kingres "$1" /opt/kingres/bin/psql -X -p 55432 -h /var/tmp -U postgres -d postgres -Atq -c "create extension plpython3u" 2>&1 >/dev/null' _ "${name}"
check "CREATE EXTENSION plperl fails without the package" bash -c '! docker exec -u kingres "$1" /opt/kingres/bin/psql -X -p 55432 -h /var/tmp -U postgres -d postgres -Atq -c "create extension plperl" 2>&1 >/dev/null' _ "${name}"
out="$(qe "set jit = on; set jit_above_cost = 0; set jit_inline_above_cost = 0; set jit_optimize_above_cost = 0; explain (analyze, costs off) select sum(i * 2) from generate_series(1, 100000) i")" || true
check "jit = on without the jit package: the query runs, no JIT line and no error" bash -c '! grep -qi "JIT:\|error" <<<"$1" && grep -q "Aggregate" <<<"$1"' _ "${out}"

# ------------------------------------------------------------------ the optional packages
note "the optional packages (installed as a set, without a restart of the service)"
pid_before="$(x systemctl show -p MainPID --value kingres.service)"
as_pg "${P}/pg_ctl" -D /var/tmp/t16 -m fast -w stop >/dev/null
if pm_install "$(f1 plpython)" "$(f1 plperl)" "$(f1 jit)" >/var/tmp/p16-opt.log 2>&1; then pass "plpython, plperl and jit install"; else fail "plpython, plperl and jit install"; fi
check_eq "the service was not restarted (same main PID)" "${pid_before}" "$(x systemctl show -p MainPID --value kingres.service)"
as_pg "${P}/pg_ctl" -D /var/tmp/t16 -o '-p 55432 -k /var/tmp -c listen_addresses=' -l /var/tmp/t16.log -w start >/dev/null
for n in plpython plperl jit; do
    check "share/packages/${n}.json names the package and its files" bash -c 'docker exec "$1" grep -q "\"name\":\"$2\"" /opt/kingres/share/packages/$2.json' _ "${name}" "${n}"
done
cat >"/tmp/p16-digests.sh.$$" <<'SHEOF'
cd /opt/kingres || exit 1
bad=0
for j in share/packages/*.json; do
    tr '{' '\n' <"$j" | sed -n 's/.*"path":"\([^"]*\)","sha256":"\([0-9a-f]*\)".*/\2  \1/p' | sha256sum -c --quiet - || bad=1
done
exit "${bad}"
SHEOF
docker cp "/tmp/p16-digests.sh.$$" "${name}:/var/tmp/p16-digests.sh"; rm -f "/tmp/p16-digests.sh.$$"
check "every file listed in share/packages/*.json has the digest on disk" x bash /var/tmp/p16-digests.sh
if [ "${kind}" = deb ]; then
    for n in plpython plperl jit; do
        check "kingres-${n} depends on the exact version of the main package" bash -c 'docker exec "$1" dpkg-query -W -f "\${Depends}" "kingres-$2" | grep -q "kingres (= $(docker exec "$1" dpkg-query -W -f "\${Version}" kingres))"' _ "${name}" "${n}"
    done
else
    for n in plpython plperl jit; do
        check "${main}-${n} requires the exact version and release of the main package" bash -c 'docker exec "$1" rpm -q --requires "$2" | grep -q "^$3 = $(docker exec "$1" rpm -q --qf "%{VERSION}-%{RELEASE}" "$3")"' _ "${name}" "${main}-${n}" "${main}"
    done
fi

# ------------------------------------------------------------------ languages
note "the languages"
check "CREATE EXTENSION plpython3u" q -c "create extension plpython3u"
check "a PL/Python function that uses the standard library and SPI" bash -c '[ "$(docker exec -u kingres "$1" /opt/kingres/bin/psql -X -p 55432 -h /var/tmp -U postgres -d postgres -Atq -v ON_ERROR_STOP=1 -c "create function py_t(n int) returns text language plpython3u as \$\$ import json, math; r = plpy.execute(\"select \" + str(n) + \" as v\"); return json.dumps({\"v\": r[0][\"v\"], \"s\": math.isqrt(144)}) \$\$; select py_t(7)")" = "{\"v\": 7, \"s\": 12}" ]' _ "${name}"
check "CREATE EXTENSION plperlu" q -c "create extension plperlu"
check "a PL/Perl untrusted function that loads a module" bash -c '[ "$(docker exec -u kingres "$1" /opt/kingres/bin/psql -X -p 55432 -h /var/tmp -U postgres -d postgres -Atq -v ON_ERROR_STOP=1 -c "create function pl_u() returns text language plperlu as \$\$ use strict; use warnings; use POSIX qw(floor); use List::Util qw(sum); return floor(sum(1.5, 2.5, 3)); \$\$; select pl_u()")" = "7" ]' _ "${name}"
check "CREATE EXTENSION plperl (trusted)" q -c "create extension plperl"
check "a PL/Perl trusted function (the Safe compartment loads strict, warnings and utf8)" bash -c '[ "$(docker exec -u kingres "$1" /opt/kingres/bin/psql -X -p 55432 -h /var/tmp -U postgres -d postgres -Atq -v ON_ERROR_STOP=1 -c "create function pl_t(t text) returns text language plperl as \$\$ use strict; use warnings; return uc(\$_[0]); \$\$; select pl_t(\$\$kingres\$\$)")" = "KINGRES" ]' _ "${name}"
check "the trusted language cannot open a file" bash -c 'docker exec -u kingres "$1" /opt/kingres/bin/psql -X -p 55432 -h /var/tmp -U postgres -d postgres -Atq -c "create function pl_f() returns text language plperl as \$\$ open(my \$f, \"<\", \"/etc/passwd\") or die \"no\"; return \"opened\"; \$\$; select pl_f()" 2>&1 | grep -qi "trapped\|permission denied\|no"' _ "${name}"
check "the transforms are available: hstore_plpython3u, hstore_plperl, jsonb_plperl" q -c "create extension hstore; create extension hstore_plpython3u; create extension hstore_plperl; create extension jsonb_plperl"
check "a role that is not a superuser cannot create a function in plpython3u" bash -c '
  docker exec -u kingres "$1" /opt/kingres/bin/psql -X -p 55432 -h /var/tmp -U postgres -d postgres -Atq -c "create role plr login; grant create on schema public to plr" >/dev/null
  ! docker exec -u kingres "$1" /opt/kingres/bin/psql -X -p 55432 -h /var/tmp -U plr -d postgres -Atq -c "create function py_x() returns int language plpython3u as \$\$ return 1 \$\$" 2>&1 | grep -qv "permission denied for language plpython3u"' _ "${name}"
check "PostgreSQL grants USAGE on the trusted plperl to PUBLIC (the console revokes it after its install, see design 4.4)" bash -c '[ "$(docker exec -u kingres "$1" /opt/kingres/bin/psql -X -p 55432 -h /var/tmp -U plr -d postgres -Atq -c "create function pl_pub() returns int language plperl as \$\$ return 1; \$\$; select pl_pub()")" = 1 ]' _ "${name}"

# ------------------------------------------------------------------ JIT
note "JIT"
q -c "create table p16t as select i, i % 7 as m from generate_series(1, 200000) i; analyze p16t" >/dev/null
out="$(qe "set jit = on; set jit_above_cost = 0; set jit_inline_above_cost = 0; set jit_optimize_above_cost = 0; explain (analyze) select sum(i * 2) from p16t where m = 3")" || true
check "EXPLAIN (ANALYZE) shows the JIT line and its functions" bash -c 'grep -q "JIT:" <<<"$1" && grep -q "Functions:" <<<"$1" || { echo "$1"; exit 1; }' _ "${out}"
check "the same query answers the same with jit on and off" bash -c '[ "$(docker exec -u kingres "$1" /opt/kingres/bin/psql -X -p 55432 -h /var/tmp -U postgres -d postgres -Atq -c "set jit=on; set jit_above_cost=0; select sum(i*2) from generate_series(1,1000) i")" = "$(docker exec -u kingres "$1" /opt/kingres/bin/psql -X -p 55432 -h /var/tmp -U postgres -d postgres -Atq -c "set jit=off; select sum(i*2) from generate_series(1,1000) i")" ]' _ "${name}"

# ------------------------------------------------------------------ kingres-dev
note "kingres-dev: a small extension is built against the package"
if [ "${kind}" = deb ]; then dev_tools="build-essential"; else dev_tools="gcc make glibc-devel"; fi
if pm_install "$(f1 dev)" >/var/tmp/p16-dev.log 2>&1; then pass "the development package installs"; else fail "the development package installs"; fi
if [ "${kind}" = deb ]; then check "kingres-dev depends on the exact version of the main package" bash -c 'docker exec "$1" dpkg-query -W -f "\${Depends}" kingres-dev | grep -q "kingres (= $(docker exec "$1" dpkg-query -W -f "\${Version}" kingres))"' _ "${name}"
else check "${main}-devel requires the exact version and release of the main package" bash -c 'docker exec "$1" rpm -q --requires "$2" | grep -q "^$3 = $(docker exec "$1" rpm -q --qf "%{VERSION}-%{RELEASE}" "$3")"' _ "${name}" "${main}-devel" "${main}"; fi
if [ "${kind}" = deb ]; then x apt-get install -y --no-install-recommends ${dev_tools} >/dev/null 2>&1; else x dnf -y --setopt=install_weak_deps=False install ${dev_tools} >/dev/null 2>&1; fi
cat >"/tmp/p16-ext.c.$$" <<'EOF'
#include "postgres.h"
#include "fmgr.h"
PG_MODULE_MAGIC;
PG_FUNCTION_INFO_V1(p16_add);
Datum p16_add(PG_FUNCTION_ARGS) { PG_RETURN_INT32(PG_GETARG_INT32(0) + PG_GETARG_INT32(1)); }
EOF
cat >"/tmp/p16-ext.mk.$$" <<'EOF'
MODULES = p16ext
EXTENSION = p16ext
DATA = p16ext--1.0.sql
PG_CONFIG = /opt/kingres/bin/pg_config
PGXS := $(shell $(PG_CONFIG) --pgxs)
include $(PGXS)
EOF
printf "create function p16_add(int, int) returns int as 'MODULE_PATHNAME', 'p16_add' language c strict;\n" >"/tmp/p16-ext.sql.$$"
printf "comment = 'phase 16 test'\ndefault_version = '1.0'\nmodule_pathname = '\$libdir/p16ext'\nrelocatable = true\n" >"/tmp/p16-ext.control.$$"
x mkdir -p /var/tmp/p16ext
docker cp "/tmp/p16-ext.c.$$" "${name}:/var/tmp/p16ext/p16ext.c"; docker cp "/tmp/p16-ext.mk.$$" "${name}:/var/tmp/p16ext/Makefile"
docker cp "/tmp/p16-ext.sql.$$" "${name}:/var/tmp/p16ext/p16ext--1.0.sql"; docker cp "/tmp/p16-ext.control.$$" "${name}:/var/tmp/p16ext/p16ext.control"
rm -f /tmp/p16-ext.*."$$"
check "make with_llvm=no and make install build the extension against the package" x bash -c 'cd /var/tmp/p16ext && make with_llvm=no >/var/tmp/p16-make.log 2>&1 && make with_llvm=no install >>/var/tmp/p16-make.log 2>&1 || { tail -30 /var/tmp/p16-make.log; exit 1; }'
check "the extension loads and works" bash -c '[ "$(docker exec -u kingres "$1" /opt/kingres/bin/psql -X -p 55432 -h /var/tmp -U postgres -d postgres -Atq -v ON_ERROR_STOP=1 -c "create extension p16ext; select p16_add(40, 2)")" = 42 ]' _ "${name}"
check "Makefile.global holds no path of the build area and no build user (text files and the static libraries; a path at the end of a line counts)" bash -c '! docker exec "$1" sh -c "re=\"(^|[^A-Za-z0-9_.)/])(/src|/work)(/|[^A-Za-z0-9_.-]|\$)|kingres-ext\"; { grep -rIhE -e \"\$re\" /opt/kingres/lib/postgresql/pgxs /opt/kingres/include /opt/kingres/lib/pkgconfig; find /opt/kingres/lib -name \"*.a\" -type f -exec cat {} + | tr \"\\0\" \"\\n\" | grep -aE -e \"\$re\"; } | head -n 5 | grep ."' _ "${name}"
check_eq "kingres-pg_config --pgxs points into the package" "/opt/kingres/lib/postgresql/pgxs/src/makefiles/pgxs.mk" "$(x kingres-pg_config --pgxs)"

# ------------------------------------------------------------------ the rules of the set
note "the rules of the set (upgrade, a single file, another revision)"
as_pg "${P}/pg_ctl" -D /var/tmp/t16 -m fast -w stop >/dev/null
v1="$(installed_version "$(main_name)")"
if [ "${kind}" = deb ]; then
    if x apt-get install -y --no-install-recommends --no-remove "$(f2 main)" >/var/tmp/p16-single.log 2>&1; then fail "the main file alone is refused with --no-remove (apt proposes to remove the optional packages)"; else pass "the main file alone is refused with --no-remove"; fi
    check_eq "nothing changed: the main package keeps its version" "${v1}" "$(installed_version kingres)"
    check "the optional packages are still installed" bash -c 'for n in plpython plperl jit dev; do [ "$(docker exec "$1" dpkg-query -W -f "\${Status}" kingres-$n)" = "install ok installed" ] || exit 1; done' _ "${name}"
    if x dpkg -i "$(f2 main)" >/var/tmp/p16-dpkg.log 2>&1; then fail "dpkg -i of the main file alone is refused (Breaks)"; else pass "dpkg -i of the main file alone is refused (Breaks)"; fi
    check_eq "dpkg -i left the main package at its version" "${v1}" "$(installed_version kingres)"
    if x apt-get install -y --no-install-recommends --no-remove "$(f2 plpython)" >/dev/null 2>&1; then fail "an optional package of another revision over the main package is refused (the exact dependency)"; else pass "an optional package of another revision over the main package is refused (the exact dependency)"; fi
    if pm_install "$(f2 main)" "$(f2 plpython)" "$(f2 plperl)" "$(f2 jit)" "$(f2 dev)" >/var/tmp/p16-set.log 2>&1; then pass "the upgrade by the whole set (revision 2) passes"; else fail "the upgrade by the whole set (revision 2) passes"; tail -20 /var/tmp/p16-set.log || true; fi
    v2="$(installed_version kingres)"
    check "the main package and every optional package are at the new version" bash -c 'for n in plpython plperl jit dev; do [ "$(docker exec "$1" dpkg-query -W -f "\${Version}" kingres-$n)" = "$2" ] || exit 1; done' _ "${name}" "${v2}"
    if x dpkg -i "$(f1 main)" >/var/tmp/p16-down.log 2>&1; then fail "an older main package over newer optional packages is refused (the >> direction of Breaks)"; else pass "an older main package over newer optional packages is refused (the >> direction of Breaks)"; fi
    check_eq "the older main file did not replace the newer package" "${v2}" "$(installed_version kingres)"
else
    x dnf -y upgrade "$(f2 main)" >/var/tmp/p16-single.log 2>&1 || true  # dnf4 refuses (exit status 1), dnf5 may ignore the file (exit status 0): either way nothing may change
    if [ "$(installed_version "${main}")" = "${v1}" ]; then pass "the main file alone is refused or ignored (the exact Requires of the optional packages)"; else fail "the main file alone is refused or ignored (the exact Requires of the optional packages)"; fi
    check_eq "nothing changed: the main package keeps its version" "${v1}" "$(installed_version "${main}")"
    if x rpm -U "$(f2 main)" >/dev/null 2>&1; then fail "rpm -U of the main file alone is refused"; else pass "rpm -U of the main file alone is refused"; fi
    vp="$(installed_version "${main}-plpython")"; x dnf -y upgrade "$(f2 plpython)" >/dev/null 2>&1 || true
    if [ "$(installed_version "${main}-plpython")" = "${vp}" ]; then pass "an optional package of another release alone is refused or ignored"; else fail "an optional package of another release alone is refused or ignored"; fi
    if x dnf -y upgrade "$(f2 main)" "$(f2 plpython)" "$(f2 plperl)" "$(f2 jit)" "$(f2 dev)" >/var/tmp/p16-set.log 2>&1; then pass "the upgrade by the whole set (release 2) passes"; else fail "the upgrade by the whole set (release 2) passes"; tail -20 /var/tmp/p16-set.log || true; fi
    v2="$(installed_version "${main}")"
    check "the main package and every optional package are at the new version" bash -c 'for n in plpython plperl jit devel; do [ "$(docker exec "$1" rpm -q --qf "%{VERSION}-%{RELEASE}" "$2-$n")" = "$3" ] || exit 1; done' _ "${name}" "${main}" "${v2}"
fi
check_eq "the service is active after the upgrade of the set" active "$(x systemctl is-active kingres.service || true)"
as_pg "${P}/pg_ctl" -D /var/tmp/t16 -o '-p 55432 -k /var/tmp -c listen_addresses=' -l /var/tmp/t16.log -w start >/dev/null
check "the languages still work after the upgrade of the set" bash -c '[ "$(docker exec -u kingres "$1" /opt/kingres/bin/psql -X -p 55432 -h /var/tmp -U postgres -d postgres -Atq -c "select py_t(1), pl_u(), pl_t(\$\$a\$\$)")" = "{\"v\": 1, \"s\": 12}|7|A" ]' _ "${name}"

# ------------------------------------------------------------------ removal
note "removal of an optional package"
as_pg "${P}/pg_ctl" -D /var/tmp/t16 -m fast -w stop >/dev/null
pid_before="$(x systemctl show -p MainPID --value kingres.service)"
if [ "${kind}" = deb ]; then pm_remove kingres-jit >/dev/null 2>&1 || true; else pm_remove "${main}-jit" >/dev/null 2>&1 || true; fi
check_eq "the service is still active and was not restarted" "${pid_before}:active" "$(x systemctl show -p MainPID --value kingres.service):$(x systemctl is-active kingres.service || true)"
check "the jit files are gone and the main package is complete" bash -c '! docker exec "$1" test -e /opt/kingres/lib/postgresql/llvmjit.so && docker exec "$1" test -x /opt/kingres/bin/postgres' _ "${name}"
as_pg "${P}/pg_ctl" -D /var/tmp/t16 -o '-p 55432 -k /var/tmp -c listen_addresses=' -l /var/tmp/t16.log -w start >/dev/null || true
out="$(qe "set jit = on; set jit_above_cost = 0; explain (analyze, costs off) select sum(i) from generate_series(1, 1000) i")" || true
check "without the jit package a query runs with jit on and no error (JIT is silently off)" bash -c '! grep -qi "error" <<<"$1" && grep -q Aggregate <<<"$1"' _ "${out}"
as_pg "${P}/pg_ctl" -D /var/tmp/t16 -m fast -w stop >/dev/null || true


# ------------------------------------------------------------------ the states of %posttrans (RPM): optional-only transaction, stopped service, running service
if [ "${kind}" = rpm ]; then
    note "the service in the transactions of the RPM scriptlets"
    x systemctl start kingres.service >/dev/null 2>&1 || true
    pid_before="$(x systemctl show -p MainPID --value kingres.service)"
    x dnf -y reinstall "$(f2 plperl)" >/var/tmp/p16-re1.log 2>&1 || true
    check_eq "a transaction of an optional package alone does not restart the service" "${pid_before}" "$(x systemctl show -p MainPID --value kingres.service)"
    x dnf -y reinstall "$(f2 main)" >/var/tmp/p16-re2.log 2>&1 || true
    pid_after="$(x systemctl show -p MainPID --value kingres.service)"
    check "a running service is restarted once by the transaction of the main package" bash -c '[ -n "$1" ] && [ "$1" != "0" ] && [ "$1" != "$2" ]' _ "${pid_after}" "${pid_before}"
    check "the marker file of the scriptlets is gone" bash -c '! docker exec "$1" test -e /run/kingres-rpm-state' _ "${name}"
    x systemctl stop kingres.service >/dev/null 2>&1 || true
    x dnf -y reinstall "$(f2 main)" >/var/tmp/p16-re3.log 2>&1 || true
    check_eq "a service that was stopped on purpose stays stopped" inactive "$(x systemctl is-active kingres.service || true)"
fi
summary
