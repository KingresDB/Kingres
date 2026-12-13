#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/extensions/build-extension.sh
#
# Build one bundled third-party extension (phase 15, increment 7; docs/design/extension-management-phase15.md,
# "Packaging"; docs/dev/building-extensions.md) from its pinned upstream release against a KingresDB installation, and
# install the result into the staged tree of a package or image.
#
#   1. reads kingres/extensions/<name>/source.yaml and recipe.yaml (extbuild vars checks them);
#   2. downloads the archive from the pinned official URL into a NEW directory, checks its SHA-256, the git commit it was made
#      from and its entries (extbuild checksrc) before anything is extracted or run;
#   3. runs the ABI guard (abi-digest.sh --check): the layout of the structs that extensions see equals the pinned one;
#   4. builds with PGXS against the pg_config of KingresDB, with a fixed environment and prefix maps, installs into a DESTDIR,
#      and sorts every installed file: it ships (recipe "files"/"libraries"), or it is omitted with a reason, or the build fails;
#   5. strips the libraries, checks that they are PostgreSQL modules (Pg_magic_func), that their DT_NEEDED libraries are the ones
#      the recipe allows and that no RUNPATH names the build area;
#   6. installs the files into a private copy of the installation and runs the regression tests of the extension there
#      (make installcheck with its own temporary instance), so that the layout of the package is what is tested;
#   7. installs the files into the stage (PREFIX/extensions/<name>/<file>, with links from the library and the extension
#      directories of the installation), writes the licence files and the SBOM, and prints the digests for the registry.
#
# Usage:
#   build-extension.sh NAME --major N --pg PREFIX [--stage PREFIX] [--work DIR] [--doc-out DIR] [--digests-out FILE]
#                      [--cache DIR] [--extbuild PATH] [--ext-root DIR] [--no-tests] [--jobs N] [--epoch N]
#
#   NAME            the folder of the extension in kingres/extensions
#   --major N       the PostgreSQL major of the installation (checked against pg_config)
#   --pg PREFIX     the installation to build against: a prefix with bin/pg_config, headers and the PGXS files (the staged tree of
#                   build.sh before it removes the development files, or a developer install).  Never modified.
#   --stage PREFIX  the prefix the files are installed into (default: --pg)
#   --work DIR      work area (default $HOME/kingres-ext-work); the build uses DIR/<name>-pg<N>, which this script owns
#   --doc-out DIR   writes DIR/<name>/{NOTICE,<licence files>,sbom.cdx.json,abi.txt}
#   --digests-out F writes the files of the entry for the registry (extbuild files) to F
#   --cache DIR     keeps downloaded archives there under their SHA-256; a cached archive is checked like a downloaded one
#   --extbuild PATH the extbuild program (default: built with go from kingres/control-plane, or KINGRES_EXTBUILD)
#   --ext-root DIR  the folder with the recipes (default kingres/extensions)
#   --no-tests      skip the regression tests (never for a release)
#   --epoch N       SOURCE_DATE_EPOCH for the build and the file times (default: the SOURCE_DATE_EPOCH of the environment, else 1)
#
# Network access is needed once, for the download, unless --cache has the archive.  Nothing else is fetched.
# KINGRES_EXT_NO_DOWNLOAD=1 forbids even that: the archive must be in --cache (put there by fetch-sources.sh, which checks its SHA-256 before the
# build); the archive of the cache is checked again below like a downloaded one.

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
kingres_dir="$(cd "${here}/../.." && pwd)"

die() { printf 'build-extension.sh: error: %s\n' "$*" >&2; exit 1; }
log() { printf '\n==> [%s] %s\n' "${name:-?}" "$*"; }

