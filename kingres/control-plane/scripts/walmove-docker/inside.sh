#!/bin/bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Runs in the container as the user kingres: inside.sh MAJOR PORT_BASE TEST_ARGS... (the program under test is /opt/kw/cluster.test, the installation of
# PostgreSQL is mounted at /opt/pg<major>).
maj=$1; lo=$2; shift 2
export KINGRES_PG_BIN=/opt/pg$maj/bin
export LD_LIBRARY_PATH=/opt/pg$maj/lib/x86_64-linux-gnu:/opt/pg$maj/lib
export PATH=/opt/pg$maj/bin:$PATH
export KINGRESD_BIN=/opt/kw/kingresd KW_WALBASE=/work/walbase KINGRES_TEST_ROOT=/work/root TMPDIR=/work/tmp
rm -rf /work/root /work/walbase /work/tmp
mkdir -p /work/walbase /work/root /work/tmp
export KINGRES_TEST_PORT_BASE=$lo KINGRES_TEST_PORT_END=$((lo + 99))
export KINGRES_TEST_STANDBY_PORT_BASE=$((lo + 100)) KINGRES_TEST_STANDBY_PORT_END=$((lo + 199))
cd /opt/kw && exec timeout 3300 ./cluster.test -test.count=1 -test.v "$@"
