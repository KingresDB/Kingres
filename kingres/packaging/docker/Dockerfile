# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# KingresDB container image: a node that starts uninitialized and shows the
# first-run wizard.  Two stages:
#   build    runs kingres/packaging/build/build.sh (the release recipe) in
#            an Ubuntu 24.04 build environment;
#   runtime  a minimal Ubuntu 24.04 with only the run-time libraries, a
#            non-root user and the installation tree.
#
# One image per PostgreSQL major: the major is the one of the source tree in the
# build context (see build/source-info.sh), and the image is tagged
# kingres:<version>-pg<major>.  Build it with build-image.sh, which reads the
# version, the PostgreSQL version and the major from the context and passes
# them as build arguments; the build stops if they differ from what the
# release recipe found in the tree, so a wrong tag or label cannot be made.
#   kingres/packaging/docker/build-image.sh --context DIR
#
# The base image is pinned by digest for reproducibility.  To move to a newer
# Ubuntu 24.04 build, pull "ubuntu:24.04", read its digest with
#   docker image inspect ubuntu:24.04 --format '{{index .RepoDigests 0}}'
# and change the default below in a reviewed commit (apt packages are not
# pinned: they are the security updates of that Ubuntu release).
ARG UBUNTU_IMAGE=ubuntu:24.04@sha256:2198e4c65076e9cb0b3d695219df667c0e3b0072da64ca3c2648aca17dcecaf5

