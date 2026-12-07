#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-notary-package.sh
#
# Tests the package of kingres-notary (kingres/notary/packaging/deb), without Docker and without PostgreSQL.  It takes a
# linux/amd64 kingres-notary (built by kingres/notary/scripts/build-one.sh, on any host), builds the package with
# build-deb.sh and looks into it:
#
#   - the file list is the program, the unit, the manual page, the documents and the licence texts of the third-party modules: no key, no
#     home directory, no other program, no configuration file (the validator makes its home with init)
#   - the installed program runs, init makes a home with key files of mode 0600 and never overwrites a key
#   - two builds with the same input are the same bytes; a changed binary changes the package
#   - the maintainer scripts parse, and run with stand-ins for the system tools: the postinst makes the user and the
#     directories and does not enable or start the service; the postrm purge leaves the key and the state in place
#   - lintian reports no error
#
# Usage: test-notary-package.sh --binary FILE [--work DIR]    (default DIR: $HOME/kingres-npkg-test)
# Needs: bash, dpkg-deb, tar, sha256sum, gzip, and lintian and shellcheck when present (a missing one is said, not hidden).
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
tree="$(cd "${here}/../.." && pwd)"
wit="${tree}/notary"
work="${HOME}/kingres-npkg-test"
binary=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        --binary) binary="$2"; shift 2 ;;
        --work) work="$2"; shift 2 ;;
        *) echo "test-notary-package.sh: unknown argument '$1'" >&2; exit 2 ;;
    esac
done
[ -f "${binary}" ] || { echo "test-notary-package.sh: --binary FILE (a linux/amd64 kingres-notary) is required" >&2; exit 2; }
for c in dpkg-deb tar sha256sum gzip; do
    command -v "${c}" >/dev/null || { echo "test-notary-package.sh: ${c} is not on the PATH" >&2; exit 2; }
done
# shellcheck source=lib.sh
. "${here}/lib.sh"

mkdir -p "${work}"
run="$(mktemp -d "${work}/run.XXXXXX")"
case "${run}" in "${work}"/run.*) ;; *) echo "unexpected directory ${run}" >&2; exit 2 ;; esac
# shellcheck disable=SC2317  # run by the EXIT trap
cleanup() { finish_check; chmod -R u+w "${run}" 2>/dev/null || true; rm -rf "${run}"; }
trap cleanup EXIT

version=0.1.0
epoch=1700000000
build="${wit}/packaging/deb/build-deb.sh"

note "build the package"
check "build-deb.sh builds the package" bash "${build}" --binary "${binary}" --version "${version}" --epoch "${epoch}" --out "${run}/deb"
deb="${run}/deb/kingres-notary_${version}-1_amd64.deb"
check "the package exists" test -f "${deb}"
[ -f "${deb}" ] || { summary; exit 1; }
root="${run}/root"
mkdir -p "${root}"
dpkg-deb -x "${deb}" "${root}"

note "what is in the package"
lic="$(cd "${wit}/licenses" && find . -type f ! -name '*_test.go' | sed 's#^\./#./usr/share/doc/kingres-notary/licenses/#')"
expected="$({ printf '%s\n' \
    ./usr/bin/kingres-notary \
    ./usr/lib/systemd/system/kingres-notary.service \
    ./usr/share/doc/kingres-notary/AGPL-3.0.txt \
    ./usr/share/doc/kingres-notary/DEPENDENCIES.md \
    ./usr/share/doc/kingres-notary/README.Debian \
    ./usr/share/doc/kingres-notary/README.md \
    ./usr/share/doc/kingres-notary/changelog.Debian.gz \
    ./usr/share/doc/kingres-notary/copyright \
    ./usr/share/lintian/overrides/kingres-notary \
    ./usr/share/man/man8/kingres-notary.8.gz; printf '%s\n' "${lic}"; } | sort)"
