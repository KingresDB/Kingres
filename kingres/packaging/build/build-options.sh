#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/build/build-options.sh
#
# The files and the checks that tell kingresd what a build has (phase 16, sections 1.1 and 4.1):
#
#   build-options.sh write --stage DIR --pg-major N --option NAME=VALUE... [--lib NAME=VERSION]...
#       writes DIR/share/BUILD-OPTIONS: one key=value line for each of gssapi, ldap, pam, plpython, plperl and llvm (enabled or disabled),
#       pg_major, and the versions of the libraries that were used. kingresd reads the six options (internal/instance/buildopts.go); a
#       missing or unparsable file means no external method.
#   build-options.sh check-links --stage DIR --split OUTDIR
#       the checks of section 1.1: the files of the main package link none of libpython, libperl and libLLVM (a file of an optional
#       package may), and postgres has libgssapi_krb5, libldap and libpam among its NEEDED entries exactly when BUILD-OPTIONS says the
#       method is on. OUTDIR is the output of split-packages.sh. The NEEDED entries come from readelf -d (READELF overrides the program).
#   build-options.sh package-json --stage DIR --name NAME --version VERSION --list FILE
#       writes DIR/share/packages/NAME.json: name, version and the files of the list with their SHA-256 (kingresd shows the packages and
#       their versions from it).
#
# Exit status: 0 right; 1 a check failed (on stderr); 2 a usage error.

set -euo pipefail

die() { echo "build-options.sh: $*" >&2; exit 2; }
fail() { echo "build-options.sh: $*" >&2; status=1; }

cmd="${1:-}"
[ -n "${cmd}" ] || die "usage: build-options.sh write|check-links|package-json ..."
shift

stage="" major="" split="" name="" version="" list=""
opts=() libs=()
while [ "$#" -gt 0 ]; do
    case "$1" in
        --stage) stage="$2"; shift 2 ;;
        --pg-major) major="$2"; shift 2 ;;
        --option) opts+=("$2"); shift 2 ;;
        --lib) libs+=("$2"); shift 2 ;;
        --split) split="$2"; shift 2 ;;
        --name) name="$2"; shift 2 ;;
        --version) version="$2"; shift 2 ;;
        --list) list="$2"; shift 2 ;;
        *) die "unknown argument $1" ;;
    esac
done
[ -d "${stage}" ] || die "--stage must be a directory"
status=0

option_on() { # NAME: is the option enabled in the stage's BUILD-OPTIONS
    grep -Eq "^$1=enabled\$" "${stage}/share/BUILD-OPTIONS" 2>/dev/null
}

case "${cmd}" in
    write)
        case "${major}" in 18 | 19) ;; *) die "--pg-major must be 18 or 19" ;; esac
        declare -A val=([gssapi]=disabled [ldap]=disabled [pam]=disabled [plpython]=disabled [plperl]=disabled [llvm]=disabled)
        for o in "${opts[@]}"; do
            k="${o%%=*}" v="${o#*=}"
            [ "${k}" != "${o}" ] || die "--option wants NAME=VALUE: ${o}"
            [ -n "${val[${k}]:-}" ] || die "unknown option ${k}"
            case "${v}" in enabled | disabled) ;; *) die "the value of ${k} must be enabled or disabled" ;; esac
            val[${k}]="${v}"
        done
        mkdir -p "${stage}/share"
        {
            echo "# Written by the build (kingres/packaging/build/build-options.sh): what this installation was built with."
            for k in gssapi ldap pam plpython plperl llvm; do echo "${k}=${val[${k}]}"; done
            echo "pg_major=${major}"
            for l in "${libs[@]}"; do
                case "${l}" in [a-z0-9_]*=[A-Za-z0-9._+:~-]*) echo "lib.${l}" ;; *) die "--lib wants NAME=VERSION: ${l}" ;; esac
            done
        } >"${stage}/share/BUILD-OPTIONS"
        ;;

    check-links)
        [ -d "${split}" ] || die "--split must be the directory that split-packages.sh wrote"
        [ -f "${stage}/share/BUILD-OPTIONS" ] || { fail "no share/BUILD-OPTIONS in the stage"; exit "${status}"; }
        readelf="${READELF:-readelf}"
        needed() { "${readelf}" -d "$1" 2>/dev/null | sed -n 's/.*(NEEDED).*\[\(.*\)\].*/\1/p'; }
        # The files of the main package: none may need an interpreter or LLVM library.
        while IFS= read -r rel; do
            f="${stage}/${rel}"
            if [ ! -f "${f}" ] || [ -L "${f}" ]; then continue; fi
            n="$(needed "${f}")" || true
            [ -n "${n}" ] || continue
            if grep -Eq '^(libpython|libperl|libLLVM)' <<<"${n}"; then
                fail "${rel} is in the main package and links an interpreter or LLVM library: $(grep -E '^(libpython|libperl|libLLVM)' <<<"${n}" | tr '\n' ' ')"
            fi
        done <"${split}/main.files"
        # The server has the libraries of the methods exactly when BUILD-OPTIONS says so.
        pg="${stage}/bin/postgres"
        if [ -f "${pg}" ]; then
            n="$(needed "${pg}")" || true
            for pair in gssapi:libgssapi_krb5 ldap:libldap pam:libpam; do
                opt="${pair%%:*}" lib="${pair#*:}"
                has=0
                grep -Eq "^${lib}" <<<"${n}" && has=1
                if option_on "${opt}" && [ "${has}" -eq 0 ]; then
                    fail "BUILD-OPTIONS says ${opt} is enabled and postgres does not need ${lib}"
                elif ! option_on "${opt}" && [ "${has}" -eq 1 ]; then
                    fail "BUILD-OPTIONS says ${opt} is disabled and postgres needs ${lib}"
                fi
            done
        else
            fail "no bin/postgres in the stage"
        fi
        ;;

    package-json)
        if [ -z "${name}" ] || [ -z "${version}" ] || [ ! -f "${list}" ]; then die "package-json needs --name, --version and --list"; fi
        case "${name}" in plpython | plperl | jit) ;; *) die "the package ${name} is not an optional package of the release" ;; esac
        case "${version}" in *[!A-Za-z0-9._+~:-]*) die "bad version ${version}" ;; esac
        mkdir -p "${stage}/share/packages"
        out="${stage}/share/packages/${name}.json"
        {
            printf '{"name":"%s","version":"%s","files":[' "${name}" "${version}"
            first=1
            while IFS= read -r rel; do
                [ -n "${rel}" ] || continue
                case "${rel}" in *\"* | *\\* | /* | *..*) die "a path that cannot be written to the file: ${rel}" ;; esac
                sum="$(sha256sum "${stage}/${rel}" | cut -d' ' -f1)" || die "cannot read ${rel}"
                [ "${first}" -eq 1 ] || printf ','
                first=0
                printf '{"path":"%s","sha256":"%s"}' "${rel}" "${sum}"
            done <"${list}"
            printf ']}\n'
        } >"${out}"
        if [ "${first:-1}" -ne 0 ]; then rm -f "${out}"; die "the list of ${name} is empty: an optional package is never empty"; fi
        ;;

    *) die "unknown command ${cmd}" ;;
esac
exit "${status}"
