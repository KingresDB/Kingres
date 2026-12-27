#!/usr/bin/env bash
#
# kingres/bench/single.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Measurements of phase 20 (design section 24) that need one instance only: E1 (cold and warm reads), E2 (the raw read rate of pg_prewarm and the
# duration of its chunks), E4 (the cost of reading pg_buffercache) and E8 (the dump and the load of the automatic prewarm). The experiments that need a
# cluster, a write load with standbys, a throttled device or the kingresd throttle (E3, E5, E6, E7, E10, E11, E12) are not in this script.
#
# Usage: single.sh <pg install dir> <port> <work dir> [experiments, default "e1 e2 e4 e8"]
#   PG_POOL_MB   the shared_buffers of E1 and E2 (default 256)
#   E4_POOLS_MB  the pools of E4 (default "128 1024")
#   E8_POOLS_MB  the pools of E8 (default "256 1024")
#
# Output: one tab-separated line per figure on the standard output ("experiment", "case", "name", "value", "unit"); everything else goes to the
# standard error. A first block "context" records the machine (load average, the running processes of other work, memory, the kernel), so that a
# figure is never read without the state of the machine it was made on.
#
# What the script does not do, and says: it cannot empty the page cache of the operating system (that needs root), so "cold" means cold for the
# buffers of PostgreSQL after a restart, and the pages of the files are dropped from the page cache by `dd iflag=nocache` (advice to the kernel, which a
# virtual disk below it may not honour). The figures are therefore an upper bound of what a read from a real disk gives. They are for the comparison
# of cold and warm and of the sizes among themselves, not for the defaults of the settings; those wait for the measurement on dedicated hardware.
set -uo pipefail

# The owner's go-ahead (rig/go-ahead.sh): this script starts a PostgreSQL instance and a load.
# shellcheck source=rig/go-ahead.sh
. "$(dirname "$0")/rig/go-ahead.sh"
bench_require_go
set +e # go-ahead.sh sets -e; this script has always run without it

PGHOME="${1:?install dir}"
PORT="${2:?port}"
WORK="${3:?work dir}"
shift 3
EXPS="${*:-e1 e2 e4 e8}"
POOL="${PG_POOL_MB:-256}"
E4_POOLS="${E4_POOLS_MB:-128 1024}"
E8_POOLS="${E8_POOLS_MB:-256 1024}"

export PATH="$PGHOME/bin:$PATH"
export LD_LIBRARY_PATH="$PGHOME/lib/x86_64-linux-gnu:$PGHOME/lib:${LD_LIBRARY_PATH:-}"
PGDATA="$WORK/data"
LOG="$WORK/server.log"
mkdir -p "$WORK"

out() { printf '%s\t%s\t%s\t%s\t%s\n' "$1" "$2" "$3" "$4" "${5:-}"; }
say() { echo "$*" >&2; }
q() { psql -X -qAt -h 127.0.0.1 -p "$PORT" -d bench -c "$1"; }
qs() { psql -X -qAt -h 127.0.0.1 -p "$PORT" -d postgres -c "$1"; }

context() {
  out context all date "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  out context all loadavg "$(cut -d' ' -f1-3 /proc/loadavg)"
  out context all cpus "$(nproc)"
  out context all mem_available_mb "$(awk '/MemAvailable/ {print int($2/1024)}' /proc/meminfo)"
  out context all kernel "$(uname -r)"
  out context all postgres_processes "$(pgrep -c -x postgres || true)"
  out context all clustertest_binaries_running "$(pgrep -fc '[_]internal_clustertest.test' || true)"
  out context all pg_version "$(postgres --version)"
}

start() { # start <shared_buffers MB> [extra -c options]
  local mb="$1"; shift
  pg_ctl -D "$PGDATA" -l "$LOG" -w -t 300 -o "-p $PORT -c listen_addresses=127.0.0.1 -c shared_buffers=${mb}MB -c max_connections=50 -c fsync=on -c max_parallel_workers_per_gather=0 -c checkpoint_timeout=30min $*" start >/dev/null
}
stop() { pg_ctl -D "$PGDATA" -m fast -w -t 300 stop >/dev/null 2>&1 || true; }

dropcache() { # advise the kernel to drop the cached pages of every relation file of the database
  local f
  while IFS= read -r f; do dd if="$f" iflag=nocache count=0 of=/dev/null status=none 2>/dev/null || true; done < <(find "$PGDATA/base" -type f -size +0)
}

now_ms() { date +%s%3N; }

