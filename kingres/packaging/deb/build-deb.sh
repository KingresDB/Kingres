#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/deb/build-deb.sh
#
# Build kingres_<version>+pg<major>-<revision>_amd64.deb, and the four packages kingres-plpython, kingres-plperl, kingres-jit and kingres-dev of the same
# version (phase 16, packages.manifest), from the tree that
# kingres/packaging/build/build.sh staged.  The PostgreSQL major is the one the
# build recorded (WORK/info/pg-major); it is part of the package version, so
# one package name serves both majors and dpkg never has two of them.
#
# Usage and options are below.  No source is compiled here: the
# package is the staged tree plus the files of this directory.
#
# Usage:
#   build-deb.sh [--work DIR] [--out DIR] [--revision N] [--target T] [--lint]
#
#   --work DIR     the work area of build.sh (default: $HOME/kingres-packaging)
#   --out DIR      where the .deb is written (default: WORK/deb)
#   --revision N   Debian revision (default 1)
#   --target T     a Debian target of deb/targets.txt (deb12, deb13; ADR 0076): the version gets the suffix of the target
#                  (1+deb12), the changelog the name of its release (bookworm), and the file is
#                  kingres_<version>+pg<major>-<revision>+deb12_amd64.deb.  Without it the package is the Ubuntu one
#                  (no suffix, "noble"); its name and content do not change.
#   --lint         run lintian on the result and fail on errors
#
# The result is reproducible for a given staged tree: file times are the
# commit time (SOURCE_DATE_EPOCH, taken from the staged files), owners are
# root, and the archive is xz-compressed with fixed options.
#
# Layout of the package (see packaging/README.md):
#   /opt/kingres/...                     the product (staged tree)
#   /usr/bin/kingres-psql, kingresd ...  symbolic links to /opt/kingres/bin
#   /usr/lib/systemd/system/kingres.service
#   /etc/kingres/kingresd.json, kingresd.env     (conffiles)
#   /etc/pam.d/kingres                   the PAM service of the pam method, denying everything (conffile)
#   /usr/share/doc/kingres/...           copyright, AGPL-3.0.txt (the licence text),
#                                        changelog, README.Debian, dependency lists
#   /var/lib/kingres                     created by the postinst, not shipped
#   /var/lib/kingres/secrets             the sealed store of the secrets (0700, kingres): made by the postinst, empty, never shipped

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
work="${HOME}/kingres-packaging"
out=""
revision=1
lint=0
target=""

while [ "$#" -gt 0 ]; do
    case "$1" in
        --work)     work="$2"; shift 2 ;;
        --out)      out="$2"; shift 2 ;;
        --revision) revision="$2"; shift 2 ;;
        --target)   target="$2"; shift 2 ;;
        --lint)     lint=1; shift ;;
        *) echo "build-deb.sh: unknown argument '$1' (see the header of this script)" >&2; exit 2 ;;
    esac
done
out="${out:-${work}/deb}"

die() { printf 'build-deb.sh: error: %s\n' "$*" >&2; exit 1; }

# The Debian target (ADR 0076): the suffix of the version and the name of the release come from deb/targets.txt, the one list of the targets.
dist_suffix=""
codename=noble
if [ -n "${target}" ]; then
    [ -f "${here}/targets.txt" ] || die "no ${here}/targets.txt"
    read -r _ dist_suffix codename _ <<<"$(awk -v t="${target}" '$1 == t {print; exit}' "${here}/targets.txt")"
    [ -n "${dist_suffix}" ] && [ -n "${codename}" ] || die "the target ${target} is not in ${here}/targets.txt"
    [ "${dist_suffix}" = "+${target}" ] || die "the suffix of ${target} in targets.txt is ${dist_suffix}, expected +${target}"
fi

stage="${work}/stage"
info="${work}/info"
if [ ! -d "${stage}" ] || [ ! -f "${info}/version" ]; then die "no staged tree in ${work}; run build/build.sh first"; fi
version="$(cat "${info}/version")"
pg_version="$(cat "${info}/pg-version")"
pg_major="$(cat "${info}/pg-major")"
prefix="$(cat "${info}/prefix")"
[ "${prefix}" = /opt/kingres ] || die "the package layout needs the prefix /opt/kingres, not ${prefix}"
deb_version="${version}+pg${pg_major}"
full_version="${deb_version}-${revision}${dist_suffix}"
shlibs="$(cat "${info}/shlibs.depends")"
case "${shlibs}" in "#"*|"") die "${info}/shlibs.depends is not a Debian dependency list (the work area was built with KINGRES_SKIP_SHLIBDEPS for the RPM); run build/build.sh again without it" ;; esac
bi_platform="$(sed -n 's/^platform: //p' "${stage}${prefix}/share/BUILD-INFO" | head -1)"
if [ -n "${target}" ] && [ "${bi_platform}" != "${target}" ]; then die "BUILD-INFO says the platform is ${bi_platform:-nothing}, the target is ${target}: build.sh must run with KINGRES_PLATFORM=${target}"; fi
epoch="$(sed -n 's/^SOURCE_DATE_EPOCH: //p' "${stage}${prefix}/share/BUILD-INFO")"
[ -n "${epoch}" ] || die "no SOURCE_DATE_EPOCH in the build info"

