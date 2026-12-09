#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-image.sh
#
# Build the container image from a clean snapshot of the repository and test
# it:
#   - the image builds (the multi-stage build runs the release recipe);
#   - a container becomes healthy and reports the node state "uninitialized";
#   - the panel's index page and favicon are served;
#   - the container runs as a non-root user, with a read-only root file system
#     and no capabilities;
#   - the setup token is written to the volume, readable only by the service
#     user, announced in the log without being printed, and survives a restart;
#   - the server binary reports the KingresDB version (initdb, start,
#     SELECT version(), CREATE EXTENSION of both extensions);
#   - no secret is baked into the image.
#
# Usage:
#   test-image.sh [--context DIR] [--rev REV] [--port PORT] [--tag TAG] [--keep]
#
#   --context DIR  build context (a clean snapshot).  Default: a snapshot of
#                  REV plus the working-tree kingres/packaging directory
#                  (so that packaging work that is not committed yet is built).
#   --rev REV      commit or branch of the default snapshot (default HEAD;
#                  kingres-18 or kingres-19 for a release).  The PostgreSQL major
#                  tested is the one of that source tree.
#   --port PORT    host port for the panel (default 58790, bound to 127.0.0.1)
#   --tag TAG      image tag (default kingres:<version>-pg<major>, the name of the
#                  release; docker/build-image.sh derives it from the tree)
#   --keep         leave the container and the volume behind
#
# Needs docker (the user must be in the docker group) and curl.

# The test commands are single-quoted on purpose: they run inside the container.
# shellcheck disable=SC2016
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "${here}/lib.sh"
# shellcheck source=flow.sh
. "${here}/flow.sh"

context=""
rev=HEAD
port=58790
tag=""
keep=0
while [ "$#" -gt 0 ]; do
    case "$1" in
        --context) context="$2"; shift 2 ;;
        --rev)     rev="$2"; shift 2 ;;
        --port)    port="$2"; shift 2 ;;
        --tag)     tag="$2"; shift 2 ;;
        --keep)    keep=1; shift ;;
        *) echo "test-image.sh: unknown argument '$1'" >&2; exit 2 ;;
    esac
done

name="kingres-image-test"
volume="kingres-image-test-data"
tmp="$(mktemp -d)"

cleanup() {
    finish_check
    if [ "${keep}" -eq 0 ]; then
        docker rm -f "${name}" >/dev/null 2>&1 || true
        docker volume rm -f "${volume}" >/dev/null 2>&1 || true
    fi
    rm -rf "${tmp}"
}
trap cleanup EXIT
docker rm -f "${name}" >/dev/null 2>&1 || true
docker volume rm -f "${volume}" >/dev/null 2>&1 || true

wait_healthy() {
    local h=starting
    for _ in $(seq 1 90); do
        h="$(docker inspect --format '{{.State.Health.Status}}' "${name}")"
        [ "${h}" = healthy ] && break
        sleep 1
    done
    printf '%s' "${h}"
}

# ------------------------------------------------------------------ build
if [ -z "${context}" ]; then
    context="${tmp}/context"
    "${here}/../build/snapshot.sh" "${context}" --rev "${rev}" --overlay kingres/packaging
fi
commit="$(cat "${context}/.kingres-commit" 2>/dev/null || echo unknown)"
# What this source tree is: nothing here is typed twice.
info="${here}/../build/source-info.sh"
kversion="$("${info}" "${context}" kingres_version)"
pg_version="$("${info}" "${context}" pg_version)"
major="$("${info}" "${context}" pg_major)"
[ -n "${tag}" ] || tag="kingres:$("${info}" "${context}" image_tag)"

note "building the image ${tag} (PostgreSQL ${pg_version}) from ${commit}"
start=$SECONDS
"${here}/../docker/build-image.sh" --context "${context}" --tag "${tag}"
echo "image build time: $((SECONDS - start)) s"
echo "image size: $(docker image inspect "${tag}" --format '{{.Size}}') bytes"

