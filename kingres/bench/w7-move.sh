#!/usr/bin/env bash
#
# kingres/bench/w7-move.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# W7, the measurement of one bucket move or of a whole rebalance on S4 after a fourth server joined empty (design 10). One cell: a fresh S4 of three servers,
# a table distributed with --buckets buckets and loaded until one bucket holds about --bucket-mb MiB, the fourth server joined, then
#   --mode move       one bucket of group 1 is moved to the group of the fourth server with kingres.move_bucket, phases sampled every 50 ms
#   --mode rebalance  the rebalance of the control plane runs to its end
# with --load none, or write50 (an open-loop write load at half of the rate that the system gave in a 15 s test before the move).
#
# Usage: w7-move.sh --out DIR --bucket-mb N [--buckets 16] [--mode move|rebalance] [--load none|write50] [--keep]
# KGB_IMAGE is required (see systems/common.sh). It writes DIR/summary.tsv ("name<TAB>value<TAB>unit"), phase.log, and for a load the per-second series.
# Reads what the product exposes: kingres.buckets (partition_size is local to the node, so it is summed over the servers), kingres.bucket_move_status
# (phase, times), pg_stat_wal and pg_stat_replication of every primary (WAL generated and WAL sent to the standbys, kept apart as the design asks).

set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=rig/go-ahead.sh
. "${here}/rig/go-ahead.sh"
bench_require_go # the owner's go-ahead: no move run without it
# shellcheck source=systems/common.sh
. "${here}/systems/common.sh"
cl="${here}/systems/kingres-cluster.sh"
die() { echo "error: $*" >&2; exit 2; }
out="" mb="" buckets=16 mode=move load=none keep=0
while [ $# -gt 0 ]; do
  case "$1" in
    --out) out="$2"; shift 2 ;;
    --bucket-mb) mb="$2"; shift 2 ;;
    --buckets) buckets="$2"; shift 2 ;;
    --mode) mode="$2"; shift 2 ;;
    --load) load="$2"; shift 2 ;;
    --keep) keep=1; shift ;;
    *) die "unknown option $1" ;;
  esac
done
{ [ -n "${out}" ] && [ -n "${mb}" ]; } || die "usage: w7-move.sh --out DIR --bucket-mb N [--buckets 16] [--mode move|rebalance] [--load none|write50] [--keep]"
case "${mode}" in move | rebalance) ;; *) die "--mode is move or rebalance" ;; esac
case "${load}" in none | write50) ;; *) die "--load is none or write50" ;; esac
mkdir -p "${out}"
: >"${out}/summary.tsv"
note() { printf '%s %s\n' "$(date -u +%T)" "$*" >&2; }
fig() { printf '%s\t%s\t%s\n' "$1" "$2" "$3" >>"${out}/summary.tsv"; }
cleanup() { [ "${keep}" = 1 ] || "${cl}" down >/dev/null 2>&1 || true; }
trap cleanup EXIT

"${cl}" down >/dev/null 2>&1 || true
"${cl}" up --servers 3
kgb_bench_sync
kgb_client_up
sc="$("${cl}" setup-connstr)"
P() { docker exec kgb-client psql -X -At -v ON_ERROR_STOP=1 "${sc}" -c "$1"; }
PH() { docker exec kgb-client psql -X -At -v ON_ERROR_STOP=1 "postgresql://kingresd@kgb-k$1:5432/bench?sslmode=require" -c "$2"; }
now_ms() { date +%s%3N; }

P "DROP TABLE IF EXISTS w7kv" >/dev/null
P "CREATE TABLE w7kv (id bigint PRIMARY KEY, v bigint NOT NULL, pad text NOT NULL)" >/dev/null
P "SELECT kingres.create_distributed_table('w7kv', 'id', bucket_count => ${buckets})" >/dev/null
total_bytes() { local n t=0 v; for n in "$@"; do v="$(PH "${n}" "SELECT coalesce(sum(partition_size),0) FROM kingres.buckets WHERE table_name = 'w7kv'::regclass")"; t=$((t + v)); done; echo "${t}"; }
load_rows() { P "INSERT INTO w7kv SELECT i, i, repeat('x', 100) FROM generate_series($1::bigint, $2::bigint) i" >/dev/null; }
# bytes per row from a first load, then the rest until a bucket holds about --bucket-mb
load_rows 1 200000
P "CHECKPOINT" >/dev/null 2>&1 || true
b0="$(total_bytes 1 2 3)"
per_row=$((b0 / 200000)); [ "${per_row}" -gt 0 ] || die "the size of a row could not be read (kingres.buckets.partition_size is ${b0})"
want_rows=$(( buckets * mb * 1048576 / per_row ))
note "row size ${per_row} B, ${want_rows} rows for ${buckets} buckets of ${mb} MiB"
for ((lo = 200001; lo <= want_rows; lo += 2000000)); do
  hi=$((lo + 1999999)); [ "${hi}" -le "${want_rows}" ] || hi="${want_rows}"
  load_rows "${lo}" "${hi}"