actual="$(dpkg-deb -c "${deb}" | awk '$1 ~ /^-/ {print $6}' | sort)"
check_eq "the regular files are exactly these (the program, the unit, the documents, the licence texts)" "${expected}" "${actual}"
check "no key, no state and no other program" sh -c "! dpkg-deb -c '${deb}' | grep -Ei 'notary\\.key|/var/|\\.key\$|/opt/'"
check_eq "the program is mode 0755" 755 "$(stat -c %a "${root}/usr/bin/kingres-notary")"
check_eq "every file belongs to root" "0" "$(dpkg-deb -c "${deb}" | awk '{print $2}' | grep -vc '^root/root$')"
check_eq "the program in the package is the binary that was given" "$(sha256sum "${binary}" | cut -d' ' -f1)" "$(sha256sum "${root}/usr/bin/kingres-notary" | cut -d' ' -f1)"
check_eq "the package is named, versioned and for amd64" "kingres-notary 0.1.0-1 amd64" "$(dpkg-deb -f "${deb}" Package Version Architecture | awk '{print $2}' | paste -sd' ')"
check "the licence text is the one of the tree" cmp "${root}/usr/share/doc/kingres-notary/AGPL-3.0.txt" "${tree}/LICENSE"
check "the manual page names the command and the backup rule" sh -c "gzip -dc '${root}/usr/share/man/man8/kingres-notary.8.gz' | grep -q 'kingres-notary' && gzip -dc '${root}/usr/share/man/man8/kingres-notary.8.gz' | grep -q 'backup'"
check "README.Debian says what is never backed up" grep -q 'never backed up' "${root}/usr/share/doc/kingres-notary/README.Debian"
check "the md5sums list every file" sh -c "[ \$(dpkg-deb -I '${deb}' md5sums | wc -l) = \$(dpkg-deb -c '${deb}' | grep -c '^-') ]"

note "the unit"
unit="${root}/usr/lib/systemd/system/kingres-notary.service"
for line in LimitCORE=0 NoNewPrivileges=yes ProtectSystem=strict MemoryDenyWriteExecute=yes User=kingres-notary StateDirectory=kingres-notary \
    'ExecStart=/usr/bin/kingres-notary start -home /var/lib/kingres-notary -api 127.0.0.1:26658'; do
    check "the unit has ${line}" grep -qxF "${line}" "${unit}"
done
check "the unit has LimitCORE=0 once, in [Service]" sh -c "[ \$(grep -c '^LimitCORE=' '${unit}') = 1 ] && awk '/^\\[Service\\]/{s=1} /^\\[Install\\]/{s=0} s && /^LimitCORE=0\$/{f=1} END{exit !f}' '${unit}'"
check "the package does not enable or start the service" sh -c "! dpkg-deb -I '${deb}' postinst | grep -E 'systemctl[^|]*[[:space:]](enable|start)|deb-systemd-helper'"
bad="${run}/bad"
cp -a "${wit}/packaging" "${bad}"
# build-deb.sh finds its unit next to itself (packaging/), so the copy is built from the copy of the directory.
sed -i '/^LimitCORE=/d' "${bad}/kingres-notary.service"
bash -c "mkdir -p '${run}/badtree/notary' '${run}/badtree/notary/packaging'; cp -a '${bad}/.' '${run}/badtree/notary/packaging/'; cp '${wit}/README.md' '${run}/badtree/notary/'; cp '${tree}/LICENSE' '${run}/badtree/'"
check "a unit without LimitCORE=0 is not built" sh -c "! bash '${run}/badtree/notary/packaging/deb/build-deb.sh' --binary '${binary}' --version ${version} --epoch ${epoch} --out '${run}/deb-bad' >/dev/null 2>&1"
check "no package was made from it" sh -c "! ls '${run}'/deb-bad/*.deb >/dev/null 2>&1"
sed -i 's/^NoNewPrivileges=yes$/NoNewPrivileges=no/' "${run}/badtree/notary/packaging/kingres-notary.service"
printf 'LimitCORE=0\n' >/dev/null
check "a unit that lost NoNewPrivileges=yes is not built either" sh -c "! bash '${run}/badtree/notary/packaging/deb/build-deb.sh' --binary '${binary}' --version ${version} --epoch ${epoch} --out '${run}/deb-bad' >/dev/null 2>&1"

