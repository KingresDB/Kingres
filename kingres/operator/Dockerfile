# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# The operator image (design 18): a static binary in an empty image, with a fixed
# non-root user, no shell and no package. The binary is built outside, by
# scripts/build-image.sh, with the pinned Go, so that the build is the same on
# every machine; this file only puts it in. No CA bundle is needed: the operator
# talks to the Kubernetes API with the CA of the pod and to the servers with the
# CA of the cluster.
FROM scratch
ARG TARGETARCH
ARG VERSION
ARG REVISION=unknown
COPY kingres-operator-${TARGETARCH} /kingres-operator
LABEL org.opencontainers.image.title="KingresDB operator" \
      org.opencontainers.image.description="The operator of KingresDB on Kubernetes" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}" \
      org.opencontainers.image.source="https://github.com/KingresDB/Kingres" \
      org.opencontainers.image.vendor="RooyeKhat Media Co" \
      org.opencontainers.image.licenses="AGPL-3.0-only" \
      org.kingres.version="${VERSION}"
USER 10001:10001
ENTRYPOINT ["/kingres-operator"]
CMD ["manager"]
