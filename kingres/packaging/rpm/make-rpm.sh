#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/rpm/make-rpm.sh
#
# Build kingres-pg<major>-<version>-<revision><dist>.x86_64.rpm from the tree that
# kingres/packaging/build/build.sh staged (the RPM twin of deb/build-deb.sh).  It runs on
# the RHEL family or Fedora, in a container of the target (the Dockerfile of this directory is the builder; the dist tag comes from it), and needs rpm-build,
# and rpmlint for --lint.  No source is compiled here: the package is the staged tree plus
# the files of this directory and of deb/ (unit, settings, copyright), assembled into a
# package root in the same layout as the Debian package, and described by kingres.spec.
#
# Usage:
#   make-rpm.sh [--work DIR] [--out DIR] [--revision N] [--lint]
#
#   --work DIR     the work area of build.sh (default: $HOME/kingres-packaging); build.sh must
#                  have run with KINGRES_SKIP_SHLIBDEPS=1 where dpkg is not there
#   --out DIR      where the .rpm is written (default: WORK/rpm)
#   --revision N   the RPM release number (default 1)
#   --lint         run rpmlint (rpmlintrc of this directory) and fail on errors
#
# The result is reproducible for a given staged tree: file times and the build time are the
# commit time (SOURCE_DATE_EPOCH, from BUILD-INFO), owners are root, the build host is a
# fixed name, and the payload is xz-compressed with fixed options.
#
# Layout (the Debian package's; see packaging/README.md and rpm/README.md):
#   /opt/kingres/...                     the product (staged tree)
#   /usr/bin/kingres-psql, kingresd ...  symbolic links to /opt/kingres/bin
#   /usr/lib/systemd/system/kingres.service
#   /etc/kingres/kingresd.json, kingresd.env     (config, noreplace)
#   /etc/pam.d/kingres                   the PAM service of the pam method, denying everything (config, noreplace)
#   /usr/share/doc/kingres/...           copyright, AGPL-3.0.txt, README.rpm, dependency lists
#   /var/lib/kingres                     owned by the package, empty

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
deb="${here}/../deb"
work="${HOME}/kingres-packaging"
out=""
revision=1
lint=0

while [ "$#" -gt 0 ]; do
    case "$1" in
        --work)     work="$2"; shift 2 ;;
        --out)      out="$2"; shift 2 ;;
        --revision) revision="$2"; shift 2 ;;
        --lint)     lint=1; shift ;;
        *) echo "make-rpm.sh: unknown argument '$1' (see the header of this script)" >&2; exit 2 ;;
    esac
done
out="${out:-${work}/rpm}"
case "${revision}" in ''|*[!0-9]*) echo "make-rpm.sh: --revision must be a number" >&2; exit 2 ;; esac

die() { printf 'make-rpm.sh: error: %s\n' "$*" >&2; exit 1; }
command -v rpmbuild >/dev/null || die "rpmbuild is not installed (dnf install rpm-build)"

stage="${work}/stage"
info="${work}/info"
if [ ! -d "${stage}" ] || [ ! -f "${info}/version" ]; then die "no staged tree in ${work}; run build/build.sh first"; fi
version="$(cat "${info}/version")"
pg_version="$(cat "${info}/pg-version")"
pg_major="$(cat "${info}/pg-major")"
prefix="$(cat "${info}/prefix")"
[ "${prefix}" = /opt/kingres ] || die "the package layout needs the prefix /opt/kingres, not ${prefix}"
# An RPM version has no "-": 0.2.0-rc1 is 0.2.0~rc1, which sorts before 0.2.0.
rpm_version="${version//-/\~}"
epoch="$(sed -n 's/^SOURCE_DATE_EPOCH: //p' "${stage}${prefix}/share/BUILD-INFO")"
[ -n "${epoch}" ] || die "no SOURCE_DATE_EPOCH in the build info"
export SOURCE_DATE_EPOCH="${epoch}"
# The platform that build.sh wrote into BUILD-INFO (kingresd reads it to choose the digest set) must be the target this package is made for: a build outside
# the Dockerfile with KINGRES_PLATFORM unset would write ubuntu2404-amd64 into an RPM, and kingresd would then check it against the Ubuntu set.
bi_platform="$(sed -n 's/^platform: //p' "${stage}${prefix}/share/BUILD-INFO" | head -1)"
[ -n "${KINGRES_PLATFORM:-}" ] || die "KINGRES_PLATFORM is not set: it names the target (el9, el10, fc44, fc45) and must be what build.sh was run with"
[ "${bi_platform}" = "${KINGRES_PLATFORM}" ] || die "BUILD-INFO says the platform is ${bi_platform:-nothing}, KINGRES_PLATFORM is ${KINGRES_PLATFORM}: build.sh must run with the same KINGRES_PLATFORM"

