#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/cdc/build-cdc-runner-image.sh: builds the runner image kingres/cdc-runner:<version> (change data capture on Kubernetes, ADR 0086):
# the sidecar of every server pod.  One image for both PostgreSQL majors; amd64 only.  Built from the same package root as the -cdc image variant.
# Usage: build-cdc-runner-image.sh (--deb kingres-cdc_<v>_amd64.deb | --root DIR) --version V [--tag kingres/cdc-runner:V] [--go GO]
#   --deb      the package of either major (the runner files are the same in both)
#   --root     a package root that build-cdc-deb.sh --root-only made (or the /opt/kingres-cdc, /usr/share/doc/kingres-cdc and /etc/kingres/cdc-runner.conf of an image)
#   --version  the release version; it is written into the image and its labels
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
deb="" root="" version="" tag="" go="go"
while [ "$#" -gt 0 ]; do
    case "$1" in
        --deb) deb="$2"; shift 2 ;; --root) root="$2"; shift 2 ;; --version) version="$2"; shift 2 ;; --tag) tag="$2"; shift 2 ;; --go) go="$2"; shift 2 ;;
        *) echo "build-cdc-runner-image.sh: unknown argument $1" >&2; exit 2 ;;
    esac
done
[ -n "${version}" ] || { echo "build-cdc-runner-image.sh: --version is required" >&2; exit 2; }
{ [ -f "${deb}" ] || [ -d "${root}" ]; } || { echo "build-cdc-runner-image.sh: --deb or --root is required" >&2; exit 2; }
[ -n "${tag}" ] || tag="kingres/cdc-runner:${version}"
ctx="$(mktemp -d)"
trap 'rm -rf "${ctx}"' EXIT
if [ -f "${deb}" ]; then
    mkdir -p "${ctx}/cdc-root"
    dpkg-deb -x "${deb}" "${ctx}/cdc-root"
else
    mkdir -p "${ctx}/cdc-root"
    cp -a "${root}/." "${ctx}/cdc-root/"
fi
for p in opt/kingres-cdc/jre/bin/java opt/kingres-cdc/bin/kingres-cdc-runner usr/share/doc/kingres-cdc etc/kingres/cdc-runner.conf; do
    [ -e "${ctx}/cdc-root/${p}" ] || { echo "build-cdc-runner-image.sh: the package root has no ${p}" >&2; exit 1; }
done
# the scripts and the configuration of THIS tree replace the ones of the package, so that the image carries the current -no-drop launcher and driver script
install -m 0755 "${here}/kingres-cdc-runner" "${here}/kingres-cdc-driver" "${ctx}/cdc-root/opt/kingres-cdc/bin/"
( cd "${here}/launcher" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 "${go}" build -trimpath -ldflags="-s -w -X main.version=${version}" -o "${ctx}/kingres-cdc-launcher" . \
    && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 "${go}" build -trimpath -ldflags='-s -w' -o "${ctx}/kingres-cdc-fetch-drivers" ./fetch )
docker build --build-arg VERSION="${version}" -f "${here}/../docker/Dockerfile.cdc-runner" -t "${tag}" "${ctx}"
printf 'built %s\n' "${tag}"
