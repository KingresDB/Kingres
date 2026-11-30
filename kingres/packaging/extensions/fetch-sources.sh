#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/extensions/fetch-sources.sh
#
# Fetch the pinned source archives of the bundled third-party extensions ONCE, before a build, into a local cache directory, and
# check each against the SHA-256 that kingres/extensions/<project>/source.yaml records.  A release build then needs no network for
# the extension sources: the Docker builds get the archives through the build context (docker/build-image.sh, rpm/build-rpm.sh),
# build.sh reads them from the cache (KINGRES_EXT_CACHE), and build-extension.sh checks every one again (SHA-256, git commit, entries)
# before it extracts anything.  source.yaml stays the only place that has the URL and the digest; this script reads them, it
# has no list of its own.  Background: docs/dev/building-extensions.md, "Fetching the sources before the build".
#
# Usage:
#   fetch-sources.sh [--ext-root DIR] [--cache DIR] [--major N] [--stage-to DIR] [--offline] [--retries N] [--quiet]
#
#   --ext-root DIR   the folder with the recipes (default kingres/extensions of this checkout)
#   --cache DIR      the cache (default: $KINGRES_EXT_CACHE, else ${XDG_CACHE_HOME:-$HOME/.cache}/kingres/ext-sources).  It holds
#                    <sha256>.tar.gz, the name build-extension.sh --cache reads.  Never below /tmp, /var/tmp, /dev/shm or /run.
#   --major N        only the archives that PostgreSQL major N builds (default: all majors)
#   --stage-to DIR   also copy the verified archives into DIR (a new or empty directory; this is how a build context gets them)
#   --offline        never touch the network: check the cache only, and fail when an archive is missing
#                    (also KINGRES_EXT_FETCH_OFFLINE=1)
#   --retries N      download attempts per archive (default 5, with a growing pause)
#   --quiet          print only errors and the cache directory
#
# Prints the cache directory on its last line of standard output.  Exit status 0: every archive is in the cache and has its SHA-256.
# A folder without source.yaml files is not an error (nothing to fetch).  When the network is down and a file is missing, the error says
# which file, from where, and under which name to put it by hand.

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
kingres_dir="$(cd "${here}/../.." && pwd)"

die() { printf 'fetch-sources.sh: error: %s\n' "$*" >&2; exit 1; }
say() { [ "${quiet}" = 1 ] || printf '%s\n' "$*"; }

ext_root="${kingres_dir}/extensions"; cache="${KINGRES_EXT_CACHE:-}"; major=""; stage_to=""
offline="${KINGRES_EXT_FETCH_OFFLINE:-0}"; retries=5; quiet=0
while [ "$#" -gt 0 ]; do
    case "$1" in
        --ext-root)  ext_root="$2"; shift 2 ;;
        --cache)     cache="$2"; shift 2 ;;
        --major)     major="$2"; shift 2 ;;
        --stage-to)  stage_to="$2"; shift 2 ;;
        --offline)   offline=1; shift ;;
        --retries)   retries="$2"; shift 2 ;;
        --quiet)     quiet=1; shift ;;
        *) die "unknown argument '$1' (see the header of this script)" ;;
    esac
done
[[ "${retries}" =~ ^[1-9][0-9]*$ ]] || die "--retries must be a positive number"
[ -z "${major}" ] || [[ "${major}" =~ ^[0-9]+$ ]] || die "--major must be a number"
[ -d "${ext_root}" ] || die "no recipe folder ${ext_root}"

if [ -z "${cache}" ]; then
    [ -n "${XDG_CACHE_HOME:-}" ] || [ -n "${HOME:-}" ] || die "no HOME: give --cache or KINGRES_EXT_CACHE"
    cache="${XDG_CACHE_HOME:-${HOME}/.cache}/kingres/ext-sources"