[ "$#" -ge 1 ] || die "usage: build-extension.sh NAME --major N --pg PREFIX [options] (see the header of this script)"
name="$1"; shift
major=""; pg=""; stage=""; work="${HOME}/kingres-ext-work"; doc_out=""; digests_out=""; cache=""
extbuild="${KINGRES_EXTBUILD:-}"; ext_root="${kingres_dir}/extensions"; run_tests=1; jobs="$(nproc)"
epoch="${SOURCE_DATE_EPOCH:-1}"
while [ "$#" -gt 0 ]; do
    case "$1" in
        --major)       major="$2"; shift 2 ;;
        --pg)          pg="$2"; shift 2 ;;
        --stage)       stage="$2"; shift 2 ;;
        --work)        work="$2"; shift 2 ;;
        --doc-out)     doc_out="$2"; shift 2 ;;
        --digests-out) digests_out="$2"; shift 2 ;;
        --cache)       cache="$2"; shift 2 ;;
        --extbuild)    extbuild="$2"; shift 2 ;;
        --ext-root)    ext_root="$2"; shift 2 ;;
        --no-tests)    run_tests=0; shift ;;
        --jobs)        jobs="$2"; shift 2 ;;
        --epoch)       epoch="$2"; shift 2 ;;
        *) die "unknown argument '$1'" ;;
    esac
done
[[ "${name}" =~ ^[a-z][a-z0-9_]*$ ]] || die "NAME '${name}' is not a plain extension name"
[[ "${major}" =~ ^[0-9]+$ ]] || die "--major is required"
[ -n "${pg}" ] && [ -x "${pg}/bin/pg_config" ] || die "--pg must name an installation with bin/pg_config"
pg="$(cd "${pg}" && pwd)"
stage="${stage:-${pg}}"
mkdir -p "${stage}"; stage="$(cd "${stage}" && pwd)"
[[ "${epoch}" =~ ^[0-9]+$ ]] || die "--epoch must be a number"
[ "$(id -u)" -ne 0 ] || [ -n "${KINGRES_BUILD_AS_ROOT:-}" ] || die "run as an unprivileged user (KINGRES_BUILD_AS_ROOT=1 inside a throw-away container)"
if [ "${run_tests}" = 1 ] && [ "$(id -u)" -eq 0 ]; then
    echo "build-extension.sh: running as root: the regression tests are not run (initdb refuses to run as root); the SHA-256 of the files in the registry are those of the tested build" >&2
    run_tests=0
fi
recipe_dir="${ext_root}/${name}"
[ -d "${recipe_dir}" ] || die "no recipe folder ${recipe_dir}"

# ------------------------------------------------------------ the helper program
if [ -z "${extbuild}" ]; then
    command -v go >/dev/null || die "no extbuild program: pass --extbuild, set KINGRES_EXTBUILD, or put go on the PATH"
    mkdir -p "${work}/bin"
    extbuild="${work}/bin/extbuild"
    ( cd "${kingres_dir}/control-plane" && GOTOOLCHAIN=local GOFLAGS=-mod=readonly go build -trimpath -o "${extbuild}" ./internal/extregistry/extbuild ) ||
        die "cannot build extbuild"
fi
[ -x "${extbuild}" ] || die "${extbuild} is not executable"

# The recipe is read and checked by extbuild; every value it prints passed the checks of its format and is quoted.
vars="$("${extbuild}" vars -dir "${recipe_dir}" -major "${major}")" || die "the recipe of ${name} is not valid for PostgreSQL ${major}"
eval "${vars}"
[ "${X_NAME}" = "${name}" ] || die "the recipe names ${X_NAME}, not ${name}"

# -------------------------------------------------------------- the installation
pg_config="${pg}/bin/pg_config"
have_major="$("${pg_config}" --version | sed -n 's/^PostgreSQL \([0-9]*\).*/\1/p')"
[ "${have_major}" = "${major}" ] || die "${pg_config} is PostgreSQL ${have_major}, not ${major}"
pg_version="$("${pg_config}" --version)"
bindir="$("${pg_config}" --bindir)"; pkglibdir="$("${pg_config}" --pkglibdir)"; sharedir="$("${pg_config}" --sharedir)"
[ -f "$("${pg_config}" --pgxs)" ] || die "the installation has no PGXS files (pg_config --pgxs): it is not a development install"
prefix="$(cd "${bindir}/.." && pwd)"
case "${pkglibdir}/" in "${prefix}/"*) ;; *) die "the library directory ${pkglibdir} is not below ${prefix}" ;; esac
case "${sharedir}/" in "${prefix}/"*) ;; *) die "the share directory ${sharedir} is not below ${prefix}" ;; esac
rel_lib="${pkglibdir#"${prefix}"/}"; rel_ext="${sharedir#"${prefix}"/}/extension"

