#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/build/split-packages.sh
#
# Splits a staged installation tree into packages by packages.manifest (phase 16, section 1.1) and checks the split:
#   - every file of the stage belongs to exactly one package (the main package owns what no pattern names);
#   - no file matches the patterns of two packages;
#   - every package named by --require owns at least one file;
#   - nothing is left out: the lists together are the whole stage.
# It writes one list for each package, OUT/<package>.files (paths relative to the stage, sorted, one per line), and prints a summary.
# It reads the stage and writes only below OUT; it does not need a compiler, a package manager or Docker.
#
# Usage: split-packages.sh --stage DIR --out DIR [--manifest FILE] [--require plpython,plperl,jit]
# Exit status: 0 the split is right; 1 a check failed (what is wrong is on stderr); 2 a usage error.

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
stage="" out="" manifest="${here}/packages.manifest" require=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        --stage) stage="$2"; shift 2 ;;
        --out) out="$2"; shift 2 ;;
        --manifest) manifest="$2"; shift 2 ;;
        --require) require="$2"; shift 2 ;;
        *) echo "split-packages.sh: unknown argument $1" >&2; exit 2 ;;
    esac
done
[ -d "${stage}" ] || { echo "split-packages.sh: --stage must be a directory" >&2; exit 2; }
[ -n "${out}" ] || { echo "split-packages.sh: --out is required" >&2; exit 2; }
[ -f "${manifest}" ] || { echo "split-packages.sh: no manifest ${manifest}" >&2; exit 2; }

# The patterns: parallel arrays.
pkgs=() globs=()
while IFS= read -r line || [ -n "${line}" ]; do
    case "${line}" in '' | '#'*) continue ;; esac
    p="" g="" extra=""
    read -r p g extra <<<"${line}"
    if [ -z "${p}" ] || [ -z "${g}" ] || [ -n "${extra}" ]; then
        echo "split-packages.sh: bad manifest line: ${line}" >&2
        exit 2
    fi
    if [ "${p}" = main ]; then
        echo "split-packages.sh: the main package has no patterns of its own: ${line}" >&2
        exit 2
    fi
    case "${p}" in *[!a-z0-9-]*) echo "split-packages.sh: bad package name ${p}" >&2; exit 2 ;; esac
    pkgs+=("${p}")
    globs+=("${g}")
done <"${manifest}"

mkdir -p "${out}"
rm -f "${out}"/*.files
status=0
declare -A count=()
count[main]=0
for p in "${pkgs[@]}"; do count[${p}]=0; done

# Every regular file and link of the stage, relative to it (a directory that holds files is not listed itself).
while IFS= read -r -d '' f; do
    rel="${f#"${stage}"/}"
    matched=" "
    for i in "${!pkgs[@]}"; do
        # shellcheck disable=SC2053 # the pattern is a glob on purpose
        if [[ "${rel}" == ${globs[$i]} ]]; then
            case "${matched}" in *" ${pkgs[$i]} "*) ;; *) matched+="${pkgs[$i]} " ;; esac
        fi
    done
    # shellcheck disable=SC2086 # the list is words on purpose
    set -- ${matched}
    if [ "$#" -gt 1 ]; then
        echo "split-packages.sh: ${rel} belongs to more than one package:${matched% }" >&2
        status=1
        continue
    fi
    owner="${1:-main}"
    printf '%s\n' "${rel}" >>"${out}/${owner}.files"
    count[${owner}]=$((count[${owner}] + 1))
done < <(find "${stage}" \( -type f -o -type l \) -print0 | sort -z)

for p in main "${pkgs[@]}"; do
    [ -e "${out}/${p}.files" ] || : >"${out}/${p}.files"
    sort -o "${out}/${p}.files" "${out}/${p}.files"
done

# Nothing is left out and nothing is twice: the lists together are the stage.
total=0
for p in "${!count[@]}"; do total=$((total + count[${p}])); done
all="$(find "${stage}" \( -type f -o -type l \) | wc -l)"
if [ "${status}" -eq 0 ] && [ "${total}" -ne "${all}" ]; then
    echo "split-packages.sh: the lists hold ${total} files, the stage ${all}" >&2
    status=1
fi
dups="$(cat "${out}"/*.files | sort | uniq -d | head -n 5)"
if [ -n "${dups}" ]; then
    echo "split-packages.sh: files in two lists: ${dups}" >&2
    status=1
fi

# An optional package that is required must not be empty.
if [ -n "${require}" ]; then
    IFS=, read -r -a need <<<"${require}"
    for p in "${need[@]}"; do
        if [ "${count[${p}]:-0}" -eq 0 ]; then
            echo "split-packages.sh: the package ${p} is required and owns no file" >&2
            status=1
        fi
    done
fi

printf 'split:'
for p in main $(printf '%s\n' "${pkgs[@]}" | sort -u); do printf ' %s=%s' "${p}" "${count[${p}]:-0}"; done
printf '\n'
exit "${status}"
