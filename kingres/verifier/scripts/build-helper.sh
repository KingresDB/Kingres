#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Builds the upgrade helper (kingres-upgrade-helper, phase 19) with the same reproducible
# flags as build-one.sh.  The helper is built once for each package manager: the Debian
# build is linked with -X main.packageManager=dpkg, the RPM build with rpm; a request
# cannot choose.  kingres/packaging/build/build.sh calls this script, so the helper in a
# package is the bytes of the source tree and the pinned Go release, nothing else.
#
# Usage: scripts/build-helper.sh VERSION dpkg|rpm OUTPUT
set -euo pipefail

[ "$#" -eq 3 ] || { echo "usage: build-helper.sh VERSION dpkg|rpm OUTPUT" >&2; exit 2; }
version="$1" pm="$2" output="$3"
case "${version}" in
    *[!0-9A-Za-z._+-]*|[!0-9A-Za-z]*) echo "build-helper.sh: the version '${version}' may hold only letters, digits and . _ + - and must start with a letter or digit" >&2; exit 2 ;;
esac
case "${pm}" in dpkg|rpm) ;; *) echo "build-helper.sh: the package manager is dpkg or rpm, not '${pm}'" >&2; exit 2 ;; esac
mod="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
case "${output}" in /*) ;; *) output="$(pwd)/${output}" ;; esac

# The environment is made explicit, as in build-one.sh: nothing the caller exported can change the bytes.
unset GOFLAGS GOEXPERIMENT GOFIPS140 GODEBUG GOWORK GOPROXY GOAMD64 GOARM64 GO386 GOARM GOMIPS GOPPC64 GORISCV64 GOWASM CC CXX CGO_CFLAGS CGO_LDFLAGS
export GOENV=off CGO_ENABLED=0 GOFLAGS=-mod=readonly GOAMD64=v1 GOARM64=v8.0 GOWORK=off GOTOOLCHAIN=local
cd "${mod}"
GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false \
    -ldflags "-s -w -buildid= -X main.version=${version} -X main.packageManager=${pm}" \
    -o "${output}" ./cmd/kingres-upgrade-helper
