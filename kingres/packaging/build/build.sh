#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/build/build.sh
#
# The release build recipe of KingresDB.  From a clean source tree it builds
#   1. the server, its client programs and the contrib modules (including every
#      KingresDB extension, contrib/kingres_*) with meson, as an optimized
#      build with assertions OFF;
#   2. the web panel (npm ci, type-check, vite build);
#   3. kingresd with the panel embedded, and kingres-verify and the upgrade helper when their module
#      exists (static Linux binaries, -trimpath, version embedded);
#   4. the bundled third-party extensions of kingres/extensions, built against
#      the staged server before its development files are pruned
#      (kingres/packaging/extensions/build-all.sh);
# and stages the installation tree under STAGE/<prefix> (default prefix
# /opt/kingres).  The staged tree is what the container image and the .deb
# package are made from.
#
# One recipe builds either supported PostgreSQL major.  Which one is decided by
# the source tree it is given: the version of the project() call in its
# meson.build (see source-info.sh), checked again against the server that was
# built.  Nothing is typed twice.  The result says it in share/BUILD-INFO and
# in the files of WORK/info (pg-version, pg-major).
#
# The developer scripts (kingres/dev/*.sh) are separate and unchanged: they
# build with assertions for testing; this script never replaces them.
#
# Usage:
#   build.sh [--src DIR] [--rev REV] [--overlay PATH]... [--work DIR]
#            [--prefix PREFIX] [--jobs N]
#
#   --src DIR       build this source tree as it is (it must be a clean
#                   export: no node_modules, no build directories).  Without
#                   it the script exports a snapshot of REV (default HEAD)
#                   with snapshot.sh, so uncommitted work is never built.
#   --rev REV       commit to export when --src is not given
#   --overlay PATH  passed to snapshot.sh (working-tree files to add)
#   --work DIR      work area (default: $HOME/kingres-packaging).  Receives
#                   src/ (snapshot), build/ (meson), stage/ (installation
#                   tree), info/ (build info and dependency list).
#   --prefix PREFIX installation prefix inside the package (default /opt/kingres)
#   --jobs N        parallel jobs (default: nproc)
#   --prebuilt-extensions DIR
#                   do not build the bundled third-party extensions: take the files that
#                   the pinned builder image built (extensions/extract-from-image.sh),
#                   so that the package carries the bytes of the image; the registry
#                   check still applies
#
# Requirements: the pinned Go and Node.js of versions.env on PATH (install them
# with toolchain.sh), and the packages listed in kingres/dev/setup-ubuntu.sh
# plus libsystemd-dev, libxml2-dev, liburing-dev, libnuma-dev, uuid-dev, libldap-dev,
# libkrb5-dev, libpam0g-dev (phase 16: the three authentication methods) and
# dpkg-dev.  Network access is needed for "npm ci" and "go mod download" only.
#
# Environment:
#   KINGRES_ALLOW_TOOL_MISMATCH=1   accept other Go/Node versions (the result
#                                   is then not the reproducible release)
#   KINGRES_BUILD_AS_ROOT=1         allow running as root (throw-away
#                                   containers only; the image build uses it)
#   KINGRES_SKIP_SHLIBDEPS=1        do not run dpkg-shlibdeps (the RPM builder of
#                                   packaging/rpm has none; rpmbuild computes the
#                                   dependencies of the RPM itself)
#   SOURCE_DATE_EPOCH               timestamp for the staged files (default:
#                                   the commit time of the snapshot)
#   KINGRES_EXT_CACHE=DIR           keeps the archives of the bundled third-party
#                                   extensions (pgvector, pg_cron, pgaudit); an
#                                   archive from the cache is checked against its
#                                   pinned SHA-256 like a downloaded one
#   KINGRES_EXT_NO_DOWNLOAD=1       the archives must already be in KINGRES_EXT_CACHE (put there by
#                                   extensions/fetch-sources.sh); nothing is downloaded
#   KINGRES_EXT_ALLOW_UNPINNED=1    a difference between the built extensions and
#                                   the registry is reported and does not fail the
#                                   build; for reading the digests of a new version
#                                   (never a release; docs/dev/building-extensions.md)

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=versions.env
. "${here}/versions.env"

src=""
rev=HEAD
overlays=()
work="${HOME}/kingres-packaging"
prefix=/opt/kingres
jobs="$(nproc)"
prebuilt_ext=""

while [ "$#" -gt 0 ]; do
    case "$1" in
        --src)     src="$2"; shift 2 ;;
        --rev)     rev="$2"; shift 2 ;;
        --overlay) overlays+=("$2"); shift 2 ;;
        --work)    work="$2"; shift 2 ;;
        --prefix)  prefix="$2"; shift 2 ;;
        --jobs)    jobs="$2"; shift 2 ;;
        --prebuilt-extensions) prebuilt_ext="$2"; shift 2 ;;
        *) echo "build.sh: unknown argument '$1' (see the header of this script)" >&2; exit 2 ;;
    esac
done

log() { printf '\n==> %s\n' "$*"; }
die() { printf 'build.sh: error: %s\n' "$*" >&2; exit 1; }

if [ "$(id -u)" -eq 0 ] && [ -z "${KINGRES_BUILD_AS_ROOT:-}" ]; then
    die "run as an unprivileged user (KINGRES_BUILD_AS_ROOT=1 inside a throw-away container)"
fi

