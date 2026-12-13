# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# The Debian builder (ADR 0076): builds KingresDB from a clean source tree on one target of deb/targets.txt (Debian 12 = deb12,
# Debian 13 = deb13) and makes kingres_<version>+pg<major>-<revision>+debNN_amd64.deb.  Two stages:
#   build   runs kingres/packaging/build/build.sh (the release recipe, unchanged) on the target, then kingres/packaging/deb/build-deb.sh
#           --target <target>, with the dependency list that dpkg-shlibdeps finds against the libraries of THAT release;
#   out     an empty image that holds only the files of the result, so that
#               docker build --target out --output type=local,dest=DIR
#           writes them to a directory without running a container.
# Build it with build-deb-target.sh, which makes the clean snapshot of a commit that is the context and reads the version, the PostgreSQL
# version and the major from it (build/source-info.sh); the build stops if they differ from what the recipe found, as for the image and the RPM.
#
# A binary built on Ubuntu 24.04 (glibc 2.39, libicu74) does not run on Debian 12 (glibc 2.36, libicu72), and one built on Debian 13 (glibc
# 2.41) does not run on Debian 12: each target is built in a container of that release, which is why the package is not repackaged.
#
# The base image is pinned by digest: it is the line of the target in deb/targets.txt, which build-deb-target.sh passes in as BASE_IMAGE.  The
# packages of the builder come from a dated snapshot of the Debian archive (the SNAPSHOT column of that line), as in docker/Dockerfile for
# Ubuntu.  "scratch" as the default makes a forgotten BASE_IMAGE fail at the first RUN instead of building on something else.
ARG BASE_IMAGE=scratch
ARG TARGET