# ------------------------------------------------------------------- run
note "starting the container"
docker run --detach --name "${name}" --read-only --tmpfs /tmp --stop-timeout 120 \
    --cap-drop ALL --security-opt no-new-privileges \
    --publish "127.0.0.1:${port}:8091" --volume "${volume}:/var/lib/kingres" \
    "${tag}" >/dev/null

check_eq "container health" healthy "$(wait_healthy)"
base="http://127.0.0.1:${port}"
node_down=0
if [ "$(docker inspect --format '{{.State.Health.Status}}' "${name}")" != healthy ]; then
    node_down=1
    echo "info: the container is not healthy (state: $(docker inspect --format '{{.State.Status}}' "${name}")); its log:"
    docker logs --tail 12 "${name}" 2>&1 | cut -c1-260 || true
fi

if [ "${node_down}" -eq 0 ]; then
state="$(curl -fsS "${base}/api/v1/setup/state" || true)"
check_eq "setup state" uninitialized "$(printf '%s' "${state}" | sed -n 's/^{"state":"\([a-z]*\)".*/\1/p')"
check_eq "readiness endpoint" 200 "$(curl -s -o /dev/null -w '%{http_code}' "${base}/api/v1/readyz")"
index="$(curl -fsS "${base}/" || true)"
check "index page is the panel (HTML with a script)" grep -q '<script' <<<"${index}"
check_eq "favicon status" 200 "$(curl -s -o /dev/null -w '%{http_code}' "${base}/favicon.svg")"
check_eq "favicon type" image/svg+xml "$(curl -s -o /dev/null -w '%{content_type}' "${base}/favicon.svg" | sed 's/;.*//')"
check_eq "unknown API path is a problem, not HTML" 404 "$(curl -s -o /dev/null -w '%{http_code}' "${base}/api/v1/nope")"

note "identity and files"
check_eq "process user id" 10001 "$(docker exec "${name}" id -u)"
check_eq "setup token mode and owner" "600 kingres" \
    "$(docker exec "${name}" stat -c '%a %U' /var/lib/kingres/setup-token)"
check_eq "data directory mode and owner" "750 kingres" "$(docker exec "${name}" stat -c '%a %U' /var/lib/kingres)"
logs="$(docker logs "${name}" 2>&1)"
check "log says where the token is" grep -q 'setup-token' <<<"${logs}"
token="$(docker exec "${name}" cat /var/lib/kingres/setup-token)"
check "log does not contain the token" bash -c '! grep -qF -- "$1" <<<"$2"' _ "${token}" "${logs}"
writable="$(docker exec "${name}" find /opt/kingres /var/lib/kingres -perm -o+w ! -type l | head -1)"
check_eq "no world-writable path in the tree and the volume" "" "${writable}"

note "restart keeps the node state"
start=$SECONDS
docker restart "${name}" >/dev/null
echo "restart time: $((SECONDS - start)) s"
check_eq "healthy again after restart" healthy "$(wait_healthy)"
check "same setup token after restart" test "${token}" = "$(docker exec "${name}" cat /var/lib/kingres/setup-token)"

else
    echo "NOT RUN  panel, identity, token and restart checks (the container does not become healthy)"
fi

note "the server binary and the extensions (as the image's own user)"
smoke_out="$(docker run --rm --read-only --tmpfs /tmp --cap-drop ALL \
    --volume "${here}/pg-smoke.sh:/pg-smoke.sh:ro" --entrypoint bash "${tag}" /pg-smoke.sh /tmp/smoke 2>&1 || true)"
