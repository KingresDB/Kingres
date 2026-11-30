#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-builder-pins.sh
#
# Tests the pinned install of rpm/builder-packages.sh without Docker and without a package manager: stand-ins for dnf and rpm
# record the command lines and keep a list of "installed" packages, and the script runs against a work folder and a repository
# folder of its own (KINGRES_BUILD_DIR, KINGRES_YUM_REPOS_DIR).  It checks what the real builds depend on:
#   - the whole pinned list is ONE transaction per family (CRB enabled for it with --enablerepo=crb, EPEL with --enablerepo=epel
#     on el10; epel-release is the only separate install, and it is pinned),
#   - the vault repository file is written BEFORE the first install, is disabled by default, has gpgcheck and skip_if_unavailable,
#     and is gone afterwards, on success and on failure,
#   - a pinned package that the mirrors no longer have is tried again with the vault enabled (el9, el10), and stops the build
#     on Fedora and when there is no "# minor:" line,
#   - a pin file with a missing package, a set that differs after the install, and a missing pin file all stop the build.
# The real proof (a pinned build per family) needs Docker: docs/dev/building-extensions.md, "Pinning the builder packages".
#
# Usage: test-builder-pins.sh [--work DIR]      (default $HOME/kingres-test-builder-pins; the folder is removed at the end)

set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
pkg="$(cd "${here}/.." && pwd)"
script="${pkg}/rpm/builder-packages.sh"
work="${HOME}/kingres-test-builder-pins"
while [ "$#" -gt 0 ]; do case "$1" in --work) work="$2"; shift 2 ;; *) echo "unknown argument $1" >&2; exit 2 ;; esac; done
# shellcheck source=lib.sh
. "${here}/lib.sh"

[ ! -e "${work}" ] || { echo "test-builder-pins.sh: ${work} exists; remove it or give --work" >&2; exit 2; }
mkdir -p "${work}/bin"
trap 'rm -rf "${work}"' EXIT

cat >"${work}/bin/rpm" <<'STUB'
#!/usr/bin/env bash
# rpm -qa --qf ...: the "installed" list of the test
cat "${STUB_INSTALLED}"
STUB
cat >"${work}/bin/dnf" <<'STUB'
#!/usr/bin/env bash
set -u
echo "dnf $*" >>"${STUB_LOG}"
[ -f "${STUB_FIRST_SEEN}" ] || { if [ -f "${KINGRES_YUM_REPOS_DIR}/kingres-vault.repo" ]; then echo "vault-file-before-first-call" >"${STUB_FIRST_SEEN}"; else echo "no-vault-file-before-first-call" >"${STUB_FIRST_SEEN}"; fi; }
case "$*" in *config-manager*) exit 0 ;; esac
vault=0; case "$*" in *kingres-vault-*) vault=1 ;; esac
pk=(); for a in "$@"; do case "${a}" in -*|install) ;; *) pk+=("${a}") ;; esac; done
for p in "${pk[@]}"; do
    if [ "${vault}" = 0 ] && grep -qxF "${p}" "${STUB_GONE}" 2>/dev/null; then echo "No match for argument: ${p}" >&2; exit 1; fi
    if [ "${vault}" = 1 ] && [ ! -f "${KINGRES_YUM_REPOS_DIR}/kingres-vault.repo" ]; then echo "vault enabled but no repo file" >&2; exit 1; fi
done
for p in "${pk[@]}"; do
    n="${p%%-[0-9]*:*}"
    grep -v "^${n}-[0-9]*:" "${STUB_INSTALLED}" >"${STUB_INSTALLED}.n" || true
    echo "${p}" >>"${STUB_INSTALLED}.n"; mv "${STUB_INSTALLED}.n" "${STUB_INSTALLED}"
done
exit 0
STUB
chmod +x "${work}/bin/rpm" "${work}/bin/dnf"

