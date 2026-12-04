#!/bin/bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Runs in the container as the user kingres: inside.sh MAJOR PORT_BASE TEST_ARGS... (the program under test is /opt/kw/cluster.test, the installation of
# PostgreSQL is mounted at /opt/pg<major>).
#
# With a directory mounted at /evidence (run-walmove-docker.sh --evidence) the output of the test goes to /evidence/test.log, the test root is kept, and a
# failed run copies its evidence there before the container (and with it /work/root) is gone; see collect_evidence below.
maj=$1; lo=$2; shift 2
export KINGRES_PG_BIN=/opt/pg$maj/bin
export LD_LIBRARY_PATH=/opt/pg$maj/lib/x86_64-linux-gnu:/opt/pg$maj/lib
export PATH=/opt/pg$maj/bin:$PATH
export KINGRESD_BIN=/opt/kw/kingresd KW_WALBASE=/work/walbase KINGRES_TEST_ROOT=/work/root TMPDIR=/work/tmp
rm -rf /work/root /work/walbase /work/tmp /work/ev.list
mkdir -p /work/walbase /work/root /work/tmp
export KINGRES_TEST_PORT_BASE=$lo KINGRES_TEST_PORT_END=$((lo + 99))
export KINGRES_TEST_STANDBY_PORT_BASE=$((lo + 100)) KINGRES_TEST_STANDBY_PORT_END=$((lo + 199))

# collect_evidence copies what explains a failed cluster test into /evidence/root: every regular file of the test root (none larger than 20 MB) except the
# data of the PostgreSQL instances: of a directory pgdata only its log directory, its *.conf files and the markers postmaster.pid, backup_label,
# standby.signal and recovery.signal are kept. That holds, for every server, the log of kingresd, the instance logs, kingres-startup.log, the lease
# directory with its fence and wait markers, and the fault directory. The memory counters of the container, a list of the WAL roots and the processes follow.
collect_evidence() {
    local ev=/evidence rc=$1
    # what is copied to /evidence (a directory of the machine) is open to its user, who can have another uid than the user of the container
    umask 000
    mkdir -p "$ev/root"
    cd /work/root || return
    { find . -type f -size -20480k -not -path '*/pgdata/*'
      find . -type f -size -20480k -path '*/pgdata/*' | grep -E '/pgdata/(log/.*|[^/]*\.conf|postmaster\.pid|backup_label|standby\.signal|recovery\.signal)$'
    } > /work/ev.list 2>/dev/null
    tar -cf - -T /work/ev.list 2>/dev/null | tar -xf - -C "$ev/root" --no-same-permissions --no-same-owner
    chmod -R a+rwX "$ev/root" 2>/dev/null
    { echo "exit code of the test: $rc"; date -u +%FT%TZ
      for f in memory.events memory.peak memory.max memory.current; do [ -r /sys/fs/cgroup/$f ] && { echo "== $f"; cat /sys/fs/cgroup/$f; }; done
      for f in memory.oom_control memory.max_usage_in_bytes memory.failcnt memory.limit_in_bytes; do [ -r /sys/fs/cgroup/memory/$f ] && { echo "== $f"; cat /sys/fs/cgroup/memory/$f; }; done
    } > "$ev/cgroup-memory.txt" 2>&1
    ( cd /work && find walbase -maxdepth 3 -printf '%p %s %u\n' ) > "$ev/walbase-list.txt" 2>&1
    ps -eo pid,ppid,etime,rss,args > "$ev/ps.txt" 2>&1
}

cd /opt/kw || exit 1
if [ -d /evidence ]; then
    export KINGRES_TEST_KEEP=1
    timeout 3300 ./cluster.test -test.count=1 -test.v "$@" > /evidence/test.log 2>&1
    rc=$?
    # a run that passed keeps nothing of the root; one that failed or timed out keeps the evidence
    [ "$rc" -eq 0 ] || collect_evidence "$rc"
    echo "$rc" > /evidence/exit-code
    exit "$rc"
fi
exec timeout 3300 ./cluster.test -test.count=1 -test.v "$@"
