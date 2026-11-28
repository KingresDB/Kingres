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
if [ "${target}" = el10 ]; then
    dnf -y install epel-release
    dnf config-manager --set-disabled epel
    dnf -y --setopt=install_weak_deps=False --enablerepo=epel install rpmlint
    dnf config-manager --set-disabled epel
    dnf -y repolist enabled
fi
dnf clean all
