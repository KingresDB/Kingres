#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/notary/packaging/deb/build-deb.sh
#
# Builds kingres-notary_<version>-<revision>_amd64.deb: a validator of the checkpoint notary of the multi-node ledger as a package of
# its own (it is not part of the kingres package; a validator belongs to a member organisation, choice I-6 of the design).
# No source is compiled here: the binary is the one that scripts/build-one.sh made (linux amd64), so a package and a
# release file of the same version and Go release carry the same bytes.
#
# Usage:
#   build-deb.sh --binary FILE --version V --epoch SECONDS [--out DIR] [--revision N] [--lint]
#
#   --binary FILE   the linux/amd64 kingres-notary (notary/scripts/build-one.sh linux amd64 V FILE)
#   --version V     the version of the program, the same text that went into build-one.sh
#   --epoch S       the time of the commit built (SOURCE_DATE_EPOCH); every file gets it, so the package is reproducible
#   --out DIR       where the .deb is written (default: the current directory)
#   --revision N    Debian revision (default 1)
#   --lint          run lintian on the result and fail on errors
#
# Layout of the package:
#   /usr/bin/kingres-notary
#   /usr/lib/systemd/system/kingres-notary.service      (from notary/packaging; not enabled by the package)
#   /usr/share/doc/kingres-notary/...                  copyright, AGPL-3.0.txt, README.md, README.Debian, changelog
# Not shipped and never removed: /var/lib/kingres-notary, the home of the validator with its keys and its signing state (README.Debian).
#   /usr/share/doc/kingres-notary/licenses   the licence texts of the third-party modules linked into the program (notary/licenses)

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
pkgdir="$(cd "${here}/.." && pwd)"
wit="$(cd "${here}/../.." && pwd)"
nt="${wit}"
tree="$(cd "${wit}/.." && pwd)"
binary="" version="" epoch="" out="$(pwd)" revision=1 lint=0

die() { printf 'build-deb.sh: error: %s\n' "$*" >&2; exit 1; }

while [ "$#" -gt 0 ]; do
    case "$1" in
        --binary)   binary="$2"; shift 2 ;;
        --version)  version="$2"; shift 2 ;;
        --epoch)    epoch="$2"; shift 2 ;;
        --out)      out="$2"; shift 2 ;;
        --revision) revision="$2"; shift 2 ;;
        --lint)     lint=1; shift ;;
        *) die "unknown argument '$1' (see the header of this script)" ;;
    esac
done
[ -f "${binary}" ] || die "--binary FILE is required and must exist"
[ -n "${version}" ] || die "--version is required"
case "${version}" in
    *[!0-9A-Za-z.+~-]*|[!0-9]*) die "the version '${version}' must start with a digit and hold only letters, digits and . + ~ -" ;;
esac
case "${epoch}" in
    ''|*[!0-9]*) die "--epoch is required (seconds since 1970)" ;;
esac
case "${revision}" in ''|*[!0-9]*) die "--revision must be a number" ;; esac
command -v dpkg-deb >/dev/null || die "dpkg-deb is not on the PATH"
# The package carries one program; it must be the static linux binary and say its version.
[ "$(head -c 4 "${binary}" | od -An -c | tr -d ' ')" = '177ELF' ] || die "${binary} is not an ELF file"

# The unit must switch core dumps off (the key is in memory) and keep the hardening that the package relies on.
for line in LimitCORE=0 NoNewPrivileges=yes ProtectSystem=strict MemoryDenyWriteExecute=yes User=kingres-notary; do
    grep -qx "${line}" "${pkgdir}/kingres-notary.service" || die "kingres-notary.service has no line '${line}'"
done
grep -q '^WantedBy=multi-user.target$' "${pkgdir}/kingres-notary.service" || die "kingres-notary.service has no [Install] section"

full_version="${version}-${revision}"
mkdir -p "${out}"
work="$(mktemp -d "${out}/.kingres-notary-deb.XXXXXX")"
case "${work}" in */.kingres-notary-deb.*) ;; *) die "unexpected work directory ${work}" ;; esac
trap 'chmod -R u+w "${work}" 2>/dev/null || true; rm -rf "${work}"' EXIT
root="${work}/root"
mkdir -p "${root}" "${out}"

