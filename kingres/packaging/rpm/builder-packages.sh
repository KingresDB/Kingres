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
#                    and others); no EPEL
#   Fedora           the "fedora" repository (and its updates); nothing else is enabled
# Nothing from EPEL, COPR or a third party is used on any target.
#
# Usage: builder-packages.sh <el9|el10|fcNN>

set -euo pipefail
target="${1:?usage: builder-packages.sh <target>}"

common=(
    gcc make meson ninja-build bison flex perl perl-FindBin perl-IPC-Cmd perl-Time-HiRes
    python3 pkgconf-pkg-config glibc-devel binutils findutils diffutils file git
    readline-devel zlib-devel libicu-devel openssl-devel lz4-devel libzstd-devel
    systemd-devel libxml2-devel liburing-devel numactl-devel libuuid-devel
    xz tar gzip curl ca-certificates which
    rpm-build rpmlint systemd-rpm-macros
)

case "${target}" in
    el9 | el10)
        # curl-minimal is what these images have; the full curl would replace it.
        common=("${common[@]/curl/curl-minimal}")
        dnf -y install dnf-plugins-core
        dnf config-manager --set-enabled crb
        ;;
    fc[0-9]*)
        # dnf5 (Fedora 41 and later) has config-manager built in; nothing to enable.
        common=("${common[@]/curl/curl-minimal}")
        ;;
    *) echo "builder-packages.sh: unknown target ${target}" >&2; exit 2 ;;
esac
dnf -y --setopt=install_weak_deps=False install "${common[@]}"
dnf clean all
