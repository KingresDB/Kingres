#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/notary/packaging/rpm/build-rpm.sh
#
# Builds kingres-notary-<version>-<revision>.x86_64.rpm from a binary that notary/scripts/build-one.sh made, with the same
# files as the Debian package (deb/build-deb.sh).  It needs rpmbuild, so it runs inside a builder of the target (the
# containers of kingres/packaging/rpm); the checks of the recipe that need no rpmbuild are in
# kingres/packaging/test/test-notary-package.sh.
#
# Usage: build-rpm.sh --binary FILE --version V --epoch SECONDS --out DIR [--revision N]
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
pkgdir="$(cd "${here}/.." && pwd)"
wit="$(cd "${here}/../.." && pwd)"
tree="$(cd "${wit}/.." && pwd)"
binary="" version="" epoch="" out="" revision=1

die() { printf 'build-rpm.sh: error: %s\n' "$*" >&2; exit 1; }

while [ "$#" -gt 0 ]; do
    case "$1" in
        --binary)   binary="$2"; shift 2 ;;
        --version)  version="$2"; shift 2 ;;
        --epoch)    epoch="$2"; shift 2 ;;
        --out)      out="$2"; shift 2 ;;
        --revision) revision="$2"; shift 2 ;;
        *) die "unknown argument '$1' (see the header of this script)" ;;
    esac
done
[ -f "${binary}" ] || die "--binary FILE is required and must exist"
[ -n "${out}" ] || die "--out DIR is required"
case "${version}" in
    *[!0-9A-Za-z.+~-]*|[!0-9]*) die "the version '${version}' must start with a digit and hold only letters, digits and . + ~ -" ;;
esac
case "${epoch}" in ''|*[!0-9]*) die "--epoch is required (seconds since 1970)" ;; esac
case "${revision}" in ''|*[!0-9]*) die "--revision must be a number" ;; esac
command -v rpmbuild >/dev/null || die "rpmbuild is not on the PATH (run this in a builder of packaging/rpm)"
[ "$(head -c 4 "${binary}" | od -An -c | tr -d ' ')" = '177ELF' ] || die "${binary} is not an ELF file"
for line in LimitCORE=0 NoNewPrivileges=yes ProtectSystem=strict MemoryDenyWriteExecute=yes User=kingres-notary; do
    grep -qx "${line}" "${pkgdir}/kingres-notary.service" || die "kingres-notary.service has no line '${line}'"
done

mkdir -p "${out}"
work="$(mktemp -d "${out}/.kingres-notary-rpm.XXXXXX")"
case "${work}" in */.kingres-notary-rpm.*) ;; *) die "unexpected work directory ${work}" ;; esac
trap 'chmod -R u+w "${work}" 2>/dev/null || true; rm -rf "${work}"' EXIT
root="${work}/root"
install -D -m 0755 "${binary}" "${root}/usr/bin/kingres-notary"
install -D -m 0644 "${pkgdir}/kingres-notary.service" "${root}/usr/lib/systemd/system/kingres-notary.service"
doc="${root}/usr/share/doc/kingres-notary"
install -D -m 0644 "${wit}/README.md" "${doc}/README.md"
install -D -m 0644 "${tree}/LICENSE" "${doc}/AGPL-3.0.txt"
install -D -m 0644 "${wit}/DEPENDENCIES.md" "${doc}/DEPENDENCIES.md"
[ -f "${wit}/licenses/MODULES.txt" ] || die "notary/licenses is missing: run notary/scripts/gen-licenses.sh"
( cd "${wit}/licenses" && find . -type f ! -name "*_test.go" -print0 | sort -z | while IFS= read -r -d "" f; do install -D -m 0644 "$f" "${doc}/licenses/${f#./}"; done )
mkdir -p "${root}/usr/share/man/man8"
{
    printf '.TH KINGRES-NOTARY 8 "" "kingres-notary %s" "KingresDB"\n' "${version}"
    printf '%s\n' '.SH NAME' 'kingres-notary \- a validator of the KingresDB checkpoint notary'
    printf '%s\n' '.SH SYNOPSIS' '.B kingres-notary init \-home' '.I DIR' '.br' '.B kingres-notary start \-home' '.I DIR' '.B \-api' '.I ADDR' '.br' '.B kingres-notary version'
    printf '%s\n' '.SH DESCRIPTION' 'One validator of the BFT network that records the signed checkpoints of ledger logs in one order.' \
        'The validator signing state must never be restored from a backup (backup of the keys only: see the README).'
    printf '%s\n' '.SH FILES' '/var/lib/kingres-notary, /usr/share/doc/kingres-notary/README.md'
} | gzip -9n >"${root}/usr/share/man/man8/kingres-notary.8.gz"
find "${root}" -exec touch -h --date="@${epoch}" {} +

top="${work}/rpmbuild"
mkdir -p "${top}"
rpmbuild -bb --quiet --define "_topdir ${top}" \
    --define "notary_version ${version//-/\~}" --define "revision ${revision}" \
    --define "pkgroot ${root}" --define "source_date_epoch ${epoch}" \
    --define "_buildhost reproducible" --define "use_source_date_epoch_as_buildtime 1" --define "clamp_mtime_to_source_date_epoch 1" \
    "${here}/kingres-notary.spec"
find "${top}/RPMS" -name '*.rpm' -exec cp {} "${out}/" \;
ls "${out}"/kingres-notary-*.rpm