root="${work}/rpm-root"
rm -rf "${root}"
mkdir -p "${root}" "${out}"

# ---- the product ------------------------------------------------------------
mkdir -p "${root}/opt"
cp -a "${stage}${prefix}" "${root}${prefix}"

: >"${work}/rpm-main-excludes.tmp"

# ---- the optional packages and kingres-pg<major>-devel (phase 16, design 3.1 to 3.3) ----------------------------------------------------------------------
# build.sh moved the files of plpython, plperl, jit and dev to WORK/stage-<name> (packages.manifest). They are put into the same package root, so that one rpmbuild
# run makes all the packages from one spec (one release, one dist tag). The main package owns /opt/kingres and EXCLUDES every file of the others (the lines
# "%exclude" in its file list, below); each other package lists its own files and the directories that the main package does not have. The names:
# kingres-pg<major>-plpython, -plperl, -jit and -devel (which also provides kingres-dev).
declare -A pkg_file_list=() pkg_requires=()
for p in plpython plperl jit dev; do
    tree="${work}/stage-${p}${prefix}"
    [ -d "${tree}" ] || die "no staged tree ${tree} of the package ${p}; run build/build.sh again"
    list="${work}/rpm-${p}.files"
    : >"${list}"
    ( cd "${tree}" && find . -mindepth 1 -type d | sort ) | while IFS= read -r d; do
        d="${d#./}"
        [ -d "${root}${prefix}/${d}" ] || printf '%%dir %s\n' "${prefix}/${d}" >>"${list}"
    done
    # A directory that only this package has is excluded from the main package too (its topmost one: the files below it are excluded as well), or the main package
    # would own empty directories such as /opt/kingres/include.
    ( cd "${tree}" && find . -mindepth 1 -type d | sort ) | while IFS= read -r d; do
        d="${d#./}"
        [ -d "${root}${prefix}/${d}" ] || printf '%s\n' "${d}"
    done | awk '{ for (i in top) if (index($0 "/", top[i] "/") == 1) next; top[NR] = $0; print }' | while IFS= read -r d; do
        printf '%%exclude %s\n' "${prefix}/${d}" >>"${work}/rpm-main-excludes.tmp"
    done
    ( cd "${tree}" && find . \( -type f -o -type l \) | sort ) | while IFS= read -r f; do
        f="${f#./}"
        printf '%s\n' "${prefix}/${f}" >>"${list}"
        printf '%%exclude %s\n' "${prefix}/${f}" >>"${work}/rpm-main-excludes.tmp"
    done
    # rpm generates library requirements only for executables, and a module of a package is not one, so the sonames that the modules need are written as Requires here
    # (the same job as dpkg-shlibdeps for the Debian packages). The C library and what the main package already needs are left out; the private libpq is found by RUNPATH.
    needs="$(find "${tree}" -type f \( -name "*.so" -o -name "*.so.*" \) -print0 | xargs -0 -r readelf -d 2>/dev/null | sed -n "s/.*(NEEDED).*\[\(.*\)\]/\1/p" | sort -u \
        | grep -Ev "^(libc|libm|libdl|libpthread|librt|libutil|ld-linux.*|libpq|libresolv)\.so" | sed "s/$/()(64bit)/" | paste -sd, - | sed "s/,/, /g" || true)"
    pkg_requires[${p}]="${needs}"
    pkg_file_list[${p}]="${list}"
done

# ---- command-line names -----------------------------------------------------
# As in the Debian package: the clients get a "kingres-" prefix on the PATH, because
# /usr/bin/psql, pg_dump and the others belong to the distribution's postgresql packages.
mkdir -p "${root}/usr/bin"
for c in psql pg_dump pg_dumpall pg_restore pg_basebackup pg_isready pg_config; do
    [ -x "${root}${prefix}/bin/${c}" ] || die "missing client program ${c}"
    ln -s "${prefix}/bin/${c}" "${root}/usr/bin/kingres-${c}"
