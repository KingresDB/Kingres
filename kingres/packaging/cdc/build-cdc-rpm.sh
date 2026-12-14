#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/cdc/build-cdc-rpm.sh
#
# Builds kingres-pg<major>-cdc-<version>-<revision><dist>.x86_64.rpm for one target of packaging/rpm/targets.txt, in a
# container of that target's base image (pinned by digest there).  The package root is the same as the Debian package's
# (build-cdc-deb.sh --root-only makes it), so the two packages carry the same files.
#
# Usage: build-cdc-rpm.sh --target el9|el10|fc44|fc45 --runner DIR --jre-archive FILE --version V --pg-major N [--revision N]
#                         [--epoch SECONDS] --out DIR
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo="$(cd "${here}/../.." && pwd)"
target="" runner="" jre="" version="" pgmajor="" revision=1 epoch="" out=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        --target) target="$2"; shift 2 ;;
        --runner) runner="$2"; shift 2 ;;
        --jre-archive) jre="$2"; shift 2 ;;
        --version) version="$2"; shift 2 ;;
        --pg-major) pgmajor="$2"; shift 2 ;;
        --revision) revision="$2"; shift 2 ;;
        --epoch) epoch="$2"; shift 2 ;;
        --out) out="$2"; shift 2 ;;
        *) echo "build-cdc-rpm.sh: unknown argument $1" >&2; exit 2 ;;
    esac
done
die() { printf 'build-cdc-rpm.sh: error: %s\n' "$*" >&2; exit 1; }
[ -n "${target}" ] && [ -n "${runner}" ] && [ -n "${jre}" ] && [ -n "${version}" ] && [ -n "${pgmajor}" ] && [ -n "${out}" ] || die "--target, --runner, --jre-archive, --version, --pg-major and --out are required"
[ -n "${epoch}" ] || epoch="$(git -C "${repo}" log -1 --format=%ct 2>/dev/null || date +%s)"
read -r _ dist base_image _ <<<"$(awk -v t="${target}" '$1 == t {print; exit}' "${repo}/packaging/rpm/targets.txt")"
[ -n "${dist:-}" ] && [ -n "${base_image:-}" ] || die "target ${target} is not in packaging/rpm/targets.txt"
case "${base_image}" in *@sha256:*) ;; *) die "the base image of ${target} is not pinned by digest" ;; esac
work="$(mktemp -d "${out%/}.rpmwork.XXXXXX")"
trap 'rm -rf "${work}"' EXIT
# the package root, made by the Debian build script (stops after the root is made)
"${here}/build-cdc-deb.sh" --runner "${runner}" --jre-archive "${jre}" --version "${version}" --pg-major "${pgmajor}" --revision "${revision}" --epoch "${epoch}" --root-only "${work}/root" >/dev/null
rm -rf "${work}/root/DEBIAN" "${work}/root/usr/share/lintian"
mkdir -p "${out}"
rpm_version="${version//-/\~}"
cp "${here}/kingres-cdc.spec" "${work}/kingres-cdc.spec"
# the container runs as root: whatever it leaves in the work and output folders is given back to the caller, also when
# rpmbuild fails, so the clean-up of the work folder and the next run can remove it
docker run --rm -e "HOST_IDS=$(id -u):$(id -g)" -v "${work}:/w:rw" -v "${out}:/out:rw" "${base_image}" bash -euc '
  trap "chown -R \"\$HOST_IDS\" /w /out" EXIT
  dnf -y -q install rpm-build systemd-rpm-macros >/dev/null
  cd /w
  rpmbuild -bb --define "_topdir /w/top" --define "kingres_version '"${rpm_version}"'" --define "pg_major '"${pgmajor}"'" \
    --define "revision '"${revision}"'" --define "pkgroot /w/root" --define "source_date_epoch '"${epoch}"'" --define "dist '"${dist}"'" \
    --buildroot /w/top/BR kingres-cdc.spec
  cp /w/top/RPMS/x86_64/*.rpm /out/
'
ls -l "${out}"/kingres-pg${pgmajor}-cdc-*.rpm