root="${work}/deb-root"
rm -rf "${root}"
mkdir -p "${root}" "${out}"

# ---- the product ------------------------------------------------------------
mkdir -p "${root}/opt"
cp -a "${stage}${prefix}" "${root}${prefix}"

# ---- command-line names -----------------------------------------------------
# The clients keep their upstream names inside /opt/kingres/bin and get a
# "kingres-" prefix on the PATH, because /usr/bin/psql, pg_dump and the others
# belong to the distribution's postgresql-client packages (and to any other
# PostgreSQL on the machine).  A prefix cannot collide with those, needs no
# update-alternatives, and makes it plain which server a tool talks to.
mkdir -p "${root}/usr/bin"
for c in psql pg_dump pg_dumpall pg_restore pg_basebackup pg_isready pg_config; do
    [ -x "${root}${prefix}/bin/${c}" ] || die "missing client program ${c}"
    ln -s "${prefix}/bin/${c}" "${root}/usr/bin/kingres-${c}"
done
ln -s "${prefix}/bin/kingresd" "${root}/usr/bin/kingresd"
[ -x "${root}${prefix}/bin/kingres-cli" ] || die "kingres-cli is missing from the staged tree"
ln -s "${prefix}/bin/kingres-cli" "${root}/usr/bin/kingres-cli"
if [ -x "${root}${prefix}/bin/kingres-verify" ]; then
    ln -s "${prefix}/bin/kingres-verify" "${root}/usr/bin/kingres-verify"
fi

# ---- service, configuration, documentation ----------------------------------
# The unit must switch core dumps off: the daemon can hold the ledger signing key in memory
# (ledger-phase7.md, 3.2.2).  A unit that lost the line does not build.
grep -qx "LimitCORE=0" "${here}/kingres.service" || die "kingres.service has no LimitCORE=0 line"

install -D -m 0644 "${here}/kingres.service" "${root}/usr/lib/systemd/system/kingres.service"
install -D -m 0644 "${here}/kingres-wal.conf" "${root}/usr/lib/tmpfiles.d/kingres-wal.conf"
# The upgrade helper (phase 19): the root-owned program that installs a signed set of packages for the console upgrade, and its two units.  The units are the ones
# of the RPM too.  No link in /usr/bin: the helper is started by its socket unit, and root runs its local commands by the full path.  A package without it would
# leave "kingres-cli upgrade start" with nothing to install with, so a staged tree that has none is an error.
[ -x "${root}${prefix}/bin/kingres-upgrade-helper" ] || die "kingres-upgrade-helper is missing from the staged tree (kingres/verifier must build it)"
[ "$("${root}${prefix}/bin/kingres-upgrade-helper" version | awk '{print $NF}')" = "(dpkg)" ] || die "the staged kingres-upgrade-helper is not the build for dpkg (build.sh must run without KINGRES_SKIP_SHLIBDEPS and KINGRES_PACKAGE_MANAGER)"
grep -q "^ExecStart=/opt/kingres/bin/kingres-upgrade-helper serve$" "${here}/kingres-upgrade@.service" || die "kingres-upgrade@.service does not start the helper from /opt/kingres/bin"
grep -qx "SocketGroup=kingres" "${here}/kingres-upgrade.socket" && grep -qx "SocketMode=0660" "${here}/kingres-upgrade.socket" || die "kingres-upgrade.socket is not root:kingres 0660"
install -D -m 0644 "${here}/kingres-upgrade.socket" "${root}/usr/lib/systemd/system/kingres-upgrade.socket"
install -D -m 0644 "${here}/kingres-upgrade@.service" "${root}/usr/lib/systemd/system/kingres-upgrade@.service"
install -D -m 0644 "${here}/kingresd.json" "${root}/etc/kingres/kingresd.json"
install -D -m 0600 "${here}/kingresd.env" "${root}/etc/kingres/kingresd.env"
install -D -m 0644 "${here}/kingres.pam" "${root}/etc/pam.d/kingres"
doc="${root}/usr/share/doc/kingres"
install -D -m 0644 "${here}/copyright" "${doc}/copyright"
install -D -m 0644 "${here}/README.Debian" "${doc}/README.Debian"
sed -e "s/@DEB_VERSION@/${deb_version}/" -e "s/@REVISION@/${revision}${dist_suffix}/" -e "s/@CODENAME@/${codename}/" \
    -e "s/@PG_MAJOR@/${pg_major}/" -e "s/@PG_VERSION@/${pg_version}/" "${here}/changelog" |
    gzip -9n >"${doc}/changelog.Debian.gz"
