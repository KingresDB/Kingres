#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-rpm-selinux.sh
#
# Reads the SELinux policy of the target of an .rpm and checks that the package works under
# it WITHOUT a policy module of its own, by analysis, not by running a system with SELinux
# enforcing (the kernel of the test machine, WSL2, has no SELinux, so the service can never
# be started enforcing there; test-rpm.sh says "NOT RUN" for that).  In a container of the
# target (the pinned base image of rpm/targets.txt, found by the dist tag of the file name) it
# installs the policy of the distribution (selinux-policy-targeted) and the analysis tools
# (setools-console: sesearch, seinfo; libselinux-utils: matchpathcon) and checks:
#   labels       every file of the package gets a label from the file contexts of the policy
#                (matchpathcon), and the labels of the files that matter are the ones the
#                analysis in rpm/README.md assumes: programs and /usr/bin links bin_t, libraries
#                lib_t, the unit systemd_unit_file_t, settings etc_t, the data directory var_lib_t;
#                no file of the package gets the label of the confined domain of another service
#   transition   init_t executing a bin_t file runs it in unconfined_service_t
#                (type_transition), allowed with NoNewPrivileges (process2 nnp_transition,
#                nosuid_transition), bin_t is an entrypoint of that domain
#   domain       unconfined_service_t is an unconfined domain (attributes unconfined_domain_type
#                and corenet_unconfined_type), may bind the ports of the service and execute
#                bin_t files, map lib_t files, and use the data directory (var_lib_t: read, write,
#                create, unlink); and, for the WAL root (phase 20, T-W9), dir setattr, add_name, remove_name, write and file create, write, unlink on
#                var_lib_t, unlabeled_t, default_t and file_t (the label of the root of a file system that an administrator mounted there)
# What this cannot show: that a running system has no AVC denial (no kernel with SELinux).
#
# Usage: test-rpm-selinux.sh --rpm FILE   (KINGRES_TEST_CONTAINER_NAME names the container, for a machine that shares its Docker)
# Needs docker and network access to the distribution's repositories.  Takes about a minute.

set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
rpm_file=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        --rpm) rpm_file="$2"; shift 2 ;;
        *) echo "test-rpm-selinux.sh: unknown argument '$1'" >&2; exit 2 ;;
    esac
done
[ -f "${rpm_file}" ] || { echo "test-rpm-selinux.sh: --rpm FILE is required" >&2; exit 2; }
rpm_file="$(cd "$(dirname "${rpm_file}")" && pwd)/$(basename "${rpm_file}")"
vr="$(basename "${rpm_file}" | sed -n 's/^kingres-pg[0-9][0-9]*-\(.*\)\.x86_64\.rpm$/\1/p')"
target="${vr##*.}"
read -r _ _ image _ <<<"$(awk -v t="${target}" '$1 == t {print; exit}' "${here}/../rpm/targets.txt")"
[ -n "${image:-}" ] || { echo "test-rpm-selinux.sh: ${target} is not a target of rpm/targets.txt" >&2; exit 2; }

echo "SELinux policy analysis of $(basename "${rpm_file}") on ${target} (${image})"
exec docker run --rm -i ${KINGRES_TEST_CONTAINER_NAME:+--name "${KINGRES_TEST_CONTAINER_NAME}"} --volume "${rpm_file}:/pkg.rpm:ro" "${image}" bash -s <<'INNER'
set -uo pipefail
passed=0; failed=0
pass() { printf 'PASS  %s\n' "$1"; passed=$((passed + 1)); }
fail() { printf 'FAIL  %s\n' "$1"; failed=$((failed + 1)); }
check() { local what="$1"; shift; if "$@" >/dev/null 2>&1; then pass "${what}"; else fail "${what}"; fi; }

# The policy and the tools, from the distribution's repositories.  The container has no
# SELinux in its kernel, so the policy package's scriptlets build the store but nothing is
# enforced; sesearch reads the policy file.
if ! dnf -y --setopt=install_weak_deps=False install selinux-policy-targeted setools-console libselinux-utils policycoreutils >/tmp/dnf.log 2>&1; then
    tail -20 /tmp/dnf.log; echo "FAIL  the policy and the tools install"; exit 1
fi
echo "policy: $(rpm -q selinux-policy-targeted); setools: $(rpm -q setools-console)"
pol="$(ls /etc/selinux/targeted/policy/policy.* 2>/dev/null | sort -V | tail -1)"
[ -n "${pol}" ] || { echo "FAIL  no compiled targeted policy found"; exit 1; }
echo "policy file: ${pol}"
rpm -qlp /pkg.rpm >/tmp/files
echo "files in the package: $(wc -l </tmp/files)"

