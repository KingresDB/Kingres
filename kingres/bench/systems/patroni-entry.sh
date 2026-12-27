#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/bench/systems/patroni-entry.sh: the entry point of an S2 container. It runs Patroni with the configuration that systems/s2-patroni.sh mounted at
# /conf/patroni.yml, and nothing else. The data directory is on a volume at /pgdata. Patroni starts and stops PostgreSQL itself.
set -eu
exec /opt/patroni/bin/patroni /conf/patroni.yml