wk="${work}/${name}-pg${major}"
[ "${#wk}" -le 70 ] || die "the work path ${wk} is too long for unix sockets of the tests; use a shorter --work"
if [ -e "${wk}" ]; then
    [ -f "${wk}/.build-extension" ] || die "${wk} exists and is not a work area of this script; remove it by hand"
    rm -rf "${wk}"
fi
mkdir -p "${wk}"; touch "${wk}/.build-extension"
mkdir -p "${wk}/log" "${wk}/inst" "${wk}/src" "${wk}/sock"

# ------------------------------------------------------------------- ABI guard
log "ABI guard against ${pg}"
abi_rc=0
"${here}/abi-digest.sh" --extbuild "${extbuild}" --check "${pg}" >"${wk}/abi.txt" 2>"${wk}/abi.err" || abi_rc=$?
sed 's/^/    /' "${wk}/abi.txt"
if [ "${abi_rc}" -ne 0 ]; then
    # No variable skips this: the pin of a new profile is written by "abi-digest.sh --pin" on an installation of that profile, in a reviewed commit.
    cat "${wk}/abi.err" >&2
    die "the ABI guard failed"
fi
abi_combined="$(sed -n 's/^combined //p' "${wk}/abi.txt")"
[ -n "${abi_combined}" ] || die "the ABI guard printed no digest"

# --------------------------------------------------------------------- download
archive=""
if [ -n "${cache}" ] && [ -f "${cache}/${X_SHA256}.tar.gz" ]; then
    archive="${cache}/${X_SHA256}.tar.gz"
    log "using the cached archive ${archive}"
elif [ "${KINGRES_EXT_NO_DOWNLOAD:-}" = 1 ]; then
    die "KINGRES_EXT_NO_DOWNLOAD=1 and the archive ${X_SHA256}.tar.gz of ${X_URL} is not in the cache ${cache:-(no --cache given)}: run extensions/fetch-sources.sh before the build (docs/dev/building-extensions.md, \"Fetching the sources before the build\")"
else
    log "downloading ${X_URL}"
    dl="$(mktemp -d "${wk}/dl.XXXXXX")"
    command -v curl >/dev/null || die "curl is not installed"
    curl --proto '=https' --tlsv1.2 --fail --silent --show-error --location --max-redirs 5 --max-time 600 \
        --max-filesize 209715200 --output "${dl}/archive.tar.gz" "${X_URL}" || die "the download failed"
    archive="${dl}/archive.tar.gz"
fi
# The archive is copied once into a private file, read-only; that copy is hashed, checked and extracted, so nothing can change it in between (a writable cache
# included).  The check refuses every link in it.
priv="${wk}/archive.tar.gz"
cp "${archive}" "${priv}"
chmod 0400 "${priv}"
"${extbuild}" checksrc -dir "${recipe_dir}" -major "${major}" -file "${priv}" || die "the archive does not match the recipe (not extracted, not built)"
log "the archive matches: sha256 ${X_SHA256}, commit ${X_COMMIT}; signature: ${X_SIGNATURE}"
if [ -n "${cache}" ] && [ ! -f "${cache}/${X_SHA256}.tar.gz" ]; then
    mkdir -p "${cache}"
    cp "${priv}" "${cache}/${X_SHA256}.tar.gz.tmp.$$" && mv -f "${cache}/${X_SHA256}.tar.gz.tmp.$$" "${cache}/${X_SHA256}.tar.gz"
fi
src="${wk}/src"
tar -xzf "${priv}" -C "${src}" --strip-components="${X_STRIP}" --no-same-owner --no-same-permissions
for f in "${X_LICENSE_FILES[@]}"; do [ -f "${src}/${f}" ] || die "the source has no ${f}: the licence text must travel with the binaries"; done

