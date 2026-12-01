#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/extensions/test/check-bundled.sh
#
# Check the bundled third-party extensions (pgvector, pg_cron, pgaudit) of an installed tree, a Debian package or an image
# against the registry (kingres/extensions/extensions.yaml):
#   - every file that the registry lists for the major of the tree is below <prefix>/extensions/<project>/ as a regular file with
#     the SHA-256 of the registry, and nothing else is there;
#   - PostgreSQL finds each library, control file and script through a link to that file (lib/postgresql, share/postgresql/extension);
#   - the licence notice, the licence text and the SBOM of each extension are in the documentation directory;
#   - (a tree whose programs run, and an image) a throw-away server with the libraries preloaded creates each extension and uses it: a
#     vector query that uses an HNSW index, a pg_cron job that runs, an audit line of pgaudit.
#
# Usage:
#   check-bundled.sh --tree PREFIX [--registry FILE] [--doc DIR] [--no-smoke]
#   check-bundled.sh --deb FILE [--registry FILE]          (static checks only: the programs of an unpacked package do not run)
#   check-bundled.sh --image IMAGE [--registry FILE]       (runs the checks inside the image, as the user of the image)
#
#   --tree PREFIX    the installation (/opt/kingres in a package or an image)
#   --doc DIR        the documentation directory with extensions/<project>/ (default /usr/share/doc/kingres, the one of the package)
#   --registry FILE  extensions.yaml (default: the one of the repository that holds this script)
#   --major N        the PostgreSQL major, for a tree that has no share/BUILD-INFO (a developer installation)
#   --no-smoke       do not start a server
#
# Exit status 0 when every check passed.

set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
registry="$(cd "${here}/../../.." && pwd)/extensions/extensions.yaml"
mode=""; target=""; doc="/usr/share/doc/kingres"; smoke=1; major=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        --tree|--deb|--image) mode="$1"; target="$2"; shift 2 ;;
        --registry) registry="$2"; shift 2 ;;
        --doc)      doc="$2"; shift 2 ;;
        --major)    major="$2"; shift 2 ;;
        --no-smoke) smoke=0; shift ;;
        *) echo "check-bundled.sh: unknown argument '$1' (see the header of this script)" >&2; exit 2 ;;
    esac
done
[ -n "${mode}" ] && [ -n "${target}" ] || { echo "check-bundled.sh: needs --tree, --deb or --image" >&2; exit 2; }
[ -f "${registry}" ] || { echo "check-bundled.sh: no registry at ${registry}" >&2; exit 2; }

pass=0; fail=0
ok()   { pass=$((pass + 1)); printf 'ok    %s\n' "$*"; }
bad()  { fail=$((fail + 1)); printf 'FAIL  %s\n' "$*"; }
check() { # check DESCRIPTION COMMAND...
    local d="$1"; shift
    if "$@" >/dev/null 2>&1; then ok "${d}"; else bad "${d}"; fi
}
finish() { printf '\n%d passed, %d failed\n' "${pass}" "${fail}"; [ "${fail}" -eq 0 ]; }

# ------------------------------------------------------------------ image: run this script inside it
if [ "${mode}" = "--image" ]; then
    command -v docker >/dev/null || { echo "check-bundled.sh: docker is not available" >&2; exit 2; }
    exec docker run --rm --entrypoint bash -v "${here}/check-bundled.sh:/check-bundled.sh:ro" -v "${registry}:/registry.yaml:ro" \
        "${target}" /check-bundled.sh --tree /opt/kingres --registry /registry.yaml --doc /usr/share/doc/kingres
fi

# ------------------------------------------------------------------ deb: unpack, then the static checks
if [ "${mode}" = "--deb" ]; then
    work="$(mktemp -d "${TMPDIR:-${HOME}}/check-bundled.XXXXXX")"
    trap 'rm -rf "${work}"' EXIT
    dpkg-deb -x "${target}" "${work}/root" || { echo "check-bundled.sh: cannot unpack ${target}" >&2; exit 2; }
    mode="--tree"; target="${work}/root/opt/kingres"; doc="${work}/root/usr/share/doc/kingres"; smoke=0
fi

prefix="${target}"
[ -d "${prefix}/share" ] || { echo "check-bundled.sh: ${prefix} is not an installation" >&2; exit 2; }

[ -n "${major}" ] || major="$(sed -n 's/^PostgreSQL: .*(major \([0-9]*\)).*/\1/p' "${prefix}/share/BUILD-INFO" 2>/dev/null)"
[ -n "${major}" ] || { echo "check-bundled.sh: ${prefix}/share/BUILD-INFO does not say the major (--major N for a developer installation)" >&2; exit 2; }
echo "installation ${prefix}: PostgreSQL ${major}"

# reg_default EXT MAJOR: the default version that the registry gives the extension for the major.
reg_default() {
    awk -v e="$1" -v m="$2" '$0 == "  - name: " e { inb = 1; next } inb && /^  - name:/ { exit } inb && index($0, "versions: [{major:") > 0 { n = split($0, parts, "major: "); for (i = 2; i <= n; i++) if (parts[i] ~ ("^" m ",")) { sub(/.*default: "/, "", parts[i]); sub(/".*/, "", parts[i]); print parts[i]; exit } }' "${registry}"
}