done
ln -s "${prefix}/bin/kingresd" "${root}/usr/bin/kingresd"

# The parts that are there only when the build staged them: the spec reads this file as
# the optional part of its file list.
optional="${work}/rpm-optional.files"
: >"${optional}"
if [ -x "${root}${prefix}/bin/kingres-verify" ]; then
    ln -s "${prefix}/bin/kingres-verify" "${root}/usr/bin/kingres-verify"
    printf '%s\n' '/usr/bin/kingres-verify' '/usr/share/man/man1/kingres-verify.1*' >>"${optional}"
fi
# HOOK: extension packages and their digest sets, per platform.  A third-party extension
# (pgvector, pg_cron, pgaudit; branch p15-pkg) is compiled against the staged pg_config of THIS
# build, with this target's compiler, so its binary differs from the Debian package's and from
# every other target's: the registry has one digest set per platform (files[].platform),
# keyed by the target of rpm/targets.txt (el9, el10, fc44, fc45: $KINGRES_PLATFORM in the
# builder).  build/build.sh already does the work for a target that HAS a set: it builds the
# extensions into the staged tree, checks them against that set and the package carries them.
# A target that has no set yet builds none (BUILD-INFO says so) and kingresd refuses to switch
# them on there.  To give a target its set: docs/dev/building-extensions.md, "One set of
# digests per platform".  Nothing in this script builds an extension.

# HOOK: kingres-cli.  A program of the product that is not tied to a PostgreSQL major.  When
# build.sh stages it as bin/kingres-cli it is linked into /usr/bin like kingresd, and its
# manual page (written by build/man-pages.sh) is listed.  If the project makes a package of
# its own for it, delete this block and let that package own the files.
if [ -x "${root}${prefix}/bin/kingres-cli" ]; then
    ln -s "${prefix}/bin/kingres-cli" "${root}/usr/bin/kingres-cli"
    printf '%s\n' '/usr/bin/kingres-cli' >>"${optional}"
fi
# its manual page, when build/man-pages.sh wrote one (checked after the pages are made, below)
for p in plpython plperl jit dev; do cp -a "${work}/stage-${p}${prefix}/." "${root}${prefix}/"; done
# The main package's list: what it has of its own, then the exclusions.
cat "${work}/rpm-main-excludes.tmp" >>"${optional}"
rm -f "${work}/rpm-main-excludes.tmp"

# ---- service, configuration, documentation ----------------------------------
# The unit is the one of the Debian package except for the one line that names the README
# (README.Debian there).  A copy that drifts is not allowed, so the difference is checked.
# It must switch core dumps off (the ledger signing key can be in memory).
grep -qx "LimitCORE=0" "${deb}/kingres.service" || die "kingres.service has no LimitCORE=0 line"
unit="${root}/usr/lib/systemd/system/kingres.service"
mkdir -p "$(dirname "${unit}")"
sed 's#^Documentation=file:///usr/share/doc/kingres/README.Debian$#Documentation=file:///usr/share/doc/kingres/README.rpm#' \
    "${deb}/kingres.service" >"${unit}"
chmod 0644 "${unit}"
# The upgrade helper (phase 19) and its two units, as in the Debian package (the units are the same files except for the README they name).  The helper is the
# rpm build of it (build.sh made it with -X main.packageManager=rpm); a package without it leaves the console upgrade with nothing to install with.
[ -x "${root}${prefix}/bin/kingres-upgrade-helper" ] || die "kingres-upgrade-helper is missing from the staged tree (kingres/verifier must build it)"
[ "$("${root}${prefix}/bin/kingres-upgrade-helper" version | awk '{print $NF}')" = "(rpm)" ] || die "the staged kingres-upgrade-helper is not the build for rpm: build.sh must run with KINGRES_SKIP_SHLIBDEPS=1 (or KINGRES_PACKAGE_MANAGER=rpm)"
grep -q "^ExecStart=/opt/kingres/bin/kingres-upgrade-helper serve$" "${deb}/kingres-upgrade@.service" || die "kingres-upgrade@.service does not start the helper from /opt/kingres/bin"
grep -qx "SocketGroup=kingres" "${deb}/kingres-upgrade.socket" && grep -qx "SocketMode=0660" "${deb}/kingres-upgrade.socket" || die "kingres-upgrade.socket is not root:kingres 0660"
for u in kingres-upgrade.socket kingres-upgrade@.service; do
    sed 's#^Documentation=file:///usr/share/doc/kingres/README.Debian$#Documentation=file:///usr/share/doc/kingres/README.rpm#' \
        "${deb}/${u}" >"${root}/usr/lib/systemd/system/${u}"
    chmod 0644 "${root}/usr/lib/systemd/system/${u}"
    grep -q "^Documentation=file:///usr/share/doc/kingres/README.rpm$" "${root}/usr/lib/systemd/system/${u}" || die "${u} does not name README.rpm"
