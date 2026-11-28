# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# The RPM builder: builds KingresDB from a clean source tree on the RHEL 9 family
# (AlmaLinux 9) and makes kingres-pg<major>-<version>-<revision>.el9.x86_64.rpm.  Two stages:
#   build   runs kingres/packaging/build/build.sh (the release recipe, unchanged) on AlmaLinux 9,
#           then kingres/packaging/rpm/make-rpm.sh, with rpmlint;
#   out     an empty image that holds only the files of the result, so that
#               docker build --target out --output type=local,dest=DIR
#           writes them to a directory without running a container.
# Build it with build-rpm.sh, which makes the clean snapshot of a commit that is the context
# and reads the version, the PostgreSQL version and the major from it (build/source-info.sh);
# the build stops if they differ from what the recipe found, as for the image.
#
# A binary built on Ubuntu 24.04 (glibc 2.39) does not run on the RHEL 9 family (glibc 2.34),
# which is why the RPM is built here and not repackaged from the Debian build.
#
# The base image is pinned by digest, as for the container image of the product.  To move to
# a newer AlmaLinux 9 build, pull "almalinux:9", read its digest with
#   docker image inspect almalinux:9 --format '{{index .RepoDigests 0}}'
# and change the default below (and the same digest in test/Dockerfile.systemd-rpm) in a
# reviewed commit.  The dnf packages are not pinned: they are that release's updates.
ARG ALMA_IMAGE=almalinux:9@sha256:02df05719ef287ebd0df0a1eedb9172a00bd70703aed7b25660e426b8e0d6047

# ------------------------------------------------------------------ build
FROM ${ALMA_IMAGE} AS build
# Only packages of the distribution (BaseOS, AppStream and CRB, the developer repository of
# the same distribution; no EPEL).  meson, ninja-build and the -devel packages of liburing
# are in CRB.
RUN dnf -y install dnf-plugins-core \
 && dnf config-manager --set-enabled crb \
 && dnf -y --setopt=install_weak_deps=False install \
        gcc make meson ninja-build bison flex perl perl-FindBin perl-IPC-Cmd perl-Time-HiRes \
        python3 pkgconf-pkg-config glibc-devel binutils findutils diffutils file git \
        readline-devel zlib-devel libicu-devel openssl-devel lz4-devel libzstd-devel \
        systemd-devel libxml2-devel liburing-devel numactl-devel libuuid-devel \
        xz tar gzip curl-minimal ca-certificates which \
        rpm-build rpmlint systemd-rpm-macros \
 && dnf clean all

# The pinned Go and Node.js (checksum-verified); a separate layer so that a source change
# does not download them again.
COPY kingres/packaging/build/versions.env kingres/packaging/build/toolchain.sh /opt/kingres-build/
RUN bash /opt/kingres-build/toolchain.sh /opt/kingres-toolchain
ENV PATH=/opt/kingres-toolchain/go/bin:/opt/kingres-toolchain/node/bin:${PATH}

COPY . /src
ARG SOURCE_DATE_EPOCH
# KINGRES_SKIP_SHLIBDEPS: there is no dpkg-shlibdeps here; rpmbuild finds the dependencies.
RUN KINGRES_BUILD_AS_ROOT=1 KINGRES_SKIP_SHLIBDEPS=1 bash /src/kingres/packaging/build/build.sh \
        --src /src --work /work --jobs "$(nproc)"

# The identity the caller states (build-rpm.sh derives it from the same tree) must be what
# the recipe found.  Declared after the build so that it does not invalidate the cached build.
ARG VERSION
ARG PG_VERSION
ARG PG_MAJOR
ARG REVISION=1
RUN if [ -z "${VERSION}" ] || [ -z "${PG_VERSION}" ] || [ -z "${PG_MAJOR}" ]; then \
        echo "build the RPM with kingres/packaging/rpm/build-rpm.sh: it passes VERSION, PG_VERSION and PG_MAJOR" >&2; exit 1; fi \
 && if [ "${VERSION}" != "$(cat /work/info/version)" ] \
    || [ "${PG_VERSION}" != "$(cat /work/info/pg-version)" ] \
    || [ "${PG_MAJOR}" != "$(cat /work/info/pg-major)" ]; then \
        echo "build arguments ${VERSION} ${PG_VERSION} ${PG_MAJOR} differ from the source tree: $(cat /work/info/version) $(cat /work/info/pg-version) $(cat /work/info/pg-major)" >&2; exit 1; fi
RUN bash /src/kingres/packaging/rpm/make-rpm.sh --work /work --out /out --revision "${REVISION}" --lint \
 && cp /work/info/BUILD-INFO /out/BUILD-INFO \
 && cd /out && sha256sum -- *.rpm >SHA256SUMS

# -------------------------------------------------------------------- out
FROM scratch AS out
COPY --from=build /out/ /
