#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/cdc/build-cdc-image.sh: builds the image variant kingres:<version>-pgNN-cdc on top of the plain image.
# Usage: build-cdc-image.sh --deb kingres-cdc_<v>_amd64.deb --base kingres/kingres:<v>-pgNN --tag kingres/kingres:<v>-pgNN-cdc [--go GO]
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
deb="" base="" tag="" go="go"
while [ "$#" -gt 0 ]; do
    case "$1" in
        --deb) deb="$2"; shift 2 ;; --base) base="$2"; shift 2 ;; --tag) tag="$2"; shift 2 ;; --go) go="$2"; shift 2 ;;
        *) echo "build-cdc-image.sh: unknown argument $1" >&2; exit 2 ;;
    esac
done
[ -f "${deb}" ] && [ -n "${base}" ] && [ -n "${tag}" ] || { echo "build-cdc-image.sh: --deb, --base and --tag are required" >&2; exit 2; }
ctx="$(mktemp -d)"
trap 'rm -rf "${ctx}"' EXIT
mkdir -p "${ctx}/cdc-root"
dpkg-deb -x "${deb}" "${ctx}/cdc-root"
( cd "${here}/launcher" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 "${go}" build -trimpath -ldflags='-s -w' -o "${ctx}/kingres-cdc-launcher" . )
install -m 0755 "${here}/cdc-entrypoint" "${ctx}/cdc-entrypoint"
docker build --build-arg BASE="${base}" -f "${here}/../docker/Dockerfile.cdc" -t "${tag}" "${ctx}"