install -D -m 0755 "${binary}" "${root}/usr/bin/kingres-notary"
install -D -m 0644 "${pkgdir}/kingres-notary.service" "${root}/usr/lib/systemd/system/kingres-notary.service"
doc="${root}/usr/share/doc/kingres-notary"
install -D -m 0644 "${here}/copyright" "${doc}/copyright"
install -D -m 0644 "${here}/README.Debian" "${doc}/README.Debian"
install -D -m 0644 "${wit}/README.md" "${doc}/README.md"
install -D -m 0644 "${tree}/LICENSE" "${doc}/AGPL-3.0.txt"
install -D -m 0644 "${nt}/DEPENDENCIES.md" "${doc}/DEPENDENCIES.md"
# the licence texts of every linked third-party module (two are MPL-2.0: the texts ship with the binary)
[ -f "${nt}/licenses/MODULES.txt" ] || die "notary/licenses is missing: run notary/scripts/gen-licenses.sh"
( cd "${nt}/licenses" && find . -type f ! -name "*_test.go" -print0 | sort -z | while IFS= read -r -d "" f; do install -D -m 0644 "$f" "${doc}/licenses/${f#./}"; done )
sed -e "s/@VERSION@/${version}/" -e "s/@REVISION@/${revision}/" "${here}/changelog" | gzip -9n >"${doc}/changelog.Debian.gz"
chmod 0644 "${doc}/changelog.Debian.gz"
install -D -m 0644 "${here}/lintian-overrides" "${root}/usr/share/lintian/overrides/kingres-notary"

# A short manual page, so that the command has one (the page says where the documents are).
mkdir -p "${root}/usr/share/man/man8"
{
    printf '.TH KINGRES-NOTARY 8 "" "kingres-notary %s" "KingresDB"\n' "${version}"
    printf '%s\n' '.SH NAME' 'kingres-notary \- a validator of the KingresDB checkpoint notary'
    printf '%s\n' '.SH SYNOPSIS' '.B kingres-notary init \-home' '.I DIR' '.br' '.B kingres-notary start \-home' '.I DIR' '.B \-api' '.I ADDR' '.br' '.B kingres-notary version'
    printf '%s\n' '.SH DESCRIPTION' 'One validator of the BFT network that records the signed checkpoints of ledger logs in one order.' \
        'The validator signing state must never be restored from a backup (backup of the keys only: see the README).'
    printf '%s\n' '.SH FILES' '/var/lib/kingres-notary, /usr/share/doc/kingres-notary/README.md'
} | gzip -9n >"${root}/usr/share/man/man8/kingres-notary.8.gz"
chmod 0644 "${root}/usr/share/man/man8/kingres-notary.8.gz"

find "${root}" -type d -exec chmod 0755 {} +

ctl="${root}/DEBIAN"
mkdir -p "${ctl}"
install -m 0755 "${here}/postinst" "${here}/prerm" "${here}/postrm" "${ctl}/"
( cd "${root}" && find . -path ./DEBIAN -prune -o -type f -print0 | sort -z | xargs -0 md5sum | sed 's# \./# #' ) >"${ctl}/md5sums"
chmod 0644 "${ctl}/md5sums"

installed_size="$(du -sk --exclude=DEBIAN "${root}" | cut -f1)"
cat >"${ctl}/control" <<EOF
Package: kingres-notary
Version: ${full_version}
Architecture: amd64
Maintainer: Mohammad Rasoul Kazemi (RooyeKhat) <rooyekhat.media@gmail.com>
Installed-Size: ${installed_size}
Depends: adduser, init-system-helpers (>= 1.62)
Recommends: ca-certificates
Section: database
Priority: optional
Homepage: https://github.com/KingresDB/Kingres
Description: a validator of the KingresDB checkpoint notary
 kingres-notary is one validator of a CometBFT network that records the signed
 checkpoints of KingresDB ledger logs in one order. It verifies each checkpoint and
 its consistency proof, refuses a rollback or a fork, and keeps two conflicting
 checkpoints of one size as evidence. It executes no SQL and holds no member data.
 .
 Validators run by one party are one trust domain with that party: the network shows
 that the mechanism works, not that the operator is constrained. The service is not
 enabled by the package: make the home directory with kingres-notary init first
 (README.Debian). The validator signing state must never be restored from a backup.
EOF
chmod 0644 "${ctl}/control"

find "${root}" -exec touch -h --date="@${epoch}" {} +
export SOURCE_DATE_EPOCH="${epoch}"
deb="${out}/kingres-notary_${full_version}_amd64.deb"
rm -f "${deb}"
dpkg-deb --root-owner-group -Zxz -z6 --build "${root}" "${deb}" >/dev/null
printf 'built %s (%s bytes)\n' "${deb}" "$(stat -c %s "${deb}")"

if [ "${lint}" -eq 1 ]; then
    command -v lintian >/dev/null || die "lintian is not installed"
    lintian --info --display-info --fail-on error --tag-display-limit 0 "${deb}" | tee "${out}/lintian-notary.txt" ||
        die "lintian reported errors (see ${out}/lintian-notary.txt)"
fi