# a run: scenario NAME TARGET [options]; makes a pin file of 60 filler packages plus the named ones, installs the first 40 as the base image
n=0
run() { # run TARGET MINOR(or -) GONE(or -) EXTRA(or -) [nopins]
    local t="$1" minor="$2" gone="$3" extra="$4" nopins="${5:-}"
    n=$((n + 1)); d="${work}/r${n}"; mkdir -p "${d}/build" "${d}/repos"
    {
        [ "${minor}" = - ] || echo "# minor: ${minor}"
        for i in $(seq 1 60); do echo "filler${i}-0:1.0-1.el9.x86_64"; done
        echo "gcc-0:11.5.0-5.el9.x86_64"
        echo "dnf-plugins-core-0:4.3.0-1.el9.noarch"
        [ "${t}" != el10 ] || echo "epel-release-0:10-1.el10.noarch"
    } >"${d}/pins.txt"
    grep -v '^#' "${d}/pins.txt" | head -40 >"${d}/installed"
    [ "${extra}" = - ] || echo "${extra}" >>"${d}/installed"
    : >"${d}/gone"; [ "${gone}" = - ] || echo "${gone}" >"${d}/gone"
    : >"${d}/log"
    pf="${d}/pins.txt"; [ -z "${nopins}" ] || pf="${d}/absent.txt"
    set +e
    out="$(PATH="${work}/bin:${PATH}" STUB_INSTALLED="${d}/installed" STUB_LOG="${d}/log" STUB_GONE="${d}/gone" STUB_FIRST_SEEN="${d}/first" \
        KINGRES_BUILD_DIR="${d}/build" KINGRES_YUM_REPOS_DIR="${d}/repos" KINGRES_BUILDER_PINS="${pf}" BUILDER_PINS=enforce bash "${script}" "${t}" 2>&1)"
    rc=$?
    set -e
    log="$(cat "${d}/log")"
}
has() { printf '%s\n' "${out}" | grep -q -- "$1"; }
logs() { printf '%s\n' "${log}" | grep -q -- "$1"; }
installs() { printf '%s\n' "${log}" | grep -c ' install '; }

note "el9: one pinned transaction, CRB enabled for it"
run el9 9.9 - -
check_eq "the install succeeds" 0 "${rc}"
check_eq "exactly one install transaction" 1 "$(installs)"
check "it enables crb for that transaction" logs '--enablerepo=crb install'
check "and it carries the plugin as a pinned package" logs 'dnf-plugins-core-0:4.3.0-1.el9.noarch'
check "weak dependencies are off" logs 'install_weak_deps=False'
check "crb is switched on afterwards, as the unpinned builder left it" logs 'config-manager --set-enabled crb'
check "the result says the set is exactly the pinned one" has 'exactly the 62 pinned'
check "the vault file is written before the first dnf call" grep -q '^vault-file-before-first-call' "${d}/first"
check "and it is gone afterwards" test ! -e "${d}/repos/kingres-vault.repo"

note "el9: a pinned package that the mirrors lost comes from the vault"
run el9 9.9 gcc-0:11.5.0-5.el9.x86_64 -
check_eq "the build succeeds through the vault" 0 "${rc}"
check_eq "two install attempts" 2 "$(installs)"
check "the second attempt enables the vault" logs 'enablerepo=kingres-vault-[*] install'
check "the message names the vault of the recorded minor" has 'vault of 9.9'
check "the vault file is gone afterwards" test ! -e "${d}/repos/kingres-vault.repo"
# the repository file of the vault, kept for inspection by a run that fails after writing it
run el9 9.8 gcc-0:11.5.0-5.el9.x86_64 zzextra-0:1-1.x86_64
check "a run that fails later still removes the vault file" test ! -e "${d}/repos/kingres-vault.repo"
check "the extra package is reported" has 'zzextra'
check "and the build stops" test "${rc}" -ne 0