echo "${smoke_out}"
check_smoke_output "image" "${major}" "${smoke_out}"
check "kingres-verify runs" docker run --rm --entrypoint kingres-verify "${tag}" --help
check "kingres-cli runs" docker run --rm --entrypoint kingres-cli "${tag}" version
check "the backup helper and the PostgreSQL tools of backup and restore are in the image" docker run --rm --entrypoint sh "${tag}" -c \
    'for p in kingres-backup pg_basebackup pg_combinebackup pg_verifybackup pg_waldump; do [ -x /opt/kingres/bin/$p ] || { echo "missing $p"; exit 1; }; done; /opt/kingres/bin/kingres-backup 2>&1 | grep -q usage'
check "the image does not carry the upgrade helper or its units (a server that runs from the image is not upgraded by the console; phase 19 design, section 12)" docker run --rm --entrypoint sh "${tag}" -c '! test -e /opt/kingres/bin/kingres-upgrade-helper && ! test -e /usr/lib/systemd/system/kingres-upgrade.socket && ! test -e /usr/lib/systemd/system/kingres-upgrade@.service'
# the release keys of the project (ADR 0080): the same files as the packages ship, byte for byte, owned by root and not writable by others, with every parent of them
# also owned by root and not writable by others; kingresd of a server without a helper reads them for its key state and refuses a path that is not like this
for kf in "${here}"/../release-keys/*.key; do
    kn="$(basename "${kf}")"
    check_eq "the image holds the release key ${kn:0:12} as it is in the tree" "$(cat "${kf}")" \
        "$(docker run --rm --entrypoint cat "${tag}" "/opt/kingres/share/release-keys/${kn}")"
    check_eq "the release key ${kn:0:12} belongs to root with mode 644" "root:644" \
        "$(docker run --rm --entrypoint stat "${tag}" -c '%U:%a' "/opt/kingres/share/release-keys/${kn}")"
done
check_eq "the key directory and its parents belong to root and are not writable by others" "root:755 root:755 root:755 root:755" \
    "$(docker run --rm --entrypoint stat "${tag}" -c '%U:%a' /opt/kingres/share/release-keys /opt/kingres/share /opt/kingres /opt | tr '\n' ' ' | sed 's/ $//')"
check "nothing but release key files is in the key directory of the image" docker run --rm --entrypoint sh "${tag}" -c \
    '! ls /opt/kingres/share/release-keys | grep -qvE "^[0-9a-f]{64}\.(key|retired)$" && [ -z "$(find /opt/kingres/share/release-keys ! -user root -o -perm /022)" ]'
# the build marker of the official image (ADR 0080): kingresd reads the shipped key files itself only where this marker is and the helper binary is not
check_eq "the image has the build marker, owned by root, mode 644" "image root:644" \
    "$(docker run --rm --entrypoint sh "${tag}" -c 'printf "%s %s\n" "$(cat /opt/kingres/share/IMAGE-BUILD)" "$(stat -c %U:%a /opt/kingres/share/IMAGE-BUILD)"')"
# the real read, as the user of the container (uid 10001): the shipped key is listed as trusted, with no warning
for kf in "${here}"/../release-keys/*.key; do
    kn="$(basename "${kf}" .key)"
    check_eq "kingresd, run as the container user, reads the release key ${kn:0:12} from the image" "image-build: yes ${kn} trusted" \
        "$(docker run --rm --user 10001:10001 --entrypoint /opt/kingres/bin/kingresd "${tag}" -print-shipped-keys 2>/dev/null | tr '\n' ' ' | sed 's/ $//')"
done
check_eq "that read gives no warning" "" "$(docker run --rm --user 10001:10001 --entrypoint /opt/kingres/bin/kingresd "${tag}" -print-shipped-keys 2>&1 >/dev/null)"
if [ "${node_down}" -eq 0 ]; then
    check_eq "kingresd reports its version" "${kversion}" \
        "$(curl -fsS "${base}/api/v1/setup/state" | sed -n 's/.*"version":"\([^"]*\)".*/\1/p')"
fi

