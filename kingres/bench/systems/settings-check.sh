#!/usr/bin/env bash
#
# kingres/bench/systems/settings-check.sh
#
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Reads the settings every instance of a running system actually has and compares them with systems/pg-common.conf (issue 119: "held equal" is a claim that
# is measured here, not assumed). For every instance of the system it writes into DIR
#   settings-<instance>.tsv       name, setting, unit, source of every row of pg_settings
#   role-settings-<instance>.txt  pg_db_role_setting (a per-database or per-role synchronous_commit would change the durability)
#   replication-<instance>.txt    pg_stat_replication of the instance (application_name, state, sync_state), and synchronous_standby_names
# and then compares every setting of pg-common.conf with the instance. A difference that systems/settings-differences.txt does not list for this system
# (with its reason) fails the check (exit 1); a listed difference is printed and written to DIR/settings-differences.txt, so the report shows what differs
# between the systems instead of claiming equality. The durability line (fsync, synchronous_commit, full_page_writes, synchronous_standby_names) is printed for every instance.
#
# Usage: settings-check.sh SYSTEM DIR      SYSTEM is s1, s2, s3 or s4; the system is up.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=../rig/go-ahead.sh
. "${here}/../rig/go-ahead.sh"
bench_require_go
die() { echo "settings-check: $*" >&2; exit 1; }
system="${1:-}" dir="${2:-}"
if [ -z "${system}" ] || [ -z "${dir}" ]; then die "usage: settings-check.sh s1|s2|s3|s4 DIR"; fi
mkdir -p "${dir}"

# psql_of INSTANCE prints the command line that runs psql in the instance (a read-only session on its first database). An instance is CONTAINER or CONTAINER:PORT.
# S1 is read over the local socket (its initdb uses trust for local and scram for TCP), S2 over TCP on 127.0.0.1 (trust there), S3 and S4 as the service role.
psql_of() {
  # INSTANCE is CONTAINER, CONTAINER:PORT or CONTAINER:PORT:PWHOST (a standby has the roles of its primary, so the password is the service password of the primary's server)
  local c="${1%%:*}" rest="" port=5432 pwh="${1%%:*}"
  if [ "${c}" != "${1}" ]; then rest="${1#*:}"; port="${rest%%:*}"; [ "${rest}" = "${port}" ] || pwh="${rest#*:}"; fi
  case "${system}" in
    s1) echo "docker exec kgb-s1 psql -X -At -U postgres -d postgres" ;;
    s2) echo "docker exec ${c} psql -X -At -h 127.0.0.1 -U postgres -d postgres" ;;
    s3 | s4) echo "docker exec -e PGPASSWORD=$(docker exec "${pwh}" cat /var/lib/kingres/service-credentials) ${c} psql -X -At -h 127.0.0.1 -p ${port} -U kingresd -d bench" ;;
  esac
}
case "${system}" in
  s1) insts="kgb-s1" ;;
  s2) insts="$(docker ps --format '{{.Names}}' | grep -E '^kgb-pg[0-9]+$' | sort)" ;;
  s3 | s4)
    # every instance of the shard catalog (kingres.node): the primaries and the standbys, with the port each runs on
    first="$(docker ps --format '{{.Names}}' | grep -E '^kgb-k[0-9]+$' | sort | sed -n 1p)"
    [ -n "${first}" ] || die "no server of ${system} runs"
    # shellcheck disable=SC2046
    insts="$($(psql_of "${first}") -c "SELECT n.host || ':' || n.port || ':' || coalesce((SELECT p.host FROM kingres.node p WHERE p.group_id = n.group_id AND p.role = 'primary' LIMIT 1), n.host) FROM kingres.node n ORDER BY n.host, n.port")"
    [ -n "${insts}" ] || insts="$(docker ps --format '{{.Names}}' | grep -E '^kgb-k[0-9]+$' | sort)" ;;
  *) die "unknown system ${system}" ;;
esac
[ -n "${insts}" ] || die "no instance of ${system} runs"

# the expected values of pg-common.conf in canonical units (bytes, seconds, or the text)
expected="${dir}/settings-expected.tsv"
awk -F= '
  /^[[:space:]]*#/ || NF < 2 { next }
  { n = $1; v = $2; gsub(/^[ \t]+|[ \t]+$/, "", n); gsub(/^[ \t]+|[ \t]+$/, "", v)
    if (v ~ /^[0-9]+(kB|MB|GB|TB)$/) { u = v; sub(/^[0-9]+/, "", u); k = v + 0
      m["kB"] = 1024; m["MB"] = 1048576; m["GB"] = 1073741824; m["TB"] = 1099511627776; v = k * m[u] }
    else if (v ~ /^[0-9]+min$/) { v = (v + 0) * 60 }
    print n "\t" v }' "${here}/pg-common.conf" >"${expected}"