done
P "ANALYZE" >/dev/null
P "CHECKPOINT" >/dev/null 2>&1 || true
total="$(total_bytes 1 2 3)"
fig table_bytes "${total}" B
fig bucket_bytes_mean "$((total / buckets))" B
fig rows "${want_rows}" rows

"${cl}" add-server 4
tg="$(P "SELECT group_id FROM kingres.nodes WHERE host = 'kgb-k4' AND role = 'primary'")"
[ -n "${tg}" ] || die "the fourth server has no group"
cid="$(P "SELECT colocation_id FROM kingres.dist_table WHERE relid = 'w7kv'::regclass")"
bk="$(P "SELECT bucket FROM kingres.buckets WHERE table_name = 'w7kv'::regclass AND group_id = 1 ORDER BY bucket LIMIT 1")"
[ -n "${bk}" ] || die "no bucket on group 1"
note "bucket ${bk} of colocation ${cid} moves from group 1 to group ${tg}"

# WAL counters: generated (pg_stat_wal) and sent to the standbys (pg_stat_replication), per server, in one snapshot
snap() { # snap FILE
  local n
  : >"$1"
  for n in 1 2 3 4; do
    printf 'k%s\t%s\t%s\n' "${n}" "$(PH "${n}" "SELECT wal_bytes::bigint FROM pg_stat_wal")" "$(PH "${n}" "SELECT coalesce(max(pg_wal_lsn_diff(sent_lsn, '0/0'))::bigint, 0) FROM pg_stat_replication")" >>"$1"
  done
}

# the foreground load: a write script over the keys of the table, at half of the rate that the system gave
fg_pid=""
if [ "${load}" = write50 ]; then
  docker exec -i kgb-client sh -c 'cat > /out/w7_write.sql' <<'SQL'
\set id random(1, :rows)
UPDATE w7kv SET v = v + 1 WHERE id = :id;
SQL
  hosts="$("${cl}" connstr)"
  docker exec kgb-client sh -c "pgbench -n -M prepared -c 16 -j 4 -T 15 -D rows=${want_rows} -f /out/w7_write.sql '${hosts}'" >"${out}/rate-test.txt" 2>&1 || true
  rate="$(sed -n 's/^tps = \([0-9.]*\).*/\1/p' "${out}/rate-test.txt" | head -1)"
  rate="${rate%.*}"; if [ -z "${rate}" ] || [ "${rate}" -le 0 ]; then die "the 15 s test of the write load gave no rate"; fi
  rate=$((rate / 2)); fig load_rate "${rate}" tx/s
  docker exec kgb-client sh -c "rm -f /out/w7fg.*; pgbench -n -M prepared -c 16 -j 4 -T 1800 -R ${rate} -D rows=${want_rows} -f /out/w7_write.sql -l --log-prefix=/out/w7fg '${hosts}' >/out/w7fg.txt 2>&1" &
  fg_pid=$!
  sleep 20
fi

# the phase sampler: every 50 ms, the newest move
docker exec -i kgb-client sh -c 'cat > /out/w7_sample.sql' <<'SQL'
SELECT (extract(epoch from clock_timestamp()) * 1000)::bigint, move_id, phase FROM kingres.bucket_move_status ORDER BY move_id DESC LIMIT 1;
\watch 0.05
SQL
docker exec -d kgb-client sh -c "stdbuf -oL psql -X -At '${sc}' -f /out/w7_sample.sql > /out/w7_phase.log 2>&1"
sleep 1
snap "${out}/wal-before.tsv"
t_start="$(now_ms)"
if [ "${mode}" = move ]; then
  mid="$(P "SELECT kingres.move_bucket(${cid}, ${bk}, ${tg})")"
  t_ret="$(now_ms)"
  fig move_call_ms "$((t_ret - t_start))" ms
  # the move itself is over when it reaches cleaning (the bucket is switched); the orphan tables of the source live for kingres.move_cleanup_delay (10 min by default),
  # so the cell cleans them at once, timed on its own
  for _ in $(seq 1 3600); do
    case "$(P "SELECT phase FROM kingres.bucket_move_status WHERE move_id = ${mid}")" in cleaning | done) break ;; esac
    sleep 1
  done
  t_done="$(now_ms)"
  fig move_to_cleaning_ms "$((t_done - t_start))" ms
  t_c0="$(now_ms)"; P "SELECT kingres.cleanup_moved_buckets(true)" >/dev/null; fig orphan_cleanup_ms "$(( $(now_ms) - t_c0 ))" ms
