#!/usr/bin/env bash
#
# kingres/bench/rig/describe-run.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# What identifies a comparison run besides the machine (rig/describe.sh): the image of the build under test and the images and tools around it, by id and by
# digest where the registry gave one, the settings that every system shares, the scripts' own revision, and the limits of the containers. Everything is
# measured from the running machine and printed as key=value lines; nothing is guessed. Read-only (it asks docker and reads files).
#
# Usage: describe-run.sh IMAGE SYSTEMS_DIR [KINGRES_BENCH_BINARY]

set -euo pipefail
# shellcheck source=go-ahead.sh
. "$(dirname "${BASH_SOURCE[0]}")/go-ahead.sh"
bench_require_go # it starts short containers to read the versions
image="${1:?image}"
sysdir="${2:?systems dir}"
bin="${3:-}"
kv() { printf '%s=%s\n' "$1" "$2"; }
repo="$(cd "${sysdir}/.." && pwd)"

kv build_image "${image}"
kv build_image_id "$(docker image inspect -f '{{.Id}}' "${image}")"
kv build_image_repo_digests "$(docker image inspect -f '{{range .RepoDigests}}{{.}} {{end}}' "${image}")"
kv build_image_created "$(docker image inspect -f '{{.Created}}' "${image}")"
kv build_image_labels "$(docker image inspect -f '{{json .Config.Labels}}' "${image}")"
kv postgres_version "$(docker run --rm --entrypoint postgres "${image}" --version 2>/dev/null || echo unavailable)"
kv pgbench_version "$(docker run --rm --entrypoint pgbench "${image}" --version 2>/dev/null || echo unavailable)"
kv psql_version "$(docker run --rm --entrypoint psql "${image}" --version 2>/dev/null || echo unavailable)"
# shellcheck disable=SC1091
etcd="$(sed -n 's/^ETCD_IMAGE=//p' "${sysdir}/versions.lock")"
kv etcd_image "${etcd}"
kv etcd_image_id "$(docker image inspect -f '{{.Id}}' "${etcd}" 2>/dev/null || echo not-pulled)"
kv etcd_image_repo_digests "$(docker image inspect -f '{{range .RepoDigests}}{{.}} {{end}}' "${etcd}" 2>/dev/null || echo none)"
id12="$(docker image inspect -f '{{.Id}}' "${image}" | sed 's/^sha256://' | cut -c1-12)"
pat="kgb-patroni:${id12}"
kv patroni_image "${pat}"
kv patroni_image_id "$(docker image inspect -f '{{.Id}}' "${pat}" 2>/dev/null || echo not-built)"
kv patroni_pip_freeze "$(docker run --rm --entrypoint cat "${pat}" /opt/patroni/requirements.frozen 2>/dev/null | tr '\n' ' ' || echo unavailable)"
kv patroni_apt_packages "$(docker run --rm --entrypoint dpkg-query "${pat}" -W -f '${Package}=${Version}\n' python3 python3-venv ca-certificates curl iproute2 procps 2>/dev/null | tr '\n' ' ' || echo unavailable)"
hap="$(sed -n 's/^HAPROXY_IMAGE=//p' "${sysdir}/versions.lock")"
kv haproxy_image "${hap}"
kv haproxy_image_id "$(docker image inspect -f '{{.Id}}' "${hap}" 2>/dev/null || echo not-pulled)"
kv haproxy_image_repo_digests "$(docker image inspect -f '{{range .RepoDigests}}{{.}} {{end}}' "${hap}" 2>/dev/null || echo none)"
kv versions_lock_sha256 "$(sha256sum "${sysdir}/versions.lock" | cut -d' ' -f1)"
kv pg_common_conf_sha256 "$(sha256sum "${sysdir}/pg-common.conf" | cut -d' ' -f1)"
kv docker_server "$(docker version --format '{{.Server.Version}}' 2>/dev/null || echo unknown)"
kv docker_client "$(docker version --format '{{.Client.Version}}' 2>/dev/null || echo unknown)"
kv docker_runtime "$(docker info --format '{{.DefaultRuntime}} {{.Driver}} cgroup-{{.CgroupVersion}}' 2>/dev/null || echo unknown)"
kv docker_server_cpus "$(docker info --format '{{.NCPU}}' 2>/dev/null || echo unknown)"
kv docker_server_mem_bytes "$(docker info --format '{{.MemTotal}}' 2>/dev/null || echo unknown)"
kv limits_server "memory=${KGB_SERVER_MEM:-6g} cpus=${KGB_SERVER_CPUS:-5}"
kv limits_client "memory=${KGB_CLIENT_MEM:-3g} cpus=${KGB_CLIENT_CPUS:-6}"
kv pinned_cpus "${KGB_PIN:-0}"
rev="${KGB_REPO_REVISION:-$(git -C "${repo}" rev-parse HEAD 2>/dev/null || echo unavailable)}" # a worktree seen from WSL has no usable git: the caller may name the revision
kv repository_revision "${rev}"
kv repository_dirty "$(if ! git -C "${repo}" rev-parse HEAD >/dev/null 2>&1; then echo unknown; elif [ -n "$(git -C "${repo}" status --porcelain -- . 2>/dev/null)" ]; then echo yes; else echo no; fi)"
kv scripts_sha256 "$(cd "${repo}" && find . -type f \( -name '*.sh' -o -name '*.sql' -o -name '*.conf' -o -name '*.plan' -o -name 'Dockerfile*' -o -name 'versions.lock' \) -not -path './test/*' | LC_ALL=C sort | xargs sha256sum | sha256sum | cut -d' ' -f1)"
if [ -n "${bin}" ] && [ -f "${bin}" ]; then kv kingres_bench_sha256 "$(sha256sum "${bin}" | cut -d' ' -f1)"; fi
kv timestamp_utc "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