# ------------------------------------------------------------------------ build
export LC_ALL=C TZ=UTC SOURCE_DATE_EPOCH="${epoch}"
# ${PREFIX} in a make variable of the recipe is the prefix the product is installed under (a run path that the Makefile of a release build does not have).
final_prefix="${KINGRES_FINAL_PREFIX:-/opt/kingres}"
mv_args=()
for v in "${X_MAKE_VARS[@]}"; do mv_args+=("${v//\$\{PREFIX\}/${final_prefix}}"); done
# with_llvm=no (phase 16, design 1.3): the server is built with JIT, whose PGXS kit would make bitcode for the extension and need clang; the bundled extensions ship none, so
# that their files and digests do not depend on the optional package jit.
make_args=("PG_CONFIG=${pg_config}" "with_llvm=no" "COPT=-ffile-prefix-map=${src}=. -fdebug-prefix-map=${src}=." "${mv_args[@]}")
# The Makefile of PGXS puts the library directory of pg_config into the run path of the module: in a staged build that is the directory of the stage, a path of the build
# area that is wrong in the product and part of the bytes.  When the prefix of the product is known (build.sh sets KINGRES_FINAL_PREFIX) the run path is the library directory
# of that prefix: the rpath of the Makefile is switched off (whatever its variables are called in this build of the PGXS kit) and the module gets its own.
if [ -n "${KINGRES_FINAL_PREFIX:-}" ]; then
    make_args+=("rpathdir=${final_prefix}/lib" "rpath=" "enable_rpath=no" "PG_LDFLAGS=-Wl,-rpath,${final_prefix}/lib,--enable-new-dtags")
fi
# After the archive nothing is fetched: where the build may enter a network namespace of its own (KINGRES_EXT_OFFLINE=1, an unprivileged user namespace) it does,
# and says so when it cannot.
offline() { "$@"; }
if [ "${KINGRES_EXT_OFFLINE:-}" = 1 ]; then
    if unshare -rn true 2>/dev/null; then offline() { unshare -rn "$@"; }; log "the build runs without a network"
    else echo "build-extension.sh: WARNING: no network namespace here (unshare -rn fails): the build is not cut off from the network" >&2; fi
fi
log "building with ${jobs} jobs against ${pg_version}"
( cd "${src}" && offline make -j "${jobs}" "${make_args[@]}" ) >"${wk}/log/build.log" 2>&1 || { tail -40 "${wk}/log/build.log" >&2; die "the build failed (${wk}/log/build.log)"; }
if grep -E 'warning:' "${wk}/log/build.log" >"${wk}/log/warnings.txt"; then
    log "the compiler said $(wc -l <"${wk}/log/warnings.txt") warning line(s) (${wk}/log/warnings.txt)"
fi
( cd "${src}" && offline make install "${make_args[@]}" "DESTDIR=${wk}/inst" ) >"${wk}/log/install.log" 2>&1 || { tail -40 "${wk}/log/install.log" >&2; die "make install failed"; }

# ------------------------------------------------- sort the installed files
inst="${wk}/inst"
built="${wk}/built"          # the files that ship, flat
mkdir -p "${built}"
matches() { # matches NAME PATTERN...: shell pattern match of a file name
    local n="$1" p; shift
    for p in "$@"; do case "${n}" in ${p}) return 0 ;; esac; done
    return 1
}
in_array() { local n="$1" x; shift; for x in "$@"; do [ "${x}" = "${n}" ] && return 0; done; return 1; }
declare -A shipped=()
while IFS= read -r -d '' f; do
    rel="${f#"${inst}"}"; base="$(basename "${f}")"
    dir="$(dirname "${rel}")"
    if [ "${dir}" = "${pkglibdir}" ] && [[ "${base}" == *.so ]]; then
        lib="${base%.so}"
        if in_array "${lib}" "${X_LIBRARIES[@]}"; then
            cp "${f}" "${built}/${base}"; shipped["${base}"]=lib; continue
        fi
    elif [ "${dir}" = "${sharedir}/extension" ] && matches "${base}" "${X_FILES[@]}"; then
        cp "${f}" "${built}/${base}"; shipped["${base}"]=ext; continue
    fi
    if matches "${base}" "${X_OMIT[@]}"; then continue; fi
    die "make install installed ${rel}, which the recipe neither ships (libraries, files) nor omits (omit with a reason)"