note "the image says which PostgreSQL major it is"
label() { docker image inspect "${tag}" --format "{{index .Config.Labels \"$1\"}}"; }
check_eq "label org.kingres.postgresql.major" "${major}" "$(label org.kingres.postgresql.major)"
check_eq "label org.kingres.postgresql.version" "${pg_version}" "$(label org.kingres.postgresql.version)"
check_eq "label org.kingres.version" "${kversion}" "$(label org.kingres.version)"
check_eq "label org.opencontainers.image.version" "${kversion}-pg${major}" "$(label org.opencontainers.image.version)"
check_eq "label org.opencontainers.image.source (GitHub Packages connect the image to the repository by it)" "https://github.com/KingresDB/Kingres" "$(label org.opencontainers.image.source)"
check_eq "label org.opencontainers.image.licenses" "AGPL-3.0-only AND PostgreSQL" "$(label org.opencontainers.image.licenses)"
check_eq "the server in the image is PostgreSQL ${pg_version}" "postgres (PostgreSQL) ${pg_version}" \
    "$(docker run --rm --entrypoint postgres "${tag}" --version)"
check_eq "share/BUILD-INFO says the same" "PostgreSQL: ${pg_version} (major ${major})" \
    "$(docker run --rm --entrypoint sed "${tag}" -n 's/^\(PostgreSQL: .*\)$/\1/p' /opt/kingres/share/BUILD-INFO)"

note "every KingresDB extension is installed; licences"
imgx() { docker run --rm --entrypoint "$1" "${tag}" "${@:2}"; }
check_extension_files "image" imgx
check_licence_files "image" imgx
check_auth_build "image" imgx

note "no secrets baked into the image"
env_dump="$(docker image inspect "${tag}" --format '{{json .Config.Env}}')"
check "image environment holds no password or token" bash -c '! grep -Eiq "password|secret|token=" <<<"$1"' _ "${env_dump}"
check "image contains no setup token" bash -c '! docker run --rm --entrypoint sh "$1" -c "test -e /var/lib/kingres/setup-token"' _ "${tag}"

# ----------------------------------------------------- the real thing: a cluster
if [ "${node_down}" -eq 0 ]; then
# The panel's port is published, so these requests reach kingresd from the
# Docker bridge address, not from loopback: this also proves that
# KINGRES_ALLOW_REMOTE_SETUP=true works.
API_CURL=(curl)
API_BASE="${base}/api/v1"
DATA_DIR=/var/lib/kingres
TOKEN_CMD=read_token
read_token() { docker exec "${name}" cat /var/lib/kingres/setup-token; }
PSQL_CMD=(docker exec -e "PGPASSWORD=${FLOW_PASSWORD}" "${name}" psql -X -h 127.0.0.1 -p 5432 -U "${FLOW_ADMIN}")
# The service role kingresd (a superuser) for the checks that need one.
SERVICE_PSQL=(docker exec "${name}" bash -c 'PGPASSWORD="$(cat /var/lib/kingres/service-credentials)" exec psql -X -h 127.0.0.1 -p 5432 -U kingresd "$@"' _)
db_up() { psql_run -d postgres -Atc 'select 1' >/dev/null 2>&1; }
postmaster_pid() { docker exec "${name}" head -1 /var/lib/kingres/instances/1/pgdata/postmaster.pid 2>/dev/null || echo none; }
# PIDs repeat in a fresh container, so the start time (line 3) identifies a postmaster.
postmaster_start() { docker exec "${name}" sed -n 3p /var/lib/kingres/instances/1/pgdata/postmaster.pid 2>/dev/null || echo none; }
volume_logs() { docker run --rm --entrypoint sh --volume "${volume}:/var/lib/kingres:ro" "${tag}" -c 'cat /var/lib/kingres/instances/1/pgdata/log/* 2>/dev/null'; }
wait_api() { wait_for "API answers" 60 curl -fsS "${base}/api/v1/readyz"; }