# ---- labels
# matchpathcon reads the file contexts of the policy; the files do not exist here, so it
# answers for the path alone.
lab() { matchpathcon -n "$1" 2>/dev/null | cut -d: -f3; }
want() {
    local path="$1" type="$2" got
    got="$(lab "${path}")"
    if [ "${got}" = "${type}" ]; then pass "label of ${path} is ${type}"; else fail "label of ${path}: expected ${type}, got ${got:-nothing}"; fi
}
want /opt/kingres/bin/postgres bin_t
want /opt/kingres/bin/kingresd bin_t
want /opt/kingres/bin/pg_ctl bin_t
want /usr/bin/kingresd bin_t
want /usr/bin/kingres-psql bin_t
want /opt/kingres/lib/libpq.so.5 lib_t
want /opt/kingres/lib/postgresql/kingres_shard.so lib_t
want /usr/lib/systemd/system/kingres.service systemd_unit_file_t
want /etc/kingres/kingresd.json etc_t
want /etc/kingres/kingresd.env etc_t
want /var/lib/kingres var_lib_t
want /var/lib/kingres/instances/1/pgdata/PG_VERSION var_lib_t
# every file of the package, and the types that occur
tr '\n' '\0' </tmp/files | xargs -0 -n 400 matchpathcon -n 2>/dev/null | cut -d: -f3 | sort | uniq -c | sort -rn >/tmp/types
echo "labels of the files of the package (count type):"; sed 's/^/    /' /tmp/types
# The types a file of this package may get: product files under /opt are bin_t, lib_t or
# usr_t; files under /usr usr_t, bin_t, man_t or systemd_unit_file_t; /etc etc_t; the data
# directory var_lib_t.  A type that belongs to another service (postgresql_*, httpd_*, ...)
# would put the files under the policy of that service.
bad="$(awk '{print $2}' /tmp/types | grep -Ev '^(bin_t|lib_t|usr_t|etc_t|man_t|systemd_unit_file_t|var_lib_t|locale_t|textrel_shlib_t|ld_so_t)$' || true)"
if [ -z "${bad}" ]; then pass "no file of the package gets the label of another service's domain"; else fail "unexpected labels: ${bad}"; fi

# ---- the transition and the domain
tt="$(sesearch -T -s init_t -t bin_t -c process "${pol}" 2>/dev/null)"
echo "${tt}" | sed 's/^/    /'
check "init_t running a bin_t file transitions to unconfined_service_t" grep -q 'type_transition init_t bin_t:process unconfined_service_t' <<<"${tt}"
nnp="$(sesearch -A -s init_t -t unconfined_service_t -c process2 "${pol}" 2>/dev/null)"
echo "${nnp}" | sed 's/^/    /'
check "init_t may do nnp_transition and nosuid_transition into unconfined_service_t (NoNewPrivileges=yes)" bash -c 'grep -q nnp_transition <<<"$1" && grep -q nosuid_transition <<<"$1"' _ "${nnp}"
ep="$(sesearch -A -s unconfined_service_t -t bin_t -c file -p entrypoint "${pol}" 2>/dev/null)"
check "bin_t is an entrypoint of unconfined_service_t" grep -q entrypoint <<<"${ep}"
attrs="$(seinfo -t unconfined_service_t -x 2>/dev/null)"
echo "${attrs}" | sed 's/^/    /'
check "unconfined_service_t is in the attribute unconfined_domain_type" grep -qw unconfined_domain_type <<<"${attrs}"
check "unconfined_service_t is in the attribute corenet_unconfined_type (any port)" grep -qw corenet_unconfined_type <<<"${attrs}"
bind="$(sesearch -A -s unconfined_service_t -t postgresql_port_t -c tcp_socket -p name_bind "${pol}" 2>/dev/null)"
check "unconfined_service_t may bind postgresql_port_t (5432)" test -n "${bind}"
bind="$(sesearch -A -s unconfined_service_t -t unreserved_port_t -c tcp_socket -p name_bind "${pol}" 2>/dev/null)"
check "unconfined_service_t may bind unreserved_port_t (8091, 8092)" test -n "${bind}"
exe="$(sesearch -A -s unconfined_service_t -t bin_t -c file -p execute "${pol}" 2>/dev/null)"
check "unconfined_service_t may execute bin_t files (kingresd starts pg_ctl and postgres)" test -n "${exe}"
mapl="$(sesearch -A -s unconfined_service_t -t lib_t -c file -p map "${pol}" 2>/dev/null)"
check "unconfined_service_t may map lib_t files (the shared libraries and the extensions)" test -n "${mapl}"
for p in read write create unlink; do
    r="$(sesearch -A -s unconfined_service_t -t var_lib_t -c file -p "${p}" "${pol}" 2>/dev/null)"
    check "unconfined_service_t may ${p} var_lib_t files (the data directory)" test -n "${r}"
done
# T-W9 (phase 20, the WAL root): the root /var/lib/kingres/wal is a mount point of a file system of the administrator, so its label is that of the
# root of the file system that was mounted, which can be var_lib_t, unlabeled_t, default_t or file_t.  The service (unconfined_service_t, an unconfined
# domain) must be able to create, write and remove files and directories there under each of them, without a policy module and without a label of ours.
# The write probe of walcheck reports selinux_context only when it is denied on an enforcing host.
for t in var_lib_t unlabeled_t default_t file_t; do
    for cls_perms in "dir:setattr add_name remove_name write" "file:create write unlink"; do
        cls="${cls_perms%%:*}"
        for p in ${cls_perms#*:}; do
            r="$(sesearch -A -s unconfined_service_t -t "${t}" -c "${cls}" -p "${p}" "${pol}" 2>/dev/null)"
            check "unconfined_service_t may ${p} ${cls} of ${t} (the WAL root)" test -n "${r}"
        done
    done
done
# no policy module of the package (nothing to install: no semodule call, no .pp or .te file)
check "the package carries no SELinux policy module and calls no semodule, semanage or restorecon" \
    bash -c '! rpm -qp --scripts /pkg.rpm | grep -Eq "semodule|semanage|restorecon|setsebool" && ! grep -Eq "[.](pp|te)$" /tmp/files'

printf '\n%s passed, %s failed\n' "${passed}" "${failed}"
[ "${failed}" -eq 0 ]
INNER
