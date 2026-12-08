#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/witness/packaging/deb/build-deb.sh
#
# Builds kingres-witness_<version>-<revision>_amd64.deb: the witness of the multi-node ledger as a package of its
# own (it is not part of the kingres package; a witness belongs to another organisation than the cluster it watches).
# No source is compiled here: the binary is the one that scripts/build-one.sh made (linux amd64), so a package and a
# release file of the same version and Go release carry the same bytes.
#
# Usage:
#   build-deb.sh --binary FILE --version V --epoch SECONDS [--out DIR] [--revision N] [--lint]
#
#   --binary FILE   the linux/amd64 kingres-witness (witness/scripts/build-one.sh linux amd64 V FILE)
#   --version V     the version of the program, the same text that went into build-one.sh
#   --epoch S       the time of the commit built (SOURCE_DATE_EPOCH); every file gets it, so the package is reproducible
#   --out DIR       where the .deb is written (default: the current directory)
#   --revision N    Debian revision (default 1)
#   --lint          run lintian on the result and fail on errors
#
# Layout of the package:
#   /usr/bin/kingres-witness
#   /usr/lib/systemd/system/kingres-witness.service      (from witness/packaging; not enabled by the package)
#   /etc/kingres-witness/witness.json                   (a conffile: the example, it does not start until edited)
#   /usr/share/doc/kingres-witness/...                  copyright, AGPL-3.0.txt, README.md, README.Debian, changelog
# Not shipped and never removed: /etc/kingres-witness/witness.key and /var/lib/kingres-witness (README.Debian).

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
pkgdir="$(cd "${here}/.." && pwd)"
wit="$(cd "${here}/../.." && pwd)"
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
for line in LimitCORE=0 NoNewPrivileges=yes ProtectSystem=strict MemoryDenyWriteExecute=yes User=kingres-witness; do
    grep -qx "${line}" "${pkgdir}/kingres-witness.service" || die "kingres-witness.service has no line '${line}'"
done
grep -q '^WantedBy=multi-user.target$' "${pkgdir}/kingres-witness.service" || die "kingres-witness.service has no [Install] section"

full_version="${version}-${revision}"
mkdir -p "${out}"
work="$(mktemp -d "${out}/.kingres-witness-deb.XXXXXX")"
case "${work}" in */.kingres-witness-deb.*) ;; *) die "unexpected work directory ${work}" ;; esac
trap 'chmod -R u+w "${work}" 2>/dev/null || true; rm -rf "${work}"' EXIT
root="${work}/root"
mkdir -p "${root}" "${out}"

install -D -m 0755 "${binary}" "${root}/usr/bin/kingres-witness"
install -D -m 0644 "${pkgdir}/kingres-witness.service" "${root}/usr/lib/systemd/system/kingres-witness.service"
# The example configuration is a conffile: an operator's edits survive an upgrade (dpkg asks).  The group may read it.
install -D -m 0640 "${pkgdir}/witness.example.json" "${root}/etc/kingres-witness/witness.json"
doc="${root}/usr/share/doc/kingres-witness"
install -D -m 0644 "${here}/copyright" "${doc}/copyright"
install -D -m 0644 "${here}/README.Debian" "${doc}/README.Debian"
install -D -m 0644 "${wit}/README.md" "${doc}/README.md"
install -D -m 0644 "${tree}/LICENSE" "${doc}/AGPL-3.0.txt"
install -D -m 0644 "${pkgdir}/witness.example.json" "${doc}/witness.example.json"
sed -e "s/@VERSION@/${version}/" -e "s/@REVISION@/${revision}/" "${here}/changelog" | gzip -9n >"${doc}/changelog.Debian.gz"
chmod 0644 "${doc}/changelog.Debian.gz"
install -D -m 0644 "${here}/lintian-overrides" "${root}/usr/share/lintian/overrides/kingres-witness"

# A short manual page, so that the command has one (the page says where the documents are).
mkdir -p "${root}/usr/share/man/man8"
{
    printf '.TH KINGRES-WITNESS 8 "" "kingres-witness %s" "KingresDB"\n' "${version}"
    printf '.SH NAME\nkingres-witness \\- a witness of the KingresDB ledger\n'
    printf '.SH SYNOPSIS\n.B kingres-witness run \\-config\n.I FILE\n.br\n.B kingres-witness keygen \\-name\n.I NAME\n.B \\-out\n.I KEYFILE\n.br\n.B kingres-witness version\n'
    printf '.SH DESCRIPTION\nCosigns a checkpoint of a ledger log only when it extends the one cosigned before.\n'
    printf 'The key file and the state directory must never be restored from a backup.\n'
    printf '.SH FILES\n/etc/kingres-witness/witness.json, /var/lib/kingres-witness, /usr/share/doc/kingres-witness/README.md\n'
} | gzip -9n >"${root}/usr/share/man/man8/kingres-witness.8.gz"
chmod 0644 "${root}/usr/share/man/man8/kingres-witness.8.gz"

find "${root}" -type d -exec chmod 0755 {} +

ctl="${root}/DEBIAN"
mkdir -p "${ctl}"
install -m 0755 "${here}/postinst" "${here}/prerm" "${here}/postrm" "${ctl}/"
printf '/etc/kingres-witness/witness.json\n' >"${ctl}/conffiles"
( cd "${root}" && find . -path ./DEBIAN -prune -o -type f -print0 | sort -z | xargs -0 md5sum | sed 's# \./# #' ) >"${ctl}/md5sums"
chmod 0644 "${ctl}/md5sums" "${ctl}/conffiles"

installed_size="$(du -sk --exclude=DEBIAN "${root}" | cut -f1)"
cat >"${ctl}/control" <<EOF
Package: kingres-witness
Version: ${full_version}
Architecture: amd64
Maintainer: Mohammad Rasoul Kazemi (RooyeKhat) <rooyekhat.media@gmail.com>
Installed-Size: ${installed_size}
Depends: adduser, init-system-helpers (>= 1.62)
Recommends: ca-certificates
Section: database
Priority: optional
Homepage: https://github.com/KingresDB/Kingres
Description: a witness of the KingresDB multi-node ledger
 kingres-witness follows the checkpoints of one or more KingresDB ledger logs and
 cosigns a new checkpoint only when it extends the last one it cosigned, so that a
 history that was rewritten or shown differently to different people is refused.
 It speaks the C2SP tlog-witness protocol and signs with the Ed25519 checkpoint
 cosignature of C2SP tlog-cosignature.
 .
 A witness protects an auditor only when it is run by an organisation that is not
 the operator of the cluster it watches.  The service is not enabled by the package:
 make the key and edit /etc/kingres-witness/witness.json first (README.Debian).
 The key file and the state must never be restored from a backup.
EOF
chmod 0644 "${ctl}/control"

find "${root}" -exec touch -h --date="@${epoch}" {} +
export SOURCE_DATE_EPOCH="${epoch}"
deb="${out}/kingres-witness_${full_version}_amd64.deb"
rm -f "${deb}"
dpkg-deb --root-owner-group -Zxz -z6 --build "${root}" "${deb}" >/dev/null
printf 'built %s (%s bytes)\n' "${deb}" "$(stat -c %s "${deb}")"

if [ "${lint}" -eq 1 ]; then
    command -v lintian >/dev/null || die "lintian is not installed"
    lintian --info --display-info --fail-on error --tag-display-limit 0 "${deb}" | tee "${out}/lintian-witness.txt" ||
        die "lintian reported errors (see ${out}/lintian-witness.txt)"
fi