done < <(find "${inst}" \( -type f -o -type l \) -print0 | sort -z)
for l in "${X_LIBRARIES[@]}"; do [ -f "${built}/${l}.so" ] || die "the build did not install the library ${l}.so"; done
for p in "${X_FILES[@]}"; do
    ok=0; for s in "${!shipped[@]}"; do case "${s}" in ${p}) ok=1 ;; esac; done
    [ "${ok}" = 1 ] || die "the recipe ships '${p}' and make install did not install a file of that name"
done
[ -f "${built}/${X_EXTENSION}--${X_CONTROL_VERSION}.sql" ] || [ "${X_EXTENSION}" != "${X_NAME}" ] || [ -f "${built}/${X_EXTENSION}--1.0.sql" ] ||
    die "no install script for ${X_EXTENSION}"
grep -q "^default_version *= *'${X_CONTROL_VERSION}'" "${built}/${X_EXTENSION}.control" ||
    die "the control file's default_version is not ${X_CONTROL_VERSION}, the version the recipe's source says"

# -------------------------------------------------- the libraries are modules
needed_args=()
for l in "${X_LIBRARIES[@]}"; do
    so="${built}/${l}.so"
    strip --strip-unneeded "${so}"
    chmod 0755 "${so}"
    syms="$(readelf --dyn-syms -W "${so}")"
    case "${syms}" in *' Pg_magic_func'*) ;; *) die "${l}.so has no Pg_magic_func: it is not a PostgreSQL module" ;; esac
    while IFS= read -r n; do
        in_array "${n}" "${X_NEEDED[@]}" || die "${l}.so depends on ${n}, which the recipe does not allow (neededLibraries)"
        needed_args+=(-needed "${n}")
    done < <(readelf -d -W "${so}" | sed -n 's/.*(NEEDED).*\[\(.*\)\]/\1/p')
    rp="$(readelf -d -W "${so}" | sed -n 's/.*(\(RUNPATH\|RPATH\)).*\[\(.*\)\]/\2/p')"
    # The run-time search path of a library is the library directory of the installation (the one pg_config says, or the final prefix of the
    # product, /opt/kingres/lib, that the Makefile of a staged build has baked in): nothing that names the work area of this build.
    while IFS= read -r rline; do
    IFS=: read -r -a rps <<<"${rline}"
    for r in "${rps[@]}"; do
        if [ -n "${KINGRES_FINAL_PREFIX:-}" ]; then allowed_rp=("${final_prefix}/lib"); else allowed_rp=("$("${pg_config}" --libdir)" "${prefix}/lib"); fi
        if [ -n "${r}" ] && ! in_array "${r}" "${allowed_rp[@]}"; then
            grep -e "-shared" "${wk}/log/build.log" | cut -c1-1500 >&2
            die "${l}.so has a RUNPATH entry (${r}) that is not the library directory of the installation (the link command is above)"
        fi
    done
    done <<<"${rp}"
done

