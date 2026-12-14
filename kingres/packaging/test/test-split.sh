#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-split.sh
#
# Tests the split of a staged tree into packages and the files that describe a build (phase 16, sections 1.1 and 4.1) without Docker, a compiler or a
# package manager: split-packages.sh with packages.manifest, and build-options.sh (BUILD-OPTIONS, the link checks with a stand-in for readelf, and
# share/packages/<name>.json). Each rule has a case that must pass and a case that must fail, so that no check passes vacuously.
# The real proof (the packages of a real build, their dependencies, the upgrade by set) needs Docker: see the increments 2 and 3 of the design.
#
# Usage: test-split.sh [--work DIR]      (default $HOME/kingres-test-split; the folder is removed at the end)

set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
pkg="$(cd "${here}/.." && pwd)"
split="${pkg}/build/split-packages.sh"
opts="${pkg}/build/build-options.sh"
manifest="${pkg}/build/packages.manifest"
work="${HOME}/kingres-test-split"
while [ "$#" -gt 0 ]; do case "$1" in --work) work="$2"; shift 2 ;; *) echo "unknown argument $1" >&2; exit 2 ;; esac; done
# shellcheck source=lib.sh
. "${here}/lib.sh"

[ ! -e "${work}" ] || { echo "test-split.sh: ${work} exists; remove it or give --work" >&2; exit 2; }
mkdir -p "${work}"
trap 'rm -rf "${work}"' EXIT

stage="${work}/stage"
mk() { mkdir -p "${stage}/$(dirname "$1")"; printf '%s\n' "${2:-content of $1}" >"${stage}/$1"; }
fake_stage() {
    rm -rf "${stage}"
    mkdir -p "${stage}"
    for f in bin/postgres bin/psql bin/pg_config bin/kingresd lib/libpq.so.5 lib/libpq.so lib/postgresql/plpgsql.so lib/postgresql/kingres_shard.so \
        lib/postgresql/plpython3.so lib/postgresql/hstore_plpython3.so lib/postgresql/jsonb_plpython3.so \
        lib/postgresql/plperl.so lib/postgresql/hstore_plperl.so \
        lib/postgresql/llvmjit.so lib/postgresql/llvmjit_types.bc lib/postgresql/bitcode/postgres/main.bc lib/postgresql/bitcode/postgres.index.bc \
        share/postgresql/extension/plpgsql.control share/postgresql/extension/plpython3u.control share/postgresql/extension/hstore_plpython3u.control share/postgresql/extension/plperl.control \
        share/postgresql/extension/plperlu--1.0.sql share/postgresql/extension/kingres_shard.control share/BUILD-INFO \
        include/postgres.h lib/pkgconfig/libpq.pc lib/postgresql/pgxs/Makefile.global lib/libpgcommon.a lib/libpgport.a; do mk "${f}"; done
}
lines() { grep -c '' "$1" 2>/dev/null || echo 0; }

# --- the split --------------------------------------------------------------------------------------------------------------------
note "the split of a stage"
fake_stage
out="${work}/out"
check "the split of a right stage passes with every optional package required" "${split}" --stage "${stage}" --out "${out}" --require plpython,plperl,jit,dev
check_eq "plpython owns the language, its transforms and its control files" "5" "$(lines "${out}/plpython.files")"
check_eq "plperl owns the language, its transform and its files" "4" "$(lines "${out}/plperl.files")"
check_eq "jit owns the provider, the types file and the bitcode" "4" "$(lines "${out}/jit.files")"
check_eq "dev owns the headers, the PGXS kit, pkgconfig, libpq.so and the two static libraries" "6" "$(lines "${out}/dev.files")"
check "the main package owns the server and the clients" grep -qx 'bin/postgres' "${out}/main.files"
check "the main package owns pg_config (the PG_CONFIG of PGXS needs no header)" grep -qx 'bin/pg_config' "${out}/main.files"
check "the main package owns the languages that need no package (plpgsql)" grep -qx 'lib/postgresql/plpgsql.so' "${out}/main.files"
check "the main package owns the KingresDB extensions" grep -qx 'lib/postgresql/kingres_shard.so' "${out}/main.files"
check "the main package owns no file of an optional package" bash -c "! grep -E 'plpython|plperl|llvmjit|bitcode|pgxs' '${out}/main.files'"
check "the lists together are the stage and no file is in two" bash -c \
    "test \"\$(cat '${out}'/*.files | wc -l)\" = \"\$(find '${stage}' -type f | wc -l)\" && test -z \"\$(cat '${out}'/*.files | sort | uniq -d)\""
