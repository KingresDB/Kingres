#!/usr/bin/env bash
#
# kingres/bench/workloads/w04-joins/run.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# W4, joins in each path of kingres_shard (design 8.2). Usage:
#   run.sh --connstr STR --out DIR [--rows 4000000] [--clients 8] [--seconds 45] [--distributed] [--setup-connstr STR] [--mode simple|prepared]
# Tables (arithmetic on generate_series, so every system holds the same rows and the digests can be compared, H8): orders (--rows rows, distributed by
# customer_id), customer (a tenth of that, distributed by id and colocated with orders), ticket (half of --rows, distributed by id, a colocation group of its own),
# promo (a two-hundredth, distributed by id, small) and region (20 rows, a reference table).
# One script per path (w4_*.sql, the header comments say the path that its EXPLAIN must show, the switch that turns the path off, and the values of the digest run).
# With --distributed on a system of two groups or more (S4), for each script: the EXPLAIN of the statement must name the path (a plan that changed path invalidates the run, exit 1); the digest of the
# answer with the path on and with the switch off must be equal; the script runs with 1 client and with --clients clients for --seconds, with the path on and
# again with the switch off (the complete scan, ADR 0022). Without --distributed (S1, S2) the statements run as plain SQL, with no switch.
# The default --mode is simple: the statement of a pgbench script then reaches the server with its values, as the EXPLAIN assertion saw it (a prepared statement may be
# planned generically and take another path).
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
# shellcheck source=../common/lib.sh
. "${here}/../common/lib.sh"
mode_given=0
for a in "$@"; do [ "${a}" != "--mode" ] || mode_given=1; done
parse_common "$@"
[ "${mode_given}" = 1 ] || MODE=simple
[ "${ROWS}" -ne 100000 ] || ROWS=4000000 # the default of the shared parser is the W6 size; W4 defaults to 4,000,000 orders
[ "${CLIENTS}" -gt 1 ] || die "--clients must be above 1 (the script runs with 1 and with --clients clients)"
customers=$(( ROWS / 10 ))
tickets=$(( ROWS / 2 ))
promos=$(( ROWS / 200 ))
[ "${promos}" -ge 200 ] || die "--rows is too small (at least 40000)"

psql_q "${SETUP_CONNSTR}" "DROP TABLE IF EXISTS orders, customer, ticket, promo, region" >/dev/null
psql -X -q -v ON_ERROR_STOP=1 "${SETUP_CONNSTR}" >/dev/null <<'SQL'
CREATE TABLE region (id int PRIMARY KEY, name text NOT NULL);
CREATE TABLE customer (id bigint PRIMARY KEY, name text NOT NULL, region_id int NOT NULL, segment int NOT NULL);
CREATE TABLE orders (id bigint NOT NULL, customer_id bigint NOT NULL, region_id int NOT NULL, amount numeric NOT NULL, status int NOT NULL, PRIMARY KEY (customer_id, id));
CREATE TABLE ticket (id bigint PRIMARY KEY, customer_id bigint NOT NULL, region_id int NOT NULL, severity int NOT NULL);
CREATE TABLE promo (id bigint PRIMARY KEY, region_id int NOT NULL, pct int NOT NULL);
SQL
if [ "${DISTRIBUTED}" -eq 1 ]; then
  psql_q "${SETUP_CONNSTR}" "SELECT kingres.create_reference_table('region')" >/dev/null
  psql_q "${SETUP_CONNSTR}" "SELECT kingres.create_distributed_table('customer', 'id')" >/dev/null
  psql_q "${SETUP_CONNSTR}" "SELECT kingres.create_distributed_table('orders', 'customer_id', colocate_with => 'customer')" >/dev/null
  psql_q "${SETUP_CONNSTR}" "SELECT kingres.create_distributed_table('ticket', 'id')" >/dev/null
  psql_q "${SETUP_CONNSTR}" "SELECT kingres.create_distributed_table('promo', 'id')" >/dev/null