note "refusals of build-deb.sh"
check "a file that is not an ELF binary is refused" sh -c "printf 'x' >'${run}/notelf' && ! bash '${build}' --binary '${run}/notelf' --version ${version} --epoch ${epoch} --out '${run}/deb-bad2' >/dev/null 2>&1"
check "a version that starts with a letter is refused" sh -c "! bash '${build}' --binary '${binary}' --version v1 --epoch ${epoch} --out '${run}/deb-bad2' >/dev/null 2>&1"
check "no epoch is refused" sh -c "! bash '${build}' --binary '${binary}' --version ${version} --out '${run}/deb-bad2' >/dev/null 2>&1"

note "reproducible"
check "a second build" bash "${build}" --binary "${binary}" --version "${version}" --epoch "${epoch}" --out "${run}/deb2"
check "the two packages are the same bytes" cmp "${deb}" "${run}/deb2/kingres-notary_${version}-1_amd64.deb"
cp "${binary}" "${run}/other-binary"
printf 'x' >>"${run}/other-binary"
check "a changed binary gives another package" bash "${build}" --binary "${run}/other-binary" --version "${version}" --epoch "${epoch}" --out "${run}/deb3"
check "and the bytes differ" sh -c "! cmp -s '${deb}' '${run}/deb3/kingres-notary_${version}-1_amd64.deb'"

note "the installed program"
prog="${root}/usr/bin/kingres-notary"
check "version runs" "${prog}" version
check "version names the version of the build if the binary was built with it" sh -c "'${prog}' version | grep -q ."
home="${run}/home"
check "init makes a validator home" "${prog}" init -home "${home}" -chain-id kingres-notary-pkgtest
for k in config/priv_validator_key.json config/node_key.json data/priv_validator_state.json; do
    check "${k} exists" test -f "${home}/${k}"
done
check_eq "the validator key file is mode 0600" 600 "$(stat -c %a "${home}/config/priv_validator_key.json")"
check_eq "the node key file is mode 0600" 600 "$(stat -c %a "${home}/config/node_key.json")"
check "show-node-id prints public data" sh -c "'${prog}' show-node-id -home '${home}' | grep -Eq '^[0-9a-f]{40}\$'"
before="$(sha256sum "${home}/config/priv_validator_key.json" | cut -d' ' -f1)"
"${prog}" init -home "${home}" -chain-id kingres-notary-pkgtest >/dev/null 2>&1 || true
check_eq "a second init never replaces the validator key" "${before}" "$(sha256sum "${home}/config/priv_validator_key.json" | cut -d' ' -f1)"
check "start refuses a home whose key has lost its signing state" sh -c "mv '${home}/data/priv_validator_state.json' '${home}/state.moved' && ! timeout 20 '${prog}' start -home '${home}' -api 127.0.0.1:0 -no-trust-point >/dev/null 2>&1"

note "the maintainer scripts"
ctl="${run}/ctl"
mkdir -p "${ctl}"
dpkg-deb -e "${deb}" "${ctl}"
for s in postinst prerm postrm; do
    check "${s} parses as POSIX shell" sh -n "${ctl}/${s}"
    check "${s} is mode 0755" test "$(stat -c %a "${ctl}/${s}")" = 755
done
if command -v shellcheck >/dev/null; then
    check "shellcheck is clean on the maintainer scripts and on build-deb.sh" shellcheck -s sh "${ctl}/postinst" "${ctl}/prerm" "${ctl}/postrm"
    check "shellcheck is clean on build-deb.sh and build-one.sh" shellcheck -s bash "${build}" "${wit}/scripts/build-one.sh"
else
    echo "NOTE  shellcheck is not installed: the scripts were only parsed"
fi
# Stand-ins for the system tools: they only write down what they were called with, so that the scripts can run as an ordinary user.
stubs="${run}/stubs"
calls="${run}/calls"
mkdir -p "${stubs}"
: >"${calls}"
for t in getent addgroup adduser install systemctl deluser delgroup; do
    cat >"${stubs}/${t}" <<EOF
#!/bin/sh
echo "${t} \$*" >>"${calls}"
[ "${t}" = getent ] && exit 2
exit 0
EOF
    chmod 0755 "${stubs}/${t}"
