#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/extensions/platform-sets.sh
#
# The ONE rule that says which platforms the registry (kingres/extensions/extensions.yaml) has digest sets for, used by build/build.sh (through skip-platform.sh) and by
# release/release.sh.  A set is a line of files[] of a bundled entry: {major: N, path: "...", sha256: "...", platform: "<name>"}; the platform may be quoted or not
# (both spellings are the same set), a line without a platform belongs to the default platform ubuntu2404-amd64.
#
# Usage:
#   platform-sets.sh has REGISTRY PLATFORM
#       exit 0 when some entry has a set of PLATFORM (any major), 1 otherwise
#   platform-sets.sh missing REGISTRY PLATFORM MAJOR
#       prints the name of every bundled entry that lists files but has no set of PLATFORM for MAJOR, one per line;
#       exit 0 when there is none, 1 when there is at least one (the three extensions need a set each, not just one of them)
set -euo pipefail

cmd="${1:?has or missing}"; registry="${2:?registry}"; platform="${3:?platform}"; major="${4:-}"
[ -f "${registry}" ] || { echo "platform-sets.sh: no registry at ${registry}" >&2; exit 2; }

# name of the entry, major and platform of every file line: "<entry> <major> <platform>" (platform "-" for the default one)
lines="$(awk '
    BEGIN { name = "(unnamed)" }
    /^[[:space:]]*#/ { next }
    /^  - name: / { name = $3; next }
    /\{major: [0-9]+,.*sha256:/ {
        m = $0; sub(/.*\{major: /, "", m); sub(/[,}].*/, "", m)
        p = "-"
        if (match($0, /platform: "?[A-Za-z0-9_-]+"?[,} ]/)) {
            p = substr($0, RSTART + 10, RLENGTH - 10); gsub(/["},  ]/, "", p)
        }
        print name, m, p
    }' "${registry}")"

case "${cmd}" in
    has)
        while read -r _ _ p; do [ "${p}" = "${platform}" ] && exit 0; done <<<"${lines}"
        exit 1 ;;
    missing)
        [[ "${major}" =~ ^[0-9]+$ ]] || { echo "platform-sets.sh: missing needs a major" >&2; exit 2; }
        rc=0
        [ -n "${lines}" ] || { echo "(the registry lists no file of a bundled extension)"; exit 1; }
        while read -r e; do
            [ -n "${e}" ] || continue
            if ! grep -qx "${e} ${major} ${platform}" <<<"${lines}"; then printf '%s\n' "${e}"; rc=1; fi
        done < <(awk '{print $1}' <<<"${lines}" | sort -u)
        exit "${rc}" ;;
    *) echo "platform-sets.sh: unknown command ${cmd}" >&2; exit 2 ;;
esac
