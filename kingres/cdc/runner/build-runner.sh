#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/cdc/runner/build-runner.sh
#
# Builds the runner (phase 25) with Maven in the pinned JDK 21 container image and checks the class path against
# the lock file: every jar of the resolution must be in cdc-runner.lock with the same SHA-256 and an accepted
# licence (tools/lock.py).  Output: OUT/kingres-cdc-runner.jar and OUT/lib/*.jar (the connectors' own jars, no
# driver of Oracle, IBM or MySQL).
#
# Usage: build-runner.sh --out DIR [--work DIR] [--update-lock]
#   --work    a scratch directory (a copy of this directory is built there; default: a new directory under OUT)
#   --update-lock  rewrite cdc-runner.lock and cdc-runner.spdx instead of checking them (a reviewed change)
# Needs: docker (or podman via DOCKER=podman), python3.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
out="" work="" update=0
while [ "$#" -gt 0 ]; do
    case "$1" in
        --out) out="$2"; shift 2 ;;
        --work) work="$2"; shift 2 ;;
        --update-lock) update=1; shift ;;
        *) echo "build-runner.sh: unknown argument $1" >&2; exit 2 ;;
    esac
done
[ -n "${out}" ] || { echo "build-runner.sh: --out is required" >&2; exit 2; }
mkdir -p "${out}"
out="$(cd "${out}" && pwd)"
[ -n "${work}" ] || work="${out}/work"
mkdir -p "${work}/m2" "${work}/src"
work="$(cd "${work}" && pwd)"
cp -r "${here}/pom.xml" "${here}/src" "${work}/src/"
docker="${DOCKER:-docker}"
# maven:3-eclipse-temurin-21 as pulled on 2026-12-12, pinned by digest so that the build tool is the same every time
image="${CDC_BUILD_IMAGE:-maven@sha256:cb4a3b073836d89b4d9d5589abac7d3d4bf1fc68fb748a8aae5c5b31ae877f9c}"
run() {
    "${docker}" run --rm -u "$(id -u):$(id -g)" -e HOME=/tmp/h -v "${work}/src:/w" -v "${work}/m2:/tmp/h/.m2" -w /w "${image}" "$@"
}
run mvn -B -q package -DskipTests
run mvn -B -q dependency:copy-dependencies -DoutputDirectory=/w/target/lib
run mvn -B -q dependency:list -DoutputAbsoluteArtifactFilename=true -DoutputFile=/w/deplist.txt
sed -i "s|/tmp/h/.m2|${work}/m2|" "${work}/src/deplist.txt"
if [ "${update}" = 1 ]; then
    python3 "${here}/tools/lock.py" generate "${work}/src/deplist.txt" "${here}/cdc-runner.lock" "${here}/cdc-runner.spdx"
else
    python3 "${here}/tools/lock.py" check "${work}/src/deplist.txt" "${here}/cdc-runner.lock"
fi
mkdir -p "${out}/lib"
cp "${work}/src/target/kingres-cdc-runner-"*.jar "${out}/kingres-cdc-runner.jar"
cp "${work}/src/target/lib/"*.jar "${out}/lib/"
echo "runner built in ${out}"