note "create a cluster through the API"
flow_init_cluster image-test
check "setup token removed after setup" bash -c '! docker exec "$1" test -e /var/lib/kingres/setup-token' _ "${name}"
check_eq "container stays healthy" healthy "$(wait_healthy)"
flow_login || exit 1
check_eq "instance process user id" 10001 "$(docker exec "${name}" sh -c 'ps -o uid= -C postgres | sort -u | tr -d " "')"
check "instance socket is in the volume" docker exec "${name}" test -S /var/lib/kingres/run/1/.s.PGSQL.5432
flow_create_data
flow_check_data "after setup"
flow_check_extensions "image"
pm1="$(postmaster_pid)"

note "docker stop: clean shutdown within the grace period"
start=$SECONDS
docker stop "${name}" >/dev/null
stop_time=$((SECONDS - start))
echo "stop time: ${stop_time} s"
check "stopped within the grace period (120 s)" test "${stop_time}" -lt 120
check_eq "exit code after docker stop" 0 "$(docker inspect --format '{{.State.ExitCode}}' "${name}")"
logs="$(volume_logs)"
check "instance log: database system is shut down" grep -q 'database system is shut down' <<<"${logs}"
check "no postmaster.pid left in the volume" bash -c '! docker run --rm --entrypoint sh --volume "$1:/v:ro" "$2" -c "test -e /v/instances/1/pgdata/postmaster.pid"' _ "${volume}" "${tag}"

note "docker start: the same database comes back"
docker start "${name}" >/dev/null
check_eq "healthy again" healthy "$(wait_healthy)"
wait_for "database is back" 60 db_up
check_eq "node state: no wizard" clustered "$(curl -fsS "${base}/api/v1/setup/state" | sed -n 's/^{"state":"\([a-z]*\)".*/\1/p')"
flow_check_api "after docker start"
flow_check_data "after docker start"
logs="$(volume_logs)"
check "no crash recovery was needed" bash -c '! grep -qi "automatic recovery in progress\|not properly shut down" <<<"$1"' _ "${logs}"

note "docker restart"
pm2="$(postmaster_start)"
start=$SECONDS
docker restart "${name}" >/dev/null
echo "restart time: $((SECONDS - start)) s"
check_eq "healthy again" healthy "$(wait_healthy)"
wait_for "database is back" 60 db_up
check "postmaster was restarted (start time ${pm2} -> $(postmaster_start))" test "$(postmaster_start)" != "${pm2}"
flow_check_api "after docker restart"
flow_check_data "after docker restart"
logs="$(volume_logs)"
check "still no crash recovery" bash -c '! grep -qi "automatic recovery in progress\|not properly shut down" <<<"$1"' _ "${logs}"
: "${pm1}"

note "a new container on the same volume"
docker stop "${name}" >/dev/null
docker rm "${name}" >/dev/null
docker run --detach --name "${name}" --read-only --tmpfs /tmp --stop-timeout 120 \
    --cap-drop ALL --security-opt no-new-privileges \
    --publish "127.0.0.1:${port}:8091" --volume "${volume}:/var/lib/kingres" \
    "${tag}" >/dev/null
check_eq "healthy" healthy "$(wait_healthy)"
wait_for "database is back" 60 db_up
check_eq "node state: no wizard, no new token" clustered "$(curl -fsS "${base}/api/v1/setup/state" | sed -n 's/^{"state":"\([a-z]*\)".*/\1/p')"
flow_check_api "new container"
flow_check_data "new container"
logs="$(volume_logs)"
check "no crash recovery after removing the container with the database running" \
    bash -c '! grep -qi "automatic recovery in progress\|not properly shut down" <<<"$1"' _ "${logs}"
docker stop "${name}" >/dev/null

else
    echo "NOT RUN  the cluster through the API, docker stop/start/restart, a new container on the volume (the container does not become healthy: kingresd stops at start)"
fi

summary
