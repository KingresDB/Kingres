#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/cdc/build-cdc-deb.sh
#
# Builds kingres-cdc_<version>+pg<major>-<revision>_amd64.deb, the optional package of phase 25 (design section 13):
# the runner and the jars of the lock file, the bundled Java runtime (the vendor's unmodified JRE image, checked against
# the pin in packaging/build/versions.env), the launcher, the units, the driver script, the notices and the SBOM.
# The package depends on kingres at exactly the same version and on no Java package of the distribution.
#
# Usage: build-cdc-deb.sh [--root-only DIR] --runner DIR --jre-archive FILE --version V --pg-major N [--revision N] [--epoch SECONDS] [--out DIR] [--lint]
#   --runner       the OUT directory of cdc/runner/build-runner.sh (kingres-cdc-runner.jar and lib/)
#   --jre-archive  the Temurin archive named by CDC_JRE_URL (downloaded by the caller into the offline cache)
#   --version      the product version, as in the main package (for example 0.4.0)
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo="$(cd "${here}/../.." && pwd)"
runner="" jre="" version="" pgmajor="" revision=1 epoch="" out="" lint=0 rootonly=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        --runner) runner="$2"; shift 2 ;;
        --jre-archive) jre="$2"; shift 2 ;;
        --version) version="$2"; shift 2 ;;
        --pg-major) pgmajor="$2"; shift 2 ;;
        --revision) revision="$2"; shift 2 ;;
        --epoch) epoch="$2"; shift 2 ;;
        --out) out="$2"; shift 2 ;;
        --lint) lint=1; shift ;;
        --root-only) rootonly="$2"; out="${out:-$2.out}"; shift 2 ;;
        *) echo "build-cdc-deb.sh: unknown argument $1" >&2; exit 2 ;;
    esac
