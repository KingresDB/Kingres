#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Entry point of the KingresDB image (run by tini as the main process).
#
# kingresd starts the database instance as an independent process and leaves
# it running when kingresd exits.  A container has no service manager that
# stops it afterwards, so this script plays that role:
#   - it starts kingresd and forwards SIGTERM/SIGINT to it;
#   - when kingresd has exited (after a signal or by itself), it runs
#     "kingresd -stop-instances", which shuts the instance down with a fast
#     shutdown, and only then exits with kingresd's exit status.
# kingresd no longer renews the group lease from its exit until the instance is
# down, and a fast shutdown can take longer than the lease.  "-stop-instances"
# therefore tells the lease watchdog (which outlives kingresd) to stand down as
# soon as the shutdown has been requested; a kingresd that hangs or is killed
# never does, so the watchdog still covers that case.
# "docker stop" must therefore be given enough time (compose.yaml sets
# stop_grace_period: 120s; with docker run use --stop-timeout 120).
#
# It also says where the one-time setup token is.  The token itself is never
# printed here or logged by kingresd.

set -eu

data_dir="${KINGRES_DATA_DIR:-/var/lib/kingres}"

# The Unix sockets of the instances and their lock files live in the volume (<socket dir>/<id>/.s.PGSQL.<port> and .lock), but the processes that wrote them do
# not: this script runs in a new process id namespace, where nothing of an earlier life of the container is alive, and process ids start again from 1.  PostgreSQL
# refuses to start when the lock file of its socket names a process that is alive, and an id of a dead postmaster is now the id of some new process (issue 65).
# The sockets and their locks are therefore removed here, before anything starts: they are runtime files, not data.  kingresd does the same check for the lock of
# the data directory (postmaster.pid), which is data-adjacent and which it only removes when it has proved the process is not the postmaster of that directory.
#
# One safeguard: an instance directory is left alone when its postmaster.pid shows a postmaster that runs (a process of PostgreSQL whose working directory is that
# data directory, or a System V shared memory segment, named by the seventh line, with processes attached).  In a new container neither can be, unless the volume
# is shared with another running container, which is not supported (a data volume must never be shared by two containers that run PostgreSQL); the check then
# only keeps the files of that other postmaster from being taken away here.
instance_runs() {
    id="$1"
    pgdata="${data_dir}/instances/${id}/pgdata"
    pidfile="${pgdata}/postmaster.pid"
    [ -f "${pidfile}" ] || return 1
    pm="$(sed -n 1p "${pidfile}" 2>/dev/null | tr -dc '0-9')"
    if [ -n "${pm}" ] && [ -r "/proc/${pm}/cmdline" ]; then
        case "$(tr '\0' ' ' <"/proc/${pm}/cmdline" 2>/dev/null)" in
            *postgres* | *postmaster*)
                if [ "/proc/${pm}/cwd" -ef "${pgdata}" ]; then return 0; fi
                ;;
        esac
    fi
    # The seventh line names the segment: "key id".  It is read without any globbing (awk, then read), so a line such as "*" is only text.  Fail closed: a line that is
    # cut off, that is not two numbers, or a table that cannot be read, keeps the files (the same as kingresd, which then does not remove anything either).
    shm_table="${KINGRES_SHM_TABLE:-/proc/sysvipc/shm}"
    line7="$(awk 'NR == 7 { seen = 1; print; exit } END { if (!seen) print "CUT" }' "${pidfile}" 2>/dev/null)" || return 0
    [ "${line7}" != "CUT" ] || return 0
    shm_key=""
    shm_id=""
    shm_rest=""
    read -r shm_key shm_id shm_rest <<EOT || true
${line7}
EOT
    if [ -z "${shm_key}" ] && [ -z "${shm_id}" ]; then return 1; fi # the postmaster has not made its segment yet
    case "${shm_key}${shm_id}" in *[!0-9]*) return 0 ;; esac
    [ -n "${shm_key}" ] && [ -n "${shm_id}" ] && [ -z "${shm_rest}" ] || return 0
    if [ "${shm_key}" -eq 0 ] 2>/dev/null && [ "${shm_id}" -eq 0 ] 2>/dev/null; then return 1; fi # "0 0": no segment named
    [ -r "${shm_table}" ] || return 0 # a segment is named and cannot be looked up
    rc=0
    # The key is a 32 bit value that the table prints signed; the id is compared as a number, and 0 is a valid id.
    awk -v key="${shm_key}" -v id="${shm_id}" 'NR > 1 {
        k = $1 + 0; if (k < 0) k += 4294967296
        if (($2 + 0) == (id + 0) && k == (key % 4294967296) && ($7 + 0) > 0) found = 1
    } END { exit (found ? 0 : 1) }' "${shm_table}" 2>/dev/null || rc=$?
    case "${rc}" in
        0) return 0 ;; # processes are attached
        1) return 1 ;; # the segment is not there, or nobody is attached
        *) return 0 ;; # awk failed: not known
    esac
}
sock_dir="${KINGRES_SOCKET_DIR:-${data_dir}/run}"
if [ -d "${sock_dir}" ]; then
    for d in "${sock_dir}"/*/; do
        [ -d "${d}" ] || continue
        id="$(basename "${d}")"
        if instance_runs "${id}"; then
            echo "a postmaster of instance ${id} runs: its sockets and locks are left alone" >&2
            continue
        fi
        find "${d}" -mindepth 1 -maxdepth 1 -name '.s.PGSQL.*' \( -type s -o -type f \) -exec rm -f -- {} + 2>/dev/null || true
    done
fi

cat >&2 <<EOF
KingresDB node starting.  Panel and API: port ${KINGRES_LISTEN##*:}.
If this node is uninitialized, the one-time setup token is written to
  ${data_dir}/setup-token   (readable only by the service user)
Read it with:   docker exec $(hostname) cat ${data_dir}/setup-token
EOF

/opt/kingres/bin/kingresd "$@" &
child=$!

stopping=0
# shellcheck disable=SC2317 # called through the trap
forward() {
    stopping=1
    kill -TERM "${child}" 2>/dev/null || true
}
trap forward TERM INT

status=0
# "wait" returns early (status above 128) when a trapped signal arrives; wait
# again until kingresd is really gone.
while kill -0 "${child}" 2>/dev/null; do
    wait "${child}" || status=$?
done
[ "${stopping}" -eq 0 ] || status=0

echo "kingresd exited; stopping the database instance" >&2
/opt/kingres/bin/kingresd "$@" -stop-instances || echo "stopping the instances failed" >&2
exit "${status}"