fi
# a write to a reference table may use constants only (found 2026-12-13: an operator that is not built in is refused), so the 20 rows are literals
regions="$(seq 1 20 | awk '{ printf "%s(%d, '\''r%d'\'')", (NR > 1 ? "," : ""), $1, $1 }')"
psql_q "${SETUP_CONNSTR}" "INSERT INTO region VALUES ${regions}" >/dev/null
chunk=1000000
load() { # load TABLE COUNT SELECT-LIST-over-g
  local t="$1" n="$2" sel="$3" lo hi
  for ((lo = 1; lo <= n; lo += chunk)); do
    hi=$(( lo + chunk - 1 )); [ "${hi}" -le "${n}" ] || hi="${n}"
    psql_q "${SETUP_CONNSTR}" "INSERT INTO ${t} SELECT ${sel} FROM generate_series(${lo}::bigint, ${hi}) g" >/dev/null
  done
  [ "$(psql_q "${SETUP_CONNSTR}" "SELECT count(*) FROM ${t}")" = "${n}" ] || die "${t} holds a different number of rows than ${n}"
}
load customer "${customers}" "g, 'c' || g::text, (1 + g % 20)::int, (g % 10)::int"
load orders "${ROWS}" "g, 1 + (g * 7) % ${customers}, (1 + g % 20)::int, (g % 1000) / 10.0, (g % 5)::int"
load ticket "${tickets}" "g, 1 + (g * 13) % ${customers}, (1 + g % 20)::int, (g % 4)::int"
load promo "${promos}" "g, (1 + g % 20)::int, (g % 30)::int"
psql_q "${SETUP_CONNSTR}" "ANALYZE" >/dev/null
psql_q "${SETUP_CONNSTR}" "CHECKPOINT" >/dev/null 2>&1 || true

# sw_opts "a=off b=off" prints "-c a=off -c b=off", the form of PGOPTIONS
sw_opts() { local s out=""; for s in $1; do out="${out:+${out} }-c ${s}"; done; printf "%s" "${out}"; }
# a script may fix settings for every run of it (path on or off) in a "-- settings: a=b c=d" header
# header FILE KEY prints the value of a "-- KEY: value" comment line of a script
header() { sed -n "s/^-- ${2}: //p" "$1" | head -1; }
# settings_of FILE prints the settings that every run of the script carries; at a small size (under a million orders) the planner may prefer the scan to a repartitioned
# plan by cost, so the script's "-- small:" header (force) is added, and the size is stated in the run descriptor
settings_of() { local s; s="$(header "$1" settings)"; if [ "${ROWS}" -lt 1000000 ]; then s="${s} $(header "$1" small)"; fi; printf "%s" "${s}"; }
# statement FILE prints the SQL of a script without its comments and pgbench commands
statement() { sed '/^--/d;/^\\set/d' "$1"; }
vars_of() { local v out=() p; for p in $(header "$1" vars); do out+=(-v "${p}"); done; printf '%s\n' "${out[@]}"; }
# run_digest FILE [SWITCH]: the md5 of the answer for the values of the "vars" header, with the switch set when one is given
run_digest() {
  local f="$1" sw="${2:-}" opts="" v
  opts="$(sw_opts "$(settings_of "${f}") ${sw}")"
  mapfile -t v < <(vars_of "${f}")
  statement "${f}" | PGOPTIONS="${opts}" psql -X -At -v ON_ERROR_STOP=1 "${v[@]}" "${CONNSTR}" -f - | md5sum | cut -c1-32
}
# the plan of the statement as the client sees it
plan_of() {
  local f="$1" sw="${2:-}" opts="" v
  opts="$(sw_opts "$(settings_of "${f}") ${sw}")"
  mapfile -t v < <(vars_of "${f}")
  { printf 'EXPLAIN (VERBOSE, COSTS OFF) '; statement "${f}"; } | PGOPTIONS="${opts}" psql -X -At -v ON_ERROR_STOP=1 "${v[@]}" "${CONNSTR}" -f -
}
# time_run NAME FILE CLIENTS [SWITCH]: one pgbench run, its figures with the prefix NAME
time_run() {
  local name="$1" f="$2" c="$3" sw="${4:-}" opts="" threads tmp="${OUT}/tmp.$$"
  opts="$(sw_opts "$(settings_of "${f}") ${sw}")"
  threads=$(( c / 2 )); [ "${threads}" -ge 1 ] || threads=1
  rm -f "${OUT}/${name}".[0-9]*
  PGOPTIONS="${opts}" pgbench -n -M "${MODE}" -c "${c}" -j "${threads}" -T "${SECONDS_RUN}" --failures-detailed -l "--log-prefix=${OUT}/${name}" -f "${f}" "${CONNSTR}" >"${OUT}/${name}.pgbench.txt" 2>&1 || die "pgbench failed, see ${OUT}/${name}.pgbench.txt"
  : >"${tmp}"
  pgbench_figures "${OUT}/${name}.pgbench.txt" "${tmp}"
  log_percentiles "${OUT}/${name}" "${tmp}"
  awk -F'\t' -v p="${name}_" 'BEGIN { OFS = "\t" } { print p $1, $2, $3 }' "${tmp}" >>"${OUT}/summary.tsv"
  rm -f "${tmp}" "${OUT}/${name}".[0-9]*
}