done
grep -qx "Documentation=file:///usr/share/doc/kingres/README.rpm" "${unit}" || die "the Documentation line of the unit was not changed"
[ "$(diff "${deb}/kingres.service" "${unit}" | grep -c '^[<>]')" -eq 2 ] || die "the unit differs from the Debian unit in more than the Documentation line"
grep -qx "LimitCORE=0" "${unit}" || die "the unit lost LimitCORE=0"
install -D -m 0644 "${deb}/kingres-wal.conf" "${root}/usr/lib/tmpfiles.d/kingres-wal.conf"

install -D -m 0644 "${deb}/kingresd.json" "${root}/etc/kingres/kingresd.json"
install -D -m 0600 "${deb}/kingresd.env" "${root}/etc/kingres/kingresd.env"
install -D -m 0644 "${deb}/kingres.pam" "${root}/etc/pam.d/kingres"
mkdir -p "${root}/var/lib/kingres" "${root}/var/lib/kingres/secrets"
doc="${root}/usr/share/doc/kingres"
# The Debian copyright file (machine-readable) says which licence covers which files; it
# lists README.Debian among the AGPL files, so README.rpm is added next to it.
sed 's#^\( *\)usr/share/doc/kingres/README.Debian$#&\n\1usr/share/doc/kingres/README.rpm#' "${deb}/copyright" >"${work}/rpm-copyright"
grep -q 'usr/share/doc/kingres/README.rpm' "${work}/rpm-copyright" || die "README.rpm was not added to the copyright file"
install -D -m 0644 "${work}/rpm-copyright" "${doc}/copyright"
# README.rpm is written for el9 (the text of the first RPM); the other targets get the same text with
# the name of their system, their dist tag and the policy that was read for them.  For el9 the file is
# copied as it is, so that the el9 package is what it was before the other targets were added.
platform="${KINGRES_PLATFORM:-el9}"
case "${platform}" in
    el9)  readme_label="the RHEL 9 family (AlmaLinux 9, Rocky Linux 9)"; readme_policy="AlmaLinux 9 (selinux-policy-targeted 38.1.86)" ;;
    el10) readme_label="the RHEL 10 family (AlmaLinux 10, Rocky Linux 10)"; readme_policy="AlmaLinux 10 (selinux-policy-targeted 42.1.27)" ;;
    fc44) readme_label="Fedora 44"; readme_policy="Fedora 44 (selinux-policy-targeted 44.12)" ;;
    fc45) readme_label="Fedora 45"; readme_policy="Fedora 45 (selinux-policy-targeted 45.27)" ;;
    *)    readme_label="this system (${platform})"; readme_policy="this system (its selinux-policy-targeted)" ;;
esac
if [ "${platform}" = el9 ]; then
    cp "${here}/README.rpm" "${work}/README.rpm"
else
    title="KingresDB for ${readme_label}"
    {
        printf '%s\n' "${title}"
        printf '%*s\n' "${#title}" '' | tr ' ' '='
        tail -n +3 "${here}/README.rpm" | sed -e "s#\.el9\.x86_64\.rpm#.${platform}.x86_64.rpm#g" \
            -e "s#policy of AlmaLinux 9 (selinux-policy-targeted 38.1.86)#policy of ${readme_policy}#"
    } >"${work}/README.rpm"
fi
install -D -m 0644 "${work}/README.rpm" "${doc}/README.rpm"
for f in AGPL-3.0.txt DEPENDENCIES.control-plane.md DEPENDENCIES.web.md; do
    [ -f "${info}/doc/${f}" ] || die "${info}/doc/${f} is missing; run build/build.sh again"
    install -D -m 0644 "${info}/doc/${f}" "${doc}/${f}"