# a link is a file of the stage too
ln -s plpgsql.so "${stage}/lib/postgresql/link.so"
check "a link is listed and owned once" bash -c "'${split}' --stage '${stage}' --out '${out}' >/dev/null && grep -qx 'lib/postgresql/link.so' '${out}/main.files'"

note "what must fail"
check "a package that is required and has no file fails" bash -c "! '${split}' --stage '${stage}' --out '${out}' --require plruby 2>/dev/null"
rm -rf "${stage}/lib/postgresql/bitcode" "${stage}/lib/postgresql/llvmjit.so" "${stage}/lib/postgresql/llvmjit_types.bc"
check "a build without the JIT files fails when the jit package is required" bash -c "! '${split}' --stage '${stage}' --out '${out}' --require jit 2>/dev/null"
check "and passes when it is not required" "${split}" --stage "${stage}" --out "${out}" --require plpython,plperl
fake_stage
printf 'plperl lib/postgresql/plpython3.so\n' | cat "${manifest}" - >"${work}/ambiguous.manifest"
check "a file that two packages claim fails, and says which" bash -c \
    "! '${split}' --stage '${stage}' --out '${out}' --manifest '${work}/ambiguous.manifest' 2>'${work}/err' && grep -q 'plpython3.so belongs to more than one package' '${work}/err'"
printf 'main lib/*\n' >"${work}/main.manifest"
check "the main package cannot name patterns" bash -c "! '${split}' --stage '${stage}' --out '${out}' --manifest '${work}/main.manifest' 2>/dev/null"
printf 'plpython\n' >"${work}/bad.manifest"
check "a bad manifest line fails" bash -c "! '${split}' --stage '${stage}' --out '${out}' --manifest '${work}/bad.manifest' 2>/dev/null"
check "a missing stage is a usage error" bash -c "! '${split}' --stage '${work}/none' --out '${out}' 2>/dev/null"

# --- BUILD-OPTIONS ----------------------------------------------------------------------------------------------------------------
note "BUILD-OPTIONS"
fake_stage
check "write with all six options" "${opts}" write --stage "${stage}" --pg-major 18 --option gssapi=enabled --option ldap=enabled --option pam=enabled \
    --option plpython=enabled --option plperl=enabled --option llvm=enabled --lib libkrb5=1.20.1 --lib llvm=18
bo="${stage}/share/BUILD-OPTIONS"
for k in gssapi ldap pam plpython plperl llvm; do check "${k} is enabled" grep -qx "${k}=enabled" "${bo}"; done
check "the major is written" grep -qx 'pg_major=18' "${bo}"
check "a library version is written" grep -qx 'lib.libkrb5=1.20.1' "${bo}"
"${opts}" write --stage "${stage}" --pg-major 19 --option gssapi=enabled
check "an option that is not given is disabled" grep -qx 'ldap=disabled' "${bo}"
check "an unknown option fails" bash -c "! '${opts}' write --stage '${stage}' --pg-major 18 --option selinux=enabled 2>/dev/null"
check "a value that is not enabled or disabled fails" bash -c "! '${opts}' write --stage '${stage}' --pg-major 18 --option ldap=auto 2>/dev/null"
check "another major fails" bash -c "! '${opts}' write --stage '${stage}' --pg-major 17 2>/dev/null"