done
die() { printf 'build-cdc-deb.sh: error: %s\n' "$*" >&2; exit 1; }
[ -d "${runner}" ] && [ -f "${runner}/kingres-cdc-runner.jar" ] || die "--runner must be the output directory of build-runner.sh"
[ -f "${jre}" ] || die "--jre-archive is required"
[ -n "${version}" ] && [ -n "${pgmajor}" ] || die "--version and --pg-major are required"
[ -n "${out}" ] || die "--out is required"
[ -n "${epoch}" ] || epoch="$(git -C "${repo}" log -1 --format=%ct 2>/dev/null || date +%s)"
# shellcheck source=../build/versions.env
. "${repo}/packaging/build/versions.env"
have="$(sha256sum "${jre}" | cut -d' ' -f1)"
[ "${have}" = "${CDC_JRE_SHA256_X64}" ] || die "the runtime archive has SHA-256 ${have}; the pin is ${CDC_JRE_SHA256_X64}"
full="${version}+pg${pgmajor}-${revision}"
work="$(mktemp -d "${out%/}.work.XXXXXX")"
trap 'rm -rf "${work}"' EXIT
root="${work}/root"
o="${root}/opt/kingres-cdc"
install -d -m 0755 "${o}/bin" "${o}/lib/lib" "${o}/jre" "${o}/drivers/oracle" "${o}/drivers/db2" "${o}/drivers/mysql"
tar -xzf "${jre}" -C "${o}/jre" --strip-components=1
install -m 0644 "${runner}/kingres-cdc-runner.jar" "${o}/lib/kingres-cdc-runner.jar"
install -m 0644 "${runner}"/lib/*.jar "${o}/lib/lib/"
install -m 0755 "${here}/kingres-cdc-runner" "${here}/kingres-cdc-driver" "${o}/bin/"
install -d -m 0755 "${root}/etc/kingres" "${root}/usr/lib/systemd/system" "${root}/usr/share/doc/kingres-cdc" "${root}/usr/share/lintian/overrides"
install -m 0644 "${here}/cdc-runner.conf" "${root}/etc/kingres/cdc-runner.conf"
install -m 0644 "${here}/kingres-cdc.socket" "${here}/kingres-cdc@.service" "${root}/usr/lib/systemd/system/"
d="${root}/usr/share/doc/kingres-cdc"
install -m 0644 "${repo}/cdc/runner/cdc-runner.lock" "${repo}/cdc/runner/cdc-runner.spdx" "${d}/"
install -m 0644 "${here}/copyright" "${here}/NOTICE" "${d}/"
cp "${o}/jre/NOTICE" "${d}/NOTICE.temurin"
cp -r "${o}/jre/legal" "${d}/legal-temurin"
install -m 0644 "${here}/lintian-overrides" "${root}/usr/share/lintian/overrides/kingres-cdc"
# The record of the package that kingresd reads (hostfacts: /opt/kingres-cdc/share/packages/kingres-cdc.json): name, version and every file of /opt/kingres-cdc with its SHA-256,
# the same shape as the records of the other optional packages, and the same version form (<version>+pg<major>, without the revision and the Debian suffix), so that the
# deb, the RPM (which takes this root) and the -cdc image report the same version. Without it the capability gate of change data capture cannot see the package (package_missing everywhere).
install -d -m 0755 "${o}/share/packages"
# The list is made first, so that a failure of find or sort stops the build (set -e does not see one inside a process substitution), and a path with a control character
# (a tab or a newline would break the record) is refused.
( cd "${root}" && find opt/kingres-cdc -type f -print | LC_ALL=C sort ) >"${work}/cdc-files.txt"
[ -s "${work}/cdc-files.txt" ] || die "no file under /opt/kingres-cdc to list in the record"
if grep -q '[[:cntrl:]]' "${work}/cdc-files.txt"; then die "a path with a control character cannot be written to the record"; fi
{
    printf '{"name":"kingres-cdc","version":"%s","files":[' "${version}+pg${pgmajor}"
    first=1
    while IFS= read -r rel; do
        case "${rel}" in *\"* | *\\*) die "a path that cannot be written to the record: ${rel}" ;; esac
        sum="$(sha256sum "${root}/${rel}")" || die "cannot read ${rel}"
        [ "${first}" -eq 1 ] || printf ','
        first=0
        printf '{"path":"%s","sha256":"%s"}' "${rel}" "${sum%% *}"
    done <"${work}/cdc-files.txt"
    printf ']}\n'
} >"${work}/kingres-cdc.json" # outside the tree, so that the list does not meet it
install -m 0644 "${work}/kingres-cdc.json" "${o}/share/packages/kingres-cdc.json"
find "${root}" -type d -exec chmod 0755 {} +
find "${d}" -type f -exec chmod 0644 {} +
if [ -n "${rootonly}" ]; then # the package root only, for build-cdc-rpm.sh (the RPM carries the same files)
    mkdir -p "${rootonly}"
    cp -a "${root}/." "${rootonly}/"
    exit 0
fi
# the Debian changelog (the RPM carries its own in the spec)
{
    printf "kingres-cdc (%s) stable; urgency=medium\n\n" "${full}"
    printf "  * KingresDB %s change data capture runner for PostgreSQL %s; see the CHANGELOG of\n" "${version}" "${pgmajor}"
    printf "    KingresDB for the changes of this release.\n\n"
    printf " -- Mohammad Rasoul Kazemi (RooyeKhat) <rooyekhat.media@gmail.com>  %s\n" "$(LC_ALL=C date -u -R -d "@${epoch}")"
} | gzip -9n >"${d}/changelog.Debian.gz"
chmod 0644 "${d}/changelog.Debian.gz"
ctl="${root}/DEBIAN"
mkdir -p "${ctl}"
install -m 0755 "${here}/postinst" "${here}/prerm" "${here}/postrm" "${ctl}/"
printf '/etc/kingres/cdc-runner.conf\n' >"${ctl}/conffiles"
( cd "${root}" && find . -path ./DEBIAN -prune -o -type f -print0 | sort -z | xargs -0 md5sum | sed 's# \./# #' ) >"${ctl}/md5sums"
size="$(du -sk --exclude=DEBIAN "${root}" | cut -f1)"
cat >"${ctl}/control" <<CTL
Package: kingres-cdc
Version: ${full}
Architecture: amd64
Maintainer: Mohammad Rasoul Kazemi (RooyeKhat) <rooyekhat.media@gmail.com>
Installed-Size: ${size}
Depends: kingres (= ${full}), libc6 (>= 2.17), adduser, init-system-helpers (>= 1.62)
Section: database
Priority: optional
Homepage: https://github.com/KingresDB/Kingres
Description: KingresDB change data capture from MySQL, MariaDB, SQL Server, Oracle and DB2
 The runner of phase 25: a Java program around Debezium that reads the change log
 of another database and hands it to kingresd. The package carries its own Java
 runtime (Eclipse Temurin ${CDC_JRE_VERSION}, unmodified) under /opt/kingres-cdc/jre and
 uses nothing of the distribution's Java. The JDBC drivers of Oracle, IBM Db2 and
 MySQL are not part of it; add them with kingres-cdc-driver.
 .
 It installs an inert socket unit; nothing runs until the feature is switched on.
CTL
find "${root}" -exec touch -h --date="@${epoch}" {} +
export SOURCE_DATE_EPOCH="${epoch}"
mkdir -p "${out}"
deb="${out}/kingres-cdc_${full}_amd64.deb"
rm -f "${deb}"
dpkg-deb --root-owner-group -Zxz -z6 --build "${root}" "${deb}"
printf 'built %s (%s bytes)\n' "${deb}" "$(stat -c %s "${deb}")"
if [ "${lint}" = 1 ]; then
    command -v lintian >/dev/null || die "lintian is not installed"
    lintian --info --display-info --fail-on error --tag-display-limit 0 "${deb}" | tee "${out}/lintian-cdc.txt"
fi