setup() {
  stop
  rm -rf "$PGDATA"
  initdb -D "$PGDATA" -A trust >/dev/null
  start "$POOL"
  qs "CREATE DATABASE bench" >/dev/null
  q "CREATE EXTENSION pg_prewarm" >/dev/null
  q "CREATE EXTENSION pg_buffercache" >/dev/null
}

# table <name> <MiB>: a table of about that size with an integer key and a text pad.
table() {
  local rows=$(( $2 * 1024 * 1024 / 240 ))
  q "DROP TABLE IF EXISTS $1" >/dev/null
  q "CREATE TABLE $1 (id int PRIMARY KEY, pad text)" >/dev/null
  q "INSERT INTO $1 SELECT g, repeat('x', 200) FROM generate_series(1, $rows) g" >/dev/null
  q "VACUUM $1" >/dev/null
  q "CHECKPOINT" >/dev/null
  echo "$rows"
}

# percentile <file with one number per line> <p>
percentile() { sort -n "$1" | awk -v p="$2" '{a[NR]=$1} END {if (NR==0) {print "nan"; exit} i=int(NR*p/100); if (i<1) i=1; print a[i]}'; }

point_reads() { # point_reads <table> <rows> <seconds>  -> prints "tps p50 p95 p99" (latencies in ms)
  local t="$1" rows="$2" secs="$3" sc="$WORK/pr.sql" lg="$WORK/pgb"
  printf '\\set id random(1, %s)\nSELECT pad FROM %s WHERE id = :id;\n' "$rows" "$t" > "$sc"
  rm -f "$lg"*
  local res
  res=$(pgbench -n -h 127.0.0.1 -p "$PORT" -c 4 -j 2 -T "$secs" -l --log-prefix="$lg" -f "$sc" bench 2>&1)
  local tps
  tps=$(echo "$res" | awk '/^tps =/ {print $3}')
  cat "$lg"* | awk '{print $3/1000.0}' > "$WORK/lat.txt"
  echo "$tps $(percentile "$WORK/lat.txt" 50) $(percentile "$WORK/lat.txt" 95) $(percentile "$WORK/lat.txt" 99)"
}

resident_pct() { # resident_pct <table>
  q "SELECT round(100.0 * count(*) / greatest(pg_relation_size('$1'::regclass) / current_setting('block_size')::int, 1), 1) FROM pg_buffercache b WHERE b.relfilenode = pg_relation_filenode('$1'::regclass) AND b.reldatabase = (SELECT oid FROM pg_database WHERE datname = 'bench')"
}

e1() {
  say "E1: cold and warm reads, pool ${POOL} MB"
  local pct
  for pct in 25 50 100; do
    local mb=$(( POOL * pct / 100 )) t="t$pct" rows
    rows=$(table "$t" "$mb")
    out e1 "$t" table_mb "$mb" MiB
    # cold: the buffers of PostgreSQL are empty after the restart and the page cache is advised to drop the files
    stop; dropcache; start "$POOL"
    local ms0 ms1
    ms0=$(now_ms); q "SELECT count(*) FROM $t" >/dev/null; ms1=$(now_ms)
    out e1 "$t" scan_cold_ms "$((ms1 - ms0))" ms
    ms0=$(now_ms); q "SELECT count(*) FROM $t" >/dev/null; ms1=$(now_ms)
    out e1 "$t" scan_second_ms "$((ms1 - ms0))" ms
    stop; dropcache; start "$POOL"
    local r
    r=$(point_reads "$t" "$rows" 10)
    # shellcheck disable=SC2086 # the reader splits the four figures on purpose
    set -- $r
    out e1 "$t" point_cold_tps "$1" tps; out e1 "$t" point_cold_p50 "$2" ms; out e1 "$t" point_cold_p95 "$3" ms; out e1 "$t" point_cold_p99 "$4" ms
    # warm: the table is read into the buffers first
    stop; dropcache; start "$POOL"
    q "SELECT pg_prewarm('$t'::regclass, 'buffer')" >/dev/null
    out e1 "$t" resident_after_prewarm_pct "$(resident_pct "$t")" percent
    r=$(point_reads "$t" "$rows" 10)
    # shellcheck disable=SC2086 # the reader splits the four figures on purpose
    set -- $r
    out e1 "$t" point_warm_tps "$1" tps; out e1 "$t" point_warm_p50 "$2" ms; out e1 "$t" point_warm_p95 "$3" ms; out e1 "$t" point_warm_p99 "$4" ms
    ms0=$(now_ms); q "SELECT count(*) FROM $t" >/dev/null; ms1=$(now_ms)
    out e1 "$t" scan_warm_ms "$((ms1 - ms0))" ms
    q "DROP TABLE $t" >/dev/null
  done
}