fi
case "${cache}" in /*) ;; *) die "the cache directory must be an absolute path: ${cache}" ;; esac
case "${cache}/" in
    /tmp/*|/var/tmp/*|/dev/shm/*|/run/*) die "the cache directory ${cache} is on a temporary file system: choose one in the home of the build user" ;;
esac
( umask 077 && mkdir -p "${cache}" ) || die "cannot create the cache directory ${cache}"
cache="$(cd "${cache}" && pwd)"
# The cache must be the caller's own and closed to others: a directory that someone else owns or can write to could be filled or swapped under the checks.
# (Every file is hashed anyway; this keeps a hostile directory from making the build fail or fill the disk.)
cache_owner="$(stat -c %u "${cache}")"; cache_mode="$(stat -c %a "${cache}")"
[ "${cache_owner}" = "$(id -u)" ] || die "the cache directory ${cache} is owned by uid ${cache_owner}, not by the user that runs this (uid $(id -u)); give a directory of that user (KINGRES_EXT_CACHE, --cache) or chown it, e.g. when a release is run as root with a cache made by another user"
[ $((8#${cache_mode} & 8#022)) -eq 0 ] || die "the cache directory ${cache} has mode ${cache_mode}: group or others can write to it (chmod go-w)"
[ -w "${cache}" ] || die "the cache directory ${cache} is not writable"
# A download directory left by an interrupted run (older than two hours) is removed; the one of this run is removed by the trap.
dl=""
trap '[ -z "${dl}" ] || rm -rf "${dl}"' EXIT
find "${cache}" -mindepth 1 -maxdepth 1 -type d -name '.dl.??????' -user "$(id -u)" -mmin +120 -exec rm -rf {} + 2>/dev/null || true

# source.yaml -> "<majors> <url> <sha256>" per source entry (the format is fixed: docs/dev/building-extensions.md; extbuild checks the rest at build time).
parse_source() {
    awk -v q="'" '
        function val(s) { sub(/^[^:]*:[ \t]*/, "", s); sub(/[ \t]*#.*$/, "", s); gsub("^[\"" q "]|[\"" q "]$", "", s); return s }
        function flush() { if (url != "" || sha != "") print (majors == "" ? "-" : majors), url, sha; url = ""; sha = ""; majors = "" }
        /^[ \t]*-[ \t]*majors:/ { flush(); m = $0; sub(/^[^\[]*\[/, "", m); sub(/\].*$/, "", m); gsub(/[ \t]/, "", m); majors = "," m ","; next }
        /^[ \t]+url:/    { url = val($0); next }
        /^[ \t]+sha256:/ { sha = val($0); next }
        END { flush() }
    ' "$1"
}

hash_of() { sha256sum "$1" | cut -d' ' -f1; }

sources=()
for s in "${ext_root}"/*/source.yaml; do
    [ -e "${s}" ] || continue
    while IFS= read -r line; do
        [ -n "${line}" ] || continue
        sources+=("$(basename "$(dirname "${s}")") ${line}")
    done < <(parse_source "${s}")
done
if [ "${#sources[@]}" -eq 0 ]; then
    say "no source.yaml in ${ext_root}: nothing to fetch"
    printf '%s\n' "${cache}"
    exit 0
fi

if [ -n "${stage_to}" ]; then
    mkdir -p "${stage_to}"
    [ -z "$(ls -A "${stage_to}")" ] || die "${stage_to} is not empty"
fi

fetched=0; have=0
for e in "${sources[@]}"; do
    read -r proj majors url sha <<<"${e}"
    [ -n "${url}" ] && [ -n "${sha}" ] || die "${proj}: a source entry of source.yaml has no url or no sha256"
    [[ "${sha}" =~ ^[0-9a-f]{64}$ ]] || die "${proj}: the sha256 '${sha}' in source.yaml is not 64 lowercase hex digits"
    case "${url}" in
        https://github.com/*|https://api.pgxn.org/*|https://ftp.postgresql.org/*) ;;
        *) die "${proj}: the url ${url} is not https on a host that the recipe format allows" ;;
    esac
    if [ -n "${major}" ] && [ "${majors}" != "-" ] && [[ "${majors}" != *",${major},"* ]]; then continue; fi
    dest="${cache}/${sha}.tar.gz"
    if [ -f "${dest}" ] && [ "$(hash_of "${dest}")" = "${sha}" ]; then
        say "have   ${proj}: ${sha}.tar.gz"
        have=$((have + 1))
    else
        if [ -e "${dest}" ]; then
            printf 'fetch-sources.sh: %s does not have the SHA-256 in its name: removing it and fetching again\n' "${dest}" >&2
            rm -f "${dest}"
        fi
        hint="Put the archive of ${url} (SHA-256 ${sha}) into ${cache} as ${sha}.tar.gz, from a machine that can reach it or from a copy you trust and have checked with sha256sum, then run this again."
        [ "${offline}" != 1 ] || die "${proj}: ${sha}.tar.gz is not in the cache ${cache} and --offline is set. ${hint}"
        command -v curl >/dev/null || die "curl is not installed. ${hint}"
        dl="$(mktemp -d "${cache}/.dl.XXXXXX")"
        ok=0; n=0; why=""
        while [ "${n}" -lt "${retries}" ]; do
            n=$((n + 1))
            rm -f "${dl}/archive.tar.gz"
            code=""
            if code="$(curl --proto '=https' --tlsv1.2 --fail --silent --show-error --location --max-redirs 5 --connect-timeout 30 --max-time 300 \
                    --max-filesize 209715200 --write-out '%{http_code}' --output "${dl}/archive.tar.gz" "${url}" 2>"${dl}/curl.err")"; then
                # --max-filesize only counts when the server says how long the file is: bound the size that arrived as well.
                if [ "$(wc -c <"${dl}/archive.tar.gz")" -gt 209715200 ]; then why="the archive is larger than 200 MiB"; break; fi
                got="$(hash_of "${dl}/archive.tar.gz")"
                if [ "${got}" = "${sha}" ]; then ok=1; break; fi
                why="the SHA-256 is ${got}, not ${sha}: the pin in source.yaml or the archive upstream changed; this is not a network error and is not worked around"
                hint="Check source.yaml against the upstream release page (docs/dev/building-extensions.md, \"Changing a version\")."
                # A wrong digest is not a network flake: the pin or the upstream archive changed.  Retrying cannot help.
                break
            fi
            why="$(tr '\n' ' ' <"${dl}/curl.err")(HTTP status ${code:-none})"
            # A client error (404, 403, ...) is the answer of the server, not a flake: retrying cannot help.  408, 429 and the 5xx errors and every network error are retried.
            case "${code}" in 4[0-9][0-9]) case "${code}" in 408|429) ;; *) break ;; esac ;; esac
            if [ "${n}" -lt "${retries}" ]; then
                pause=$((n * ${KINGRES_EXT_FETCH_PAUSE:-3}))
                say "retry  ${proj}: attempt ${n} of ${retries} failed (${why}); waiting ${pause} s"
                sleep "${pause}"
            fi
        done
        if [ "${ok}" != 1 ]; then
            rm -rf "${dl}"
            die "${proj}: cannot fetch ${url}: ${why}. ${hint}"
        fi
        mv -f "${dl}/archive.tar.gz" "${dest}"
        rm -rf "${dl}"
        chmod 0644 "${dest}"
        say "fetched ${proj}: ${sha}.tar.gz"
        fetched=$((fetched + 1))
    fi
    if [ -n "${stage_to}" ]; then
        cp "${dest}" "${stage_to}/${sha}.tar.gz"
        [ "$(hash_of "${stage_to}/${sha}.tar.gz")" = "${sha}" ] || die "${proj}: the copy in ${stage_to} does not have the SHA-256 ${sha}"
    fi
done
say "${have} archives already in the cache, ${fetched} fetched"
printf '%s\n' "${cache}"