done
ln -s "${prefix}/share/BUILD-INFO" "${doc}/BUILD-INFO"

# ---- the bundled third-party extensions ------------------------------------------
# pgvector, pg_cron and pgaudit are part of THIS package, as in the Debian package and the image (ADR 0029; not separate kingres-pg<major>-<name>
# packages).  build.sh staged the files below ${prefix}/extensions/<project>/ with links in lib/postgresql and share/postgresql/extension (the cp of the
# staged tree above carried both), and wrote the licence notice, the licence text, the SBOM and the ABI digests of each to ${info}/doc/extensions.
# A platform whose digests the registry does not have gets no extension (BUILD-INFO says so); the package is then what it was.  The spec lists the files
# through the optional file list; the licence of each extension is %license.
if [ -d "${root}${prefix}/extensions" ]; then
    [ -d "${info}/doc/extensions" ] || die "the staged tree has extensions and ${info}/doc/extensions is missing; run build/build.sh again"
    if [ -e "${info}/unpinned-extensions" ] && [ "${KINGRES_EXT_ALLOW_UNPINNED:-}" != 1 ]; then
        die "the extensions of this build are not pinned (${info}/unpinned-extensions): not a package for a release"
    fi
    for d in "${info}/doc/extensions"/*/; do
        p="$(basename "${d}")"
        for f in NOTICE sbom.cdx.json abi.txt; do
            [ -f "${d}${f}" ] || die "${d}${f} is missing; run build/build.sh again"
        done
        for f in "${d}"*; do
            install -D -m 0644 "${f}" "${doc}/extensions/${p}/$(basename "${f}")"
            case "$(basename "${f}")" in
                LICENSE*|NOTICE) printf '%%license /usr/share/doc/kingres/extensions/%s/%s\n' "${p}" "$(basename "${f}")" >>"${optional}" ;;
                *)               printf '%s\n' "/usr/share/doc/kingres/extensions/${p}/$(basename "${f}")" >>"${optional}" ;;
            esac
        done
    done
    printf '%s\n' '%dir /usr/share/doc/kingres/extensions' >>"${optional}"
    for d in "${info}/doc/extensions"/*/; do printf '%%dir /usr/share/doc/kingres/extensions/%s\n' "$(basename "${d}")" >>"${optional}"; done
fi

# ---- manual pages ------------------------------------------------------------
# shellcheck source=../build/man-pages.sh
. "${here}/../build/man-pages.sh"
write_man_pages "${root}" "${version}" "${pg_major}" "${prefix}" /usr/share/doc/kingres/README.rpm
if [ -x "${root}${prefix}/bin/kingres-cli" ] && [ -e "${root}/usr/share/man/man1/kingres-cli.1.gz" ]; then
    printf '%s\n' '/usr/share/man/man1/kingres-cli.1*' >>"${optional}"
fi

# ---- permissions and times ----------------------------------------------------
find "${root}" -type d -exec chmod 0755 {} +
chmod 0750 "${root}/var/lib/kingres"
chmod 0700 "${root}/var/lib/kingres/secrets"
find "${root}${prefix}" -type f -perm -u+x -exec chmod 0755 {} +
find "${root}${prefix}" -type f ! -perm -u+x -exec chmod 0644 {} +
find "${root}${prefix}/lib" -type f -name '*.so*' -exec chmod 0644 {} +
chmod 0600 "${root}/etc/kingres/kingresd.env"
find "${root}" -exec touch -h --date="@${epoch}" {} +

# ---- rpmbuild ------------------------------------------------------------------
top="${work}/rpmbuild"
rm -rf "${top}"
mkdir -p "${top}"/{BUILD,RPMS,SRPMS,SPECS,SOURCES,BUILDROOT}
cp "${here}/kingres.spec" "${top}/SPECS/kingres.spec"
rpmbuild -bb --quiet \
    --define "_topdir ${top}" \
    --define "kingres_version ${rpm_version}" \
    --define "pg_major ${pg_major}" \
    --define "pg_version ${pg_version}" \
    --define "revision ${revision}" \
    --define "pkgroot ${root}" \
    --define "optional_files ${optional}" \
    --define "plpython_files ${pkg_file_list[plpython]}" \
    --define "plperl_files ${pkg_file_list[plperl]}" \
    --define "jit_files ${pkg_file_list[jit]}" \
    --define "devel_files ${pkg_file_list[dev]}" \
    --define "plpython_requires ${pkg_requires[plpython]}" \
    --define "plperl_requires ${pkg_requires[plperl]}" \
    --define "jit_requires ${pkg_requires[jit]}" \
    "${top}/SPECS/kingres.spec"