fail=0
rm -f "${dir}/ok"
: >"${dir}/settings-differences.txt"
for i in ${insts}; do
  # shellcheck disable=SC2046
  p="$(psql_of "${i}")"
  i="${i%:*}"; case "${system}" in s3 | s4) i="${i//:/-}" ;; esac # the label of the instance in file names (kgb-k3-6432)
  ${p} -F $'\t' -c "SELECT name, setting, coalesce(unit, ''), source FROM pg_settings ORDER BY name" >"${dir}/settings-${i}.tsv" || die "cannot read pg_settings of ${i}"
  ${p} -c "SELECT coalesce(d.datname, '-'), coalesce(r.rolname, '-'), setconfig FROM pg_db_role_setting s LEFT JOIN pg_database d ON d.oid = s.setdatabase LEFT JOIN pg_roles r ON r.oid = s.setrole" >"${dir}/role-settings-${i}.txt" || true
  { ${p} -c "SELECT application_name, state, sync_state FROM pg_stat_replication ORDER BY 1" || true; printf 'synchronous_standby_names\t%s\n' "$(${p} -c "SHOW synchronous_standby_names" || true)"; } >"${dir}/replication-${i}.txt"
  # compare, in canonical units
  awk -F'\t' -v inst="${i}" -v sys="${system}" '
    FNR == NR { want[$1] = $2; next }
    { n = $1; v = $2; u = $3
      if (u == "8kB") v = v * 8192; else if (u == "kB") v = v * 1024; else if (u == "MB") v = v * 1048576; else if (u == "min") v = v * 60; else if (u == "ms") v = v / 1000
      have[n] = v }
    END { for (n in want) { w = want[n]; h = (n in have) ? have[n] : "(not a setting of this build)"
        # a path or list is compared as text; a number as a number; the settings that pg_settings reports as a name with a different spelling are compared in lower case
        if (tolower(h) != tolower(w) && (h + 0 != w + 0 || h !~ /^[0-9.]+$/ || w !~ /^[0-9.]+$/)) print sys "\t" inst "\t" n "\t" w "\t" h } }' \
    "${expected}" "${dir}/settings-${i}.tsv" | sort >"${dir}/settings-diff-${i}.tsv"
  while IFS=$'\t' read -r s inst name want have; do
    # a listed difference is "SYSTEM NAME ~PATTERN REASON": it explains the difference only when the value the instance has matches the extended regular expression
    reason=""
    while read -r ls ln lp lr; do
      case "${ls}" in '#'* | '') continue ;; esac
      if [ "${ls}" = "${s}" ] && [ "${ln}" = "${name}" ] && [[ "${have}" =~ ${lp#\~} ]]; then reason="${lr}"; break; fi
    done <"${here}/settings-differences.txt"
    if [ -n "${reason}" ]; then
      printf '%s\t%s\t%s\twanted %s\thas %s\tlisted: %s\n' "${s}" "${inst}" "${name}" "${want}" "${have}" "${reason}" >>"${dir}/settings-differences.txt"
    else
      printf 'UNLISTED DIFFERENCE %s %s: %s wanted %s has %s\n' "${s}" "${inst}" "${name}" "${want}" "${have}" >&2
      printf '%s\t%s\t%s\twanted %s\thas %s\tUNLISTED\n' "${s}" "${inst}" "${name}" "${want}" "${have}" >>"${dir}/settings-differences.txt"
      fail=1
    fi
  done <"${dir}/settings-diff-${i}.tsv"
  printf 'durability %s: %s\n' "${i}" "$(awk -F'\t' '$1 ~ /^(fsync|synchronous_commit|full_page_writes|synchronous_standby_names|wal_level|max_wal_size|shared_buffers)$/ { printf "%s=%s ", $1, $2 }' "${dir}/settings-${i}.tsv")"
done
# what the product refused of the common settings when they were applied at cluster setup (S3 and S4), with its own text: the reason for a listed difference
if [ -n "${KGB_DATA:-}" ] && [ -f "${KGB_DATA}/kc/config/config-refused.tsv" ]; then cp "${KGB_DATA}/kc/config/config-refused.tsv" "${dir}/config-refused.tsv"; fi
[ "${fail}" = 0 ] || [ -n "${KGB_SETTINGS_WARN:-}" ] || die "the settings of ${system} differ from pg-common.conf in a way that settings-differences.txt does not explain: ${dir}/settings-differences.txt"
# the marker of a passing check, written last: the orchestrator skips the check only when it is there
: >"${dir}/ok"