platform="$(sed -n 's/^platform: //p' "${prefix}/share/BUILD-INFO" 2>/dev/null | head -1)"
platform="${platform:-ubuntu2404-amd64}"
# The registry's lines of this platform: a line without a platform is the default platform (ubuntu2404-amd64), one with platform: "X" is the set of X.
if [ "${platform}" = ubuntu2404-amd64 ]; then reg_lines() { grep -v 'platform: "'; }; else reg_lines() { grep "platform: \"${platform}\""; }; fi
# The files of the registry for this major: "<project>/<file> <sha256>"
mapfile -t listed < <(reg_lines <"${registry}" | sed -En 's/^.*major: '"${major}"', path: "\$extdir\/([^"]+)", sha256: "([0-9a-f]{64})".*$/\1 \2/p')
[ "${#listed[@]}" -gt 0 ] || { echo "check-bundled.sh: the registry lists no bundled file for major ${major}" >&2; exit 2; }
declare -A want=()
projects=()
for l in "${listed[@]}"; do
    want["${l% *}"]="${l#* }"
    p="${l%%/*}"
    case " ${projects[*]:-} " in *" ${p} "*) ;; *) projects+=("${p}") ;; esac
done

# 1. the files and their digests
for f in "${!want[@]}"; do
    p="${prefix}/extensions/${f}"
    if [ ! -f "${p}" ] || [ -L "${p}" ]; then bad "extensions/${f} is a regular file"; continue; fi
    have="$(sha256sum "${p}" | cut -d' ' -f1)"
    if [ "${have}" = "${want[${f}]}" ]; then ok "extensions/${f} has the digest of the registry"; else bad "extensions/${f}: sha256 ${have}, the registry says ${want[${f}]}"; fi
done
extra=0
while IFS= read -r -d '' f; do
    rel="${f#"${prefix}"/extensions/}"
    [ -n "${want[${rel}]:-}" ] || { bad "extensions/${rel} is installed and the registry does not list it"; extra=1; }
done < <(find "${prefix}/extensions" -mindepth 1 \( -type f -o -type l \) -print0 2>/dev/null)
[ "${extra}" = 0 ] && ok "nothing is installed below extensions/ that the registry does not list"

# 2. where PostgreSQL looks
libdir="${prefix}/lib/postgresql"; extdir="${prefix}/share/postgresql/extension"
if pgc="$("${prefix}/bin/pg_config" --pkglibdir 2>/dev/null)" && [ -d "${pgc}" ]; then libdir="${pgc}"; extdir="$("${prefix}/bin/pg_config" --sharedir)/extension"; fi
for f in "${!want[@]}"; do
    base="${f#*/}"
    case "${base}" in *.so) dir="${libdir}" ;; *) dir="${extdir}" ;; esac
    if [ -L "${dir}/${base}" ] && [ "$(readlink -f "${dir}/${base}")" = "$(readlink -f "${prefix}/extensions/${f}")" ]; then
        ok "${dir#"${prefix}"/}/${base} is a link to extensions/${f}"
    else
        bad "${dir#"${prefix}"/}/${base} is not a link to extensions/${f}"
    fi
done

# 3. the documents
if [ -d "${doc}/extensions" ] || [ "${mode}" != "--tree" ] || [ -n "${doc}" ]; then
    for p in "${projects[@]}"; do
        for d in NOTICE sbom.cdx.json abi.txt; do
            check "${doc}/extensions/${p}/${d} is there" test -s "${doc}/extensions/${p}/${d}"
        done
        n="$(find "${doc}/extensions/${p}" -maxdepth 1 -type f \( -name 'LICENSE*' -o -name 'COPYING*' \) 2>/dev/null | wc -l)"
        if [ "${n}" -ge 1 ]; then ok "${p}: the licence text travels with the binaries"; else bad "${p}: no licence text in ${doc}/extensions/${p}"; fi
        if grep -q '"id": "PostgreSQL"' "${doc}/extensions/${p}/sbom.cdx.json" 2>/dev/null; then ok "${p}: the SBOM names the licence"; else bad "${p}: the SBOM does not name the licence"; fi
        if grep -A1 '"kingres:postgresql-major"' "${doc}/extensions/${p}/sbom.cdx.json" 2>/dev/null | grep -q "\"${major}\""; then ok "${p}: the SBOM is the one of PostgreSQL ${major}"; else bad "${p}: the SBOM is not the one of PostgreSQL ${major}"; fi
    done
fi
if grep -q '^UNPINNED extensions:' "${prefix}/share/BUILD-INFO" 2>/dev/null; then bad "BUILD-INFO says the extensions are unpinned (built with KINGRES_EXT_ALLOW_UNPINNED): not a release"; else ok "BUILD-INFO does not say the extensions are unpinned"; fi
for p in "${projects[@]}"; do
    if grep -q '"kingres:unpinned"' "${doc}/extensions/${p}/sbom.cdx.json" 2>/dev/null; then bad "${p}: the SBOM says the build was unpinned"; fi