# ---------------------------------------------------------------- toolchain
need_tool() {
    local p
    p="$(command -v "$1" || true)"
    [ -n "${p}" ] || die "$1 not found on PATH (see toolchain.sh)"
    case "${p}" in
        /mnt/*) die "$1 resolves to ${p}, a Windows program; put the Linux toolchain first on PATH" ;;
    esac
}
for t in go node npm meson ninja cc; do need_tool "${t}"; done

go_have="$(go env GOVERSION)"
node_have="$(node --version)"
if [ "${go_have}" != "go${GO_VERSION}" ] || [ "${node_have}" != "v${NODE_VERSION}" ]; then
    msg="toolchain mismatch: have ${go_have} and ${node_have}, pinned go${GO_VERSION} and v${NODE_VERSION}"
    [ -n "${KINGRES_ALLOW_TOOL_MISMATCH:-}" ] || die "${msg} (KINGRES_ALLOW_TOOL_MISMATCH=1 overrides)"
    echo "warning: ${msg}" >&2
fi

# ------------------------------------------------------------ source tree
mkdir -p "${work}"
if [ -z "${src}" ]; then
    src="${work}/src"
    rm -rf "${src}"
    snap_args=("${src}" --rev "${rev}")
    for o in "${overlays[@]}"; do snap_args+=(--overlay "${o}"); done
    log "exporting a snapshot of ${rev}"
    "${here}/snapshot.sh" "${snap_args[@]}"
fi
[ -f "${src}/meson.build" ] || die "${src} is not a KingresDB source tree"
commit="$(cat "${src}/.kingres-commit" 2>/dev/null || echo unknown)"

"${here}/source-info.sh" "${src}" >/dev/null || die "cannot read the versions from ${src}/meson.build"
version="$("${here}/source-info.sh" "${src}" kingres_version)"
pg_version="$("${here}/source-info.sh" "${src}" pg_version)"
pg_major="$("${here}/source-info.sh" "${src}" pg_major)"
log "building KingresDB ${version} on PostgreSQL ${pg_version} (major ${pg_major})"

# The KingresDB extensions of this tree: contrib/kingres_*/ with a control
# file.  Every one of them has to end up in the staged tree.
mapfile -t kingres_exts < <(
    for c in "${src}"/contrib/kingres_*/kingres_*.control; do
        [ -e "${c}" ] || continue
        basename "${c}" .control
    done | sort)
[ "${#kingres_exts[@]}" -gt 0 ] || die "no contrib/kingres_*/*.control in ${src}"

if [ -z "${SOURCE_DATE_EPOCH:-}" ]; then
    full="${commit%%+*}"
    if [ "${full}" != unknown ] && git -c safe.directory='*' -C "${here}" cat-file -e "${full}" 2>/dev/null; then
        SOURCE_DATE_EPOCH="$(git -c safe.directory='*' -C "${here}" show -s --format=%ct "${full}")"
    else
        SOURCE_DATE_EPOCH="$(date +%s)"
    fi
fi
export SOURCE_DATE_EPOCH

build_dir="${work}/build"
stage="${work}/stage"
info="${work}/info"
rm -rf "${stage}" "${info}"
mkdir -p "${info}"

# ----------------------------------------------------------------- server
# Every option, and why:
#   --buildtype=release   -O3 and no debug info.  Assertions are separate.
#   -Dcassert=false       assertions off: they cost speed and the product
#                         must not abort on an internal consistency check.
#   -Dtap_tests=disabled  tests are not part of the product (developers run them
#                         with kingres/dev and the test scripts of this directory).
#   -Ddocs=disabled       the documentation is not built or installed.
#   -Dicu=enabled         ICU collations; required for portable sorting.
#   -Dssl=openssl         TLS for client and replication connections.
#   -Dlz4/-Dzstd=enabled  compression for TOAST, WAL, base backups.
#   -Dreadline=enabled    line editing in psql (not libedit: licence/behaviour).
#   -Dzlib=enabled        pg_dump -Fc, base backup compression.
#   -Dsystemd=enabled     sd_notify support; harmless when the server is not
#                         started by systemd.
#   -Dlibxml=enabled      SQL/XML functions that applications expect.
#   -Duuid=e2fs           uuid-ossp through libuuid (util-linux), already on
#                         every Ubuntu system.
#   -Dliburing=enabled    io_method=io_uring of PostgreSQL 18 (the default
#                         method, worker, does not need it).
#   -Dlibnuma=enabled     NUMA-aware memory placement (numa views).
#   -Dsystem_tzdata=/usr/share/zoneinfo
#                         time zone rules come from the operating system's
#                         tzdata package, so time zone updates need no new
#                         KingresDB build.  The package depends on tzdata.
#   -Dllvm=enabled        JIT (the provider llvmjit.so and the bitcode of the modules), from release 0.5.0 (phase 16, ADR 0041): it needs a C++ compiler,
#                         llvm-config and clang. llvmjit.so is the one file that links libLLVM, and it goes to the optional package jit (packages.manifest),
#                         so the main package has no LLVM dependency. "enabled" and not "auto": a builder without LLVM fails instead of making a package
#                         without the feature.
#   -Dgssapi/ldap/pam=enabled
#                         authentication of PostgreSQL logins by Kerberos (GSSAPI), a
#                         directory (LDAP) and the operating system (PAM), from release
#                         0.3.0 (phase 16, owner decision of 2026-12-03: the minimal scope,
#                         in the main package). They add run-time dependencies on
#                         libgssapi-krb5, libldap and libpam, which dpkg-shlibdeps and rpm
#                         find by themselves; the control plane turns a rule of a method
#                         that the build lacks into reject (share/BUILD-OPTIONS says what
#                         the build has, see below).
#   -Dplpython/plperl=enabled
#                         PL/Python (plpython3u) and PL/Perl (plperl, plperlu) with their
#                         transforms, from release 0.5.0 (phase 16, ADR 0041): their modules are
#                         the only files that link libpython and libperl, and they go to the
#                         optional packages plpython and plperl.
#   -Dselinux/libcurl/libxslt/nls/pltcl=disabled
#                         not part of the product; each adds a run-time dependency and an
#                         attack surface that is not needed (see packaging/README.md,
#                         "What is not included"). PL/Tcl and NLS only on request.
#   -Dbonjour/-Ddtrace/-Dbsd_auth=disabled  not on Linux / not wanted.
#   --libdir lib          libraries in <prefix>/lib (not the multiarch directory),
#                         so that the layout is the same in every container.
#   -Dc_link_args=-Wl,-z,relro,-z,now
#                         full RELRO and immediate binding (hardening).
#   -Drpath=true          (default) the installed binaries find libpq in
#                         <prefix>/lib without ld.so configuration.
# pgport, blocksize and the other compile-time constants keep the upstream
# defaults so that data directories and drivers behave as documented.
meson_opts=(
    --prefix "${prefix}"
    --libdir lib
    --buildtype release
    -Dcassert=false
    -Dtap_tests=disabled
    -Ddocs=disabled
    -Dicu=enabled
    -Dssl=openssl
    -Dlz4=enabled
    -Dzstd=enabled
    -Dreadline=enabled
    -Dzlib=enabled
    -Dsystemd=enabled
    -Dlibxml=enabled
    -Duuid=e2fs
    -Dliburing=enabled
    -Dlibnuma=enabled
    -Dsystem_tzdata=/usr/share/zoneinfo
    -Dllvm=enabled
    -Dgssapi=enabled
    -Dldap=enabled
    -Dpam=enabled
    -Dselinux=disabled
    -Dlibcurl=disabled
    -Dlibxslt=disabled
    -Dnls=disabled
    -Dplperl=enabled
    -Dplpython=enabled
    -Dpltcl=disabled
    -Dbonjour=disabled
    -Ddtrace=disabled
    -Dbsd_auth=disabled
    "-Dc_link_args=['-Wl,-z,relro,-z,now']"
)

log "configuring the server (release build, assertions off)"
rm -rf "${build_dir}"
meson setup "${build_dir}" "${src}" "${meson_opts[@]}"
log "compiling with ${jobs} jobs"
ninja -C "${build_dir}" -j "${jobs}"
log "staging the server into ${stage}"
DESTDIR="${stage}" meson install -C "${build_dir}" --no-rebuild --strip >"${info}/meson-install.log"

# share/BUILD-OPTIONS tells kingresd what this build has (phase 16, design 1.1): the three methods, the two languages and JIT are all on. The server must link the
# libraries of the methods exactly when the file says so, and no file of the main package may link libpython, libperl or libLLVM (build-options.sh check-links, after
# the split below). The versions of the libraries that were used are written too.
libver() { # libver COMMAND...: the first line of its output as a version word, "unknown" when the tool is not there
    local v
    v="$("$@" 2>/dev/null | head -n1 | tr -c 'A-Za-z0-9._+:~\n-' '_')" || true
    printf '%s' "${v:-unknown}"
}
bash "${here}/build-options.sh" write --stage "${stage}${prefix}" --pg-major "${pg_major}" \
    --option gssapi=enabled --option ldap=enabled --option pam=enabled --option plpython=enabled --option plperl=enabled --option llvm=enabled \
    --lib "libkrb5=$(libver pkg-config --modversion krb5)" --lib "libldap=$(libver pkg-config --modversion ldap)" \
    --lib "python=$(libver python3 -c 'import platform; print(platform.python_version())')" --lib "perl=$(libver perl -e 'printf "%vd\n", $^V')" \
    --lib "llvm=$(libver llvm-config --version)"
pg_needed="$(readelf -d "${stage}${prefix}/bin/postgres" | sed -n 's/.*(NEEDED).*\[\(.*\)\].*/\1/p')"
for lib in libgssapi_krb5 libldap libpam; do
    grep -q "^${lib}" <<<"${pg_needed}" || die "bin/postgres does not link ${lib}: the build did not enable its method"
done
for f in lib/postgresql/plpython3.so lib/postgresql/plperl.so lib/postgresql/llvmjit.so lib/postgresql/llvmjit_types.bc share/postgresql/extension/plpython3u.control \
         share/postgresql/extension/plperl.control share/postgresql/extension/plperlu.control; do
    [ -e "${stage}${prefix}/${f}" ] || die "${f} was not installed: the build did not enable PL/Python, PL/Perl or JIT"
done

# ----------------------------------------------- bundled third-party extensions
# The extensions of kingres/extensions (pgvector, pg_cron, pgaudit; phase 15, docs/dev/building-extensions.md) are built from their pinned upstream
# releases against the server that was just staged, which still has the headers and the PGXS files, and the staged tree is checked against the SHA-256
# of the registry.  They go to <prefix>/extensions/<project>/ with links where PostgreSQL looks for them; their licence notices and SBOMs are written to
# WORK/info/doc/extensions, from which the package and the image take them.  KINGRES_EXT_CACHE keeps the downloaded archives (each is checked again before
# use); KINGRES_EXT_ALLOW_UNPINNED=1 reports a difference from the registry instead of failing (never for a release).
if [ -n "${prebuilt_ext}" ]; then
    log "taking the bundled third-party extensions from ${prebuilt_ext}"
    ( cd "${src}/kingres/control-plane" && GOTOOLCHAIN=local GOFLAGS=-mod=readonly go mod download && GOTOOLCHAIN=local GOFLAGS=-mod=readonly CGO_ENABLED=0 go build -trimpath -o "${work}/extregistry-gen" ./internal/extregistry/gen ) || die "cannot build the check of the extensions"
    bash "${src}/kingres/packaging/extensions/stage-prebuilt.sh" --from "${prebuilt_ext}" --stage "${stage}${prefix}" --major "${pg_major}" --doc-out "${info}/doc" --info "${info}" --gen "${work}/extregistry-gen" || die "the prebuilt extensions were not staged"
elif bash "${src}/kingres/packaging/extensions/skip-platform.sh" "${KINGRES_PLATFORM:-ubuntu2404-amd64}" "${src}/kingres/extensions/extensions.yaml"; then
    # A platform whose digests the registry does not have yet (an RPM target before its extension build has added the set: docs/dev/building-extensions.md, "One set of
    # digests per platform") builds no third-party extension: the files of another platform cannot be used, and a build would fail the registry check. The package says so, and
    # kingresd refuses to switch these extensions on there (an empty set fails closed).
    log "no digests of the platform ${KINGRES_PLATFORM} in the registry: the bundled third-party extensions are not built for it"
    ext_skipped_platform="${KINGRES_PLATFORM}"
elif ls "${src}"/kingres/extensions/*/source.yaml >/dev/null 2>&1; then
    log "building the bundled third-party extensions"
    # The helper programs are built here, with the modules that "go mod download" gets for the programs of this recipe (go.sum checks them): the extension step itself
    # fetches nothing but the three archives.
    ext_bin="${work}/extbin"
    mkdir -p "${ext_bin}"
    ( cd "${src}/kingres/control-plane" &&
      GOTOOLCHAIN=local GOFLAGS=-mod=readonly go mod download &&
      GOTOOLCHAIN=local GOFLAGS=-mod=readonly CGO_ENABLED=0 go build -trimpath -o "${ext_bin}/extbuild" ./internal/extregistry/extbuild &&
      GOTOOLCHAIN=local GOFLAGS=-mod=readonly CGO_ENABLED=0 go build -trimpath -o "${ext_bin}/extregistry-gen" ./internal/extregistry/gen ) ||
        die "cannot build the helper programs of the extensions"
    ext_args=(--pg "${stage}${prefix}" --major "${pg_major}" --work "${work}/extensions" --doc-out "${info}/doc" --info "${info}" --epoch "${SOURCE_DATE_EPOCH}"
              --extbuild "${ext_bin}/extbuild")
    [ -z "${KINGRES_EXT_CACHE:-}" ] || ext_args+=(--cache "${KINGRES_EXT_CACHE}")
    ext_args+=(--jobs "${jobs}")   # the bundled extensions compile with the jobs of the rest of the build (KINGRES_IMAGE_JOBS, KINGRES_RPM_JOBS)
    export KINGRES_FINAL_PREFIX="${prefix}" KINGRES_EXTREGISTRY_GEN="${ext_bin}/extregistry-gen"
    if [ "$(id -u)" -eq 0 ] && [ -n "${KINGRES_EXT_BUILD_USER:-}" ]; then
        # As root (the image build) the extensions are built, and their regression tests run, by an unprivileged user: the Makefiles of upstream are code, and initdb of the
        # tests refuses root.  The user gets NOTHING of the staged server: it reads it (the headers and the PGXS kit) and writes into a private tree of its own (extstage, the
        # work area and extout).  Root then checks that tree against the registry and copies only the extension files, with their links, into the stage (stage-prebuilt.sh).
        ext_user="${KINGRES_EXT_BUILD_USER}"
        id "${ext_user}" >/dev/null 2>&1 || die "the user ${ext_user} of KINGRES_EXT_BUILD_USER does not exist"
        rm -rf "${work}/extensions" "${work}/extstage" "${work}/extout" "${work}/extfrom" "${work}/extcache"
        mkdir -p "${work}/extensions" "${work}/extstage" "${work}/extout"
        chown -R "${ext_user}" "${work}/extensions" "${work}/extstage" "${work}/extout"
        chmod -R a+rX "${src}" "${ext_bin}"
        # The archives are copied into a folder of the build user (a cache in the home of root, mode 0700, cannot be read by that user); removed after the step.
        ext_user_cache=""
        if [ -n "${KINGRES_EXT_CACHE:-}" ]; then
            trap 'rm -rf "${work}/extcache"' EXIT   # on every way out of the step, die included
            bash "${here}/stage-ext-cache.sh" "${ext_user}" "${KINGRES_EXT_CACHE}" "${work}/extcache" || die "the source archives could not be staged for ${ext_user}"
            ext_user_cache="${work}/extcache"
        fi
        runuser -u "${ext_user}" -- env PATH="${PATH}" HOME="${work}/extensions" KINGRES_BUILD_AS_ROOT= KINGRES_EXT_OFFLINE="${KINGRES_EXT_OFFLINE:-}" \
            KINGRES_EXT_NO_DOWNLOAD="${KINGRES_EXT_NO_DOWNLOAD:-}" \
            KINGRES_FINAL_PREFIX="${prefix}" KINGRES_EXTREGISTRY_GEN="${ext_bin}/extregistry-gen" KINGRES_EXT_ALLOW_UNPINNED="${KINGRES_EXT_ALLOW_UNPINNED:-}" \
            bash "${src}/kingres/packaging/extensions/build-all.sh" --pg "${stage}${prefix}" --major "${pg_major}" --stage "${work}/extstage" --work "${work}/extensions" \
                --doc-out "${work}/extout/doc" --info "${work}/extout/info" --epoch "${SOURCE_DATE_EPOCH}" --extbuild "${ext_bin}/extbuild" \
                --jobs "${jobs}" ${ext_user_cache:+--cache "${ext_user_cache}"} \
            || die "the bundled extensions did not build"
        rm -rf "${work}/extcache"
        # Back as root: what the user made is read, checked against the registry and copied; the user's tree is not used afterwards.
        mkdir -p "${work}/extfrom/doc"
        cp -a "${work}/extstage/extensions" "${work}/extfrom/extensions"
        # The documents (licences, SBOMs) the user wrote are taken as regular files only, owned by root: a link, a device or anything else is refused.
        doc_in="${work}/extout/doc/extensions"
        if [ -n "$(find "${doc_in}" ! -type d ! -type f -print -quit)" ]; then die "${doc_in} has an entry that is not a regular file or a directory"; fi
        while IFS= read -r -d '' d; do mkdir -p "${work}/extfrom/doc/extensions/${d#"${doc_in}"/}"; done < <(find "${doc_in}" -mindepth 1 -type d -print0)
        mkdir -p "${work}/extfrom/doc/extensions"
        while IFS= read -r -d '' f; do install -m 0644 -o root -g root "${f}" "${work}/extfrom/doc/extensions/${f#"${doc_in}"/}"; done < <(find "${doc_in}" -type f -print0)
        install -m 0644 -o root -g root "${work}/extout/info/bundled-extensions" "${work}/extfrom/bundled-extensions"
        chown -R root:root "${work}/extfrom"
        # The digest files and the check result of the user's build are copied BEFORE the check of root, so that a build that is allowed to differ (KINGRES_EXT_ALLOW_UNPINNED,
        # the way the digests of a new version are read) still leaves them in info/.
        for f in "${work}"/extout/info/ext-digests-*.yaml "${work}/extout/info/ext-check.txt" "${work}/extout/info/unpinned-extensions"; do
            [ ! -f "${f}" ] || install -m 0644 -o root -g root "${f}" "${info}/$(basename "${f}")"
        done
        if ! bash "${src}/kingres/packaging/extensions/stage-prebuilt.sh" --from "${work}/extfrom" --stage "${stage}${prefix}" --major "${pg_major}" --doc-out "${info}/doc" --info "${info}" \
            --gen "${ext_bin}/extregistry-gen" --platform "${KINGRES_PLATFORM:-ubuntu2404-amd64}"; then
            [ "${KINGRES_EXT_ALLOW_UNPINNED:-}" = 1 ] || die "the extensions built by ${ext_user} are not what the registry says"
            echo "build.sh: WARNING: the extensions differ from the registry; KINGRES_EXT_ALLOW_UNPINNED=1 is set, so this build is not a release" >&2
        fi
    else
        bash "${src}/kingres/packaging/extensions/build-all.sh" "${ext_args[@]}" || die "the bundled extensions did not build"
    fi
fi

# ecpg and its libraries stay out of every package (nothing in KingresDB needs them), and so do the static libraries of libpq and of ecpg.
rm -f  "${stage}${prefix}/lib/libpq.a" "${stage}${prefix}"/lib/libecpg* "${stage}${prefix}"/lib/libpgtypes* "${stage}${prefix}/bin/ecpg" \
       "${stage}${prefix}"/lib/pkgconfig/libecpg*.pc "${stage}${prefix}/lib/pkgconfig/libpgtypes.pc"

# ----------------------------------------------------------- the split into packages
# One build, several packages (phase 16, design 1.1): packages.manifest names the files of the optional packages plpython, plperl and jit and of kingres-dev (the
# headers, the PGXS kit, pkgconfig, libpq.so and the two static libraries that PGXS needs); every other file belongs to the main package. The development files
# were used above, by the build of the bundled extensions, and are moved to a tree of their own below instead of being deleted. The lists are written to
# WORK/info/split, each optional package gets share/packages/<name>.json (its files with their SHA-256), the checks of the design run (the main package links no
# interpreter or LLVM library; the server links the three authentication libraries), and the files of each package other than the main one are moved to
# WORK/stage-<package>/<prefix>, so that WORK/stage is the main package, as before.
log "splitting the staged tree into packages"
split_out="${info}/split"
split_args=(--stage "${stage}${prefix}" --out "${split_out}" --manifest "${here}/packages.manifest" --require plpython,plperl,jit,dev)
bash "${here}/split-packages.sh" "${split_args[@]}" || die "the split into packages failed"
for p in plpython plperl jit; do
    bash "${here}/build-options.sh" package-json --stage "${stage}${prefix}" --name "${p}" --version "${version}+pg${pg_major}" --list "${split_out}/${p}.files" ||
        die "the description of the package ${p} was not written"
done
bash "${here}/split-packages.sh" "${split_args[@]}" || die "the split into packages failed after the descriptions were written"
bash "${here}/build-options.sh" check-links --stage "${stage}${prefix}" --split "${split_out}" || die "the files of the main package link a library that only an optional package may link"
split_packages=(plpython plperl jit dev)
for p in "${split_packages[@]}"; do
    rm -rf "${work}/stage-${p}"
    while IFS= read -r rel; do
        [ -n "${rel}" ] || continue
        mkdir -p "$(dirname "${work}/stage-${p}${prefix}/${rel}")"
        mv "${stage}${prefix}/${rel}" "${work}/stage-${p}${prefix}/${rel}"
        rmdir -p --ignore-fail-on-non-empty "$(dirname "${stage}${prefix}/${rel}")" 2>/dev/null || true
    done <"${split_out}/${p}.files"
done
# Checks on what was moved: the kit that a third-party extension is built with is complete, and it holds no path of this build area.
for f in lib/postgresql/pgxs/src/makefiles/pgxs.mk lib/postgresql/pgxs/src/Makefile.global include/postgresql/server/postgres.h lib/libpq.so; do
    [ -e "${work}/stage-dev${prefix}/${f}" ] || [ -L "${work}/stage-dev${prefix}/${f}" ] || die "kingres-dev lacks ${f}"
done
# Makefile.global records the build directory (abs_top_builddir) and the source directory (abs_top_srcdir; meson writes both), which PGXS never reads; point both
# at the install prefix.
for v in abs_top_builddir abs_top_srcdir; do
    sed -i "s|^${v} = .*|${v} = ${prefix}|" "${work}/stage-dev${prefix}/lib/postgresql/pgxs/src/Makefile.global"
done
# A path of the build area is the work directory or the source directory at the start of a word (not a relative "src/" in a comment), followed by "/", by the end
# of the line or by a character that cannot continue a directory name (a variable that holds just the directory, as abs_top_srcdir did, ends the line).
build_path_re="(^|[^A-Za-z0-9_.)/])(${work}/(build|stage|src|info)|${src})(/|[^A-Za-z0-9_.-]|\$)"
if grep -rIlE -e "${build_path_re}" "${work}/stage-dev${prefix}" 2>/dev/null | head -n1 | grep -q .; then
    grep -rInE -e "${build_path_re}" "${work}/stage-dev${prefix}" | head -n 20 | cut -c1-260 >&2
    die "kingres-dev holds a path of the build area (the lines are above)"
fi
# The static libraries are binary, so grep -I skipped them: read their strings (debug information and __FILE__ can carry the build path).
command -v strings >/dev/null || die "strings (binutils) is not installed: the static libraries of kingres-dev cannot be checked for paths of the build area"
while IFS= read -r -d '' lib; do
    if strings -a "${lib}" | grep -qE -e "${build_path_re}"; then
        strings -a "${lib}" | grep -E -e "${build_path_re}" | head -n 5 | cut -c1-260 >&2
        die "kingres-dev holds a path of the build area in the static library ${lib#"${work}/stage-dev"} (the strings are above)"
    fi
done < <(find "${work}/stage-dev${prefix}" -name '*.a' -type f -print0)

# ------------------------------------------------------------------- panel
web="${src}/kingres/web"
cp_dir="${src}/kingres/control-plane"
[ -d "${web}" ] || die "missing ${web}"
log "building the web panel"
(
    cd "${web}"
    npm ci --no-audit --no-fund
    npm run build
)
[ -f "${web}/dist/index.html" ] || die "the panel build produced no dist/index.html"
embed="${cp_dir}/internal/webui/dist"
rm -rf "${embed}"
mkdir -p "${embed}"
cp -a "${web}/dist/." "${embed}/"

# ------------------------------------------------------------ Go binaries
export GOTOOLCHAIN=local      # never download another Go release
# Nothing the builder exported may change what is built (a GOFLAGS with -tags kingres_testhooks would put the test hooks into a release): GOFLAGS is replaced, not
# added to, and the other variables that change the generated code are dropped.
unset GOFLAGS GOEXPERIMENT GOFIPS140 GODEBUG GOWORK
export GOFLAGS=-mod=readonly  # go.mod and go.sum must already be complete
[ "$(go env GOFLAGS)" = "-mod=readonly" ] || die "go env GOFLAGS is not -mod=readonly (a file written by go env -w does not apply, but something else does): the release build refuses to go on"
export CGO_ENABLED=0          # static binaries without libc
export GOOS=linux GOARCH=amd64
bin="${stage}${prefix}/bin"
mkdir -p "${bin}"

go_build() { # go_build MODULE_DIR OUTPUT PACKAGE
    ( cd "$1"
      go mod download
      go build -trimpath -buildvcs=false -buildmode=pie \
          -ldflags "-s -w -X main.version=${version} -X main.commit=${commit}" \
          -o "$2" "$3" )
}

log "building kingresd ${version}"
go_build "${cp_dir}" "${bin}/kingresd" ./cmd/kingresd
# The lease watchdog stops the instance when kingresd hangs or dies and the
# lease of the group runs out; kingresd looks for it next to itself.
go_build "${cp_dir}" "${bin}/kingres-watchdog" ./cmd/kingres-watchdog
# The archive helper of backup and restore (phase 22): PostgreSQL runs it as archive_command and restore_command, and
# kingresd names it by this path in the managed settings (/opt/kingres/bin/kingres-backup). Like the watchdog it has no
# network code of its own and reads only the files that kingresd writes.
log "building kingres-backup ${version}"
go_build "${cp_dir}" "${bin}/kingres-backup" ./cmd/kingres-backup
# The command-line client of the REST API (a static binary like kingresd; the package links it
# into /usr/bin as kingres-cli).
log "building kingres-cli ${version}"
go_build "${cp_dir}" "${bin}/kingres-cli" ./cmd/kingres-cli

if [ -f "${src}/kingres/verifier/go.mod" ]; then
    log "building kingres-verify ${version}"
    # The one script that knows the reproducible flags of the verifier builds it, so that this
    # binary is the same bytes as the linux/amd64 file of a release of the same version made with
    # the same Go release (kingres/verifier/scripts/release.sh).  It is a copy for convenience: an
    # auditor must not rely on a verifier that came from the cluster it checks.
    bash "${src}/kingres/verifier/scripts/build-one.sh" linux amd64 "${version}" "${bin}/kingres-verify" ||
        die "kingres/verifier has a go.mod but does not build"
    verify_status="built"
else
    # HOOK: kingres-verify is not in this source tree yet.  When
    # kingres/verifier/go.mod appears, the block above builds it, and the
    # image and the package pick it up from the staged bin directory.
    verify_status="absent from the source tree (hook in build.sh)"
    log "kingres/verifier has no go.mod: kingres-verify is skipped"
fi

# The root-owned upgrade helper (phase 19, ADR 0036 to 0039, 0046).  It lives in the module of the verifier and is built there, by the script that
# knows the reproducible flags, once for the package manager of the package that carries it: dpkg for the Debian package, rpm for the RPM (the RPM build
# sets KINGRES_SKIP_SHLIBDEPS; KINGRES_PACKAGE_MANAGER overrides the guess).  The Debian and the RPM package install it with its socket and service units
# (packaging/deb/kingres-upgrade.socket and kingres-upgrade@.service); the container image does not carry it (a server that
# runs from the image is not upgraded by the console, design section 12, Q5; the Dockerfile sets KINGRES_NO_UPGRADE_HELPER=1).  Without a verifier module there is no helper.
helper_status="absent from the source tree (no kingres/verifier/go.mod)"
if [ "${KINGRES_NO_UPGRADE_HELPER:-}" = 1 ]; then
    helper_status="not built: the container image does not carry it (KINGRES_NO_UPGRADE_HELPER=1)"
elif [ -f "${src}/kingres/verifier/go.mod" ]; then
    helper_pm="${KINGRES_PACKAGE_MANAGER:-}"
    if [ -z "${helper_pm}" ]; then
        if [ -n "${KINGRES_SKIP_SHLIBDEPS:-}" ]; then helper_pm=rpm; else helper_pm=dpkg; fi
    fi
    log "building kingres-upgrade-helper ${version} (${helper_pm})"
    bash "${src}/kingres/verifier/scripts/build-helper.sh" "${version}" "${helper_pm}" "${bin}/kingres-upgrade-helper" ||
        die "the upgrade helper does not build"
    [ "$("${bin}/kingres-upgrade-helper" version)" = "kingres-upgrade-helper ${version} (${helper_pm})" ] ||
        die "kingres-upgrade-helper version does not show the version and the package manager ${helper_pm}"
    helper_status="built for ${helper_pm}"
fi

# ------------------------------------------------------------ dependencies
# The run-time packages of the dynamically linked programs.  dpkg-shlibdeps
# needs a debian/control file to exist, so a throw-away tree is created.  The
# Go programs are static and are left out.  One list for the main package
# (info/shlibs.depends) and one for each optional package (info/shlibs.<name>.depends),
# each computed over the files of that package only, so that libpython, libperl and
# libLLVM are never in the list of the main package (phase 16, design 1.1).
log "computing run-time package dependencies"
shlibs_for() { # shlibs_for NAME TREE: writes info/shlibs[.NAME].depends and info/shlibdeps[.NAME].warnings
    local name="$1" tree="$2" suffix="" t f
    local -a elfs=() shl_args=()
    [ "${name}" = main ] || suffix=".${name}"
    t="$(mktemp -d)"
    mkdir -p "${t}/debian"
    printf 'Source: kingres\n\nPackage: kingres\nArchitecture: amd64\n' >"${t}/debian/control"
    # The staged tree stands in for the package's own build directory, so that
    # our private libraries (libpq, libecpg, ...) are recognised as belonging to
    # the package instead of being looked up in the system.
    ln -s "${tree}" "${t}/debian/kingres"
    mapfile -t elfs < <(
        { if [ -d "${t}/debian/kingres${prefix}/bin" ]; then
              find "${t}/debian/kingres${prefix}/bin/" -type f ! -name kingresd ! -name kingres-verify ! -name kingres-upgrade-helper
          fi
          if [ -d "${t}/debian/kingres${prefix}/lib" ]; then
              find "${t}/debian/kingres${prefix}/lib/" -type f -name '*.so*'
          fi; } | sort)
    for f in "${elfs[@]}"; do shl_args+=("-e${f}"); done
    (
        cd "${t}"
        dpkg-shlibdeps -O --warnings=1 "${shl_args[@]}" \
            2>"${info}/shlibdeps${suffix}.warnings" | sed 's/^shlibs:Depends=//' >"${info}/shlibs${suffix}.depends"
    )
    rm -rf "${t}"
    [ -s "${info}/shlibs${suffix}.depends" ] || die "no dependency list was produced for ${name}"
}
if [ -n "${KINGRES_SKIP_SHLIBDEPS:-}" ]; then
    # The RPM build (packaging/rpm) runs on a builder that has no dpkg-shlibdeps: rpmbuild
    # computes the run-time dependencies of the RPM itself, from the programs in the package.
    # The file stays, marked, so that nothing can take it for a Debian dependency list.
    printf '# not computed: KINGRES_SKIP_SHLIBDEPS is set (the RPM build computes its dependencies itself)\n' >"${info}/shlibs.depends"
    : >"${info}/shlibdeps.warnings"
else
    command -v dpkg-shlibdeps >/dev/null || die "dpkg-shlibdeps not found (apt install dpkg-dev)"
    shlibs_for main "${stage}"
    for p in plpython plperl jit; do shlibs_for "${p}" "${work}/stage-${p}"; done
fi

# --------------------------------------------- documents the package carries
# The text of the licence of KingresDB's own code and the lists of the
# third-party modules compiled into kingresd (the console is part of it).  The
# image and the package both take them from here.
mkdir -p "${info}/doc"
grep -q "^ *GNU AFFERO GENERAL PUBLIC LICENSE" "${src}/LICENSE" 2>/dev/null ||
    die "${src}/LICENSE is not the text of the GNU Affero General Public License"
cp "${src}/LICENSE" "${info}/doc/AGPL-3.0.txt"
for d in control-plane web; do
    [ -f "${src}/kingres/${d}/DEPENDENCIES.md" ] || die "missing ${src}/kingres/${d}/DEPENDENCIES.md"
    cp "${src}/kingres/${d}/DEPENDENCIES.md" "${info}/doc/DEPENDENCIES.${d}.md"
done

# ----------------------------------------------------------- verification
log "checking the staged tree"
# pg_combinebackup, pg_verifybackup and pg_waldump are what backup, verification and restore run (phase 22, design 24a); the
# meson install stages them with the other programs, and the build fails here if a PostgreSQL major ever stops doing so.
for f in postgres initdb pg_ctl psql pg_dump pg_basebackup pg_combinebackup pg_verifybackup pg_waldump pg_isready kingresd kingres-backup; do
    [ -x "${bin}/${f}" ] || die "missing staged program ${bin}/${f}"
done
ext_share="${stage}${prefix}/share/postgresql/extension"
ext_dir="${stage}${prefix}/lib/postgresql"
kingres_ext_versions=()
for e in "${kingres_exts[@]}"; do
    ctl="${src}/contrib/${e}/${e}.control"
    [ -f "${ext_share}/${e}.control" ] || die "control file of ${e} was not installed"
    # A module_pathname in the control file means a C library.
    if grep -q '^module_pathname' "${ctl}"; then
        [ -f "${ext_dir}/${e}.so" ] || die "extension library ${e}.so was not installed"
    fi
    default_version="$(sed -n "s/^default_version[[:space:]]*=[[:space:]]*'\\([^']*\\)'.*/\\1/p" "${ctl}")"
    [ -f "${ext_share}/${e}--${default_version}.sql" ] ||
        die "install script ${e}--${default_version}.sql of ${e} was not installed"
    kingres_ext_versions+=("${e} ${default_version}")
    # Every install and update script of the source tree is in the staged tree
    # (a new version that is missing from the install list of meson.build
    # would give an extension that cannot be installed or updated), nothing
    # else of that name is, and the DATA list of the Makefile (the build
    # outside the tree) names the same files.
    src_scripts="$(find "${src}/contrib/${e}" -maxdepth 1 -name "${e}--*.sql" -printf '%f\n' | sort)"
    [ -n "${src_scripts}" ] || die "${e} has no install script in the source tree"
    staged_scripts="$(find "${ext_share}" -maxdepth 1 -name "${e}--*.sql" -printf '%f\n' | sort)"
    [ "${src_scripts}" = "${staged_scripts}" ] ||
        die "the scripts of ${e} in the staged tree differ from the source tree: source [$(echo "${src_scripts}" | tr '\n' ' ')] staged [$(echo "${staged_scripts}" | tr '\n' ' ')]"
    make_scripts="$(grep -o "${e}--[0-9][0-9.]*\\(--[0-9][0-9.]*\\)\\?\\.sql" "${src}/contrib/${e}/Makefile" | sort -u)"
    [ "${src_scripts}" = "${make_scripts}" ] ||
        die "the DATA list of the Makefile of ${e} differs from its scripts: Makefile [$(echo "${make_scripts}" | tr '\n' ' ')] files [$(echo "${src_scripts}" | tr '\n' ' ')]"
done
# Two modules of PostgreSQL that the product relies on are in the staged tree
# (meson builds every contrib module and the PL/pgSQL of the server, and this
# stops the build if an option or a change of the tree ever leaves one out):
#   pg_stat_statements  its library is in the shared_preload_libraries of every
#                       instance (kingresd, instance.PreloadLibraries) and every
#                       database that kingresd makes carries the extension;
#   plpgsql             in template1 of every cluster, and kingres_timepart and
#                       the functions of the users are written in it.
for m in pg_stat_statements plpgsql; do
    [ -f "${ext_share}/${m}.control" ] || die "control file of ${m} was not installed"
    [ -f "${ext_dir}/${m}.so" ] || die "library ${m}.so was not installed"
    ls "${ext_share}/${m}"--*.sql >/dev/null 2>&1 || die "no install script of ${m} was installed"
done
# And nothing else named kingres_* may be there that the source does not have.
for f in "${ext_share}"/kingres_*.control; do
    case " ${kingres_exts[*]} " in *" $(basename "${f}" .control) "*) ;; *) die "unexpected extension $(basename "${f}")" ;; esac