: >"${OUT}/summary.tsv"
# a cluster of one group (S3) has no path to assert and no complete scan to compare with: its statements run as they are, like on S1 and S2
PATHS=0
if [ "${DISTRIBUTED}" -eq 1 ]; then
  groups="$(psql_q "${SETUP_CONNSTR}" "SELECT count(DISTINCT group_id) FROM kingres.buckets")"
  printf 'groups\t%s\tcount\n' "${groups}" >>"${OUT}/summary.tsv"
  [ "${groups}" -lt 2 ] || PATHS=1
fi
mapfile -t scripts < <(ls "${here}"/w4_*.sql)
printf 'SCRIPTS_HASH=%s\nROWS=%s\nCUSTOMERS=%s\nTICKETS=%s\nPROMOS=%s\nMODE=%s\nCLIENTS=1,%s\nSECONDS=%s\n' "$(script_hash "${scripts[@]}")" "${ROWS}" "${customers}" "${tickets}" "${promos}" "${MODE}" "${CLIENTS}" "${SECONDS_RUN}" >"${OUT}/run.env"
for f in "${scripts[@]}"; do
  name="$(basename "${f}" .sql | sed 's/^w4_//')"
  want="$(header "${f}" path)"
  if [ "${ROWS}" -lt 1000000 ] && [ -n "$(header "${f}" small-path)" ]; then want="$(header "${f}" small-path)"; fi # at a small size force may broadcast the other table
  switch="$(header "${f}" switch)"
  if [ -z "${want}" ] || [ -z "${switch}" ]; then die "${f}: the header lacks path or switch"; fi
  fallback=0
  if [ "${PATHS}" -eq 1 ]; then
    plan="$(plan_of "${f}")"
    printf '%s\n' "${plan}" >"${OUT}/${name}.plan.txt"
    if [ "${want}" = none ]; then
      if grep -q 'Pushed:\|Repartition: [a-z]* \(by\|broadcast\)' <<<"${plan}"; then echo "PATH CHANGED ${name}: expected no path, the plan has one (see ${OUT}/${name}.plan.txt)" >&2; exit 1; fi
    else
      grep -qF "${want}" <<<"${plan}" || { echo "PATH CHANGED ${name}: the plan does not show '${want}' (see ${OUT}/${name}.plan.txt)" >&2; exit 1; }
      fallback=1
    fi
  fi
  d1="$(run_digest "${f}")"
  printf '%s_digest\t%s\t-\n' "${name}" "${d1}" >>"${OUT}/summary.tsv"
  if [ "${fallback}" -eq 1 ]; then
    plan="$(plan_of "${f}" "${switch}")"
    printf '%s\n' "${plan}" >"${OUT}/${name}.fallback-plan.txt"
    if grep -q 'Pushed:' <<<"${plan}" || ! grep -q 'Kingres Distributed Scan' <<<"${plan}"; then echo "SWITCH FAILED ${name}: with ${switch} the plan is not the complete scan (see ${OUT}/${name}.fallback-plan.txt)" >&2; exit 1; fi
    d2="$(run_digest "${f}" "${switch}")"
    [ "${d1}" = "${d2}" ] || { echo "DIGEST MISMATCH ${name}: the path and the complete scan gave different answers" >&2; exit 1; }
  fi
  for c in 1 "${CLIENTS}"; do
    time_run "${name}_c${c}" "${f}" "${c}"
    [ "${fallback}" -eq 0 ] || time_run "${name}_fb_c${c}" "${f}" "${c}" "${switch}"
  done
done

# the limit of a repartitioned join (design 8.2): a moved table above repartition_max_bytes must fail with the error that names the setting
if [ "${PATHS}" -eq 1 ] && [ "${ROWS}" -ge 1000000 ]; then # at a smaller size the share of promo is below the limit even at 1 MB
  msg="$(PGOPTIONS='-c kingres_shard.enable_repartition_join=force -c kingres_shard.repartition_max_bytes=1MB' psql -X -At -v ON_ERROR_STOP=1 "${CONNSTR}" -c "SELECT count(*) FROM orders o JOIN promo p ON p.region_id = o.region_id WHERE o.status = 2 AND p.id < ${promos}" 2>&1 || true)"
  case "${msg}" in
    *repartition_max_bytes*) printf 'limit_error_names_setting\t1\tbool\n' >>"${OUT}/summary.tsv" ;;
    *) printf 'limit_error_names_setting\t0\tbool\n' >>"${OUT}/summary.tsv"; printf '%s\n' "${msg}" >"${OUT}/limit.txt" ;;
  esac
fi
cat "${OUT}/summary.tsv"
