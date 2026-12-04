# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# The container of the cluster tests of the WAL move (phase 20; run-walmove-docker.sh). A plain Ubuntu 24.04 with the libraries of a PostgreSQL build
# of this platform, a user kingres (uid 1000) and sudo for the wrapper of kingresd, which gives every server its own mount namespace with the WAL root
# mounted (kingresd-wrap). Nothing of KingresDB is in the image: the test programs and the installation of PostgreSQL are mounted at run time.
ARG BASE_IMAGE=ubuntu:24.04
FROM ${BASE_IMAGE}
RUN apt-get update -qq \
 && apt-get install -y -qq --no-install-recommends sudo libicu74 libnuma1 liburing2 libxml2 procps util-linux ca-certificates \
 && rm -rf /var/lib/apt/lists/* \
 && (userdel -r ubuntu 2>/dev/null || true) \
 && useradd -m -u 1000 -s /bin/bash kingres \
 && mkdir -p /var/lib/kingres/wal /work /opt/kw \
 && chown kingres:kingres /work \
 && echo "kingres ALL=(root) NOPASSWD:SETENV: ALL" > /etc/sudoers.d/kw \
 && echo "Defaults !use_pty" >> /etc/sudoers.d/kw \
 && chmod 0440 /etc/sudoers.d/kw