done
# The major of the server that was built is the one of the source tree.
built_major="$(sed -n 's/^#define PG_MAJORVERSION "\(.*\)"/\1/p' "${build_dir}/src/include/pg_config.h")"
[ "${built_major}" = "${pg_major}" ] || die "the tree says PostgreSQL ${pg_major}, the server built is ${built_major}"
"${bin}/postgres" --version | grep -q "^postgres (PostgreSQL) ${pg_version}\$" ||
    die "postgres --version does not report PostgreSQL ${pg_version}: $("${bin}/postgres" --version)"
readelf -d "${bin}/postgres" | grep -q BIND_NOW || die "the server was not linked with immediate binding"
"${bin}/kingresd" -version | grep -q "${commit}" || die "kingresd -version does not show the build commit"
ldd "${bin}/kingresd" 2>&1 | grep -Eq 'statically linked|not a dynamic' ||
    die "kingresd is dynamically linked"
if grep -q "^#define USE_ASSERT_CHECKING" "${build_dir}/src/include/pg_config.h"; then
    die "assertions are enabled in this build"
fi

# ------------------------------------------------------------- the release keys
# The keys that the upgrade helper trusts as shipped (ADR 0039): every <fingerprint>.key and <fingerprint>.retired of kingres/packaging/release-keys, put in
# share/release-keys of the product tree. Both packages take the whole tree, so the Debian and the RPM package carry the same files. Nothing but those
# names is copied, the directory must have a key, and each file is a key string and a newline or a retirement (kingres-release-tool keys-check reads the same
# directory with the code of the helper at release time).
keys_n=0
keys_src="${src}/kingres/packaging/release-keys"
if [ ! -d "${keys_src}" ]; then
    # A package without the keys leaves a server that trusts no shipped key, and the next upgrade cannot be verified: this is an error, not a skip. Only a build of an older
    # revision that has no such directory, and that is not a release, says so on purpose.
    if [ "${KINGRES_ALLOW_NO_RELEASE_KEYS:-}" != 1 ]; then
        die "${keys_src} does not exist: the package would ship no release keys (KINGRES_ALLOW_NO_RELEASE_KEYS=1 for a build of an older revision that is not a release)"
    fi
    echo "release keys: NONE (KINGRES_ALLOW_NO_RELEASE_KEYS=1; not a release)" >"${info}/release-keys-note"