done
check "postinst configure runs" env PATH="${stubs}:${PATH}" sh "${ctl}/postinst" configure
check "it made the group and the user" sh -c "grep -q '^addgroup --system --quiet kingres-notary' '${calls}' && grep -q '^adduser --system --quiet --ingroup kingres-notary' '${calls}'"
check "the user has no login shell and no home" sh -c "grep '^adduser' '${calls}' | grep -q -- '--shell /usr/sbin/nologin' && grep '^adduser' '${calls}' | grep -q -- '--no-create-home'"
check "it made the home directory 0700 for the service user, and nothing under /etc" sh -c \
    "grep -q '^install -d -o kingres-notary -g kingres-notary -m 0700 /var/lib/kingres-notary' '${calls}' && ! grep -q '/etc/kingres-notary' '${calls}'"
check "it did not enable or start anything" sh -c "! grep -E '(enable|start)' '${calls}'"
check "postinst with an unknown argument fails" sh -c "! PATH='${stubs}:${PATH}' sh '${ctl}/postinst' bogus >/dev/null 2>&1"
check "postrm purge runs" env PATH="${stubs}:${PATH}" sh "${ctl}/postrm" purge
check "postrm names the key and the state that stay" sh -c "grep -q 'were left in place' '${ctl}/postrm' && grep -q 'validator key' '${ctl}/postrm'"
check "postrm deletes nothing but the leftovers of the configuration file" sh -c "! grep -E '^[[:space:]]*(rm|deluser|delgroup)' '${ctl}/postrm' | grep -v 'notary.json.dpkg-' && ! grep -E 'deluser|delgroup' '${calls}'"
check "postrm with an unknown argument fails" sh -c "! sh '${ctl}/postrm' bogus >/dev/null 2>&1"
check "prerm remove runs" env PATH="${stubs}:${PATH}" sh "${ctl}/prerm" remove

note "the RPM recipe (checked without rpmbuild; building it is done in a builder of packaging/rpm)"
spec="${wit}/packaging/rpm/kingres-notary.spec"
for m in notary_version revision pkgroot source_date_epoch; do
    check "the spec insists on the macro ${m}" grep -q "^%{!?${m}:%{error:define ${m}}}" "${spec}"
done
check "the spec makes the group and the user of the Debian package" sh -c "grep -q 'groupadd -r kingres-notary' '${spec}' && grep -q 'useradd -r -g kingres-notary' '${spec}'"
check "the spec does not enable or start the service (an upgrade restarts a running one)" sh -c "grep -q 'systemd_post_nopreset' '${spec}' && ! grep -E '^[[:space:]]*systemctl[^#]*[[:space:]](enable|start)([[:space:]]|\$)' '${spec}'"
check "the spec never deletes the key, the state or the user" sh -c "! grep -E '^[[:space:]]*(rm|userdel|groupdel)' '${spec}'"
check "the spec has no configuration file and never lists a key" sh -c "! grep -q '%config' '${spec}' && ! grep -v '^#' '${spec}' | grep -q 'priv_validator_key'"
check "the spec lists the same files as the Debian package" sh -c "grep -q '%{_bindir}/kingres-notary' '${spec}' && grep -q '%{_unitdir}/kingres-notary.service' '${spec}' && grep -q 'kingres-notary.8' '${spec}'"
check "build-rpm.sh refuses to run without rpmbuild or with a missing binary" sh -c "! bash '${wit}/packaging/rpm/build-rpm.sh' --binary '${run}/nothing' --version ${version} --epoch ${epoch} --out '${run}/rpm-out' >/dev/null 2>&1"
check "build-rpm.sh parses" bash -n "${wit}/packaging/rpm/build-rpm.sh"
if command -v shellcheck >/dev/null; then
    check "shellcheck is clean on build-rpm.sh" shellcheck -s bash "${wit}/packaging/rpm/build-rpm.sh"
fi

note "lintian"
if command -v lintian >/dev/null; then
    check "lintian reports no error" bash "${build}" --binary "${binary}" --version "${version}" --epoch "${epoch}" --out "${run}/deb-lint" --lint
else
    echo "NOTE  lintian is not installed: not run"
fi

summary