else
  tid="$("${cl}" rebalance)"
  for _ in $(seq 1 7200); do
    st="$("${cl}" api 1 GET "/tasks/${tid}" | sed -n 's/^{"id":[0-9]*,"kind":"[^"]*","state":"\([a-z]*\)".*/\1/p')"
    case "${st}" in done | failed | cancelled) break ;; esac
    sleep 2
  done
  t_done="$(now_ms)"
  fig rebalance_state_is_done "$([ "${st}" = "done" ] && echo 1 || echo 0)" bool
  fig rebalance_ms "$((t_done - t_start))" ms
fi
sleep 2
snap "${out}/wal-after.tsv"
docker exec kgb-client sh -c 'pkill -f '[w]7_sample.sql'; true' >/dev/null 2>&1 || true
if [ -n "${fg_pid}" ]; then
  docker exec kgb-client sh -c 'pkill '[p]gbench'; true' >/dev/null 2>&1 || true
  wait "${fg_pid}" 2>/dev/null || true
fi
docker cp kgb-client:/out/w7_phase.log "${out}/phase.log" >/dev/null
docker exec kgb-client sh -c 'cat /out/w7fg.* 2>/dev/null' >"${out}/fg-log.txt" || true

# the figures: duration of each phase (first sample of a phase to the first sample of the next), WAL generated and sent, the dip of the load
awk -F'|' 'NF == 3 && $3 != "" { if ($3 != last) { if (last != "") printf "phase_%s_ms\t%d\tms\n", last, $1 - since; last = $3; since = $1 } end = $1 }
  END { if (last != "" && last != "done") printf "phase_%s_ms\t%d\tms\n", last, end - since }' "${out}/phase.log" >>"${out}/summary.tsv"
# a rebalance is several moves one after the other: each starts with a sample in the phase preparing (the table of kingres.bucket_move_status is not read for this)
[ "${mode}" != rebalance ] || fig rebalance_moves "$(grep -c '^phase_preparing_ms' "${out}/summary.tsv")" moves
paste "${out}/wal-before.tsv" "${out}/wal-after.tsv" | awk -F'\t' '{ g = $5 - $2; s = $6 - $3; if (s < 0) s = 0; printf "wal_generated_%s\t%d\tB\nwal_sent_to_standby_%s\t%d\tB\n", $1, g, $1, s; tg += g; ts += s }
  END { printf "wal_generated_total\t%d\tB\nwal_sent_total\t%d\tB\n", tg, ts }' >>"${out}/summary.tsv"
if [ -s "${out}/fg-log.txt" ]; then
  # pgbench log: client, transaction, latency us, script, epoch s, epoch us; per-second throughput and the mean latency before the move and during it
  awk -v t0="${t_start}" -v t1="${t_done}" '{ ms = $5 * 1000 + int($6 / 1000); s = int(ms / 1000); n[s]++; lat[s] += $3 }
    END { for (s in n) { ms = s * 1000; if (ms >= t0 - 15000 && ms < t0) { b += n[s]; bs++; bl += lat[s] } else if (ms >= t0 && ms < t1) { d += n[s]; ds++; dl += lat[s]; if (min == 0 || n[s] < min) min = n[s] } }
      if (bs) printf "fg_tps_before\t%.1f\ttx/s\nfg_latency_before_us\t%.0f\tus\n", b / bs, bl / b; if (ds) printf "fg_tps_during\t%.1f\ttx/s\nfg_tps_worst_second\t%d\ttx/s\nfg_latency_during_us\t%.0f\tus\n", d / ds, min, dl / d }' "${out}/fg-log.txt" >>"${out}/summary.tsv"
fi
cat "${out}/summary.tsv"