else
    keys_dst="${stage}${prefix}/share/release-keys"
    mkdir -p "${keys_dst}"
    for f in "${keys_src}"/*; do
        [ -e "${f}" ] || continue
        case "$(basename "${f}")" in
            [0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f].key|[0-9a-f]*.retired) ;;
            *) die "kingres/packaging/release-keys has a file that is not <fingerprint>.key or <fingerprint>.retired: $(basename "${f}")" ;;
        esac
        install -m 0644 "${f}" "${keys_dst}/$(basename "${f}")"
        keys_n=$((keys_n + 1))
    done
    ls "${keys_dst}"/*.key >/dev/null 2>&1 || die "kingres/packaging/release-keys has no key file: the helper would trust nothing"
fi

# The test functions of the hook library (klp_test_*) are built only for its own tests (-DKLP_TEST_FUNCS): a product library that has one would let SQL read a
# stored password.  The check is on the file that is packaged.
if [ -f "${stage}${prefix}/lib/postgresql/kingres_ldap_password.so" ]; then
    if nm -D --defined-only "${stage}${prefix}/lib/postgresql/kingres_ldap_password.so" | grep -q 'klp_test'; then
        die "kingres_ldap_password.so has test functions (klp_test_*): it was built with KLP_TEST_FUNCS"
    fi
fi

# ------------------------------------------------------------- build info
bi="${stage}${prefix}/share/BUILD-INFO"
mkdir -p "$(dirname "${bi}")"
{
    echo "KingresDB ${version}"
    echo "PostgreSQL: ${pg_version} (major ${pg_major})"
    echo "platform: ${KINGRES_PLATFORM:-ubuntu2404-amd64}"
    echo "kingres extensions: ${kingres_exts[*]}"
    # a preload library that is not an extension (no control file): the hook that gives the stored LDAP bind password to the server at login (release 0.3.1)
    if [ -f "${stage}${prefix}/lib/postgresql/kingres_ldap_password.so" ]; then
        echo "kingres preload libraries: kingres_ldap_password (ldap_password_hook, stored LDAP bind password)"
    else
        echo "kingres preload libraries: none (kingres_ldap_password was not built: a build without OpenSSL)"
    fi
    echo "kingres extension versions: $(printf '%s, ' "${kingres_ext_versions[@]}" | sed 's/, $//')"
    if [ -s "${info}/bundled-extensions" ]; then
        echo "bundled third-party extensions: $(awk '{ printf "%s%s %s (%s)", sep, $1, $2, $3; sep = ", " }' "${info}/bundled-extensions")"
    fi
    if [ -n "${ext_skipped_platform:-}" ]; then
        echo "bundled third-party extensions: none for the platform ${ext_skipped_platform} (the registry has no digests of it yet)"
    fi
    if [ -s "${info}/unpinned-extensions" ]; then
        echo "UNPINNED extensions: $(cat "${info}/unpinned-extensions") (built with KINGRES_EXT_ALLOW_UNPINNED: not a release)"
    fi
    echo "source commit: ${commit}"
    echo "prefix: ${prefix}"
    echo "release keys: ${keys_n} file(s) in share/release-keys"
    echo "kingres-verify: ${verify_status}"
    echo "kingres-upgrade-helper: ${helper_status}"
    if [ -f "${bin}/kingres-upgrade-helper" ]; then
        echo "kingres-upgrade-helper sha256: $(sha256sum "${bin}/kingres-upgrade-helper" | cut -d" " -f1) (built by kingres/verifier/scripts/build-helper.sh)"
    fi
    if [ "${verify_status}" = built ]; then
        echo "kingres-verify sha256: $(sha256sum "${bin}/kingres-verify" | cut -d" " -f1) (built by kingres/verifier/scripts/build-one.sh, flags of its own)"
    fi
    echo "go: $(go version)"
    echo "node: $(node --version)  npm: $(npm --version)"
    echo "meson: $(meson --version)  ninja: $(ninja --version)"
    echo "compiler: $(cc --version | head -1)"
    echo "libc: $(ldd --version | head -1)"
    echo "SOURCE_DATE_EPOCH: ${SOURCE_DATE_EPOCH}"
    echo "packages: main=$(grep -c "" "${split_out}/main.files") plpython=$(grep -c "" "${split_out}/plpython.files") plperl=$(grep -c "" "${split_out}/plperl.files") jit=$(grep -c "" "${split_out}/jit.files") dev=$(grep -c "" "${split_out}/dev.files") (files; share/BUILD-OPTIONS has the options)"
    echo "meson options: ${meson_opts[*]}"
    echo "go flags: CGO_ENABLED=0 -trimpath -buildmode=pie -ldflags '-s -w -X main.version=${version} -X main.commit=${commit}'"
} >"${bi}"
cp "${bi}" "${info}/BUILD-INFO"

# Normalize timestamps so that identical inputs give identical archives.
for d in "${stage}" "${work}"/stage-plpython "${work}"/stage-plperl "${work}"/stage-jit "${work}"/stage-dev; do find "${d}" -exec touch -h --date="@${SOURCE_DATE_EPOCH}" {} +; done
chmod -R go-w "${stage}" "${work}"/stage-plpython "${work}"/stage-plperl "${work}"/stage-jit "${work}"/stage-dev

printf '%s\n' "${version}" >"${info}/version"
printf '%s\n' "${pg_version}" >"${info}/pg-version"
printf '%s\n' "${pg_major}" >"${info}/pg-major"
printf '%s\n' "${kingres_exts[@]}" >"${info}/extensions"
printf '%s\n' "${kingres_ext_versions[@]}" >"${info}/extension-versions"
printf '%s\n' "${prefix}" >"${info}/prefix"
( cd "${stage}" && find . -type f -print0 | sort -z | xargs -0 sha256sum ) >"${info}/SHA256SUMS"
for p in plpython plperl jit dev; do ( cd "${work}/stage-${p}" && find . \( -type f -o -type l \) -print0 | sort -z | xargs -0 sha256sum ) >"${info}/SHA256SUMS.${p}" 2>/dev/null || true; done

log "done: KingresDB ${version} on PostgreSQL ${pg_version} staged in ${stage}${prefix}"
du -sh "${stage}${prefix}"