# One run makes five packages: the main package and the four of phase 16 (the names are kingres-pg<major>[-plpython|-plperl|-jit|-devel]).
mapfile -t built < <(find "${top}/RPMS" -name '*.rpm' -type f | sort)
[ "${#built[@]}" -eq 5 ] || die "rpmbuild did not make exactly five packages: ${built[*]}"
rpm_file=""
rpm_files=()
for b in "${built[@]}"; do
    cp "${b}" "${out}/$(basename "${b}")"
    printf 'built %s (%s bytes)\n' "${out}/$(basename "${b}")" "$(stat -c %s "${b}")"
    rpm_files+=("${out}/$(basename "${b}")")
    case "$(rpm -qp --qf '%{NAME}' "${b}")" in "kingres-pg${pg_major}") rpm_file="${out}/$(basename "${b}")" ;; esac
done
[ -n "${rpm_file}" ] || die "the main package kingres-pg${pg_major} is not among the packages that rpmbuild made"
for rf in "${rpm_files[@]}"; do
    n="$(rpm -qp --qf '%{NAME}' "${rf}")"
    case "${n}" in "kingres-pg${pg_major}") dep="${out}/dependencies.txt" ;; *) dep="${out}/dependencies-${n#kingres-pg"${pg_major}"-}.txt" ;; esac
    {
        echo "Name: ${n}"
        echo "Version-Release: $(rpm -qp --qf '%{VERSION}-%{RELEASE}' "${rf}")"
        echo "Requires:"
        rpm -qp --requires "${rf}" | sort | sed 's/^/  /'
        echo "Provides:"
        rpm -qp --provides "${rf}" | sort | sed 's/^/  /'
        echo "Conflicts:"
        rpm -qp --conflicts "${rf}" | sort | sed 's/^/  /'
    } >"${dep}"
done

if [ "${lint}" -eq 1 ]; then
    command -v rpmlint >/dev/null || die "rpmlint is not installed"
    # rpmlint exits non-zero for errors only; warnings are listed (the accepted ones are
    # filtered in rpmlintrc, each with its reason).
    # rpmlint 1.x (el9) takes the filter file with -f, rpmlint 2.x (el10, Fedora) with -r.
    # The filters are one list for both: a filter that one version of rpmlint never reports (it has no such
    # check) is not an error (--ignore-unused-rpmlintrc, rpmlint 2 only).
    # The help text is read into a variable first (a pipe into grep -q under pipefail can fail on SIGPIPE).
    lint_help="$(rpmlint --help 2>&1 || true)"
    case "${lint_help}" in
        *"-r RPMLINTRC"*) rc_opt=(-r "${here}/rpmlintrc" --ignore-unused-rpmlintrc) ;;
        *)                rc_opt=(-f "${here}/rpmlintrc") ;;
    esac
    # rpmlint may come from a repository that is not the distribution's (EPEL on el10): it checks a COPY of
    # the package, and the package that is delivered must be the same bytes afterwards.
    sum_before="$(sha256sum "${rpm_file}" | cut -d' ' -f1)"
    lint_dir="${work}/lint-copy"
    rm -rf "${lint_dir}"
    mkdir -p "${lint_dir}"
    cp "${rpm_file}" "${lint_dir}/"
    rpmlint --version | head -1 | tee "${out}/rpmlint.txt"
    rpmlint "${rc_opt[@]}" "${lint_dir}/$(basename "${rpm_file}")" | tee -a "${out}/rpmlint.txt" || die "rpmlint reported errors (see ${out}/rpmlint.txt)"
    [ "$(sha256sum "${rpm_file}" | cut -d' ' -f1)" = "${sum_before}" ] || die "the package changed while rpmlint ran"
    echo "package sha256 before and after rpmlint: ${sum_before}" | tee -a "${out}/rpmlint.txt"
fi