# ------------------------------------------------------------------ build
FROM ${BASE_IMAGE} AS build
ARG TARGET
ARG CODENAME
ARG SNAPSHOT
ENV DEBIAN_FRONTEND=noninteractive
# The snapshot mirror answers 503 for single files now and then, and a 30-minute build must not die of it: apt retries every download five times and the
# update and the install are repeated as a whole up to three times (an install is safe to repeat).  No --fix-missing.
# The first step installs ca-certificates from the archive of the day (the base image has no TLS roots yet, and its sources are http), which can be newer than
# the snapshot: the pin of 1001 on the snapshot together with --allow-downgrades (below) takes such packages back to the version of the snapshot, so every
# package of the builder is the one of the snapshot and no other.
# The sources are written in the deb822 form, which apt of Debian 12 (2.6) and of Debian 13 reads alike; the sources of the base image are removed first.
RUN test -n "${CODENAME}" && test -n "${SNAPSHOT}" && test -n "${TARGET}" \
 && retry() { n=0; until "$@"; do n=$((n + 1)); if [ "${n}" -ge 3 ]; then return 1; fi; echo "retrying after a failed step (${n} of 2)" >&2; sleep 20; done; } \
 && retry apt-get -o Acquire::Retries=5 update && retry apt-get -o Acquire::Retries=5 install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/* \
 && rm -f /etc/apt/sources.list /etc/apt/sources.list.d/* \
 && printf 'Types: deb\nURIs: https://snapshot.debian.org/archive/debian/%s/\nSuites: %s %s-updates\nComponents: main\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg\n\nTypes: deb\nURIs: https://snapshot.debian.org/archive/debian-security/%s/\nSuites: %s-security\nComponents: main\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg\n' \
        "${SNAPSHOT}" "${CODENAME}" "${CODENAME}" "${SNAPSHOT}" "${CODENAME}" >/etc/apt/sources.list.d/debian.sources \
 && printf 'Acquire::Check-Valid-Until "false";\nAcquire::Retries "5";\n' >/etc/apt/apt.conf.d/99snapshot \
 && printf 'Package: *\nPin: origin "snapshot.debian.org"\nPin-Priority: 1001\n' >/etc/apt/preferences.d/99snapshot
# The build packages: those of docker/Dockerfile (the Ubuntu build), with the same names on both Debian releases.
RUN retry() { n=0; until "$@"; do n=$((n + 1)); if [ "${n}" -ge 3 ]; then return 1; fi; echo "retrying after a failed step (${n} of 2)" >&2; sleep 20; done; } \
 && retry apt-get -o Acquire::Retries=5 update \
 && retry apt-get -o Acquire::Retries=5 install -y --no-install-recommends --allow-downgrades \
        build-essential meson ninja-build pkg-config bison flex perl python3 \
        libreadline-dev zlib1g-dev libicu-dev libssl-dev liblz4-dev libzstd-dev \
        libsystemd-dev libxml2-dev liburing-dev libnuma-dev uuid-dev \
        libldap-dev libkrb5-dev libpam0g-dev \
        python3-dev libperl-dev llvm-dev clang \
        dpkg-dev file git curl xz-utils ca-certificates \
 && rm -rf /var/lib/apt/lists/*
# lintian is installed only when the build asks for it (LINT=1): the Ubuntu release build does not run it either.
ARG LINT=0
RUN if [ "${LINT}" = 1 ]; then \
        retry() { n=0; until "$@"; do n=$((n + 1)); if [ "${n}" -ge 3 ]; then return 1; fi; echo "retrying after a failed step (${n} of 2)" >&2; sleep 20; done; }; \
        retry apt-get -o Acquire::Retries=5 update && retry apt-get -o Acquire::Retries=5 install -y --no-install-recommends --allow-downgrades lintian && rm -rf /var/lib/apt/lists/*; \
    elif [ "${LINT}" != 0 ]; then echo "LINT must be 0 or 1" >&2; exit 1; fi
# The unprivileged user that builds and tests the bundled third-party extensions (build.sh runs that step as this user when it is root).
RUN useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin kingres-ext

# The pinned Go and Node.js (checksum-verified); a separate layer so that a source change does not download them again.
COPY kingres/packaging/build/versions.env kingres/packaging/build/toolchain.sh /opt/kingres-build/
RUN bash /opt/kingres-build/toolchain.sh /opt/kingres-toolchain
ENV PATH=/opt/kingres-toolchain/go/bin:/opt/kingres-toolchain/node/bin:${PATH}

COPY . /src
ARG SOURCE_DATE_EPOCH
# A discovery build of the bundled extensions reads the digests of this target (never a release; the result is marked):
# kingres/docs/dev/building-extensions.md, "One set of digests per platform".
ARG KINGRES_EXT_ALLOW_UNPINNED=
# The number of parallel compile jobs (default: every CPU); KINGRES_DEB_JOBS=8 build-deb-target.sh keeps the machine usable.
ARG JOBS=
# KINGRES_PLATFORM: the target is the platform key of the extension digest sets.  KINGRES_EXT_OFFLINE=1 asks the extension build to cut the network;
# inside `docker build` it cannot (unshare is denied there), so here it changes nothing: the sources are pinned by SHA-256 and checked before they are extracted.
# EXT_SOURCES=cache (build-deb-target.sh always says so): the source archives of the extensions are the files that extensions/fetch-sources.sh fetched and
# checked on the build host and that build-deb-target.sh put into the context (.kingres-ext-cache/<sha256>.tar.gz); nothing is downloaded for them.
# Unlike the RPM build, dpkg-shlibdeps runs here (no KINGRES_SKIP_SHLIBDEPS) and the upgrade helper is the build for dpkg.
ARG EXT_SOURCES=download
RUN if [ "${EXT_SOURCES}" = cache ]; then export KINGRES_EXT_CACHE=/src/.kingres-ext-cache KINGRES_EXT_NO_DOWNLOAD=1; \
    elif [ "${EXT_SOURCES}" != download ]; then echo "EXT_SOURCES must be cache or download" >&2; exit 1; fi \
 && KINGRES_PLATFORM="${TARGET}" KINGRES_EXT_BUILD_USER=kingres-ext KINGRES_EXT_OFFLINE=1 \
    KINGRES_BUILD_AS_ROOT=1 bash /src/kingres/packaging/build/build.sh \
        --src /src --work /work --jobs "${JOBS:-$(nproc)}"

# The identity the caller states (build-deb-target.sh derives it from the same tree) must be what the recipe found.  Declared after the build so that it does
# not invalidate the cached build.
ARG VERSION
ARG PG_VERSION
ARG PG_MAJOR
ARG REVISION=1
RUN if [ -z "${VERSION}" ] || [ -z "${PG_VERSION}" ] || [ -z "${PG_MAJOR}" ]; then \
        echo "build the package with kingres/packaging/deb/build-deb-target.sh: it passes VERSION, PG_VERSION and PG_MAJOR" >&2; exit 1; fi \
 && if [ "${VERSION}" != "$(cat /work/info/version)" ] \
    || [ "${PG_VERSION}" != "$(cat /work/info/pg-version)" ] \
    || [ "${PG_MAJOR}" != "$(cat /work/info/pg-major)" ]; then \
        echo "build arguments ${VERSION} ${PG_VERSION} ${PG_MAJOR} differ from the source tree: $(cat /work/info/version) $(cat /work/info/pg-version) $(cat /work/info/pg-major)" >&2; exit 1; fi
ENV KINGRES_PLATFORM=${TARGET}
RUN lint=; if [ "${LINT}" = 1 ]; then lint=--lint; fi \
 && bash /src/kingres/packaging/deb/build-deb.sh --work /work --out /out --revision "${REVISION}" --target "${TARGET}" ${lint} \
 && cp /work/info/BUILD-INFO /out/BUILD-INFO \
 && for f in /work/info/ext-digests-*.yaml; do if [ -e "$f" ]; then cp "$f" /out/; fi; done \
 && dpkg-deb -f /out/kingres_*_amd64.deb Depends >/out/dependencies.txt \
 && for p in plpython plperl jit dev; do dpkg-deb -f /out/kingres-${p}_*_amd64.deb Depends >/out/dependencies-${p}.txt; done \
 && cd /out && sha256sum -- *.deb >SHA256SUMS

# -------------------------------------------------------------------- out
FROM scratch AS out
COPY --from=build /out/ /