chmod 0644 "${doc}/changelog.Debian.gz"
install -D -m 0644 "${here}/lintian-overrides" "${root}/usr/share/lintian/overrides/kingres"
# The licence text of KingresDB's own code and the third-party dependency lists,
# which build.sh took from the sources it built.
for f in AGPL-3.0.txt DEPENDENCIES.control-plane.md DEPENDENCIES.web.md; do
    [ -f "${info}/doc/${f}" ] || die "${info}/doc/${f} is missing; run build/build.sh again"
    install -D -m 0644 "${info}/doc/${f}" "${doc}/${f}"
done
# BUILD-INFO also lives with the documentation.
ln -s "${prefix}/share/BUILD-INFO" "${doc}/BUILD-INFO"
# The bundled third-party extensions: the licence notice and the licence text of each, its SBOM and the ABI digests it was built against (build.sh took them
# from the recipes, kingres/extensions).  The package check of the extensions needs them to be there when the tree has extensions.
if [ -d "${stage}${prefix}/extensions" ]; then
    [ -d "${info}/doc/extensions" ] || die "the staged tree has extensions and ${info}/doc/extensions is missing; run build/build.sh again"
    for d in "${info}/doc/extensions"/*/; do
        for f in NOTICE sbom.cdx.json abi.txt; do
            [ -f "${d}${f}" ] || die "${d}${f} is missing; run build/build.sh again"
        done
        for f in "${d}"*; do
            install -D -m 0644 "${f}" "${doc}/extensions/$(basename "${d}")/$(basename "${f}")"
        done
    done
fi

# ---- manual pages ------------------------------------------------------------
# One short page per command on the PATH (build/man-pages.sh, shared with the RPM).
# shellcheck source=../build/man-pages.sh
. "${here}/../build/man-pages.sh"
write_man_pages "${root}" "${version}" "${pg_major}" "${prefix}" /usr/share/doc/kingres/README.Debian

# ---- permissions -------------------------------------------------------------
# The staged files come from a build user; the package owns everything as root
# and nothing is writable by group or others.
find "${root}" -type d -exec chmod 0755 {} +
find "${root}${prefix}" -type f -perm -u+x -exec chmod 0755 {} +
find "${root}${prefix}" -type f ! -perm -u+x -exec chmod 0644 {} +
find "${root}${prefix}/lib" -type f -name '*.so*' -exec chmod 0644 {} +
chmod 0600 "${root}/etc/kingres/kingresd.env"

# ---- control files -----------------------------------------------------------
ctl="${root}/DEBIAN"
mkdir -p "${ctl}"
install -m 0755 "${here}/postinst" "${here}/prerm" "${here}/postrm" "${ctl}/"
# The preinst knows the major of this package (it refuses the other one).
sed "s/^PG_MAJOR=@PG_MAJOR@$/PG_MAJOR=${pg_major}/" "${here}/preinst" >"${ctl}/preinst"
chmod 0755 "${ctl}/preinst"
grep -q "^PG_MAJOR=${pg_major}$" "${ctl}/preinst" || die "the major was not put into the preinst"
printf '/etc/kingres/kingresd.json\n/etc/kingres/kingresd.env\n/etc/pam.d/kingres\n' >"${ctl}/conffiles"

# Debian policy wants md5sums of every regular file outside DEBIAN.
( cd "${root}" && find . -path ./DEBIAN -prune -o -type f -print0 | sort -z |
    xargs -0 md5sum | sed 's# \./# #' ) >"${ctl}/md5sums"
chmod 0644 "${ctl}/md5sums" "${ctl}/conffiles"

installed_size="$(du -sk --exclude=DEBIAN "${root}" | cut -f1)"
cat >"${ctl}/control" <<EOF
Package: kingres
Version: ${full_version}
Architecture: amd64
Maintainer: Mohammad Rasoul Kazemi (RooyeKhat) <rooyekhat.media@gmail.com>
Installed-Size: ${installed_size}
Depends: ${shlibs}, adduser, init-system-helpers (>= 1.62), tzdata
Recommends: ca-certificates, locales
Breaks: kingres-plpython (<< ${full_version}), kingres-plpython (>> ${full_version}), kingres-plperl (<< ${full_version}), kingres-plperl (>> ${full_version}),
 kingres-jit (<< ${full_version}), kingres-jit (>> ${full_version}), kingres-dev (<< ${full_version}), kingres-dev (>> ${full_version}),
 kingres-cdc (<< ${full_version}), kingres-cdc (>> ${full_version})
Section: database
Priority: optional
Homepage: https://github.com/KingresDB/Kingres
Description: KingresDB, a PostgreSQL-based distributed database with a management panel
 KingresDB is a PostgreSQL ${pg_major} (${pg_version}) based database server with the
 kingres_columnar, kingres_ledger, kingres_shard, kingres_sketch and
 kingres_timepart extensions, and kingresd, the control plane that serves the
 web management panel and the REST API on every node.
 .
 One package serves each supported PostgreSQL major: the major is in the
 version (+pg18, +pg19), only one of them can be installed, and the package
 refuses to replace one by the other.
 .
 The package installs one self-contained tree in /opt/kingres, so it does not
 interfere with the distribution's PostgreSQL packages, and one systemd
 service, kingres.service.  After installation the node is uninitialized and
 the panel shows the first-run wizard.  Client programs are available on the
 PATH as kingres-psql, kingres-pg_dump and so on.
EOF
chmod 0644 "${ctl}/control"

# ---- timestamps and archive --------------------------------------------------
find "${root}" -exec touch -h --date="@${epoch}" {} +
export SOURCE_DATE_EPOCH="${epoch}"
deb="${out}/kingres_${full_version}_amd64.deb"
rm -f "${deb}"
dpkg-deb --root-owner-group -Zxz -z6 --build "${root}" "${deb}"
printf 'built %s (%s bytes)\n' "${deb}" "$(stat -c %s "${deb}")"

# ---- the optional packages and kingres-dev (phase 16, design 3.1 to 3.3) --------------------------------------------------------------------------------
# The files of plpython, plperl, jit and dev are in WORK/stage-<name> (build.sh moved them out of the main package by packages.manifest). Each package depends on
# the main package at the EXACT version, so that a module and the server it loads into are one build, and the main package Breaks them in both directions (a
# file of another version of the main package never stays configured next to an installed optional package: apt would otherwise remove it without a word). They
# have no maintainer scripts: PostgreSQL loads a module on first use, so installing, upgrading or removing one never restarts the service. A package owns only
# files that the main package does not own.
make_optional() { # make_optional NAME SUMMARY DESCRIPTION [EXTRA-DEPENDS] [EXTRA-RECOMMENDS]
    local name="$1" summary="$2" description="$3" extra_depends="${4:-}" extra_recommends="${5:-}"
    local tree="${work}/stage-${name}" proot="${work}/deb-root-${name}" pshl="" pdeps pdoc psize pdeb
    [ -d "${tree}${prefix}" ] || die "no staged tree ${tree}${prefix} of the package ${name}; run build/build.sh again"
    if [ "${name}" != dev ]; then
        pshl="$(cat "${info}/shlibs.${name}.depends" 2>/dev/null || true)"
        case "${pshl}" in "#"*|"") die "${info}/shlibs.${name}.depends is not a Debian dependency list; run build/build.sh again without KINGRES_SKIP_SHLIBDEPS" ;; esac
    fi
    rm -rf "${proot}"
    mkdir -p "${proot}/opt"
    cp -a "${tree}${prefix}" "${proot}${prefix}"
    pdoc="${proot}/usr/share/doc/kingres-${name}"
    install -D -m 0644 "${here}/copyright" "${pdoc}/copyright"
    sed -e "s/@DEB_VERSION@/${deb_version}/" -e "s/@REVISION@/${revision}${dist_suffix}/" -e "s/@CODENAME@/${codename}/" \
        -e "s/@PG_MAJOR@/${pg_major}/" -e "s/@PG_VERSION@/${pg_version}/" "${here}/changelog" | gzip -9n >"${pdoc}/changelog.Debian.gz"
    chmod 0644 "${pdoc}/changelog.Debian.gz"
    install -D -m 0644 "${info}/doc/AGPL-3.0.txt" "${pdoc}/AGPL-3.0.txt"
    find "${proot}" -type d -exec chmod 0755 {} +
    find "${proot}${prefix}" -type f -perm -u+x -exec chmod 0755 {} +
    find "${proot}${prefix}" -type f ! -perm -u+x -exec chmod 0644 {} +
    find "${proot}${prefix}/lib" -type f -name '*.so*' -exec chmod 0644 {} + 2>/dev/null || true
    mkdir -p "${proot}/DEBIAN"
    ( cd "${proot}" && find . -path ./DEBIAN -prune -o -type f -print0 | sort -z | xargs -0 md5sum | sed 's# \./# #' ) >"${proot}/DEBIAN/md5sums"
    chmod 0644 "${proot}/DEBIAN/md5sums"
    pdeps="kingres (= ${full_version})"
    [ -z "${pshl}" ] || pdeps="${pdeps}, ${pshl}"
    [ -z "${extra_depends}" ] || pdeps="${pdeps}, ${extra_depends}"
    psize="$(du -sk --exclude=DEBIAN "${proot}" | cut -f1)"
    {
        echo "Package: kingres-${name}"
        echo "Version: ${full_version}"
        echo "Architecture: amd64"
        echo "Maintainer: Mohammad Rasoul Kazemi (RooyeKhat) <rooyekhat.media@gmail.com>"
        echo "Installed-Size: ${psize}"
        echo "Depends: ${pdeps}"
        [ -z "${extra_recommends}" ] || echo "Recommends: ${extra_recommends}"
        echo "Section: database"
        echo "Priority: optional"
        echo "Homepage: https://github.com/KingresDB/Kingres"
        echo "Description: ${summary}"
        printf '%s\n' "${description}" | sed 's/^/ /'
    } >"${proot}/DEBIAN/control"
    chmod 0644 "${proot}/DEBIAN/control"
    find "${proot}" -exec touch -h --date="@${epoch}" {} +
    pdeb="${out}/kingres-${name}_${full_version}_amd64.deb"
    rm -f "${pdeb}"
    dpkg-deb --root-owner-group -Zxz -z6 --build "${proot}" "${pdeb}"
    printf 'built %s (%s bytes)\n' "${pdeb}" "$(stat -c %s "${pdeb}")"
    optional_debs+=("${pdeb}")
}
optional_debs=()
make_optional plpython "PL/Python (plpython3u) for KingresDB, an untrusted procedural language" \
"The PL/Python language module of KingresDB ${deb_version} and the transform modules built
with it. The language is untrusted: only a superuser creates a function in it, and
the code runs with the rights of the server's service user. KingresDB lets only
kingres_admin switch it on, with a confirmation and a reason that are audited.
.
Install it on every server of a cluster that uses it, with the same version as the
kingres package, and drop the extension in the databases before you remove it. The
package needs no restart of the service."
make_optional plperl "PL/Perl (plperl and plperlu) for KingresDB, procedural languages" \
"The PL/Perl language modules of KingresDB ${deb_version} (the trusted plperl and the
untrusted plperlu) and the transform modules built with them. plperlu is untrusted:
only a superuser creates a function in it, and the code runs with the rights of the
server's service user. KingresDB lets only kingres_admin switch either language on,
with a confirmation and a reason that are audited.
.
Install it on every server of a cluster that uses it, with the same version as the
kingres package, and drop the extension in the databases before you remove it. The
package needs no restart of the service." "perl"
make_optional jit "JIT compilation (LLVM) for KingresDB" \
"The LLVM JIT provider of KingresDB ${deb_version} (llvmjit.so and its types file; the meson
build of PostgreSQL makes no bitcode, so server functions are not inlined). With this package
a server can compile expressions and tuple deforming of long, expensive queries
when jit is on; KingresDB sets jit off in its managed configuration, and an
administrator switches it on. Without the package the setting has no effect.
.
The package needs no restart of the service; it depends on the LLVM library of the
build, which the package manager installs."
make_optional dev "Headers and the build kit (PGXS) for KingresDB extensions" \
"The server and libpq headers, the pkg-config files, the PGXS kit (Makefile.global,
pgxs.mk and the makefile fragments), libpq.so and the static libraries of libpgcommon
and libpgport of KingresDB ${deb_version}, so that an extension that is not part of
KingresDB can be built against it:
.
    make PG_CONFIG=/opt/kingres/bin/pg_config with_llvm=no
.
It needs a compiler and make (build-essential); it does not install them. Every
extension that you build must pass with_llvm=no unless the kingres-jit package and
clang of the same LLVM version are installed." "" "build-essential"

if [ "${lint}" -eq 1 ]; then
    command -v lintian >/dev/null || die "lintian is not installed"
    # --fail-on error: exit non-zero only for errors; warnings are listed.
    lintian --info --display-info --fail-on error --tag-display-limit 0 "${deb}" "${optional_debs[@]}" |
        tee "${out}/lintian.txt" || die "lintian reported errors (see ${out}/lintian.txt)"
fi