# ------------------------------------------- tests, in a private copy of the installation
install_into() { # install_into PREFIX: the extension folder and the links that PostgreSQL finds
    local dest="$1" ext="$1/extensions/${X_NAME}" f d
    rm -rf "${ext}"
    mkdir -p "${ext}" "${dest}/${rel_lib}" "${dest}/${rel_ext}"
    for f in "${built}"/*; do
        install -m "$([ "${f%.so}" != "${f}" ] && echo 0755 || echo 0644)" "${f}" "${ext}/$(basename "${f}")"
        touch -h -d "@${epoch}" "${ext}/$(basename "${f}")"
        if [ "${shipped[$(basename "${f}")]}" = lib ]; then d="${dest}/${rel_lib}"; else d="${dest}/${rel_ext}"; fi
        ln -sfn "$(realpath --relative-to="${d}" -m "${ext}/$(basename "${f}")")" "${d}/$(basename "${f}")"
    done
}

if [ "${run_tests}" = 1 ]; then
    log "regression tests in a private copy of the installation"
    pgcopy="${wk}/pgcopy"
    cp -a "${pg}" "${pgcopy}"
    install_into "${pgcopy}"
    sd="${wk}/sock"
    regress_opts=()
    conf="${wk}/extra.conf"
    : >"${conf}"
    if [ "${#X_TEST_PRELOAD[@]}" -gt 0 ]; then
        printf "shared_preload_libraries = '%s'\n" "$(IFS=,; echo "${X_TEST_PRELOAD[*]}")" >>"${conf}"
    fi
    for c in "${X_TEST_CONFIG[@]}"; do printf '%s\n' "${c}" >>"${conf}"; done
    [ -s "${conf}" ] && regress_opts+=("--temp-config=${conf}")
    # What the Makefile of the extension names as REGRESS_OPTS is kept (its inputdir and load-extension), and the temporary instance is ours.
    printf 'print-regress-opts:\n\t@echo $(REGRESS_OPTS)\n' >"${wk}/print.mk"
    ro="$(cd "${src}" && make -s "${make_args[@]}" -f Makefile -f "${wk}/print.mk" print-regress-opts 2>/dev/null || true)"
    ro="$(printf '%s' "${ro}" | sed -e 's/--temp-instance=[^ ]*//g' -e 's/--temp-config=[^ ]*//g')"
    skip_opts=()
    if [ "${#X_TEST_SKIP[@]}" -gt 0 ]; then
        skip="$(IFS=,; echo "${X_TEST_SKIP[*]}")"
        skip_opts=("--exclude-tests=${skip}")
        log "regress tests skipped by the recipe: ${skip}"
    fi
    # pg_regress puts the socket of its temporary instance below PG_REGRESS_SOCK_DIR, never in /tmp.
    set +e
    ( cd "${src}" &&
      LD_LIBRARY_PATH="$("${pgcopy}/bin/pg_config" --libdir)${LD_LIBRARY_PATH:+:${LD_LIBRARY_PATH}}" PG_REGRESS_SOCK_DIR="${sd}" PGTZ=UTC make installcheck "PG_CONFIG=${pgcopy}/bin/pg_config" with_llvm=no "${mv_args[@]}" \
          "REGRESS_OPTS=${ro} --temp-instance=${wk}/tmp_check ${regress_opts[*]:-} ${skip_opts[*]:-}" ) >"${wk}/log/installcheck.log" 2>&1
    rc=$?
    set -e
    if [ "${rc}" -ne 0 ]; then
        tail -60 "${wk}/log/installcheck.log" >&2
        [ -f "${src}/regression.diffs" ] && head -80 "${src}/regression.diffs" >&2
        die "the regression tests of ${name} failed on PostgreSQL ${major} (${wk}/log/installcheck.log)"
    fi
    grep -E '^(ok|not ok|test |# )|tests passed|All [0-9]+ tests' "${wk}/log/installcheck.log" | tail -3 | sed 's/^/    /' || true
    rm -rf "${pgcopy}" "${wk}/tmp_check"
fi

# --------------------------------------------------------------- stage and docs
log "installing into ${stage}"
install_into "${stage}"
"${extbuild}" files -dir "${stage}/extensions/${X_NAME}" -name "${X_NAME}" -major "${major}" >"${wk}/digests.yaml"
[ -z "${digests_out}" ] || cp "${wk}/digests.yaml" "${digests_out}"
if [ -n "${doc_out}" ]; then
    d="${doc_out}/${X_NAME}"
    rm -rf "${d}"; mkdir -p "${d}"
    cp "${recipe_dir}/NOTICE" "${d}/NOTICE"
    for f in "${X_LICENSE_FILES[@]}"; do cp "${src}/${f}" "${d}/${f}"; done
    cp "${wk}/abi.txt" "${d}/abi.txt"
    compiler="$(cc --version | head -1)"
    "${extbuild}" sbom -dir "${recipe_dir}" -major "${major}" -stage "${stage}/extensions/${X_NAME}" -abi "${abi_combined}" \
        -compiler "${compiler}" -pg-version "${pg_version}" -epoch "${epoch}" $([ "${KINGRES_EXT_ALLOW_UNPINNED:-}" = 1 ] && echo -unpinned) "${needed_args[@]}" -out "${d}/sbom.cdx.json"
    find "${d}" -exec touch -h -d "@${epoch}" {} +
fi
log "done: ${name} ${X_VERSION} for ${pg_version}"
cat "${wk}/digests.yaml"
