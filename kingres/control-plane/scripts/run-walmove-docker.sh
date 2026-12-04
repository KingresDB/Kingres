#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/control-plane/scripts/run-walmove-docker.sh
#
# The cluster tests of the WAL move (internal/clustertest/walmove_linux_test.go) need a WAL root that is a real mount point on every server. They run in a
# container: three or more kingresd on one machine each get their own mount namespace with a directory of a Docker volume mounted at
# /var/lib/kingres/wal (walmove-docker/kingresd-wrap), so nothing is mounted on the machine itself.
#
#   run-walmove-docker.sh --bin DIR --pg DIR --major 18|19 [--prefix NAME] [--ports BASE] TEST_REGEXP
#
#   --bin DIR     holds cluster.test (go test -c ./internal/clustertest for linux/amd64), kingresd (built with -tags kingres_testhooks) and,
#                 optionally, kingres-watchdog
#   --pg DIR      an installation of PostgreSQL with the four extensions of this tree (a private copy: it is mounted read-only)
#   --prefix      the name of the image, the volume and the container (default kingres-walmove); nothing else is touched
#   --ports BASE  the first of the 200 ports a run takes (default 57200 for 18 and 57300 for 19)
# The container has --memory 2g and the capability SYS_ADMIN (for the mount namespaces of the servers). It is removed when the run ends.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
bin="" pg="" major="" prefix="kingres-walmove" ports=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        --bin) bin="$2"; shift 2 ;;
        --pg) pg="$2"; shift 2 ;;
        --major) major="$2"; shift 2 ;;
        --prefix) prefix="$2"; shift 2 ;;
        --ports) ports="$2"; shift 2 ;;
        *) break ;;
    esac
done
re="${1:?a test regular expression is required}"
[ -f "${bin}/cluster.test" ] && [ -f "${bin}/kingresd" ] && [ -d "${pg}/bin" ] && [ -n "${major}" ] || { echo "usage: see the head of this file" >&2; exit 2; }
[ -n "${ports}" ] || { [ "${major}" = 18 ] && ports=57200 || ports=57300; }

image="${prefix}-base:1"
docker image inspect "${image}" >/dev/null 2>&1 || docker build -q -t "${image}" "${here}/walmove-docker" >/dev/null
stage="$(mktemp -d)"
chmod 0755 "${stage}"
trap 'rm -rf "${stage}"' EXIT
cp "${bin}/cluster.test" "${stage}/cluster.test"
cp "${bin}/kingresd" "${stage}/kingresd.real"
[ -f "${bin}/kingres-watchdog" ] && cp "${bin}/kingres-watchdog" "${stage}/kingres-watchdog"
cp "${here}/walmove-docker/kingresd-wrap" "${stage}/kingresd"
cp "${here}/walmove-docker/inside.sh" "${stage}/inside.sh"
chmod 0755 "${stage}"/*
name="${prefix}-run"
docker rm -f "${name}" >/dev/null 2>&1 || true
docker run --rm --name "${name}" --memory 2g --memory-swap 2g --cap-add SYS_ADMIN --security-opt apparmor=unconfined --user kingres \
    -v "${prefix}-work:/work" -v "${pg}:/opt/pg${major}:ro" -v "${stage}:/opt/kw:ro" --entrypoint /opt/kw/inside.sh \
    "${image}" "${major}" "${ports}" -test.run "${re}"
