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
# Usage: builder-packages.sh <el9|el10|fcNN>

set -euo pipefail
target="${1:?usage: builder-packages.sh <target>}"

common=(
    gcc make meson ninja-build bison flex perl perl-FindBin perl-IPC-Cmd perl-Time-HiRes
    python3 pkgconf-pkg-config glibc-devel binutils findutils diffutils file git
    readline-devel zlib-devel libicu-devel openssl-devel lz4-devel libzstd-devel
    systemd-devel libxml2-devel liburing-devel numactl-devel libuuid-devel
    xz tar gzip curl-minimal ca-certificates which
    rpm-build systemd-rpm-macros
)

case "${target}" in
    el9)
        dnf -y install dnf-plugins-core
        dnf config-manager --set-enabled crb
        common+=(rpmlint)
        ;;
    el10)
        dnf -y install dnf-plugins-core
        dnf config-manager --set-enabled crb
        ;;
    fc[0-9]*)
        # dnf5 (Fedora 41 and later) has config-manager built in; nothing to enable.
        common+=(rpmlint)
        ;;
    *) echo "builder-packages.sh: unknown target ${target}" >&2; exit 2 ;;
esac
dnf -y --setopt=install_weak_deps=False install "${common[@]}"

# The compiler setting of the target, sourced by the Dockerfile before build.sh.  GCC 15 and later
# (Fedora 43 and later) default to C23 (-std=gnu23), in which PostgreSQL 19's pg_noreturn is the
# attribute [[noreturn]], which must come FIRST in a declaration; the extensions of KingresDB write
# "extern pg_noreturn void ..." and "static pg_noreturn void ..." (contrib/kingres_columnar:
# kingres_columnar.h, kc_catalog.c, kc_encode.c, kc_write.c; contrib/kingres_shard:
# placement_check.h), which C23 refuses.  The Fedora targets are therefore built with the C
# standard of GCC 14 and of the RHEL targets (-std=gnu17), on both majors, until the source
# says "pg_noreturn extern void" and "pg_noreturn static void" (valid in C11 and C23 alike).
# The RHEL targets use their compiler's default (gcc 11 on el9, gcc 14 on el10: gnu17).
mkdir -p /opt/kingres-build
case "${target}" in
    fc[0-9]*) printf '# sourced by the Dockerfile before build.sh (see builder-packages.sh)
export CFLAGS="${CFLAGS:+${CFLAGS} }-std=gnu17"
' >/opt/kingres-build/compiler-env.sh ;;
    *) printf '# the default compiler settings of the target
' >/opt/kingres-build/compiler-env.sh ;;
esac
if [ "${target}" = el10 ]; then
    dnf -y install epel-release
    dnf config-manager --set-disabled epel
    # What the install of rpmlint adds is logged, and no package that was there before (every build tool is) may
    # be replaced or removed by it: the list of name-version-release before must be a subset of the list after.
    rpm -qa --qf '%{NAME}-%{VERSION}-%{RELEASE}.%{ARCH}\n' | sort >/opt/kingres-build/packages-before-epel.txt
    dnf -y --setopt=install_weak_deps=False --enablerepo=epel install rpmlint
    dnf config-manager --set-disabled epel
    rpm -qa --qf '%{NAME}-%{VERSION}-%{RELEASE}.%{ARCH}\n' | sort >/opt/kingres-build/packages-after-epel.txt
    echo "packages the EPEL step added:"
    comm -13 /opt/kingres-build/packages-before-epel.txt /opt/kingres-build/packages-after-epel.txt | sed 's/^/  /'
    replaced="$(comm -23 /opt/kingres-build/packages-before-epel.txt /opt/kingres-build/packages-after-epel.txt)"
    if [ -n "${replaced}" ]; then
        echo "builder-packages.sh: the EPEL step replaced or removed builder packages:" >&2
        printf '  %s\n' ${replaced} >&2
        exit 1
    fi
    echo "no builder package was replaced or removed by the EPEL step"
    dnf -y repolist enabled
fi
dnf clean all