done
bi="$(grep '^bundled third-party extensions:' "${prefix}/share/BUILD-INFO" 2>/dev/null || true)"
if [ ! -f "${prefix}/share/BUILD-INFO" ]; then echo "(no BUILD-INFO: a developer installation)"; elif [ -n "${bi}" ]; then ok "BUILD-INFO says: ${bi#bundled third-party extensions: }"; else bad "BUILD-INFO has no line about the bundled third-party extensions"; fi

# ------------------------------------------------------------------ a server that uses them
if [ "${smoke}" = 1 ]; then
    if [ "$(id -u)" -eq 0 ]; then echo "(root: no server is started)"; finish; exit $?; fi
    export PATH="${prefix}/bin:${PATH}"
    command -v initdb >/dev/null && "${prefix}/bin/postgres" --version >/dev/null 2>&1 || { bad "the programs of ${prefix} do not run"; finish; exit $?; }
    sd="$(mktemp -d "${TMPDIR:-${HOME}}/check-bundled-pg.XXXXXX")"
    cleanup() { "${prefix}/bin/pg_ctl" -D "${sd}/data" -m immediate stop >/dev/null 2>&1; rm -rf "${sd}"; }
    trap cleanup EXIT
    port=$((40000 + RANDOM % 20000))
    "${prefix}/bin/initdb" -D "${sd}/data" -A trust -U postgres --no-sync >"${sd}/initdb.log" 2>&1 || { bad "initdb"; tail -5 "${sd}/initdb.log"; finish; exit $?; }
    cat >>"${sd}/data/postgresql.conf" <<EOF
listen_addresses = ''
port = ${port}
unix_socket_directories = '${sd}'
shared_preload_libraries = 'pg_stat_statements,pgaudit,pg_cron'
cron.use_background_workers = on
cron.database_name = 'postgres'
max_worker_processes = 24
pgaudit.log = 'write, ddl'
pgaudit.log_relation = on
log_destination = 'stderr'
logging_collector = off
log_line_prefix = '%m [%p] %a '
EOF
    "${prefix}/bin/pg_ctl" -D "${sd}/data" -l "${sd}/server.log" -w -t 60 start >/dev/null 2>&1 || { bad "the server starts with the three libraries preloaded"; tail -20 "${sd}/server.log"; finish; exit $?; }
    ok "the server starts with pgaudit and pg_cron preloaded"
    psqlc() { "${prefix}/bin/psql" -X -A -t -q -h "${sd}" -p "${port}" -U postgres -d postgres -v ON_ERROR_STOP=1 "$@"; }
    check "pg_available_extensions lists vector, pg_cron and pgaudit" test "$(psqlc -c "SELECT count(*) FROM pg_available_extensions WHERE name IN ('vector','pg_cron','pgaudit')")" = 3
    for e in vector pg_cron pgaudit; do check "CREATE EXTENSION ${e}" psqlc -c "CREATE EXTENSION ${e}"; done
    for e in vector pg_cron pgaudit; do
        check "${e} is at the version of the registry ($(reg_default "${e}" "${major}"))" test "$(psqlc -c "SELECT extversion FROM pg_extension WHERE extname = '${e}'")" = "$(reg_default "${e}" "${major}")"
    done
    psqlc -c "CREATE TABLE public.v (id int PRIMARY KEY, e vector(3)); INSERT INTO public.v SELECT i, ('[' || i % 7 || ',' || i % 11 || ',' || i % 13 || ']')::vector FROM generate_series(1, 200) i; CREATE INDEX ON public.v USING hnsw (e vector_l2_ops)" >/dev/null 2>&1
    check "a vector query uses the HNSW index" test "$(psqlc -c "SET enable_seqscan = off; EXPLAIN (COSTS OFF) SELECT id FROM public.v ORDER BY e <-> '[3,4,5]' LIMIT 3" | grep -c 'Index Scan using v_e_idx')" = 1
    psqlc -c "CREATE TABLE public.j (n int); SELECT cron.schedule('t', '1 seconds', \$\$INSERT INTO public.j VALUES (1)\$\$)" >/dev/null 2>&1
    n=0; for _ in $(seq 1 20); do n="$(psqlc -c 'SELECT count(*) FROM public.j')"; [ "${n}" -ge 1 ] && break; sleep 1; done
    check "a pg_cron job runs" test "${n}" -ge 1
    psqlc -c "CREATE TABLE public.k (n int); INSERT INTO public.k VALUES (2)" >/dev/null 2>&1
    sleep 1
    check "pgaudit writes an audit line for a write of this session (a table that the job does not write)" grep -q 'AUDIT: SESSION,[0-9]*,[0-9]*,WRITE,INSERT,TABLE,public.k,' "${sd}/server.log"
fi

finish
