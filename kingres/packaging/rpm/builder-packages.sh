#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/rpm/builder-packages.sh
#
# Installs the build tools of the RPM builder (rpm/Dockerfile) from the distribution's own
# repositories, for the target the container is.  The names of the development packages are
# the same on every target of the RHEL and Fedora families; what differs is where they live:
#   RHEL family (AlmaLinux, Rocky: el9, el10)  BaseOS, AppStream and CRB, the developer
#                    repository of the same distribution (meson, ninja-build, liburing-devel
#                    and others)
#   Fedora           the "fedora" repository (and its updates); nothing else is enabled
# Nothing from COPR or a third party is used on any target.  One exception, which cannot be
# avoided: AlmaLinux 10 (and so RHEL 10) has no rpmlint in BaseOS, AppStream or CRB, and
# rpmlint is a check on the finished package, not part of what is built.  On el10 only,
# epel-release (from the AlmaLinux "extras" repository) is installed AFTER the build
# tools and the epel repository is used for rpmlint alone (--enablerepo for that one
# command, then disabled); no EPEL package is a build dependency of the product, and the
# list of the packages that were installed is in the build log.  el9 has rpmlint in AppStream.
#
# The packages are PINNED.  rpm/pins/<target>.txt lists the exact name-epoch:version-release.arch of EVERY package of the finished builder (the base
# image's own and the ones installed here, with their dependencies).  The distribution's repositories keep only the newest build of a package, so
# an unpinned install gets the compiler and the linker of the day, and a library of a bundled extension may get other bytes than the registry
# says (docs/dev/building-extensions.md, "Pinning the builder packages").  With a pin file the script
#   1. installs exactly those versions (dnf install name-epoch:version-release.arch ...), nothing newer;
#   2. checks that the installed set EQUALS the pinned set, and stops with the difference when it does not.
# A pinned version that the mirrors no longer have makes step 1 fail at once, before any compile.  On the RHEL family the script then tries once
# more with the AlmaLinux vault of the minor release that the pin file records (vault.almalinux.org/<minor>, the same release, signed with the same key);
# on Fedora there is no such archive, and the pins must be made again (the procedure is in the same chapter).  Nothing is ever installed unpinned
# when a pin file is required.
#
# Usage: builder-packages.sh <el9|el10|fcNN> [--record FILE]
#   BUILDER_PINS=enforce (default)  the pin file /opt/kingres-build/builder-pins.txt (copied by rpm/Dockerfile) must be there and not empty
#   BUILDER_PINS=off                the old behaviour: the newest packages of the day (a discovery build; rpm/build-rpm.sh with
#                                   KINGRES_RPM_UNPINNED_BUILDER=1; never a release)
#   --record FILE                   installs unpinned (as BUILDER_PINS=off) and writes the pin file of what is installed afterwards to FILE;
#                                   rpm/pin-builder.sh runs this in a fresh container of the target's base image

set -euo pipefail
target="${1:?usage: builder-packages.sh <target> [--record FILE]}"
shift
record=""
if [ "$#" -ge 2 ] && [ "$1" = --record ]; then record="$2"; shift 2; fi
[ "$#" -eq 0 ] || { echo "builder-packages.sh: unexpected argument '$1'" >&2; exit 2; }
pins_mode="${BUILDER_PINS:-enforce}"
[ -z "${record}" ] || pins_mode=off
case "${pins_mode}" in enforce|off) ;; *) echo "builder-packages.sh: BUILDER_PINS must be enforce or off" >&2; exit 2 ;; esac
bdir="${KINGRES_BUILD_DIR:-/opt/kingres-build}"        # the work folder of the builder (a test points it elsewhere)
repos_dir="${KINGRES_YUM_REPOS_DIR:-/etc/yum.repos.d}"
pins_file="${KINGRES_BUILDER_PINS:-${bdir}/builder-pins.txt}"

nevra_list() { # every installed package as name-epoch:version-release.arch, sorted; the key pseudo packages are not packages
    rpm -qa --qf '%{NAME}-%{EPOCH}:%{VERSION}-%{RELEASE}.%{ARCH}\n' | sed 's/-(none):/-0:/' | grep -v '^gpg-pubkey-' | LC_ALL=C sort -u
}

common=(
    gcc make meson ninja-build bison flex perl perl-FindBin perl-IPC-Cmd perl-Time-HiRes
    python3 pkgconf-pkg-config glibc-devel binutils findutils diffutils file git
    readline-devel zlib-devel libicu-devel openssl-devel lz4-devel libzstd-devel
    systemd-devel libxml2-devel liburing-devel numactl-devel libuuid-devel
    openldap-devel krb5-devel pam-devel
    python3-devel perl-devel perl-ExtUtils-Embed llvm-devel clang
    xz tar gzip curl-minimal ca-certificates which
    rpm-build systemd-rpm-macros
)