e2() {
  say "E2: the read rate of pg_prewarm and the duration of its chunks, pool ${POOL} MB"
  local mb=$(( POOL * 80 / 100 )) rows blocks chunk start n ms0 ms1
  rows=$(table e2 "$mb")
  blocks=$(q "SELECT pg_relation_size('e2'::regclass) / current_setting('block_size')::int")
  for chunk in 128 1024 8192; do
    stop; dropcache; start "$POOL"
    : > "$WORK/chunks.txt"
    ms0=$(now_ms)
    for ((start = 0; start < blocks; start += chunk)); do
      local c0 c1
      c0=$(now_ms)
      q "SELECT pg_prewarm('e2'::regclass, 'buffer', 'main', $start, $((start + chunk - 1)))" >/dev/null
      c1=$(now_ms)
      echo "$((c1 - c0))" >> "$WORK/chunks.txt"
    done
    ms1=$(now_ms)
    out e2 "chunk$chunk" total_ms "$((ms1 - ms0))" ms
    out e2 "chunk$chunk" mib_per_s "$(awk -v b="$blocks" -v ms="$((ms1 - ms0))" 'BEGIN {printf "%.1f", b * 8 / 1024 / (ms / 1000.0)}')" MiB/s
    out e2 "chunk$chunk" chunk_p50 "$(percentile "$WORK/chunks.txt" 50)" ms
    out e2 "chunk$chunk" chunk_p95 "$(percentile "$WORK/chunks.txt" 95)" ms
    out e2 "chunk$chunk" chunk_p99 "$(percentile "$WORK/chunks.txt" 99)" ms
    out e2 "chunk$chunk" resident_pct "$(resident_pct e2)" percent
  done
  q "DROP TABLE e2" >/dev/null
}

e4() {
  say "E4: the cost of reading pg_buffercache"
  local pool
  for pool in $E4_POOLS; do
    stop; start "$pool"
    # fill the pool with a table of the size of the pool, so that every buffer is used
    local rows
    rows=$(table e4 "$pool")
    q "SELECT pg_prewarm('e4'::regclass, 'buffer')" >/dev/null
    local used ms0 ms1
    used=$(q "SELECT count(*) FROM pg_buffercache WHERE relfilenode IS NOT NULL")
    out e4 "pool$pool" buffers_used "$used" buffers
    for _ in 1 2 3; do
      ms0=$(now_ms)
      q "SELECT relfilenode, count(*), sum(usagecount) FROM pg_buffercache WHERE relfilenode IS NOT NULL GROUP BY 1" >/dev/null
      ms1=$(now_ms)
      out e4 "pool$pool" read_ms "$((ms1 - ms0))" ms
    done
    q "DROP TABLE e4" >/dev/null
  done
}

e8() {
  say "E8: the dump and the load of the automatic prewarm"
  local pool
  for pool in $E8_POOLS; do
    stop
    start "$pool" -c shared_preload_libraries=pg_prewarm -c pg_prewarm.autoprewarm_interval=0
    local rows
    rows=$(table e8 "$pool")
    q "SELECT pg_prewarm('e8'::regclass, 'buffer')" >/dev/null
    local ms0 ms1 n
    ms0=$(now_ms); n=$(q "SELECT autoprewarm_dump_now()"); ms1=$(now_ms)
    out e8 "pool$pool" dump_ms "$((ms1 - ms0))" ms
    out e8 "pool$pool" dump_blocks "$n" blocks
    out e8 "pool$pool" dump_file_bytes "$(stat -c %s "$PGDATA/autoprewarm.blocks")" bytes
    stop; dropcache
    : > "$LOG"
    ms0=$(now_ms)
    start "$pool" -c shared_preload_libraries=pg_prewarm -c pg_prewarm.autoprewarm_interval=0
    local waited=0
    until grep -q "autoprewarm successfully prewarmed" "$LOG" || [ "$waited" -gt 600 ]; do sleep 0.5; waited=$((waited + 1)); done
    ms1=$(now_ms)
    out e8 "pool$pool" load_ms_from_start_command "$((ms1 - ms0))" ms
    out e8 "pool$pool" load_log "$(grep -m1 'autoprewarm successfully prewarmed' "$LOG" | sed 's/^.*autoprewarm/autoprewarm/')"
    q "DROP TABLE e8" >/dev/null
  done
}

say "context"
setup
context
for e in $EXPS; do
  case "$e" in
    e1) e1 ;;
    e2) e2 ;;
    e4) e4 ;;
    e8) e8 ;;
    *) say "unknown experiment $e" ;;
  esac
done
out context all loadavg_at_end "$(cut -d' ' -f1-3 /proc/loadavg)"
stop
