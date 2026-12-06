#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-entrypoint-sockets.sh
#
# The socket clean-up of the image entry point (issue 65), run on its own against a scratch tree: stale sockets and locks are removed at the start, and an
# instance directory whose postmaster.pid shows a postmaster that runs (a process of PostgreSQL working in that data directory, or a shared memory segment
# with processes attached) is left alone.  Needs bash, perl with IPC::SysV and a Linux /proc.  Uses one scratch directory (--work, default a directory
# below $HOME) and removes it.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "${here}/lib.sh"

work="${HOME}/kw-entrypoint-sockets-$$"
while [ "$#" -gt 0 ]; do
    case "$1" in
        --work) work="$2"; shift 2 ;;
        *) echo "test-entrypoint-sockets.sh: unknown argument '$1'" >&2; exit 2 ;;
    esac
done
mkdir -p "${work}"
pids=()
cleanup() {
    for p in "${pids[@]:-}"; do [ -z "${p}" ] || kill "${p}" 2>/dev/null || true; done
    rm -rf -- "${work}"
}
trap cleanup EXIT

# The function and the loop of the entry point: from "instance_runs()" to the "fi" that closes the loop.
ep="${here}/../docker/entrypoint.sh"
sed -n '/^instance_runs() {/,/^cat >&2 <<EOF/p' "${ep}" | sed '$d' >"${work}/block.sh"
check "the block was found in the entry point" test -s "${work}/block.sh"

data_dir="${work}/data"
mk_instance() { # id: a socket dir with a socket and a lock, and a data directory
    mkdir -p "${data_dir}/run/$1" "${data_dir}/instances/$1/pgdata"
    : >"${data_dir}/run/$1/.s.PGSQL.5432"
    printf '48\n/x\n1700000000\n5432\n/s\n' >"${data_dir}/run/$1/.s.PGSQL.5432.lock"
    : >"${data_dir}/run/$1/other-file"
}
run_block() { (data_dir="${data_dir}"; sock_dir_unset=1; unset KINGRES_SOCKET_DIR; . "${work}/block.sh") 2>&1; }
gone() { [ ! -e "${data_dir}/run/$1/.s.PGSQL.5432" ] && [ ! -e "${data_dir}/run/$1/.s.PGSQL.5432.lock" ]; }
kept() { [ -e "${data_dir}/run/$1/.s.PGSQL.5432" ] && [ -e "${data_dir}/run/$1/.s.PGSQL.5432.lock" ]; }

note "stale sockets and locks go; other files stay"
mk_instance 1
printf '48\n%s\n1700000000\n5432\n/s\n*\n         0         0\nready   \n' "${data_dir}/instances/1/pgdata" >"${data_dir}/instances/1/pgdata/postmaster.pid"
run_block >/dev/null
check "instance 1: socket and lock removed" gone 1
check "instance 1: another file stays" test -e "${data_dir}/run/1/other-file"

note "an instance without any postmaster.pid"
mk_instance 2
run_block >/dev/null
check "instance 2: removed" gone 2

note "a live postgres process working in the data directory"
mk_instance 3
cp "$(command -v sleep)" "${work}/postgres"
(cd "${data_dir}/instances/3/pgdata" && exec -a "postgres -D x" "${work}/postgres" 600) &
pm=$!
pids+=("${pm}")
sleep 0.5
printf '%s\n%s\n1700000000\n5432\n/s\n*\n         0         0\nready   \n' "${pm}" "${data_dir}/instances/3/pgdata" >"${data_dir}/instances/3/pgdata/postmaster.pid"
out="$(run_block)"
check "instance 3: sockets and locks kept" kept 3
check "instance 3: said so" grep -q "instance 3 runs" <<<"${out}"

note "a live process of PostgreSQL that works in another directory (the reused id of issue 65)"
mk_instance 4
printf '%s\n%s\n1700000000\n5432\n/s\n*\n         0         0\nready   \n' "${pm}" "${data_dir}/instances/4/pgdata" >"${data_dir}/instances/4/pgdata/postmaster.pid"
run_block >/dev/null
check "instance 4: removed (the process works in the data directory of instance 3)" gone 4

note "a shared memory segment with a process attached"
mk_instance 5
seg="$(perl -MIPC::SysV=IPC_PRIVATE,IPC_CREAT,S_IRUSR,S_IWUSR -e 'my $id = shmget(IPC_PRIVATE, 4096, IPC_CREAT|S_IRUSR|S_IWUSR); die "shmget: $!" unless defined $id; print "$id\n";')"
perl -MIPC::SysV=shmat -e 'my $id = shift; my $a = shmat($id, undef, 0); defined $a or die "shmat: $!"; $| = 1; print "attached\n"; sleep 600;' "${seg}" >"${work}/attach.out" &
ap=$!
pids+=("${ap}")
for _ in $(seq 1 30); do grep -q attached "${work}/attach.out" 2>/dev/null && break; sleep 0.1; done
nattch="$(ipcs -m | awk -v id="${seg}" '$2 == id { print $6 }')"
check_eq "a process is attached to the segment" 1 "${nattch}"
printf '999\n%s\n1700000000\n5432\n/s\n*\n    123456 %9s\nready   \n' "${data_dir}/instances/5/pgdata" "${seg}" >"${data_dir}/instances/5/pgdata/postmaster.pid"
out="$(run_block)"
check "instance 5: sockets and locks kept" kept 5
kill "${ap}" 2>/dev/null || true
wait "${ap}" 2>/dev/null || true
pids=("${pm}")
sleep 0.3
mk_instance 6
printf '999\n%s\n1700000000\n5432\n/s\n*\n    123456 %9s\nready   \n' "${data_dir}/instances/6/pgdata" "${seg}" >"${data_dir}/instances/6/pgdata/postmaster.pid"
run_block >/dev/null
check "instance 6: the same segment, nobody attached any more: removed" gone 6
ipcrm -m "${seg}" 2>/dev/null || true

summary