# ------------------------------------------------------------------ build
FROM ${UBUNTU_IMAGE} AS build
ENV DEBIAN_FRONTEND=noninteractive
# The packages of the build stage come from a dated snapshot of the Ubuntu archive (snapshot.ubuntu.com), not from the archive of the day, so that the compiler, the linker
# and the libraries that make the bytes of the server and of the bundled extensions are the same in every build of one recipe.  Moving to a newer snapshot is a reviewed
# change of this date, followed by a new run of the tests and, for the extensions, new digests in the registry (docs/dev/building-extensions.md).
ARG UBUNTU_SNAPSHOT=20261128T000000Z
# The snapshot mirror answers 503 for single files now and then, and a 30-minute build must not die of it: apt retries every download five times (Acquire::Retries, in the
# apt configuration that is written with the source, and on the command line of the first step, which runs before that file exists), and the update and the install are
# repeated as a whole up to three times with a pause (an install is safe to repeat).  There is no --fix-missing: a package that cannot be had still fails the step, and the
# set of packages is the one of the command line.
RUN retry() { n=0; until "$@"; do n=$((n + 1)); if [ "${n}" -ge 3 ]; then return 1; fi; echo "retrying after a failed step (${n} of 2)" >&2; sleep 20; done; } \
 && retry apt-get -o Acquire::Retries=5 update && retry apt-get -o Acquire::Retries=5 install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/* \
 && printf 'Types: deb\nURIs: https://snapshot.ubuntu.com/ubuntu/%s\nSuites: noble noble-updates noble-security\nComponents: main universe\nSigned-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg\n' "${UBUNTU_SNAPSHOT}" >/etc/apt/sources.list.d/ubuntu.sources \
 && printf 'Acquire::Check-Valid-Until "false";\nAcquire::Retries "5";\n' >/etc/apt/apt.conf.d/99snapshot \
 && printf 'Package: *\nPin: origin "snapshot.ubuntu.com"\nPin-Priority: 1001\n' >/etc/apt/preferences.d/99snapshot
# The first step installs ca-certificates from the archive of the day (the snapshot is reached over https, which needs them), and that archive can be newer than the snapshot:
# it brought libssl3t64 in at a newer version than the snapshot has, and libssl-dev, which depends on the exact version of the snapshot, then could not be installed on a clean
# cache ("held broken packages"; apt never lowers an installed package on its own, even to the version of a repository with a higher priority, unless that priority is above 1000).
# The pin of 1001 on the snapshot (above) together with --allow-downgrades (below) takes such packages back to the version of the snapshot, so every package of the build stage is
# the one of the snapshot and no other (the date stays, and with it the bytes of the compiler and the digests of the extensions).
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

# The pinned Go and Node.js (checksum-verified); a separate layer so that a
# source change does not download them again.
COPY kingres/packaging/build/versions.env kingres/packaging/build/toolchain.sh /opt/kingres-build/
RUN bash /opt/kingres-build/toolchain.sh /opt/kingres-toolchain
ENV PATH=/opt/kingres-toolchain/go/bin:/opt/kingres-toolchain/node/bin:${PATH}

COPY . /src
ARG SOURCE_DATE_EPOCH
# The bundled third-party extensions (pgvector, pg_cron, pgaudit) are built inside this recipe, from their pinned sources, and their digests are the ones of
# the registry; "--build-arg KINGRES_EXT_ALLOW_UNPINNED=1" reads the digests of a new version instead of failing (never an image that is released; see
# docs/dev/building-extensions.md, "Pinning the digests").
ARG KINGRES_EXT_ALLOW_UNPINNED=
# The number of parallel compile jobs (default: every CPU); KINGRES_IMAGE_JOBS=8 build-image.sh keeps a shared machine usable.
ARG JOBS=
# The unprivileged user that builds and tests the bundled extensions (build.sh runs that step as this user when it is root; KINGRES_EXT_OFFLINE cuts the build from the network where
# the kernel allows a user namespace).
RUN useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin kingres-ext
# The source archives of those extensions: with EXT_SOURCES=cache (build-image.sh always says so) they are the files that
# extensions/fetch-sources.sh fetched and checked on the build host BEFORE this build and that build-image.sh put into the context
# (.kingres-ext-cache/<sha256>.tar.gz).  The build then downloads nothing for them and stops at once when one is missing, and
# build-extension.sh checks every archive again (SHA-256, commit, entries) before it extracts it.  EXT_SOURCES=download (the
# default of a plain "docker build") downloads them here, as before.
ARG EXT_SOURCES=download
# KINGRES_NO_UPGRADE_HELPER=1: the image does not carry the root-owned upgrade helper of the console upgrade (it has no systemd and no package manager of its own to run; phase 19 design, section 12).
RUN if [ "${EXT_SOURCES}" = cache ]; then export KINGRES_EXT_CACHE=/src/.kingres-ext-cache KINGRES_EXT_NO_DOWNLOAD=1; \
    elif [ "${EXT_SOURCES}" != download ]; then echo "EXT_SOURCES must be cache or download" >&2; exit 1; fi \
 && KINGRES_NO_UPGRADE_HELPER=1 KINGRES_EXT_BUILD_USER=kingres-ext KINGRES_EXT_OFFLINE=1 KINGRES_BUILD_AS_ROOT=1 bash /src/kingres/packaging/build/build.sh \
        --src /src --work /work --jobs "${JOBS:-$(nproc)}"

# The identity the caller states (build-image.sh derives it from the same
# tree) must be what the recipe found.  Declared after the build so that it
# does not invalidate the cached build.
ARG VERSION
ARG PG_VERSION
ARG PG_MAJOR
RUN if [ -z "${VERSION}" ] || [ -z "${PG_VERSION}" ] || [ -z "${PG_MAJOR}" ]; then \
        echo "build the image with kingres/packaging/docker/build-image.sh: it passes VERSION, PG_VERSION and PG_MAJOR" >&2; exit 1; fi \
 && if [ "${VERSION}" != "$(cat /work/info/version)" ] \
    || [ "${PG_VERSION}" != "$(cat /work/info/pg-version)" ] \
    || [ "${PG_MAJOR}" != "$(cat /work/info/pg-major)" ]; then \
        echo "build arguments ${VERSION} ${PG_VERSION} ${PG_MAJOR} differ from the source tree: $(cat /work/info/version) $(cat /work/info/pg-version) $(cat /work/info/pg-major)" >&2; exit 1; fi

# ---------------------------------------------------------------- runtime
FROM ${UBUNTU_IMAGE} AS runtime
ENV DEBIAN_FRONTEND=noninteractive

# Run-time packages: exactly what dpkg-shlibdeps found for the installed
# programs (version constraints and alternatives removed), plus tzdata (time
# zone rules), tini (reaps the instances kingresd starts) and CA certificates.
COPY --from=build /work/info/shlibs.depends /tmp/shlibs.depends
RUN retry() { n=0; until "$@"; do n=$((n + 1)); if [ "${n}" -ge 3 ]; then return 1; fi; echo "retrying after a failed step (${n} of 2)" >&2; sleep 20; done; } \
 && ! grep -q '^#' /tmp/shlibs.depends \
 && retry apt-get -o Acquire::Retries=5 update \
 && packages="$(sed -e 's/([^)]*)//g' -e 's/|[^,]*//g' -e 's/,/ /g' /tmp/shlibs.depends)" \
 && retry apt-get -o Acquire::Retries=5 install -y --no-install-recommends ${packages} tzdata tini ca-certificates \
 && rm -rf /var/lib/apt/lists/* /tmp/shlibs.depends