case "${target}" in
    el9|el10|fc[0-9]*) ;;
    *) echo "builder-packages.sh: unknown target ${target}" >&2; exit 2 ;;
esac
# el9 and Fedora have rpmlint in their own repositories; el10 gets it from EPEL, below (dnf5 of Fedora 41 and later has config-manager built in).
case "${target}" in
    el9|fc[0-9]*) common+=(rpmlint) ;;
esac
mkdir -p ${bdir}
die() { echo "builder-packages.sh: error: $*" >&2; exit 1; }

# ------------------------------------------------------------ pinned install
if [ "${pins_mode}" = enforce ]; then
    [ -s "${pins_file}" ] || die "no pin file for ${target} (${pins_file} is missing or empty): the builder packages must be pinned (docs/dev/building-extensions.md, \"Pinning the builder packages\"); BUILDER_PINS=off is a discovery build, never a release"
    mapfile -t pins < <(grep -v -E '^[[:space:]]*(#|$)' "${pins_file}" | LC_ALL=C sort -u)
    [ "${#pins[@]}" -gt 50 ] || die "the pin file ${pins_file} lists only ${#pins[@]} packages: it is not the list of a whole builder"
    for p in "${pins[@]}"; do
        [[ "${p}" =~ ^[A-Za-z0-9._+-]+-[0-9]+:[A-Za-z0-9._+~^]+-[A-Za-z0-9._+~^]+\.[A-Za-z0-9_]+$ ]] || die "the pin file has a line that is not name-epoch:version-release.arch: ${p}"
    done
    minor="$(sed -n 's/^# minor: *\([0-9][0-9.]*\) *$/\1/p' "${pins_file}" | head -1)"
    pin_of() { printf '%s\n' "${pins[@]}" | grep -E "^$1-[0-9]+:" | head -1; } # the pin of one package name
    opts=(-y --setopt=install_weak_deps=False)

    # The AlmaLinux vault of the minor release that the pin file records is written BEFORE the first install, disabled, and is the fallback of every install below
    # (not only the last one).  It is removed on every exit, so that no layer keeps it.  Every repository is skip_if_unavailable: a path that the vault does not have
    # for this minor (a 404) must not fail the whole fallback.  What the vault can and cannot give is in docs/dev/building-extensions.md, "Pinning the builder packages".
    vault=0
    case "${target}" in
        el9|el10)
            if [ -n "${minor}" ]; then
                trap 'rm -f "${repos_dir}/kingres-vault.repo"' EXIT
                arch="$(uname -m)"
                {
                    for r in BaseOS AppStream CRB extras; do
                        printf '[kingres-vault-%s]\nname=AlmaLinux vault %s %s\nbaseurl=https://vault.almalinux.org/%s/%s/%s/os/\nenabled=0\ngpgcheck=1\nskip_if_unavailable=1\ngpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-AlmaLinux-%s\n\n' \
                            "${r}" "${minor}" "${r}" "${minor}" "${r}" "${arch}" "${target#el}"
                    done
                } >"${repos_dir}/kingres-vault.repo"
                vault=1
            fi
            ;;
    esac

    # pinned_install REPOS PACKAGE...: one dnf transaction of exact versions; REPOS is a comma list of repositories to enable for it (crb, epel) or empty.  When it
    # fails, the same transaction is tried once more with the vault enabled (RHEL family), and then the build stops: nothing is ever installed unpinned.
    pinned_install() {
        local repos="$1"; shift
        local ro=()
        [ -z "${repos}" ] || ro=(--enablerepo="${repos}")
        if dnf "${opts[@]}" "${ro[@]}" install "$@"; then return 0; fi
        case "${target}" in
            el9|el10)
                [ "${vault}" = 1 ] || die "a pinned package is not on the mirrors and the pin file has no '# minor:' line for the AlmaLinux vault"
                echo "builder-packages.sh: a pinned package is not on the mirrors; trying the AlmaLinux vault of ${minor} (vault.almalinux.org)" >&2
                dnf "${opts[@]}" "${ro[@]}" --enablerepo='kingres-vault-*' install "$@" ||
                    die "a pinned package is on neither the mirrors nor the vault of ${minor}: the pins must be made again (docs/dev/building-extensions.md, \"Pinning the builder packages\")"
                ;;
            *) die "a pinned package is no longer on the Fedora mirrors (Fedora keeps only the newest build of a package and has no dated archive of its updates): the pins of ${target} must be made again (docs/dev/building-extensions.md, \"Pinning the builder packages\")" ;;
        esac
    }

    # CRB is enabled for the one transaction (--enablerepo=crb), without dnf-plugins-core, so that the plugin is installed IN the pinned transaction like every other
    # package.  On el10 the EPEL repository comes with epel-release: that one package (it has no dependencies of its own that matter) is the only separate install, and
    # it is pinned and has the vault fallback too; EPEL is then enabled for the main transaction only.
    repos=""
    case "${target}" in
        el9)  repos="crb" ;;
        el10)
            p="$(pin_of epel-release || true)"; [ -n "${p}" ] || die "the pin file has no epel-release"
            pinned_install "" "${p}"
            repos="crb,epel"
            ;;
    esac
    nevra_list >"${bdir}/packages-before-pins.txt"
    printf '%s\n' "${pins[@]}" >"${bdir}/packages-pinned.txt"
    mapfile -t todo < <(comm -13 "${bdir}/packages-before-pins.txt" "${bdir}/packages-pinned.txt")
    echo "pinned install for ${target}: ${#pins[@]} packages pinned, ${#todo[@]} to install or change"
    if [ "${#todo[@]}" -gt 0 ]; then pinned_install "${repos}" "${todo[@]}"; fi
    # The state the unpinned builder had: CRB enabled, EPEL (el10) disabled again.  The plugin that does it is part of the pinned set now.
    case "${target}" in
        el9|el10) dnf config-manager --set-enabled crb ;;
    esac
    [ "${target}" != el10 ] || dnf config-manager --set-disabled epel
    nevra_list >"${bdir}/packages-after-pins.txt"
    if ! diff -u "${bdir}/packages-pinned.txt" "${bdir}/packages-after-pins.txt" >"${bdir}/packages-diff.txt"; then
        echo "builder-packages.sh: the installed packages are not the pinned set (- pinned, + installed):" >&2
        cat "${bdir}/packages-diff.txt" >&2
        die "the builder is not the pinned one: the base image of ${target} (targets.txt) and its pin file disagree, or a dependency moved; make the pins again"
    fi
    echo "the installed packages are exactly the ${#pins[@]} pinned ones"