note "the vault file itself"
mkdir -p "${work}/bin2"
cat >"${work}/bin2/dnf" <<'STUB'
#!/usr/bin/env bash
cp "${KINGRES_YUM_REPOS_DIR}/kingres-vault.repo" "${STUB_KEEP}" 2>/dev/null || true
exit 1
STUB
chmod +x "${work}/bin2/dnf"
cp "${work}/bin/rpm" "${work}/bin2/rpm"
n=$((n + 1)); d="${work}/r${n}"; mkdir -p "${d}/build" "${d}/repos"
{ echo "# minor: 9.9"; for i in $(seq 1 60); do echo "filler${i}-0:1.0-1.el9.x86_64"; done; echo "dnf-plugins-core-0:4.3.0-1.el9.noarch"; } >"${d}/pins.txt"
grep -v '^#' "${d}/pins.txt" | head -40 >"${d}/installed"
set +e
PATH="${work}/bin2:${PATH}" STUB_INSTALLED="${d}/installed" STUB_KEEP="${d}/kept.repo" KINGRES_BUILD_DIR="${d}/build" KINGRES_YUM_REPOS_DIR="${d}/repos" KINGRES_BUILDER_PINS="${d}/pins.txt" bash "${script}" el9 >/dev/null 2>&1
set -e
check "the repository file has the four repositories" test "$(grep -c '^\[kingres-vault-' "${d}/kept.repo")" = 4
check "all are disabled until the fallback enables them" test "$(grep -c '^enabled=0' "${d}/kept.repo")" = 4
check "all check signatures" test "$(grep -c '^gpgcheck=1' "${d}/kept.repo")" = 4
check "all are skip_if_unavailable" test "$(grep -c '^skip_if_unavailable=1' "${d}/kept.repo")" = 4
check "the URL has the minor and the machine architecture" grep -q "vault.almalinux.org/9.9/BaseOS/$(uname -m)/os/" "${d}/kept.repo"

note "el10: epel-release alone first, then one pinned transaction with crb and epel"
run el10 10.3 - -
check_eq "the install succeeds" 0 "${rc}"
check_eq "two installs: epel-release, then the rest" 2 "$(installs)"
check "the first one is epel-release and nothing else" bash -c "printf '%s\n' \"${log}\" | grep ' install ' | head -1 | grep -q 'epel-release-0:10-1.el10.noarch' && ! printf '%s\n' \"${log}\" | grep ' install ' | head -1 | grep -q 'filler'"
check "the main transaction enables crb and epel" logs '--enablerepo=crb,epel install'
check "epel is disabled again afterwards" logs 'config-manager --set-disabled epel'
run el10 10.3 epel-release-0:10-1.el10.noarch -
check_eq "a vanished epel-release falls back to the vault too" 0 "${rc}"

note "stops, fail closed"
run fc45 - gcc-0:11.5.0-5.el9.x86_64 -
check "Fedora: a pinned package that is gone stops the build" test "${rc}" -ne 0
check "and the message says the pins must be made again" has 'no longer on the Fedora mirrors'
check "no vault file is ever written on Fedora" test ! -e "${d}/repos/kingres-vault.repo"
run el9 - gcc-0:11.5.0-5.el9.x86_64 -
check "el9 without a minor line: a gone package stops the build" test "${rc}" -ne 0
check "and says what is missing" has "no '# minor:' line"
run el9 9.9 - - nopins
check "no pin file stops the build" test "${rc}" -ne 0
check "and says so" has 'no pin file for el9'
run el10 10.3 - -
sed -i '/^epel-release/d' "${d}/pins.txt"
set +e
out="$(PATH="${work}/bin:${PATH}" STUB_INSTALLED="${d}/installed" STUB_LOG="${d}/log" STUB_GONE="${d}/gone" STUB_FIRST_SEEN="${d}/first2" KINGRES_BUILD_DIR="${d}/build" KINGRES_YUM_REPOS_DIR="${d}/repos" KINGRES_BUILDER_PINS="${d}/pins.txt" bash "${script}" el10 2>&1)"
rc=$?
set -e
check "el10 pin file without epel-release: a clear message, not a silent exit" has 'the pin file has no epel-release'

summary
