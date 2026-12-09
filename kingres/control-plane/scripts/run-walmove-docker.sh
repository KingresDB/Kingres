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
#   TEST_REGEXP names ONE test (for example '^TestWalMoveHappyPathSync$'): the WAL directories of the volume are emptied only when the container starts, so a
#   second test in the same container finds the files of the first and is refused with wal_directory_unusable (not_empty). Run the tests one container each.
#
#   --bin DIR     holds cluster.test (go test -c ./internal/clustertest for linux/amd64), kingresd (built with -tags kingres_testhooks) and,
#                 optionally, kingres-watchdog
#   --pg DIR      an installation of PostgreSQL with the four extensions of this tree (a private copy: it is mounted read-only)
#   --prefix      the name of the image, the volume and the container (default kingres-walmove); nothing else is touched
#   --ports BASE  the first of the 200 ports a run takes (default 57200 for 18 and 57300 for 19)
#   --port-range "LO HI"  sets net.ipv4.ip_local_port_range of the container (default "32768 49151"; "none" keeps the kernel's 32768-60999). The ports of a run (57200 and up) lie inside the kernel's range, so
#                 the source port of a connection on the loopback can take the port of an instance a moment before it binds it (the intermittent
#                 failure that kingres/docs/worklog.md 2026-12-04 describes); the default range ends below the ports of every run (the ports of a run must stay above 49151), which rules that out.
#   --evidence DIR  a directory of the machine (it must exist) that is mounted at /evidence. The whole output of the test is written to DIR/test.log, and
#                 when the test fails inside.sh also copies out of the test root (the container is removed): for every server the log of kingresd, the
#                 log and startup log of every instance, the lease directory with its fence and wait markers, the fault directory, the settings, and
#                 the memory counters of the container (DIR/cgroup-memory.txt). Everything copied there is readable and removable by every user, so that the user of the machine (whatever its uid) can use and delete it. Without it nothing is kept. The test root is then kept (KINGRES_TEST_KEEP=1).
#                 The evidence can hold settings, service passwords, certificates and private keys of the test cluster (the data directories of the servers):#                 keep it private and do not share it, in an issue or elsewhere, without going through it.
# The container has --memory 2g and the capability SYS_ADMIN (for the mount namespaces of the servers). It is removed when the run ends.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
bin="" pg="" major="" prefix="kingres-walmove" ports="" evidence="" portrange="32768 49151"
while [ "$#" -gt 0 ]; do
    case "$1" in
        --bin) bin="$2"; shift 2 ;;
        --pg) pg="$2"; shift 2 ;;
        --major) major="$2"; shift 2 ;;
        --prefix) prefix="$2"; shift 2 ;;
        --ports) ports="$2"; shift 2 ;;
        --evidence) evidence="$2"; shift 2 ;;
        --port-range) portrange="$2"; shift 2 ;;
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
# mktemp -d makes the stage 0700: the user of the container (uid 1000) must be able to read it also when the user of the machine has another uid
chmod 0755 "${stage}" "${stage}"/*
name="${prefix}-run"
docker rm -f "${name}" >/dev/null 2>&1 || true
evmount=()
[ -z "${evidence}" ] || { [ -d "${evidence}" ] || { echo "--evidence: ${evidence} is not a directory" >&2; exit 2; }; chmod 0777 "${evidence}"; evmount=(-v "${evidence}:/evidence"); }
rangeopt=()
[ "${portrange}" = none ] || rangeopt=(--sysctl "net.ipv4.ip_local_port_range=${portrange}")
docker run --rm --name "${name}" "${rangeopt[@]}" --memory 2g --memory-swap 2g --cap-add SYS_ADMIN --security-opt apparmor=unconfined --user kingres \
    -v "${prefix}-work:/work" -v "${pg}:/opt/pg${major}:ro" -v "${stage}:/opt/kw:ro" "${evmount[@]}" --entrypoint /opt/kw/inside.sh \
    "${image}" "${major}" "${ports}" -test.run "${re}"
