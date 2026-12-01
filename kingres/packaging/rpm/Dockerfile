# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# The RPM builder: builds KingresDB from a clean source tree on one target of rpm/targets.txt
# (AlmaLinux 9 = el9, AlmaLinux 10 = el10, Fedora = fcNN) and makes
# kingres-pg<major>-<version>-<revision><dist>.x86_64.rpm, the dist tag being the one of that
# container (.el9, .el10, .fc45).  Two stages:
#   build   runs kingres/packaging/build/build.sh (the release recipe, unchanged) on the target,
#           then kingres/packaging/rpm/make-rpm.sh, with rpmlint;
#   out     an empty image that holds only the files of the result, so that
#               docker build --target out --output type=local,dest=DIR
#           writes them to a directory without running a container.
# Build it with build-rpm.sh, which makes the clean snapshot of a commit that is the context
# and reads the version, the PostgreSQL version and the major from it (build/source-info.sh);
# the build stops if they differ from what the recipe found, as for the image.
#
# A binary built on Ubuntu 24.04 (glibc 2.39) does not run on the RHEL 9 family (glibc 2.34),
# and one built on Fedora 45 (glibc 2.44) does not run on an older release: each target is
# built in a container of that target, which is why the RPM is not repackaged from the
# Debian build or from another target's RPM.
#
# The base image is pinned by digest: it is the line of the target in rpm/targets.txt, which
# build-rpm.sh passes in as BASE_IMAGE, as for the container image of the product.  The dnf
# packages are pinned by rpm/pins/<target>.txt (every package, exact version; see builder-packages.sh).
# build-rpm.sh always passes the image of the target; "scratch" makes a forgotten one fail
# in builder-packages.sh instead of building on something else.
ARG BASE_IMAGE=scratch
ARG TARGET

# ------------------------------------------------------------------ build
FROM ${BASE_IMAGE} AS build
ARG TARGET
# Only packages of the distribution (BaseOS, AppStream and CRB on the RHEL family, the
# fedora repository on Fedora; no EPEL), chosen by builder-packages.sh.
# The packages are pinned: pins/<target>.txt has the exact name-epoch:version-release.arch of every package of the builder, builder-packages.sh installs
# those and checks that the installed set equals them (BUILDER_PINS=enforce); build-rpm.sh passes BUILDER_PINS=off only for a discovery build
# (KINGRES_RPM_UNPINNED_BUILDER=1), which is never a release.  Only the file of this target is copied, so that renewing the pins of one target does not
# touch the layers of another.
ARG BUILDER_PINS=enforce
COPY kingres/packaging/rpm/builder-packages.sh /opt/kingres-build/builder-packages.sh
COPY kingres/packaging/rpm/pins/${TARGET}.txt /opt/kingres-build/builder-pins.txt
RUN BUILDER_PINS="${BUILDER_PINS}" bash /opt/kingres-build/builder-packages.sh "${TARGET}"
# The unprivileged user that builds and tests the bundled third-party extensions (build.sh runs that step as this user
# when it is root, as docker/Dockerfile does).
RUN useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin kingres-ext

# The pinned Go and Node.js (checksum-verified); a separate layer so that a source change
# does not download them again.
COPY kingres/packaging/build/versions.env kingres/packaging/build/toolchain.sh /opt/kingres-build/
RUN bash /opt/kingres-build/toolchain.sh /opt/kingres-toolchain
ENV PATH=/opt/kingres-toolchain/go/bin:/opt/kingres-toolchain/node/bin:${PATH}

COPY . /src
ARG SOURCE_DATE_EPOCH
# A discovery build of the bundled extensions reads the digests of this target (never a release; the result is marked):
# kingres/docs/dev/building-extensions.md, "One set of digests per platform".
ARG KINGRES_EXT_ALLOW_UNPINNED=
# The number of parallel compile jobs (default: every CPU); KINGRES_RPM_JOBS=8 build-rpm.sh keeps the machine usable.
ARG JOBS=
# KINGRES_SKIP_SHLIBDEPS: there is no dpkg-shlibdeps here; rpmbuild finds the dependencies.
# compiler-env.sh: the compiler settings of the target (builder-packages.sh says why Fedora needs one).
# KINGRES_PLATFORM: the target is the platform key of the extension digest sets.
# KINGRES_EXT_OFFLINE=1 asks the extension build to cut the network; inside `docker build` it cannot (unshare is denied there), so here
# it changes nothing: the sources are pinned by SHA-256 and checked before they are extracted (building-extensions.md).
# EXT_SOURCES=cache (build-rpm.sh always says so): the source archives of the extensions are the files that extensions/fetch-sources.sh fetched and
# checked on the build host before this build and that build-rpm.sh put into the context (.kingres-ext-cache/<sha256>.tar.gz); nothing is
# downloaded for them, a missing one stops the build, and build-extension.sh checks each again before it extracts it.  "download" fetches them here.
ARG EXT_SOURCES=download
RUN if [ "${EXT_SOURCES}" = cache ]; then export KINGRES_EXT_CACHE=/src/.kingres-ext-cache KINGRES_EXT_NO_DOWNLOAD=1; \
    elif [ "${EXT_SOURCES}" != download ]; then echo "EXT_SOURCES must be cache or download" >&2; exit 1; fi \
 && . /opt/kingres-build/compiler-env.sh \
 && KINGRES_PLATFORM="${TARGET}" KINGRES_EXT_BUILD_USER=kingres-ext KINGRES_EXT_OFFLINE=1 \
    KINGRES_BUILD_AS_ROOT=1 KINGRES_SKIP_SHLIBDEPS=1 bash /src/kingres/packaging/build/build.sh \
        --src /src --work /work --jobs "${JOBS:-$(nproc)}"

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
# The platform key of the extension digest sets (the HOOK in make-rpm.sh).
ENV KINGRES_PLATFORM=${TARGET}
RUN bash /src/kingres/packaging/rpm/make-rpm.sh --work /work --out /out --revision "${REVISION}" --lint \
 && cp /work/info/BUILD-INFO /out/BUILD-INFO \
 && for f in /work/info/ext-digests-*.yaml; do if [ -e "$f" ]; then cp "$f" /out/; fi; done \
 && cd /out && sha256sum -- *.rpm >SHA256SUMS

# -------------------------------------------------------------------- out
FROM scratch AS out
COPY --from=build /out/ /