else
    # ---------------------------------------------------------- unpinned install (discovery, --record)
    case "${target}" in
        el9|el10)
            dnf -y install dnf-plugins-core
            dnf config-manager --set-enabled crb
            ;;
    esac
    dnf -y --setopt=install_weak_deps=False install "${common[@]}"
    if [ "${target}" = el10 ]; then
        dnf -y install epel-release
        dnf config-manager --set-disabled epel
        # What the install of rpmlint adds is logged, and no package that was there before (every build tool is) may
        # be replaced or removed by it: the list of name-version-release before must be a subset of the list after.
        rpm -qa --qf '%{NAME}-%{VERSION}-%{RELEASE}.%{ARCH}\n' | sort >${bdir}/packages-before-epel.txt
        dnf -y --setopt=install_weak_deps=False --enablerepo=epel install rpmlint
        dnf config-manager --set-disabled epel
        rpm -qa --qf '%{NAME}-%{VERSION}-%{RELEASE}.%{ARCH}\n' | sort >${bdir}/packages-after-epel.txt
        echo "packages the EPEL step added:"
        comm -13 ${bdir}/packages-before-epel.txt ${bdir}/packages-after-epel.txt | sed 's/^/  /'
        replaced="$(comm -23 ${bdir}/packages-before-epel.txt ${bdir}/packages-after-epel.txt)"
        if [ -n "${replaced}" ]; then
            echo "builder-packages.sh: the EPEL step replaced or removed builder packages:" >&2
            printf '  %s\n' "${replaced}" >&2
            exit 1
        fi
        echo "no builder package was replaced or removed by the EPEL step"
        dnf -y repolist enabled
    fi
    echo "builder-packages.sh: WARNING: the packages of this builder are not pinned (BUILDER_PINS=off): the extension bytes may differ from the registry; not a release build" >&2
fi

# The compiler settings of the target, sourced by the Dockerfile before build.sh: the defaults of the target's compiler (gcc 11 on el9, 14 on el10,
# 15 and 16 on Fedora).  Fedora needed -std=gnu17 while the extensions of KingresDB wrote "extern pg_noreturn void", which the C23 default of GCC 15
# refuses on PostgreSQL 19; the source has "pg_noreturn extern void" since 150fb4cf2d, and the flag is gone.
printf '# the default compiler settings of the target\n' >${bdir}/compiler-env.sh
dnf clean all

if [ -n "${record}" ]; then
    {
        echo "# The pinned packages of the RPM builder of ${target}: every package of the finished builder, name-epoch:version-release.arch."
        echo "# Made by rpm/pin-builder.sh (builder-packages.sh --record) on $(date -u +%Y-%m-%d) in a fresh container of the base image of rpm/targets.txt."
        case "${target}" in el9|el10) echo "# minor: $(rpm -q --qf '%{VERSION}' almalinux-release)" ;; esac
        nevra_list
    } >"${record}"
    echo "wrote $(grep -vc '^#' "${record}") pins to ${record}"
fi