# The libc locale en_US.UTF-8. The Ubuntu base image has only C, C.utf8 and POSIX, so a database made with
# lcCollate/lcCtype en_US.utf8 failed ("invalid LC_COLLATE locale name") and a database moved from a PostgreSQL that uses that locale
# changed its sort order. The locale is compiled into its own directory (--no-archive) and the `locales` package, which is only the
# source of the compile, is removed again: about 3 MB stay. No LANG is set; the default of a new database does not change.
RUN retry() { n=0; until "$@"; do n=$((n + 1)); if [ "${n}" -ge 3 ]; then return 1; fi; echo "retrying after a failed step (${n} of 2)" >&2; sleep 20; done; } \
 && retry apt-get -o Acquire::Retries=5 update \
 && retry apt-get -o Acquire::Retries=5 install -y --no-install-recommends locales \
 && localedef --no-archive -i en_US -f UTF-8 en_US.UTF-8 \
 && apt-get purge -y locales \
 && rm -rf /var/lib/apt/lists/* \
 && locale -a | grep -qx en_US.utf8 \
 && LC_ALL=en_US.utf8 locale charmap | grep -qx UTF-8

# A fixed uid/gid so that bind-mounted volumes can be prepared on the host.
RUN groupadd --gid 10001 kingres \
 && useradd --uid 10001 --gid kingres --home-dir /var/lib/kingres \
        --no-create-home --shell /usr/sbin/nologin kingres \
 && install -d -o kingres -g kingres -m 0750 /var/lib/kingres \
 && install -d -o kingres -g kingres -m 0700 /var/lib/kingres/secrets

COPY --from=build /work/stage/opt/kingres /opt/kingres
# The release keys of the project (ADR 0039, ADR 0080): the image has no upgrade helper, and kingresd reads these files itself for the key state of the server, as
# it reads the keys that the helper of a package server reports. Everything on the path is made root-owned and not writable by others, so that the check of kingresd
# (the directory, each of its parents and each file) accepts it, and a build without a key fails here and not at an upgrade.
RUN chown root:root /opt/kingres /opt/kingres/share \
 && chmod 0755 /opt/kingres /opt/kingres/share \
 && chown -R root:root /opt/kingres/share/release-keys \
 && chmod 0755 /opt/kingres/share/release-keys \
 && find /opt/kingres/share/release-keys -type f -exec chmod 0644 {} + \
 && ls /opt/kingres/share/release-keys/*.key >/dev/null \
 && test ! -e /opt/kingres/bin/kingres-upgrade-helper \
 && printf 'image\n' >/opt/kingres/share/IMAGE-BUILD \
 && chown root:root /opt/kingres/share/IMAGE-BUILD \
 && chmod 0644 /opt/kingres/share/IMAGE-BUILD
# IMAGE-BUILD is the build marker of the official image: kingresd reads the shipped key files itself only where this marker is and the upgrade helper is not (a package
# server in a container has its helper, and its helper is the authority for its key set).
# The PAM service of the pam method: denies everything until the operator replaces it (phase 16).
COPY --from=build /src/kingres/packaging/deb/kingres.pam /etc/pam.d/kingres
# Licences: the text of the AGPL, the lists of the third-party modules and the
# copyright file that says which licence covers which files (the same one as in
# the Debian package).
COPY --from=build /work/info/doc/ /usr/share/doc/kingres/
COPY kingres/packaging/deb/copyright /usr/share/doc/kingres/copyright
# Licences: the text of the AGPL, the lists of third-party modules and the
# copyright file that says which licence covers which files (the same one as
# in the Debian package).
COPY --from=build /work/info/doc/ /usr/share/doc/kingres/
COPY kingres/packaging/deb/copyright /usr/share/doc/kingres/copyright
COPY kingres/packaging/docker/entrypoint.sh /usr/local/bin/kingres-entrypoint
COPY kingres/packaging/docker/healthcheck.sh /usr/local/bin/kingres-healthcheck
RUN chmod 0755 /usr/local/bin/kingres-entrypoint /usr/local/bin/kingres-healthcheck

# No secrets here: the setup token is created at first start in the volume,
# the administrator is created in the wizard.
#   KINGRES_ALLOW_REMOTE_SETUP  the panel listens on 0.0.0.0 (a published port
#                               must reach it), so setup calls from other
#                               addresses are allowed; the setup token is still
#                               required.  Publish the port to 127.0.0.1 unless
#                               you mean otherwise.
#   KINGRES_PG_LISTEN           the instance accepts TCP on all interfaces of
#                               the container; pg_hba.conf (managed by kingresd)
#                               decides who may log in.
# The instance's data and Unix sockets live in the volume
# (/var/lib/kingres/instances/1/pgdata, /var/lib/kingres/run/1).  The entrypoint removes the sockets and their lock files at every start of the container
# (the processes that wrote them are gone, and process ids start again from 1: issue 65).
# KINGRES_PACKAGING=image says how this server is installed (design K21-C8, phase
# 19 A2): kingresd will report it in the field that phase 19 adds; nothing reads
# it yet. KINGRES_INTERNAL_LISTEN (the REST port plus one, 0.0.0.0:8092) is not
# set here: a cluster needs it, as compose.yaml and the Helm chart set it.
ENV KINGRES_LISTEN=0.0.0.0:8091 \
    KINGRES_ALLOW_REMOTE_SETUP=true \
    KINGRES_PG_LISTEN=0.0.0.0 \
    KINGRES_PG_PORT=5432 \
    KINGRES_DATA_DIR=/var/lib/kingres \
    KINGRES_LOG_FORMAT=json \
    KINGRES_PACKAGING=image \
    KINGRES_PG_BIN_DIR=/opt/kingres/bin \
    PATH=/opt/kingres/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

# The labels say which major this image is.  The licence expression covers what
# the image contains: KingresDB's own code under the AGPL, PostgreSQL's under the
# PostgreSQL License (/usr/share/doc/kingres/copyright has the details).
ARG VERSION
ARG PG_VERSION
ARG PG_MAJOR
ARG REVISION=unknown
ARG KINGRES_EXT_ALLOW_UNPINNED=
# The number of parallel compile jobs (default: every CPU); KINGRES_IMAGE_JOBS=8 build-image.sh keeps a shared machine usable.
ARG JOBS=
LABEL org.opencontainers.image.title="KingresDB" \
      org.opencontainers.image.description="KingresDB node with the management panel, on PostgreSQL ${PG_MAJOR}" \
      org.opencontainers.image.version="${VERSION}-pg${PG_MAJOR}" \
      org.opencontainers.image.revision="${REVISION}" \
      org.opencontainers.image.source="https://github.com/KingresDB/Kingres" \
      org.opencontainers.image.vendor="RooyeKhat Media Co" \
      org.opencontainers.image.licenses="AGPL-3.0-only AND PostgreSQL" \
      org.kingres.version="${VERSION}" \
      org.kingres.postgresql.version="${PG_VERSION}" \
      org.kingres.postgresql.major="${PG_MAJOR}" \
      org.kingres.extensions.unpinned="${KINGRES_EXT_ALLOW_UNPINNED:+true}"

USER kingres:kingres
WORKDIR /var/lib/kingres
VOLUME ["/var/lib/kingres"]
EXPOSE 8091 5432
# Stopping shuts the database down first (see entrypoint.sh): give it time,
# e.g. docker run --stop-timeout 120 (compose.yaml does).
STOPSIGNAL SIGTERM
HEALTHCHECK --interval=15s --timeout=5s --start-period=20s --retries=3 \
    CMD ["/usr/local/bin/kingres-healthcheck"]
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/kingres-entrypoint"]
CMD []

# ------------------------------------------------------------------- full
# The image with the optional packages (phase 16, design 3.5; owner decision Q3): the plain image plus PL/Python, PL/Perl and JIT, with their own run-time
# libraries (the lists that dpkg-shlibdeps made for each optional package) and the Perl interpreter and modules that PL/Perl loads when it runs. kingres-dev is not in
# it. Built FROM the plain image, so the layers of the main package are shared and its files are the same bytes in both. Tag: kingres:<version>-pg<major>-full.
# The files of share/packages/<name>.json come with the files of each package: kingresd lists them as the optional packages of the server.
FROM runtime AS full
USER root
COPY --from=build /work/info/shlibs.plpython.depends /work/info/shlibs.plperl.depends /work/info/shlibs.jit.depends /tmp/
RUN retry() { n=0; until "$@"; do n=$((n + 1)); if [ "${n}" -ge 3 ]; then return 1; fi; echo "retrying after a failed step (${n} of 2)" >&2; sleep 20; done; } \
 && ! grep -q '^#' /tmp/shlibs.plpython.depends /tmp/shlibs.plperl.depends /tmp/shlibs.jit.depends \
 && retry apt-get -o Acquire::Retries=5 update \
 && packages="$(cat /tmp/shlibs.plpython.depends /tmp/shlibs.plperl.depends /tmp/shlibs.jit.depends | sed -e 's/([^)]*)//g' -e 's/|[^,]*//g' | tr ',' '\n' | sed 's/^ *//; s/ *$//' | sort -u | tr '\n' ' ')" \
 && retry apt-get -o Acquire::Retries=5 install -y --no-install-recommends ${packages} perl \
 && rm -rf /var/lib/apt/lists/* /tmp/shlibs.*.depends
COPY --from=build /work/stage-plpython/opt/kingres /opt/kingres
COPY --from=build /work/stage-plperl/opt/kingres /opt/kingres
COPY --from=build /work/stage-jit/opt/kingres /opt/kingres
ARG VERSION
ARG PG_MAJOR
LABEL org.opencontainers.image.version="${VERSION}-pg${PG_MAJOR}-full" \
      org.kingres.image.variant="full"
USER kingres:kingres

# ------------------------------------------------------------------ plain
# The default target: the image without the interpreters and JIT (kingres:<version>-pg<major>), the image of the earlier releases plus the three authentication methods.
FROM runtime AS plain
LABEL org.kingres.image.variant="plain"
