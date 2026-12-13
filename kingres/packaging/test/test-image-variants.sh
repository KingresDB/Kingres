#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-image-variants.sh
#
# The two images of a release (phase 16, ADR 0081): the plain image has no interpreter, no LLVM and no development files, and a language cannot be
# created in it; the -full image has PL/Python, PL/Perl and JIT, and a throw-away cluster of it creates the three languages, calls a function of each and
# runs a JIT-compiled query. Neither image has kingres-dev.
#
# Usage:
#   test-image-variants.sh --plain IMAGE --full IMAGE
#
# Needs docker; the images are built with docker/build-image.sh (and --variant full). The containers run as the user of the image and are removed.

set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "${here}/lib.sh"

plain="" full=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        --plain) plain="$2"; shift 2 ;;
        --full) full="$2"; shift 2 ;;
        *) echo "test-image-variants.sh: unknown argument '$1'" >&2; exit 2 ;;
    esac
done
[ -n "${plain}" ] && [ -n "${full}" ] || { echo "test-image-variants.sh: --plain and --full are required" >&2; exit 2; }

# run IMAGE SCRIPT: the script runs in a throw-away container, with a cluster on a socket in the container's temporary directory.
run() { docker run --rm --entrypoint bash "$1" -c "$2" 2>&1; }
cluster='set -e; P=/opt/kingres/bin; D=$(mktemp -d); $P/initdb -D $D/c -U postgres -A trust >/dev/null; $P/pg_ctl -D $D/c -o "-p 5599 -k $D -c listen_addresses=" -l $D/log -w start >/dev/null; q() { $P/psql -X -p 5599 -h $D -U postgres -d postgres -Atq "$@"; }'

note "the plain image: ${plain}"
check_eq "the image variant label is plain" plain "$(docker inspect --format '{{ index .Config.Labels "org.kingres.image.variant" }}' "${plain}" 2>/dev/null || true)"
check "no PL/Python, PL/Perl or JIT file is in the plain image" bash -c '! docker run --rm --entrypoint bash "$1" -c "ls /opt/kingres/lib/postgresql/plpython3.so /opt/kingres/lib/postgresql/plperl.so /opt/kingres/lib/postgresql/llvmjit.so 2>/dev/null" | grep -q .' _ "${plain}"
check "no development file is in the plain image (no kingres-dev)" bash -c '! docker run --rm --entrypoint bash "$1" -c "ls /opt/kingres/include /opt/kingres/lib/postgresql/pgxs 2>/dev/null" | grep -q .' _ "${plain}"
check "a language cannot be created in the plain image" bash -c '! docker run --rm --entrypoint bash "$1" -c "$2; q -c \"create extension plpython3u\"" >/dev/null 2>&1' _ "${plain}" "${cluster}"
check "a query runs with jit on in the plain image (the provider is not there)" bash -c 'docker run --rm --entrypoint bash "$1" -c "$2; q -c \"set jit = on; set jit_above_cost = 0; select 1\"" >/dev/null 2>&1' _ "${plain}" "${cluster}"

note "the -full image: ${full}"
check_eq "the image variant label is full" full "$(docker inspect --format '{{ index .Config.Labels "org.kingres.image.variant" }}' "${full}" 2>/dev/null || true)"
check "the three optional packages are listed in share/packages" bash -c '[ "$(docker run --rm --entrypoint bash "$1" -c "ls /opt/kingres/share/packages | tr \"\\n\" \" \"")" = "jit.json plperl.json plpython.json " ]' _ "${full}"
check "no development file is in the -full image either" bash -c '! docker run --rm --entrypoint bash "$1" -c "ls /opt/kingres/include /opt/kingres/lib/postgresql/pgxs 2>/dev/null" | grep -q .' _ "${full}"
out="$(run "${full}" "${cluster}; q -c \"create extension plpython3u\" -c \"create extension plperlu\" -c \"create extension plperl\"; q -c \"create function py_t(x int) returns int language plpython3u as \\\$\\\$ import json; return len(json.dumps([x])) \\\$\\\$\" -c \"create function pl_u() returns int language plperlu as \\\$\\\$ use List::Util qw(sum); return sum(1,2,3); \\\$\\\$\" -c \"create function pl_t(t text) returns text language plperl as \\\$\\\$ return uc(\\\$_[0]); \\\$\\\$\"; q -c \"select py_t(1), pl_u(), pl_t('a')\"")" || true
check_eq "PL/Python, PL/Perl (untrusted) and PL/Perl run in the -full image" "3|6|A" "$(tail -n1 <<<"${out}")"
out="$(run "${full}" "${cluster}; q -c \"create table t as select i, i % 7 as m from generate_series(1, 200000) i\" -c \"analyze t\"; q -c \"set jit = on; set jit_above_cost = 0; explain (analyze, costs off) select sum(i * 2) from t where m = 3\"")" || true
check "a JIT-compiled query in the -full image shows the JIT line" bash -c 'grep -q "JIT:" <<<"$1" && grep -q "Functions:" <<<"$1"' _ "${out}"

summary