# --- the link checks (readelf is a stand-in) --------------------------------------------------------------------------------------
note "the link checks"
needs="${work}/needs"   # one file: for each path suffix, the NEEDED entries
cat >"${work}/readelf" <<'EOS'
#!/usr/bin/env bash
# a stand-in for readelf -d FILE: the entries come from $NEEDS_FILE, lines "<path suffix> <lib> <lib>..."
f="${2}"
while read -r suffix libs; do
    case "${f}" in *"${suffix}") for l in ${libs}; do echo " 0x0000000000000001 (NEEDED)             Shared library: [${l}.so.1]"; done ;; esac
done <"${NEEDS_FILE}"
exit 0
EOS
chmod +x "${work}/readelf"
export READELF="${work}/readelf" NEEDS_FILE="${needs}"
fake_stage
"${opts}" write --stage "${stage}" --pg-major 18 --option gssapi=enabled --option ldap=enabled --option pam=enabled --option plpython=enabled --option plperl=enabled --option llvm=enabled
"${split}" --stage "${stage}" --out "${out}" >/dev/null
printf 'bin/postgres libc libgssapi_krb5 libldap libpam\nlib/postgresql/plpython3.so libpython3.12\nlib/postgresql/plperl.so libperl\nlib/postgresql/llvmjit.so libLLVM\nbin/psql libc\n' >"${needs}"
check "a build whose main package links no interpreter and whose server has the three libraries passes" "${opts}" check-links --stage "${stage}" --split "${out}"
printf 'bin/postgres libc libgssapi_krb5 libldap libpam\nlib/postgresql/plpgsql.so libpython3.12\n' >"${needs}"
check "a file of the main package that links libpython fails" bash -c "! '${opts}' check-links --stage '${stage}' --split '${out}' 2>'${work}/err' && grep -q 'plpgsql.so is in the main package and links' '${work}/err'"
printf 'bin/postgres libc libgssapi_krb5 libpam\n' >"${needs}"
check "an enabled method whose library the server does not need fails" bash -c "! '${opts}' check-links --stage '${stage}' --split '${out}' 2>'${work}/err' && grep -q 'ldap is enabled and postgres does not need libldap' '${work}/err'"
"${opts}" write --stage "${stage}" --pg-major 18 --option gssapi=enabled --option ldap=enabled
printf 'bin/postgres libc libgssapi_krb5 libldap libpam\n' >"${needs}"
check "a disabled method whose library the server needs fails" bash -c "! '${opts}' check-links --stage '${stage}' --split '${out}' 2>'${work}/err' && grep -q 'pam is disabled and postgres needs libpam' '${work}/err'"
rm "${stage}/share/BUILD-OPTIONS"
check "a stage without BUILD-OPTIONS fails" bash -c "! '${opts}' check-links --stage '${stage}' --split '${out}' 2>/dev/null"

# --- share/packages/<name>.json ---------------------------------------------------------------------------------------------------
note "share/packages"
fake_stage
"${split}" --stage "${stage}" --out "${out}" >/dev/null
check "the json of plpython is written" "${opts}" package-json --stage "${stage}" --name plpython --version 0.3.0+pg18-1 --list "${out}/plpython.files"
js="${stage}/share/packages/plpython.json"
check "it names the package and its version" grep -q '"name":"plpython","version":"0.3.0+pg18-1"' "${js}"
want="$(sha256sum "${stage}/lib/postgresql/plpython3.so" | cut -d' ' -f1)"
check "it has the digest of each file" grep -q "\"path\":\"lib/postgresql/plpython3.so\",\"sha256\":\"${want}\"" "${js}"
check_eq "it has every file of the list" "5" "$(grep -o '"path"' "${js}" | wc -l)"
check "a name that is not an optional package fails" bash -c "! '${opts}' package-json --stage '${stage}' --name evil --version 1 --list '${out}/plpython.files' 2>/dev/null"
: >"${work}/empty.files"
check "an empty list fails: an optional package is never empty" bash -c "! '${opts}' package-json --stage '${stage}' --name jit --version 1 --list '${work}/empty.files' 2>/dev/null"
printf '../../etc/passwd\n' >"${work}/evil.files"
check "a path that leaves the stage fails" bash -c "! '${opts}' package-json --stage '${stage}' --name jit --version 1 --list '${work}/evil.files' 2>/dev/null"

summary
