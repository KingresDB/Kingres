#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-release.sh
#
# Tests the product release script (release/release.sh) without Docker and without
# building PostgreSQL. It makes a small test repository with the two product
# branches, replaces the three build scripts and docker by stand-ins that write fake
# files (the hooks KINGRES_REL_*), and runs the real release.sh against it:
#
#   - a dry run passes the gates and changes nothing (no output directory, no tag)
#   - every gate refuses: dirty tree, a branch at another commit, a version that
#     differs, a PostgreSQL pre-release, KingresDB directories that differ, an
#     existing tag, a missing changelog section, a missing or failed or stale check,
#     a missing Docker without --skip-images and --skip-rpm, a non-empty output directory,
#     a missing package-rpm check
#   - a run with --skip-images --skip-rpm, a run with the RPMs only and a run with a
#     stand-in docker build the packages (the RPMs, the image files), write the checksums in parts, kingres-SHA256SUMS-<part> (the plain names of the files; a signed note holds 32 lines), that sha256sum accepts and that
#     the verifier checks against its signed note (a throwaway key made in the test),
#     write the release notes from the template, prepare both tags on the right commits and
#     push nothing (a bare repository configured as the remote stays empty)
#   - a CHANGELOG heading of the version whose date is not --date, and a README file or the
#     install page that still says "not released yet", on either commit, are refused (gate 6c)
#   - a missing git committer identity, a missing or unusable key, and a bad --date are
#     refused before anything is built; the date of the notes is the local date or --date
#
# What this does not cover: the real builds (build/build.sh, build-deb.sh,
# build-image.sh), which test-deb.sh, test-image.sh and test-compose.sh cover on a
# machine with Docker.
#
# Usage: test-release.sh [--work DIR]      (default $HOME/kingres-release-test)
# Needs: bash, git, sha256sum, gzip, and kingres-release-tool and kingres-verify: built with go
# from kingres/verifier when go is on the PATH, else the programs named by KINGRES_REL_TOOL and
# KINGRES_REL_VERIFY (built for the machine this runs on). It makes one directory in DIR and removes it.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
pkg="$(cd "${here}/.." && pwd)"
release="${pkg}/release/release.sh"
work="${HOME}/kingres-release-test"
while [ "$#" -gt 0 ]; do
    case "$1" in
        --work) work="$2"; shift 2 ;;
        *) echo "test-release.sh: unknown argument '$1'" >&2; exit 2 ;;
    esac
done
for c in git sha256sum gzip; do
    command -v "${c}" >/dev/null || { echo "test-release.sh: ${c} is not on the PATH" >&2; exit 2; }
done
# shellcheck source=lib.sh
. "${here}/lib.sh"

mkdir -p "${work}"
run="$(mktemp -d "${work}/run.XXXXXX")"
case "${run}" in "${work}"/run.*) ;; *) echo "unexpected directory ${run}" >&2; exit 2 ;; esac
# shellcheck disable=SC2317  # run by the EXIT trap
cleanup() { finish_check; chmod -R u+w "${run}" 2>/dev/null || true; rm -rf "${run}"; }
trap cleanup EXIT

repo="${run}/repo"
remote="${run}/remote.git"
stubs="${run}/stubs"
version=0.1.0
mkdir -p "${repo}" "${stubs}"

# ---- the stand-ins -----------------------------------------------------------
cat >"${stubs}/build.sh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
rev=""; work=""; prebuilt=""
while [ "$#" -gt 0 ]; do case "$1" in --rev) rev="$2"; shift 2 ;; --work) work="$2"; shift 2 ;; --prebuilt-extensions) prebuilt="$2"; shift 2 ;; *) exit 2 ;; esac; done
mkdir -p "${work}"
echo "build ${rev} ${work}${prebuilt:+ prebuilt ${prebuilt}}" >>"${KINGRES_TEST_LOG}"
STUB
cat >"${stubs}/build-deb.sh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
work=""; out=""; revision=""
while [ "$#" -gt 0 ]; do case "$1" in --work) work="$2"; shift 2 ;; --out) out="$2"; shift 2 ;; --revision) revision="$2"; shift 2 ;; *) exit 2 ;; esac; done
major="${work##*pg}"
echo "deb ${major} ${revision}" >>"${KINGRES_TEST_LOG}"
printf 'fake package for pg%s\n' "${major}" >"${out}/kingres_${KINGRES_TEST_VERSION}+pg${major}-${revision}_amd64.deb"
for n in plpython plperl jit dev; do printf 'fake optional package %s for pg%s\n' "${n}" "${major}" >"${out}/kingres-${n}_${KINGRES_TEST_VERSION}+pg${major}-${revision}_amd64.deb"; done
if [ -n "${KINGRES_TEST_BIGDEB:-}" ]; then truncate -s 1073741825 "${out}/kingres_${KINGRES_TEST_VERSION}+pg${major}-${revision}_amd64.deb"; fi
STUB
cat >"${stubs}/build-rpm.sh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
rev=""; out=""; revision=""; target=""
while [ "$#" -gt 0 ]; do case "$1" in --rev) rev="$2"; shift 2 ;; --out) out="$2"; shift 2 ;; --revision) revision="$2"; shift 2 ;; --target) target="$2"; shift 2 ;; *) exit 2 ;; esac; done
dist="$(git -c safe.directory='*' -C "${KINGRES_REL_REPO}" show "${rev}:kingres/packaging/rpm/targets.txt" | awk -v t="${target}" '$1 == t {print $2}')"
[ -n "${dist}" ] || exit 3
major="$(git -c safe.directory='*' -C "${KINGRES_REL_REPO}" show "${rev}:meson.build" | sed -n "s/^ *version: '\([0-9]*\).*/\1/p" | head -1)"
mkdir -p "${out}"
echo "rpm ${major} ${revision} ${rev} ${out} ${target}" >>"${KINGRES_TEST_LOG}"
name="kingres-pg${major}-${KINGRES_TEST_VERSION}-${revision}${dist}.x86_64.rpm"
printf 'fake rpm for pg%s\n' "${major}" >"${out}/${name}"
for n in plpython plperl jit devel; do printf 'fake optional rpm %s for pg%s on %s\n' "${n}" "${major}" "${target}" >"${out}/kingres-pg${major}-${n}-${KINGRES_TEST_VERSION}-${revision}${dist}.x86_64.rpm"; done
if [ -n "${KINGRES_TEST_BIGRPM:-}" ]; then truncate -s 1073741825 "${out}/${name}"; fi
# the real builder writes more than the package: none of it may reach the release
echo "lint" >"${out}/rpmlint.txt"; echo "deps" >"${out}/dependencies.txt"; echo "sums" >"${out}/SHA256SUMS"
STUB
cat >"${stubs}/build-deb-target.sh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
rev=""; out=""; revision=""; target=""
while [ "$#" -gt 0 ]; do case "$1" in --rev) rev="$2"; shift 2 ;; --out) out="$2"; shift 2 ;; --revision) revision="$2"; shift 2 ;; --target) target="$2"; shift 2 ;; *) exit 2 ;; esac; done
dist="$(git -c safe.directory='*' -C "${KINGRES_REL_REPO}" show "${rev}:kingres/packaging/deb/targets.txt" | awk -v t="${target}" '$1 == t {print $2}')"
[ -n "${dist}" ] || exit 3
major="$(git -c safe.directory='*' -C "${KINGRES_REL_REPO}" show "${rev}:meson.build" | sed -n "s/^ *version: '\([0-9]*\).*/\1/p" | head -1)"
mkdir -p "${out}"
echo "debt ${major} ${revision} ${rev} ${out} ${target}" >>"${KINGRES_TEST_LOG}"
name="kingres_${KINGRES_TEST_VERSION}+pg${major}-${revision}${dist}_amd64.deb"
printf 'fake debian package for pg%s on %s\n' "${major}" "${target}" >"${out}/${name}"
for n in plpython plperl jit dev; do printf 'fake optional debian package %s for pg%s on %s\n' "${n}" "${major}" "${target}" >"${out}/kingres-${n}_${KINGRES_TEST_VERSION}+pg${major}-${revision}${dist}_amd64.deb"; done
# the real builder writes more than the package: none of it may reach the release
echo "deps" >"${out}/dependencies.txt"; echo "sums" >"${out}/SHA256SUMS"; echo "info" >"${out}/BUILD-INFO"
STUB
cat >"${stubs}/build-image.sh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
rev=""; tag=""; variant=""
while [ "$#" -gt 0 ]; do case "$1" in --rev) rev="$2"; shift 2 ;; --tag) tag="$2"; shift 2 ;; --variant) variant="$2"; shift 2 ;; *) exit 2 ;; esac; done
echo "image ${rev} ${tag}" >>"${KINGRES_TEST_LOG}"
STUB
cat >"${stubs}/extract.sh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
mkdir -p "$2"
echo "extract $1 $2" >>"${KINGRES_TEST_LOG}"
STUB
cat >"${stubs}/fetch.sh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
echo "fetch $*" >>"${KINGRES_TEST_LOG}"
[ -z "${KINGRES_TEST_FETCH_FAIL:-}" ] || { echo "fetch-sources.sh: error: stand-in: offline" >&2; exit 1; }
echo "${KINGRES_TEST_CACHE:-/cache-of-the-test}"
STUB
cat >"${stubs}/docker" <<'STUB'
#!/usr/bin/env bash
case "$1" in
    save) printf 'fake image %s\n' "$2" ;;
    inspect) case "${@: -1}" in *"${KINGRES_TEST_UNPINNED_ONLY:-}") printf '%s\n' "${KINGRES_TEST_UNPINNED_LABEL:-}" ;; *) echo ;; esac ;;
    *) exit 2 ;;
esac
STUB
cat >"${stubs}/cdc-runner.sh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
out=""; work=""
while [ "$#" -gt 0 ]; do case "$1" in --out) out="$2"; shift 2 ;; --work) work="$2"; shift 2 ;; *) exit 2 ;; esac; done
mkdir -p "${out}/lib"
echo "cdcrunner" >>"${KINGRES_TEST_LOG}"
echo "runner" >"${out}/kingres-cdc-runner.jar"
STUB
cat >"${stubs}/cdc-deb.sh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
runner=""; jre=""; version=""; major=""; revision=""; out=""
while [ "$#" -gt 0 ]; do case "$1" in --runner) runner="$2"; shift 2 ;; --jre-archive) jre="$2"; shift 2 ;; --version) version="$2"; shift 2 ;; --pg-major) major="$2"; shift 2 ;; --revision) revision="$2"; shift 2 ;; --out) out="$2"; shift 2 ;; *) exit 2 ;; esac; done
[ -f "${runner}/kingres-cdc-runner.jar" ] && [ -f "${jre}" ] || exit 3
mkdir -p "${out}"
echo "cdcdeb ${major} ${revision}" >>"${KINGRES_TEST_LOG}"
printf 'fake cdc package for pg%s %s\n' "${major}" "${revision}" >"${out}/kingres-cdc_${version}+pg${major}-${revision}_amd64.deb"
STUB
cat >"${stubs}/cdc-rpm.sh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
target=""; runner=""; jre=""; version=""; major=""; revision=""; out=""
while [ "$#" -gt 0 ]; do case "$1" in --target) target="$2"; shift 2 ;; --runner) runner="$2"; shift 2 ;; --jre-archive) jre="$2"; shift 2 ;; --version) version="$2"; shift 2 ;; --pg-major) major="$2"; shift 2 ;; --revision) revision="$2"; shift 2 ;; --out) out="$2"; shift 2 ;; *) exit 2 ;; esac; done
[ -f "${runner}/kingres-cdc-runner.jar" ] && [ -f "${jre}" ] || exit 3
dist="$(git -c safe.directory='*' -C "${KINGRES_REL_REPO}" show "kingres-18:kingres/packaging/rpm/targets.txt" | awk -v t="${target}" '$1 == t {print $2}')"
[ -n "${dist}" ] || exit 3
mkdir -p "${out}"
echo "cdcrpm ${major} ${revision} ${target}" >>"${KINGRES_TEST_LOG}"
printf 'fake cdc rpm for pg%s on %s\n' "${major}" "${target}" >"${out}/kingres-pg${major}-cdc-${version}-${revision}${dist}.x86_64.rpm"
STUB
cat >"${stubs}/cdc-image.sh" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
deb=""; base=""; tag=""
while [ "$#" -gt 0 ]; do case "$1" in --deb) deb="$2"; shift 2 ;; --base) base="$2"; shift 2 ;; --tag) tag="$2"; shift 2 ;; *) exit 2 ;; esac; done
[ -f "${deb}" ] || exit 3
echo "cdcimage ${tag} ${base} $(basename "${deb}")" >>"${KINGRES_TEST_LOG}"
STUB
printf 'fake java runtime\n' >"${stubs}/jre.tar.gz"
chmod +x "${stubs}"/*
export KINGRES_TEST_LOG="${run}/stub.log"
export KINGRES_TEST_VERSION="${version}"
export KINGRES_REL_REPO="${repo}"
export KINGRES_REL_BUILD_SH="${stubs}/build.sh"
export KINGRES_REL_DEB_SH="${stubs}/build-deb.sh"
export KINGRES_REL_RPM_SH="${stubs}/build-rpm.sh"
export KINGRES_REL_DEBT_SH="${stubs}/build-deb-target.sh"
export KINGRES_REL_IMAGE_SH="${stubs}/build-image.sh"
export KINGRES_REL_EXTRACT_SH="${stubs}/extract.sh"
export KINGRES_REL_FETCH_SH="${stubs}/fetch.sh"
export KINGRES_REL_DOCKER="${stubs}/docker"
export KINGRES_REL_CDC_RUNNER_SH="${stubs}/cdc-runner.sh"
export KINGRES_REL_CDC_DEB_SH="${stubs}/cdc-deb.sh"
export KINGRES_REL_CDC_RPM_SH="${stubs}/cdc-rpm.sh"
export KINGRES_REL_CDC_IMAGE_SH="${stubs}/cdc-image.sh"
export KINGRES_REL_CDC_JRE="${stubs}/jre.tar.gz"

# ---- the signing tools and a throwaway key ---------------------------------------
if [ -z "${KINGRES_REL_TOOL:-}" ] || [ -z "${KINGRES_REL_VERIFY:-}" ]; then
    command -v go >/dev/null || { echo "test-release.sh: go is not on the PATH; give KINGRES_REL_TOOL and KINGRES_REL_VERIFY" >&2; exit 2; }
    mkdir -p "${run}/tools"
    ( cd "${pkg}/../verifier" && GOTOOLCHAIN=local go build -trimpath -o "${run}/tools/kingres-release-tool" ./cmd/kingres-release-tool \
        && GOTOOLCHAIN=local go build -trimpath -o "${run}/tools/kingres-verify" ./cmd/kingres-verify ) || { echo "test-release.sh: cannot build the tools" >&2; exit 2; }
    export KINGRES_REL_TOOL="${run}/tools/kingres-release-tool"
    export KINGRES_REL_VERIFY="${run}/tools/kingres-verify"
fi
keyfile="${run}/test-release.key"
keygen_out="$("${KINGRES_REL_TOOL}" keygen --out "${keyfile}")"
pubkey="$(printf '%s
' "${keygen_out}" | sed -n 's/^public key:  //p')"
keystring="$(printf '%s
' "${keygen_out}" | sed -n 's/^key string:  //p')"
keyfp="$(printf '%s
' "${keygen_out}" | sed -n 's/^fingerprint: //p')"
[ -n "${pubkey}" ] || { echo "test-release.sh: keygen made no key" >&2; exit 2; }
unset GIT_COMMITTER_NAME GIT_COMMITTER_EMAIL

# ---- the test repository ------------------------------------------------------
tg() { git -c safe.directory='*' -C "${repo}" "$@"; }
write_meson() { # PG_VERSION KINGRES_VERSION
    cat >"${repo}/meson.build" <<MESON
project('postgresql',
  ['c'],
  version: '$1',
  license: 'PostgreSQL')

kingres_version = '$2'
MESON
}
tg init -q -b kingres-18
tg config user.name "Release Test"
tg config user.email "release-test@example.invalid"
tg config commit.gpgsign false
tg config core.autocrlf false   # a key file is exact bytes: a checkout that rewrote its line end would not be read by the helper
mkdir -p "${repo}/contrib/kingres_x" "${repo}/kingres/docs"
write_meson 18.7 "${version}"
echo "extension" >"${repo}/contrib/kingres_x/kingres_x.control"
# what the RPM build needs in a commit (release.sh checks for it before it builds anything)
mkdir -p "${repo}/kingres/packaging/rpm" "${repo}/kingres/packaging/build"
for f in rpm/Dockerfile rpm/make-rpm.sh rpm/kingres.spec rpm/builder-packages.sh build/man-pages.sh; do echo "stand-in" >"${repo}/kingres/packaging/${f}"; done
# the targets of the RPM: three, so that a missing one is noticed (the images and the hashes are made up)
printf '# minimum list of the test repository
el9
el10
fc45
' >"${repo}/kingres/packaging/rpm/targets-minimum.txt"
h64="$(printf 'a%.0s' $(seq 1 64))"
printf '# targets of the test repository
el9 .el9 almalinux:9@sha256:%s rhel
el10 .el10 almalinux:10@sha256:%s rhel
fc45 .fc45 fedora:45@sha256:%s fedora
' "${h64}" "${h64}" "${h64}" >"${repo}/kingres/packaging/rpm/targets.txt"
# what the Debian targets need in a commit (gate 6d): the builder files and targets.txt (two targets; the images and the hashes are made up)
mkdir -p "${repo}/kingres/packaging/deb"
for f in deb/Dockerfile deb/build-deb.sh deb/build-deb-target.sh; do echo "stand-in" >"${repo}/kingres/packaging/${f}"; done
printf '# Debian targets of the test repository
deb12 +deb12 bookworm debian:12@sha256:%s 20261201T000000Z
deb13 +deb13 trixie debian:13@sha256:%s 20261201T000000Z
' "${h64}" "${h64}" >"${repo}/kingres/packaging/deb/targets.txt"
printf '# minimum list of the test repository
deb12
deb13
' >"${repo}/kingres/packaging/deb/targets-minimum.txt"
# the registry of the test repository: a set of digests for every target and both majors (a line of files[] each; the hashes are made up)
mkdir -p "${repo}/kingres/extensions"
{
    echo "entries:"
    echo "  - name: vector"
    echo "    files:"
    for pf in el9 el10 fc45 deb12 deb13; do for mj in 18 19; do
        printf '      - {major: %s, path: "$extdir/pgvector/vector.so", sha256: "%s", platform: "%s"}\n' "${mj}" "${h64}" "${pf}"
    done; done
} >"${repo}/kingres/extensions/extensions.yaml"
# what the upgrade from the console needs in a commit (gate 2b; the tool reads them from the commit of kingres-18): the key directory that the packages ship, with the
# throwaway key, the hand written part of the manifest, the highest migration, the version of the internal API and the preload list
mkdir -p "${repo}/kingres/packaging/release-keys" "${repo}/kingres/packaging/release" "${repo}/kingres/control-plane/internal/sysdb/migrations" \
    "${repo}/kingres/control-plane/internal/internalapi" "${repo}/kingres/control-plane/internal/instance"
printf '%s\n' "${keystring}" >"${repo}/kingres/packaging/release-keys/${keyfp}.key"
# The extension version of the fixture is the default_version of the real control file, read from it, so that it follows the tree and cannot go stale.
shard_version="$(sed -n "s/^default_version *= *'\([0-9.]*\)'.*/\1/p" "${here}/../../../contrib/kingres_shard/kingres_shard.control")"
[ -n "${shard_version}" ] || { echo "test-release.sh: no default_version in contrib/kingres_shard/kingres_shard.control" >&2; exit 2; }
cat >"${repo}/kingres/packaging/release/upgrade-manifest.in.json" <<JSON
{
  "min_from": "0.0.1",
  "packages": {"pg18": {"deb-amd64": {"system": ["libssl3"]}}},
  "extensions": {"kingres_shard": {"default_version": "${shard_version}", "updates_from": "0.1"}},
  "routing_settings": ["kingres.routing"],
  "conffile_changes": {"removed": [], "renamed": {}, "new_mandatory": []},
  "notes_url": "https://example.invalid/releases"
}
JSON
# The highest migration of the fixture is the highest of the real tree, read from it, so that the schema version expected below follows the tree and cannot go stale.
sysdb_latest="$(ls "${here}/../../control-plane/internal/sysdb/migrations" | sed -n 's/^\([0-9]\{4\}\)_.*/\1/p' | sort -n | tail -1)"
[ -n "${sysdb_latest}" ] || { echo "test-release.sh: no migration found in kingres/control-plane/internal/sysdb/migrations" >&2; exit 2; }
sysdb_expected=$((10#${sysdb_latest}))
for n in 0001_first 0002_second "${sysdb_latest}_latest"; do echo "-- migration" >"${repo}/kingres/control-plane/internal/sysdb/migrations/${n}.sql"; done
printf 'package internalapi\n\nconst Version = "1"\n' >"${repo}/kingres/control-plane/internal/internalapi/internalapi.go"
printf 'package instance\n\nconst PreloadLibraries = "kingres_shard,kingres_ledger,pg_stat_statements"\n' >"${repo}/kingres/control-plane/internal/instance/render.go"
echo "# KINGRES_SKIP_SHLIBDEPS is known here" >"${repo}/kingres/packaging/build/build.sh"
# the packaging scripts are executable in the repository, as test-modes.sh requires of a release (the hook of gate 4b)
chmod +x "${repo}"/kingres/packaging/rpm/*.sh "${repo}"/kingres/packaging/deb/*.sh "${repo}"/kingres/packaging/build/*.sh
# test-modes.sh also reads kingres/cdc/runner (the archive of the release); the stand-in has its build script, executable
mkdir -p "${repo}/kingres/cdc/runner"
echo "stand-in" >"${repo}/kingres/cdc/runner/build-runner.sh"
chmod +x "${repo}/kingres/cdc/runner/build-runner.sh"
# the heading of the release carries the date that release.sh takes by default (the local date of the machine): it must equal --date (gate 6c)
today="$(date +%Y-%m-%d)"
cat >"${repo}/kingres/CHANGELOG.md" <<'CL'
# Changelog

## [Unreleased]

## [0.1.0] - @TODAY@

- The first release marker line.

## [0.0.1] - 2026-01-01

- An older line.
CL
sed -i "s/@TODAY@/${today}/" "${repo}/kingres/CHANGELOG.md"
# The older sections are longer than a pipe buffer (64 KiB), as the real changelog is since 0.2.1: the extraction of the section of
# the release must read past its end without killing the writer of the pipe (the release run of 0.2.1 ended on SIGPIPE there).
for i in $(seq 1 1500); do printf -- '- An older filler line number %04d of the history of the changelog.\n' "${i}"; done >>"${repo}/kingres/CHANGELOG.md"
cat >"${repo}/kingres/docs/release-notes-template.md" <<'TPL'
# KingresDB @VERSION@
Date @DATE@. PostgreSQL @PG18_VERSION@ and @PG19_VERSION@. Tags @TAG18@ and @TAG19@.
Commits @COMMIT18@ and @COMMIT19@.
## Changes
@CHANGELOG@
## Files
@ARTIFACTS@
## Checks
@CHECKS@
TPL
tg add -A
tg commit -q -m "kingres-18 state"
c18="$(tg rev-parse HEAD)"
tg checkout -q -b kingres-19
write_meson 19.0 "${version}"
tg commit -q -a -m "kingres-19 sync"
c19="$(tg rev-parse HEAD)"
tg checkout -q kingres-18
git init -q --bare "${remote}"
tg remote add origin "${remote}"

checks="${run}/checks.txt"
write_checks() { # COMMIT18 COMMIT19 [CHECK_TO_LEAVE_OUT]
    {
        echo "# a record written by hand"
        for k in tree-build core-regress extension-suites integration packaging-modes package-deb package-deb-deb12 package-deb-deb13 package-rpm-el9 package-rpm-el10 package-rpm-fc45 package-rpm-selinux-el9 package-rpm-selinux-el10 package-rpm-selinux-fc45 package-cdc package-image package-compose; do
            [ "${k}" = "${3:-}" ] || echo "$1 18 ${k} pass"
            echo "$2 19 ${k} pass"
        done
        [ "${3:-}" = console ] || echo "$1 all console pass"
    } >"${checks}"
}
write_checks "${c18}" "${c19}"

outn=0
rc=0
text=""
# release ARGS...: runs release.sh with the good defaults first; later options win
# only where the script allows, so a test passes the options it needs in full.
release() {
    outn=$((outn + 1))
    set +e
    text="$(bash "${release}" "$@" 2>&1)"
    rc=$?
    if [ "${rc}" -ne 0 ] && [ -n "${KINGRES_TEST_SHOW:-}" ]; then printf '%s\n' "${text}" | tail -n 8 >&2; fi
    set -e
}
good_args=(--version "${version}" --commit18 "${c18}" --commit19 "${c19}" --checks-file "${checks}" --key-file "${keyfile}" --work "${run}/work" --first-release)
has() { printf '%s\n' "${text}" | grep -q -- "$1"; }
no_tags() { [ -z "$(tg tag -l 'kingres-*')" ]; }
remote_empty() { [ -z "$(git -c safe.directory='*' -C "${remote}" for-each-ref)" ]; }
# the signed checksums are in parts (kingres-SHA256SUMS-pgNN-deb, -rpm, -image and -manifest, each with its note): helpers over the parts of an output directory
sums_parts() { local f; for f in "$1"/kingres-SHA256SUMS-*; do case "${f}" in *.note) ;; *) [ -e "${f}" ] && printf '%s\n' "${f}" ;; esac; done; }
sums_union() { local p; while read -r p; do cat "${p}"; done < <(sums_parts "$1"); }
verify_in_part() { # OUT FILE: the file is checked, with the real verifier, against the one part that lists its name
    local p
    p="$(grep -l -- " $(basename "$2")\$" $(sums_parts "$1") | head -n 1)" && [ -n "${p}" ] || { echo "no part of $1 lists $(basename "$2")"; return 1; }
    "${KINGRES_REL_VERIFY}" release verify --sums "${p}" --note "${p}.note" --key "${pubkey}" --binary "$2"
}
verify_files() { local d="$1" f; shift; for f in "$@"; do verify_in_part "${d}" "${f}" || return 1; done; }
part_counts() { local p; for p in $(sums_parts "$1"); do printf "%s:%s\n" "${p##*kingres-SHA256SUMS-}" "$(wc -l <"${p}" | tr -d " ")"; done | sort | tr "\n" " " | sed "s/ $//"; }
# every part: the real verifier accepts its note with the public key, no part has more than 32 lines (signednote.MaxTextLines), no name is in two parts
verify_every_part() { # OUT
    local p n
    while read -r p; do
        "${KINGRES_REL_VERIFY}" release verify --sums "${p}" --note "${p}.note" --key "${pubkey}" || return 1
        n="$(wc -l <"${p}" | tr -d ' ')"; [ "${n}" -ge 1 ] && [ "${n}" -le 32 ] || { echo "${p} has ${n} lines"; return 1; }
    done < <(sums_parts "$1")
    [ -z "$(sums_union "$1" | cut -d' ' -f3- | sort | uniq -d)" ] || { echo "a name is in two parts"; return 1; }
}
# the loop of the verifier README ("The files of the product use the same key and the same command") is what a user runs: take it from the README itself and run it, with the real verifier and the throwaway key, in a folder with every file and every part
readme_loop() { # OUT: the loop of the README, run in a folder that holds the files of OUT
    local d="${run}/loopdir" script="${run}/readme-loop.sh"
    rm -rf "${d}" && mkdir -p "${d}" && cp "$1"/pg*/* "$1"/kingres-upgrade-*.json "$1"/kingres-SHA256SUMS-* "${d}/" || return 1
    sed -n '/^for part in kingres-SHA256SUMS-\*; do$/,/^done$/p' "${pkg}/../verifier/README.md" \
        | sed -e "s|kingres-verify release verify|\"${KINGRES_REL_VERIFY}\" release verify|" -e "s|<release key>|${pubkey}|" >"${script}"
    [ "$(wc -l <"${script}")" -ge 5 ] || { echo "the loop was not found in the verifier README"; return 1; }
    ( cd "${d}" && bash "${script}" ) | grep -c '^VERIFIED' | grep -qx 7
}

# the legacy sums of each major (for the console upgrade of a 0.4.x node, which reads one kingres-SHA256SUMS with its note from the page of its own major)
legacy_ok() { # OUT MAJOR: the legacy file lists the manifest and exactly the main packages of that major, within 32 lines, and the real verifier accepts it with its note
    local d="$1/legacy/pg$2" f n names
    [ -s "${d}/kingres-SHA256SUMS" ] && [ -s "${d}/kingres-SHA256SUMS.note" ] || { echo "no legacy file for pg$2"; return 1; }
    n="$(wc -l <"${d}/kingres-SHA256SUMS" | tr -d ' ')"; [ "${n}" -le 32 ] || { echo "${n} lines"; return 1; }
    names="$(cut -d' ' -f3- "${d}/kingres-SHA256SUMS" | sort | tr '\n' ' ')"
    # what the manifest names for this major, from the manifest itself
    want="$( { echo "$(basename "$1"/kingres-upgrade-*.json)"; grep -o "kingres[A-Za-z0-9_.+-]*\(deb\|rpm\)" "$1"/kingres-upgrade-*.json | grep "pg$2" ; } | sort -u | tr '\n' ' ')"
    [ "${names}" = "${want}" ] || { echo "legacy lists [${names}], the manifest names [${want}]"; return 1; }
    grep -q -e plpython -e plperl -e '-jit' -e '-dev' -e cdc "${d}/kingres-SHA256SUMS" && { echo "an optional or cdc package is in the legacy sums"; return 1; }
    for f in $(cut -d' ' -f3- "${d}/kingres-SHA256SUMS"); do
        if [ -e "$1/pg$2/${f}" ]; then p="$1/pg$2/${f}"; else p="$1/${f}"; fi
        "${KINGRES_REL_VERIFY}" release verify --sums "${d}/kingres-SHA256SUMS" --note "${d}/kingres-SHA256SUMS.note" --key "${pubkey}" --binary "${p}" >/dev/null || return 1
    done
}

# every file of the release (the packages, the images, the manifest) is listed in exactly one part, and a part lists nothing else
every_file_in_one_part() { # OUT
    local f c
    for f in "$1"/pg*/* "$1"/kingres-upgrade-*.json; do
        c="$(sums_union "$1" | grep -c -- " $(basename "${f}")\$")"
        [ "${c}" = 1 ] || { echo "$(basename "${f}") is listed ${c} times"; return 1; }
    done
    [ "$(sums_union "$1" | wc -l | tr -d ' ')" = "$(ls "$1"/pg*/* "$1"/kingres-upgrade-*.json | wc -l | tr -d ' ')" ]
}

# ---- dry run -------------------------------------------------------------------
note "dry run"
release "${good_args[@]}" --out "${run}/out-dry" --dry-run
check "the dry run prints the date of the notes" has "Release date: $(date +%Y-%m-%d) (the local date"
check_eq "a dry run with every gate met exits 0" 0 "${rc}"
check "the dry run says it is a dry run" has "Dry run: every gate passed"
check "the dry run prints the manual steps" has "git push <remote> kingres-0.1.0-pg18 kingres-0.1.0-pg19"
check "the dry run created no output directory" test ! -e "${run}/out-dry"
check "the dry run created no tag" no_tags
check "the dry run built nothing" test ! -e "${KINGRES_TEST_LOG}"
check "the short commit prefix of 12 digits is accepted" bash -c "bash '${release}' --version ${version} --commit18 ${c18:0:12} --commit19 ${c19:0:12} --checks-file '${checks}' --out '${run}/out-dry' --dry-run"

# ---- every gate refuses ----------------------------------------------------------
note "gates"
refuses() { # DESCRIPTION PATTERN ARGS...
    local what="$1" pat="$2"
    shift 2
    release "$@"
    if [ "${rc}" -ne 0 ] && has "${pat}"; then pass "refused: ${what}"; else fail "refused: ${what} (rc ${rc}; wanted [${pat}])"; fi
    if no_tags && [ ! -e "${KINGRES_TEST_LOG}" ]; then pass "nothing built or tagged after: ${what}"; else fail "something was built or tagged after: ${what}"; fi
}
# a stand-in repository whose kingres-19 carries a packaging script committed as 100644 (a Windows checkout cannot tell)
bad="${run}/repo-bad"
cp -a "${repo}" "${bad}"
bg() { git -c safe.directory='*' -C "${bad}" "$@"; }
bg checkout -q kingres-19
chmod -x "${bad}/kingres/packaging/rpm/make-rpm.sh"
bg commit -q -a -m "a script without the executable bit"
c19bad="$(bg rev-parse HEAD)"
bg checkout -q kingres-18
write_checks "${c18}" "${c19bad}"
KINGRES_REL_REPO="${bad}" release --version "${version}" --commit18 "${c18}" --commit19 "${c19bad}" --checks-file "${checks}" --key-file "${keyfile}" --out "${run}/o0" --dry-run
if [ "${rc}" -ne 0 ] && has "kingres-19: packaging scripts that are not executable: kingres/packaging/rpm/make-rpm.sh" && ! has "kingres-18: packaging scripts that are not executable"; then
    pass "refused: a packaging script committed as 100644 (named, and only on the branch that has it)"
else
    fail "refused: a packaging script committed as 100644 (rc ${rc}): ${text}"
fi
check "the stand-in repository passes test-modes.sh on kingres-18 and fails on kingres-19" bash -c \
    "bash '${here}/test-modes.sh' --repo '${bad}' --rev '${c18}' && ! bash '${here}/test-modes.sh' --repo '${bad}' --rev '${c19bad}'"
write_checks "${c18}" "${c19}"
refuses "a wrong --version" "kingres_version is 0.1.0, --version is 0.2.0" \
    --version 0.2.0 --commit18 "${c18}" --commit19 "${c19}" --checks-file "${checks}" --out "${run}/o1"
refuses "kingres-18 at another commit" "kingres-18 is at" \
    --version "${version}" --commit18 "0123456789abcdef0123456789abcdef01234567" --commit19 "${c19}" --checks-file "${checks}" --out "${run}/o2"
refuses "kingres-19 at another commit" "kingres-19 is at" \
    --version "${version}" --commit18 "${c18}" --commit19 "0123456789abcdef0123456789abcdef01234567" --checks-file "${checks}" --out "${run}/o3"
refuses "a commit prefix shorter than 12 digits" "kingres-18 is at" \
    --version "${version}" --commit18 "${c18:0:8}" --commit19 "${c19}" --checks-file "${checks}" --out "${run}/o4"
refuses "no record of checks" "no --checks-file" \
    --version "${version}" --commit18 "${c18}" --commit19 "${c19}" --out "${run}/o5"
write_checks "${c18}" "${c19}" integration
refuses "a check that is missing" "check integration on PostgreSQL 18: missing" "${good_args[@]}" --out "${run}/o6"
write_checks "${c18}" "${c19}" console
refuses "the console check is missing" "check console (all majors): missing" "${good_args[@]}" --out "${run}/o7"
write_checks "${c18}" "${c19}"
echo "${c19} 19 package-deb fail one test failed" >>"${checks}"
refuses "a check that failed after it passed" "check package-deb on PostgreSQL 19: fail" "${good_args[@]}" --out "${run}/o8"
write_checks "${c18}" "${c19}"
echo "${c18} 19 package-deb pass" >>"${checks}"
refuses "a check recorded on the commit of the other branch" "check package-deb on PostgreSQL 19: wrong-commit" "${good_args[@]}" --out "${run}/o9"
write_checks "${c18}" "${c19}"
KINGRES_REL_DOCKER="${stubs}/no-such-docker" release "${good_args[@]}" --out "${run}/o10b"
if [ "${rc}" -ne 0 ] && has "give --skip-images to release without images"; then pass "refused: docker is missing and --skip-images is not given"; else fail "docker missing: rc ${rc}"; fi
mkdir -p "${run}/o11"
echo x >"${run}/o11/leftover"
release "${good_args[@]}" --out "${run}/o11"
if [ "${rc}" -ne 0 ] && has "is not empty: a release is never written over another"; then pass "refused: a non-empty output directory"; else fail "non-empty out: rc ${rc}"; fi
echo untracked >"${repo}/untracked-file"
release "${good_args[@]}" --out "${run}/o12" --dry-run
if [ "${rc}" -ne 0 ] && has "the working tree is not clean"; then pass "refused: an untracked file (dry run reports it as well)"; else fail "dirty tree: rc ${rc}"; fi
rm -f "${repo}/untracked-file"
tg checkout -q kingres-19
echo "drift" >"${repo}/contrib/kingres_x/drift.sql"
tg add -A
tg commit -q -m "kingres-19 drift"
c19_drift="$(tg rev-parse HEAD)"
tg checkout -q kingres-18
write_checks "${c18}" "${c19_drift}"
release --version "${version}" --commit18 "${c18}" --commit19 "${c19_drift}" --checks-file "${checks}" --work "${run}/work" --out "${run}/o13" --dry-run
if [ "${rc}" -ne 0 ] && has "differ between kingres-18 and kingres-19"; then pass "refused: the KingresDB directories differ"; else fail "directories differ: rc ${rc}"; fi
tg checkout -q kingres-19
tg reset -q --hard "${c19}"
# a kingres-19 commit that has no RPM packaging (a sync from before it was added)
tg rm -q kingres/packaging/rpm/Dockerfile kingres/packaging/build/man-pages.sh
echo "# an old build.sh" >"${repo}/kingres/packaging/build/build.sh"
tg add -A
tg commit -q -m "kingres-19 without the RPM packaging"
c19_norpm="$(tg rev-parse HEAD)"
tg checkout -q kingres-18
write_checks "${c18}" "${c19_norpm}"
release --version "${version}" --commit18 "${c18}" --commit19 "${c19_norpm}" --checks-file "${checks}" --work "${run}/work" --out "${run}/o13b" --dry-run
if [ "${rc}" -ne 0 ] && has "kingres-19 (${c19_norpm:0:12}) has no kingres/packaging/rpm/Dockerfile" && has "has no kingres/packaging/build/man-pages.sh" && has "does not know KINGRES_SKIP_SHLIBDEPS"; then pass "refused before any build: a kingres-19 commit without the RPM packaging"; else fail "no rpm packaging in a commit: rc ${rc}"; fi
check "... and the commit of kingres-18, which has it, is not named" bash -c "! grep -q 'kingres-18 (' <<<\"\$1\"" _ "${text}"
release --version "${version}" --commit18 "${c18}" --commit19 "${c19_norpm}" --checks-file "${checks}" --work "${run}/work" --out "${run}/o13c" --dry-run --skip-rpm
if ! has "has no kingres/packaging/rpm/Dockerfile"; then pass "with --skip-rpm the RPM packaging of the commits is not looked for"; else fail "skip-rpm still looks for rpm files"; fi
# a kingres-19 commit that does not know one target (a sync made before the target was added), and one with a different image
tg checkout -q kingres-19
tg reset -q --hard "${c19}"
grep -v '^fc45 ' "${repo}/kingres/packaging/rpm/targets.txt" >"${repo}/kingres/packaging/rpm/targets.tmp"
mv "${repo}/kingres/packaging/rpm/targets.tmp" "${repo}/kingres/packaging/rpm/targets.txt"
tg add -A
tg commit -q -m "kingres-19 without the target fc45"
c19_notarget="$(tg rev-parse HEAD)"
tg checkout -q kingres-18
write_checks "${c18}" "${c19_notarget}"
release --version "${version}" --commit18 "${c18}" --commit19 "${c19_notarget}" --checks-file "${checks}" --work "${run}/work" --out "${run}/o13d" --dry-run
if [ "${rc}" -ne 0 ] && has "kingres-19 (${c19_notarget:0:12}): kingres/packaging/rpm/targets.txt has no target fc45"; then pass "refused before any build: a kingres-19 commit that does not know the target fc45"; else fail "missing target in a commit: rc ${rc}"; fi
check "... and it names no other target as missing" bash -c "! grep -q 'has no target el' <<<\"\$1\"" _ "${text}"
tg checkout -q kingres-19
tg reset -q --hard "${c19}"
sed -i 's/^el10 .el10 almalinux:10@sha256:a/el10 .el10 almalinux:10@sha256:b/' "${repo}/kingres/packaging/rpm/targets.txt"
tg add -A
tg commit -q -m "kingres-19 with another image for el10"
c19_otherimg="$(tg rev-parse HEAD)"
tg checkout -q kingres-18
write_checks "${c18}" "${c19_otherimg}"
release --version "${version}" --commit18 "${c18}" --commit19 "${c19_otherimg}" --checks-file "${checks}" --work "${run}/work" --out "${run}/o13e" --dry-run
if [ "${rc}" -ne 0 ] && has "the target el10 differs from kingres-18 in kingres/packaging/rpm/targets.txt"; then pass "refused: a commit with another pinned image for a target than kingres-18"; else fail "other image in a commit: rc ${rc}"; fi
# the minimum list of targets: a target that the list names and targets.txt lacks must not be dropped silently
tg checkout -q kingres-18
tg reset -q --hard "${c18}"
printf 'fc46\n' >>"${repo}/kingres/packaging/rpm/targets-minimum.txt"
tg add -A
tg commit -q -m "kingres-18: the minimum list names fc46"
c18_min="$(tg rev-parse HEAD)"
tg checkout -q kingres-19
tg reset -q --hard "${c19}"
printf 'fc46\n' >>"${repo}/kingres/packaging/rpm/targets-minimum.txt"
tg add -A
tg commit -q -m "kingres-19: the minimum list names fc46"
c19_min="$(tg rev-parse HEAD)"
tg checkout -q kingres-18
write_checks "${c18_min}" "${c19_min}"
release --version "${version}" --commit18 "${c18_min}" --commit19 "${c19_min}" --checks-file "${checks}" --work "${run}/work" --out "${run}/o13f" --dry-run
if [ "${rc}" -ne 0 ] && has "the RPM target fc46 is in kingres/packaging/rpm/targets-minimum.txt but not in targets.txt of kingres-18" && has "--drop-rpm-target fc46"; then pass "refused: a target of the minimum list is missing from targets.txt (no silent drop)"; else fail "minimum list: rc ${rc}"; fi
release --version "${version}" --commit18 "${c18_min}" --commit19 "${c19_min}" --checks-file "${checks}" --work "${run}/work" --out "${run}/o13g" --dry-run --drop-rpm-target fc46
if [ "${rc}" -eq 0 ] && has "WARNING  the RPM target fc46 is in targets-minimum.txt but not in targets.txt" && has "NO fc46 RPM is built"; then pass "with --drop-rpm-target fc46 the drop goes on with a loud warning"; else fail "drop flag: rc ${rc}"; fi
release --version "${version}" --commit18 "${c18_min}" --commit19 "${c19_min}" --checks-file "${checks}" --work "${run}/work" --out "${run}/o13h" --dry-run --drop-rpm-target fc46 --drop-rpm-target el9
if [ "${rc}" -ne 0 ] && has "--drop-rpm-target el9: el9 is still in targets.txt"; then pass "refused: --drop-rpm-target names a target that is still built"; else fail "drop of a present target: rc ${rc}"; fi
tg checkout -q kingres-19
tg reset -q --hard "${c19}"
tg checkout -q kingres-18
tg reset -q --hard "${c18}"
# the minimum list of Debian targets: a target that the list names and deb/targets.txt lacks must not be dropped silently either
tg checkout -q kingres-18
tg reset -q --hard "${c18}"
printf 'deb14\n' >>"${repo}/kingres/packaging/deb/targets-minimum.txt"
tg add -A
tg commit -q -m "kingres-18: the Debian minimum list names deb14"
c18_dmin="$(tg rev-parse HEAD)"
tg checkout -q kingres-19
tg reset -q --hard "${c19}"
printf 'deb14\n' >>"${repo}/kingres/packaging/deb/targets-minimum.txt"
tg add -A
tg commit -q -m "kingres-19: the Debian minimum list names deb14"
c19_dmin="$(tg rev-parse HEAD)"
tg checkout -q kingres-18
write_checks "${c18_dmin}" "${c19_dmin}"
release --version "${version}" --commit18 "${c18_dmin}" --commit19 "${c19_dmin}" --checks-file "${checks}" --work "${run}/work" --out "${run}/o13i" --dry-run
if [ "${rc}" -ne 0 ] && has "the Debian target deb14 is in kingres/packaging/deb/targets-minimum.txt but not in targets.txt of kingres-18" && has "--drop-deb-target deb14"; then pass "refused: a Debian target of the minimum list is missing from deb/targets.txt (no silent drop)"; else fail "deb minimum list: rc ${rc}"; fi
release --version "${version}" --commit18 "${c18_dmin}" --commit19 "${c19_dmin}" --checks-file "${checks}" --work "${run}/work" --out "${run}/o13j" --dry-run --drop-deb-target deb14
if [ "${rc}" -eq 0 ] && has "WARNING  the Debian target deb14 is in deb/targets-minimum.txt but not in targets.txt" && has "NO deb14 package is built"; then pass "with --drop-deb-target deb14 the drop goes on with a loud warning"; else fail "deb drop flag: rc ${rc}"; fi
release --version "${version}" --commit18 "${c18_dmin}" --commit19 "${c19_dmin}" --checks-file "${checks}" --work "${run}/work" --out "${run}/o13k" --dry-run --drop-deb-target deb14 --drop-deb-target deb12
if [ "${rc}" -ne 0 ] && has "--drop-deb-target deb12: deb12 is still in deb/targets.txt"; then pass "refused: --drop-deb-target names a Debian target that is still built"; else fail "deb drop of a present target: rc ${rc}"; fi
tg checkout -q kingres-19
tg reset -q --hard "${c19}"
tg checkout -q kingres-18
tg reset -q --hard "${c18}"
write_checks "${c18}" "${c19}"
write_checks "${c18}" "${c19}"
# the digest sets of the registry: a target without one is refused, unless it is named as shipping without the extensions on purpose
tg checkout -q kingres-18
tg reset -q --hard "${c18}"
grep -v 'platform: "fc45"' "${repo}/kingres/extensions/extensions.yaml" >"${repo}/kingres/extensions/extensions.tmp"
mv "${repo}/kingres/extensions/extensions.tmp" "${repo}/kingres/extensions/extensions.yaml"
tg add -A
tg commit -q -m "kingres-18: no digest set for fc45"
c18_noset="$(tg rev-parse HEAD)"
tg checkout -q kingres-19
tg reset -q --hard "${c19}"
grep -v 'platform: "fc45"' "${repo}/kingres/extensions/extensions.yaml" >"${repo}/kingres/extensions/extensions.tmp"
mv "${repo}/kingres/extensions/extensions.tmp" "${repo}/kingres/extensions/extensions.yaml"
tg add -A
tg commit -q -m "kingres-19: no digest set for fc45"
c19_noset="$(tg rev-parse HEAD)"
tg checkout -q kingres-18
write_checks "${c18_noset}" "${c19_noset}"
release --version "${version}" --commit18 "${c18_noset}" --commit19 "${c19_noset}" --checks-file "${checks}" --work "${run}/work" --out "${run}/o14a" --dry-run
if [ "${rc}" -ne 0 ] && has "no digests of the bundled extensions for the target fc45 and PostgreSQL 18" && has "no digests of the bundled extensions for the target fc45 and PostgreSQL 19" && ! has "for the target el9" && ! has "for the target el10"; then pass "refused: the registry has no digest set for one target (the others are fine)"; else fail "missing digest set: rc ${rc}"; fi
release --version "${version}" --commit18 "${c18_noset}" --commit19 "${c19_noset}" --checks-file "${checks}" --work "${run}/work" --out "${run}/o14b" --dry-run --rpm-without-extensions fc45
if [ "${rc}" -eq 0 ] && has "WARNING  the RPM target fc45 ships WITHOUT the bundled extensions"; then pass "with --rpm-without-extensions fc45 the release goes on, with a loud warning"; else fail "without extensions on purpose: rc ${rc}"; fi
release --version "${version}" --commit18 "${c18_noset}" --commit19 "${c19_noset}" --checks-file "${checks}" --work "${run}/work" --out "${run}/o14c" --dry-run --rpm-without-extensions fc45 --rpm-without-extensions el9
if [ "${rc}" -ne 0 ] && has "--rpm-without-extensions el9: the registry has a set of digests for el9"; then pass "refused: --rpm-without-extensions names a target that has a set"; else fail "without extensions for a target with a set: rc ${rc}"; fi
release --version "${version}" --commit18 "${c18_noset}" --commit19 "${c19_noset}" --checks-file "${checks}" --work "${run}/work" --out "${run}/o14d" --dry-run --skip-rpm
if [ "${rc}" -eq 0 ]; then pass "with --skip-rpm the digest sets are not looked for"; else fail "skip-rpm and a missing digest set: rc ${rc}"; fi
# a real run (stand-in builders) for the target that ships without the extensions on purpose: the release notes say so, and no fc45 RPM is built
rm -f "${KINGRES_TEST_LOG}"
release --version "${version}" --commit18 "${c18_noset}" --commit19 "${c19_noset}" --checks-file "${checks}" --key-file "${keyfile}" --work "${run}/work" --out "${run}/o14e" --skip-images --first-release --rpm-without-extensions fc45
check_eq "the real run for a target without extensions exits 0" 0 "${rc}"
check "the notes name the target that ships without the extensions" grep -q 'ship \*\*without\*\* pgvector, pg_cron and pgaudit.*: fc45 ' "${run}/o14e/RELEASE-NOTES.md"
check "the other targets are in the notes as usual" grep -q 'kingres-pg18-.*\.el10\.x86_64\.rpm' "${run}/o14e/RELEASE-NOTES.md"
tg tag -d "kingres-${version}-pg18" "kingres-${version}-pg19" >/dev/null 2>&1 || true
rm -f "${KINGRES_TEST_LOG}"
tg checkout -q kingres-19
tg reset -q --hard "${c19}"
tg checkout -q kingres-18
tg reset -q --hard "${c18}"
write_checks "${c18}" "${c19}"
tg checkout -q kingres-19
tg reset -q --hard "${c19}"
write_meson 19rc2 "${version}"
tg commit -q -a -m "kingres-19 on a release candidate"
c19_rc="$(tg rev-parse HEAD)"
tg checkout -q kingres-18
write_checks "${c18}" "${c19_rc}"
release --version "${version}" --commit18 "${c18}" --commit19 "${c19_rc}" --checks-file "${checks}" --work "${run}/work" --out "${run}/o14" --dry-run
if [ "${rc}" -ne 0 ] && has "19rc2, which is not a final release"; then pass "refused: PostgreSQL 19rc2"; else
    if [ "${rc}" -ne 0 ] && has "PostgreSQL 19rc2, which is not a final release"; then pass "refused: PostgreSQL 19rc2"; else fail "prerelease: rc ${rc}"; fi
fi
tg checkout -q kingres-19
tg reset -q --hard "${c19}"
tg checkout -q kingres-18
write_checks "${c18}" "${c19}"
tg tag -a kingres-0.1.0-pg18 -m existing "${c18}"
release "${good_args[@]}" --out "${run}/o15" --dry-run
if [ "${rc}" -ne 0 ] && has "the tag kingres-0.1.0-pg18 exists already"; then pass "refused: the tag exists"; else fail "tag exists: rc ${rc}"; fi
KINGRES_EXT_ALLOW_UNPINNED=1 release "${good_args[@]}" --out "${run}/o15u" --dry-run
if [ "${rc}" -ne 0 ] && has "KINGRES_EXT_ALLOW_UNPINNED is set"; then pass "refused: the environment lets the extensions be built unpinned"; else fail "unpinned extensions allowed: rc ${rc}"; fi
tg tag -d kingres-0.1.0-pg18 >/dev/null
sed -i 's/^- The first release marker line\.$/&\n\n### Pending\n\n- a draft line/' "${repo}/kingres/CHANGELOG.md"
tg commit -q -a -m "kingres-18 with a draft changelog"
c18_draft="$(tg rev-parse HEAD)"
release --version "${version}" --commit18 "${c18_draft}" --commit19 "${c19}" --checks-file "${checks}" --work "${run}/work" --out "${run}/o16" --dry-run
if [ "${rc}" -ne 0 ] && has "still has a '### Pending' part"; then pass "refused: the changelog section still has a Pending part"; else fail "pending part: rc ${rc}"; fi
tg reset -q --hard "${c18}"
# the date of the release and the "not released yet" marker, on both commits (gate 6c)
note "the date and the marker of an unreleased version"
release "${good_args[@]}" --out "${run}/o16a" --dry-run
if [ "${rc}" -eq 0 ] && has "PASS  kingres-18: the CHANGELOG heading of ${version} is '## \[${version}\] - ${today}'" && has "PASS  kingres-19: the CHANGELOG heading of ${version} is"; then pass "a dated heading equal to the date passes on both commits"; else fail "dated heading: rc ${rc}"; fi
if has "PASS  kingres-18: no README file, install page or release notes heading says ${version} is 'not released yet'" && has "PASS  kingres-19: no README file, install page or release notes heading says ${version} is 'not released yet'"; then pass "no marker passes on both commits"; else fail "no marker: rc ${rc}"; fi
refuses "a --date that is not the date of the CHANGELOG heading" "kingres-18: the CHANGELOG heading of ${version} is '## \[${version}\] - ${today}', expected '## \[${version}\] - 2026-11-30'" "${good_args[@]}" --date 2026-11-30 --out "${run}/o16b" --dry-run
sed -i "s/^## \[${version}\] - ${today}\$/## [${version}] - not released/" "${repo}/kingres/CHANGELOG.md"
tg commit -q -a -m "kingres-18 with an undated heading"
c18_undated="$(tg rev-parse HEAD)"
refuses "a CHANGELOG heading without a date" "kingres-18: the CHANGELOG heading of ${version} is '## \[${version}\] - not released', expected" --version "${version}" --commit18 "${c18_undated}" --commit19 "${c19}" --checks-file "${checks}" --key-file "${keyfile}" --work "${run}/work" --out "${run}/o16c" --dry-run
tg reset -q --hard "${c18}"
tg checkout -q kingres-19
printf 'The current release is 0.1.0 (not released yet; the date is set in the commit that is tagged).\n' >"${repo}/README.md"
tg add README.md
tg commit -q -m "kingres-19 with a README that says not released yet"
c19_readme="$(tg rev-parse HEAD)"
tg checkout -q kingres-18
refuses "a README.md that says not released yet (kingres-19)" "kingres-19: README.md still says 'not released yet'" --version "${version}" --commit18 "${c18}" --commit19 "${c19_readme}" --checks-file "${checks}" --key-file "${keyfile}" --work "${run}/work" --out "${run}/o16d" --dry-run
if ! has "PASS  kingres-19: no README file"; then pass "no PASS line for the marker check of kingres-19 after its README was refused"; else fail "a PASS line for the marker check follows the FAIL of kingres-19"; fi
tg checkout -q kingres-19
tg reset -q --hard "${c19}"
tg checkout -q kingres-18
mkdir -p "${repo}/kingres/docs/guide"
printf 'The current release is KingresDB 0.1.0 (not released yet; the date is set in the commit that is tagged).\n' >"${repo}/kingres/docs/guide/install.md"
tg add kingres/docs/guide/install.md
tg commit -q -m "kingres-18 with an install page that says not released yet"
c18_install="$(tg rev-parse HEAD)"
refuses "an install page that says not released yet (kingres-18)" "kingres-18: kingres/docs/guide/install.md still says 'not released yet'" --version "${version}" --commit18 "${c18_install}" --commit19 "${c19}" --checks-file "${checks}" --key-file "${keyfile}" --work "${run}/work" --out "${run}/o16e" --dry-run
if ! has "PASS  kingres-18: no README file"; then pass "no PASS line for the marker check of kingres-18 after its install page was refused"; else fail "a PASS line for the marker check follows the FAIL of kingres-18"; fi
tg reset -q --hard "${c18}"
mkdir -p "${repo}/kingres/docs/dev"
printf '## The patch release 0.1.0 (not released)\n' >"${repo}/kingres/docs/dev/releases.md"
tg add kingres/docs/dev/releases.md
tg commit -q -m "kingres-18 with a releases.md heading that says not released"
c18_rel="$(tg rev-parse HEAD)"
refuses "a heading of releases.md that says the version is not released (kingres-18)" "kingres-18: a heading of kingres/docs/dev/releases.md still says '(not released)' of ${version}" --version "${version}" --commit18 "${c18_rel}" --commit19 "${c19}" --checks-file "${checks}" --key-file "${keyfile}" --work "${run}/work" --out "${run}/o16f" --dry-run
if ! has "PASS  kingres-18: no README file"; then pass "no PASS line for the marker check of kingres-18 after the releases.md heading was refused"; else fail "a PASS line follows the FAIL of the releases.md heading"; fi
tg reset -q --hard "${c18}"
printf 'The pgvector support of 0.9.0 is not released yet; this is 0.1.0 (2026-12-01).\n' >"${repo}/README.md"
mkdir -p "${repo}/kingres/docs/dev"
printf '## The patch release 0.9.0 (not released)\n' >"${repo}/kingres/docs/dev/releases.md"
tg add README.md kingres/docs/dev/releases.md
tg commit -q -m "kingres-18 where another version is not released yet"
c18_other="$(tg rev-parse HEAD)"
release --version "${version}" --commit18 "${c18_other}" --commit19 "${c19}" --checks-file "${checks}" --key-file "${keyfile}" --work "${run}/work" --out "${run}/o16g" --dry-run
if has "PASS  kingres-18: no README file, install page or release notes heading says ${version} is 'not released yet'"; then pass "another version that is not released yet does not stop the marker check"; else fail "another version stopped the marker check"; fi
tg reset -q --hard "${c18}"
note "identity, key and date"
# no committer identity: neither in the environment nor in any configuration
tg config --unset user.name
tg config --unset user.email
GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null GIT_CONFIG_NOSYSTEM=1 release "${good_args[@]}" --out "${run}/o20" --skip-images
if [ "${rc}" -ne 0 ] && has "no git committer identity" && no_tags && [ ! -e "${KINGRES_TEST_LOG}" ] && [ ! -e "${run}/o20" ]; then pass "refused before any build: no committer identity"; else fail "no identity: rc ${rc}"; fi
GIT_COMMITTER_NAME="From Env" GIT_COMMITTER_EMAIL="env@example.invalid" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null GIT_CONFIG_NOSYSTEM=1 release "${good_args[@]}" --out "${run}/o21" --dry-run
if [ "${rc}" -eq 0 ] && has "committer identity is set (From Env <env@example.invalid>)"; then pass "an identity from GIT_COMMITTER_* is accepted"; else fail "env identity: rc ${rc}"; fi
tg config user.name "Release Test"
tg config user.email "release-test@example.invalid"
refuses "no --key-file" "no --key-file" --version "${version}" --commit18 "${c18}" --commit19 "${c19}" --checks-file "${checks}" --work "${run}/work" --out "${run}/o22" --skip-images
release --version "${version}" --commit18 "${c18}" --commit19 "${c19}" --checks-file "${checks}" --work "${run}/work" --out "${run}/o23" --dry-run
if [ "${rc}" -eq 0 ] && has "SKIP  release key"; then pass "a dry run needs no key"; else fail "dry run without key: rc ${rc}"; fi
refuses "a key file that does not exist" "does not exist or is not readable" "${good_args[@]}" --key-file "${run}/no-such.key" --out "${run}/o24" --skip-images
echo "not a key" >"${run}/bad.key"
chmod 600 "${run}/bad.key"
refuses "a file that is not a release key" "is not a release key" "${good_args[@]}" --key-file "${run}/bad.key" --out "${run}/o25" --skip-images
refuses "a date in the wrong form" "--date must be YYYY-MM-DD" "${good_args[@]}" --date 28.11.2026 --out "${run}/o26" --skip-images
refuses "a date that does not exist" "is not a date" "${good_args[@]}" --date 2026-02-30 --out "${run}/o27" --skip-images

check "no output directory was made by a refused run" test ! -e "${run}/o1"

# ---- a release without images ---------------------------------------------------
note "docker is needed for the RPMs as well as for the images"
KINGRES_REL_DOCKER="${stubs}/no-such-docker" release "${good_args[@]}" --out "${run}/o10c" --skip-images
if [ "${rc}" -ne 0 ] && has "container images and the RPMs cannot be built" && has "--skip-rpm to release without RPMs"; then pass "refused: docker is missing, the RPMs need it (only --skip-images given)"; else fail "docker missing, rpm: rc ${rc}"; fi
check "nothing was built after that refusal" test ! -e "${KINGRES_TEST_LOG}"
write_checks "${c18}" "${c19}"
grep -v ' package-rpm-fc45 ' "${checks}" >"${checks}.norpm"
release --version "${version}" --commit18 "${c18}" --commit19 "${c19}" --checks-file "${checks}.norpm" --key-file "${keyfile}" --work "${run}/work" --out "${run}/o10d" --dry-run
if [ "${rc}" -ne 0 ] && has "check package-rpm-fc45 on PostgreSQL 18: missing" && has "check package-rpm-fc45 on PostgreSQL 19: missing" && ! has "check package-rpm-el9 on PostgreSQL 18: missing"; then pass "refused: the package-rpm check of one target is not recorded (the others are)"; else fail "package-rpm missing: rc ${rc}"; fi
release --version "${version}" --commit18 "${c18}" --commit19 "${c19}" --checks-file "${checks}.norpm" --key-file "${keyfile}" --work "${run}/work" --out "${run}/o10e" --dry-run --skip-rpm
if [ "${rc}" -eq 0 ] && has "SKIP  RPMs: --skip-rpm given"; then pass "with --skip-rpm the package-rpm checks are not required"; else fail "skip-rpm dry run: rc ${rc}"; fi
release "${good_args[@]}" --out "${run}/o10f" --dry-run
check "the plan names the RPM of every target for both majors" bash -c 'for d in el9 el10 fc45; do grep -q "kingres-pg18-$2-1.$d.x86_64.rpm" <<<"$1" && grep -q "kingres-pg19-$2-1.$d.x86_64.rpm" <<<"$1" || exit 1; done' _ "${text}" "${version}"
{ echo "# a failed rpm check"; cat "${checks}"; echo "${c18} 18 package-rpm-el10 fail the upgrade step failed"; } >"${checks}.rpmfail"
release --version "${version}" --commit18 "${c18}" --commit19 "${c19}" --checks-file "${checks}.rpmfail" --key-file "${keyfile}" --work "${run}/work" --out "${run}/o10g" --dry-run
if [ "${rc}" -ne 0 ] && has "check package-rpm-el10 on PostgreSQL 18: fail"; then pass "refused: the package-rpm check of one target failed"; else fail "package-rpm failed: rc ${rc}"; fi
grep -v ' package-rpm-selinux-el9 ' "${checks}" >"${checks}.nosel"
release --version "${version}" --commit18 "${c18}" --commit19 "${c19}" --checks-file "${checks}.nosel" --key-file "${keyfile}" --work "${run}/work" --out "${run}/o10h" --dry-run
if [ "${rc}" -ne 0 ] && has "check package-rpm-selinux-el9 on PostgreSQL 18: missing" && ! has "check package-rpm-el9 on PostgreSQL 18: missing"; then pass "refused: the SELinux analysis of one target is not recorded although its life cycle test is"; else fail "selinux check missing: rc ${rc}"; fi
rm -f "${checks}.nosel"
rm -f "${checks}.norpm" "${checks}.rpmfail"
grep -v ' package-deb-deb13 ' "${checks}" >"${checks}.nodebt"
release --version "${version}" --commit18 "${c18}" --commit19 "${c19}" --checks-file "${checks}.nodebt" --key-file "${keyfile}" --work "${run}/work" --out "${run}/o10h" --dry-run
if [ "${rc}" -ne 0 ] && has "check package-deb-deb13 on PostgreSQL 18: missing" && has "check package-deb-deb13 on PostgreSQL 19: missing" && ! has "check package-deb-deb12 on PostgreSQL 18: missing"; then pass "refused: the package-deb check of one Debian target is missing"; else fail "package-deb-deb13 missing: rc ${rc}"; fi
release --version "${version}" --commit18 "${c18}" --commit19 "${c19}" --checks-file "${checks}.nodebt" --key-file "${keyfile}" --work "${run}/work" --out "${run}/o10i" --dry-run --skip-deb-targets
if [ "${rc}" -eq 0 ] && has "SKIP  Debian packages of the targets"; then pass "with --skip-deb-targets the package-deb-<target> checks are not required"; else fail "skip-deb-targets dry run: rc ${rc}"; fi
release --version "${version}" --commit18 "${c18}" --commit19 "${c19}" --checks-file "${checks}" --key-file "${keyfile}" --work "${run}/work" --out "${run}/o10j" --dry-run --deb-without-extensions deb12
if [ "${rc}" -ne 0 ] && has "--deb-without-extensions deb12: the registry has a set of digests for deb12"; then pass "refused: --deb-without-extensions names a Debian target that has a set"; else fail "deb without extensions for a target with a set: rc ${rc}"; fi
release --version "${version}" --commit18 "${c18}" --commit19 "${c19}" --checks-file "${checks}" --key-file "${keyfile}" --work "${run}/work" --out "${run}/o10k" --dry-run --deb-without-extensions deb99
if [ "${rc}" -ne 0 ] && has "--deb-without-extensions deb99: deb99 is not a Debian target of this release"; then pass "refused: --deb-without-extensions names a target that is not in targets.txt"; else fail "deb without extensions for an unknown target: rc ${rc}"; fi
rm -f "${checks}.nodebt"

# a missing previous tag is an error unless --first-release says this is the first release (a real run; nothing is built or tagged)
note "the previous release"
rm -f "${KINGRES_TEST_LOG}"
release --version "${version}" --commit18 "${c18}" --commit19 "${c19}" --checks-file "${checks}" --key-file "${keyfile}" --work "${run}/work" --out "${run}/o50" --skip-images
if [ "${rc}" -ne 0 ] && has "no earlier release tag" && has "first-release" && no_tags && [ ! -e "${KINGRES_TEST_LOG}" ]; then pass "refused: no previous tag and no --first-release"; else fail "no previous tag: rc ${rc}: $(printf "%s" "${text}" | tail -3 | tr "
" " ")"; fi
# the pg19 package must carry the same release keys as the pg18 one
tg checkout -q kingres-19
tg rm -q -r kingres/packaging/release-keys
tg commit -q -m "kingres-19 without the release keys"
c19_nokeys="$(tg rev-parse HEAD)"
tg checkout -q kingres-18
write_checks "${c18}" "${c19_nokeys}"
release --version "${version}" --commit18 "${c18}" --commit19 "${c19_nokeys}" --checks-file "${checks}" --work "${run}/work" --out "${run}/o51" --dry-run
if [ "${rc}" -ne 0 ] && has "kingres-19 does not have the directory kingres/packaging/release-keys"; then pass "refused: kingres-19 without the release keys"; else fail "kingres-19 without keys: rc ${rc}"; fi
tg checkout -q kingres-19
tg reset -q --hard "${c19}"
tg checkout -q kingres-18
write_checks "${c18}" "${c19}"
note "release with --skip-images --skip-rpm and no docker"
out1="${run}/release-noimg"
KINGRES_REL_DOCKER="${stubs}/no-such-docker" release "${good_args[@]}" --out "${out1}" --skip-images --skip-rpm
check_eq "the run exits 0" 0 "${rc}"
un1="${run}/union1"; sums_union "${out1}" >"${un1}"
check "the skipped images are announced" has "SKIPPED: container images"
check "the pg18 package exists" test -f "${out1}/pg18/kingres_${version}+pg18-1_amd64.deb"
check "the pg19 package exists" test -f "${out1}/pg19/kingres_${version}+pg19-1_amd64.deb"
check "no image file was written" bash -c "! ls '${out1}'/pg*/*image* "
check_eq "the signed checksums have thirteen lines in all (of each major: the package, its four optional packages and the change data capture package; and the upgrade manifest)" 13 "$(wc -l <"${un1}" | tr -d ' ')"
check "the signed checksums name the packages of both majors by their plain names" bash -c 'for m in 18 19; do for n in kingres kingres-plpython kingres-plperl kingres-jit kingres-dev kingres-cdc; do grep -q " ${n}_$2+pg${m}-1_amd64.deb$" "$1" || exit 1; done; done' _ "${un1}" "${version}"
check "the change data capture runner was built once and its package once per major" bash -c "[ \"\$(grep -c '^cdcrunner' '${KINGRES_TEST_LOG}')\" = 1 ] && [ \"\$(grep -c '^cdcdeb ' '${KINGRES_TEST_LOG}')\" = 2 ]"
check "the change data capture packages are not in the upgrade manifest" bash -c "! grep -q -e 'kingres-cdc' -e '-cdc-' '${out1}/kingres-upgrade-${version}.json'"
check "the checksums are accepted by sha256sum -c in a folder that holds the files" bash -c "d='${run}/flat1' && mkdir -p \"\$d\" && cp '${out1}'/pg*/*.deb \"\$d\"/ && cp '${out1}'/kingres-upgrade-*.json \"\$d\"/ && cd \"\$d\" && sha256sum -c '${un1}'"
check "no file named SHA256SUMS is written (it would collide with the sums of the verifier on the release page)" test ! -e "${out1}/SHA256SUMS"
check "the old single kingres-SHA256SUMS and its note are no longer produced" bash -c "test ! -e '${out1}/kingres-SHA256SUMS' && test ! -e '${out1}/kingres-SHA256SUMS.note'"
check_eq "without images and RPMs the parts are the deb part of each major and the manifest, each with its signed note" "kingres-SHA256SUMS-manifest kingres-SHA256SUMS-manifest.note kingres-SHA256SUMS-pg18-deb kingres-SHA256SUMS-pg18-deb.note kingres-SHA256SUMS-pg19-deb kingres-SHA256SUMS-pg19-deb.note" "$(cd "${out1}" && ls kingres-SHA256SUMS* | tr "\n" " " | sed "s/ $//")"
check "every file of the release is in exactly one part" every_file_in_one_part "${out1}"
check "every part is signed with the throwaway key, verified by the real verifier of this tree (at most 32 lines) and lists no name of another part" verify_every_part "${out1}"
check "the output has the upgrade manifest, listed in the signed sums" bash -c "test -s '${out1}/kingres-upgrade-${version}.json' && grep -q ' kingres-upgrade-${version}.json\$' '${un1}'"
check "the manifest reads back against the sums" "${KINGRES_REL_TOOL}" manifest-verify --manifest "${out1}/kingres-upgrade-${version}.json" --sums "${un1}"
check "the manifest has the schema version (the highest migration), the internal version and the files of both majors" bash -c "grep -q '\"sysdb_version\": ${sysdb_expected}' '${out1}/kingres-upgrade-${version}.json' && grep -q '\"internal_version\": \"1\"' '${out1}/kingres-upgrade-${version}.json' && grep -q 'kingres_${version}+pg19-1_amd64.deb' '${out1}/kingres-upgrade-${version}.json' && grep -q '\"libssl3\"' '${out1}/kingres-upgrade-${version}.json'"
check "the manifest says the preload list does not change (no earlier release to compare with: the script warns)" bash -c "grep -q '\"preload_changes\": false' '${out1}/kingres-upgrade-${version}.json'"
check "the verifier accepts the manifest as a file of the release" verify_files "${out1}" "${out1}/kingres-upgrade-${version}.json"
check "the shipped key directory of the commit passes keys-check with the key that signed" "${KINGRES_REL_TOOL}" keys-check --dir "${repo}/kingres/packaging/release-keys" --key-file "${keyfile}"
check "the verifier accepts the note and every file with the public key" verify_files "${out1}" "${out1}/pg18/kingres_${version}+pg18-1_amd64.deb" "${out1}/pg19/kingres_${version}+pg19-1_amd64.deb"
check "the verifier refuses a changed sums file" bash -c "cp '${out1}/kingres-SHA256SUMS-pg18-deb' '${run}/tampered' && sed -i '1s/^./0/' '${run}/tampered' && ! '${KINGRES_REL_VERIFY}' release verify --sums '${run}/tampered' --note '${out1}/kingres-SHA256SUMS-pg18-deb.note' --key '${pubkey}' >/dev/null"
check "the notes carry the local date of the machine" grep -q "^Date $(date +%Y-%m-%d)\." "${out1}/RELEASE-NOTES.md"
check "the notes name the parts, their notes and the public key" bash -c "grep -q 'kingres-SHA256SUMS-pg18-deb.note' '${out1}/RELEASE-NOTES.md' && grep -qF '${pubkey}' '${out1}/RELEASE-NOTES.md'"
check "the manual steps send the parts and their notes with each tag" has "pg18/\* .*kingres-SHA256SUMS-\*"
check "the notes carry the version" grep -q "^# KingresDB ${version}\$" "${out1}/RELEASE-NOTES.md"
check "the notes carry the changelog section" grep -q "first release marker line" "${out1}/RELEASE-NOTES.md"
check "the notes do not carry an older section" bash -c "! grep -q 'An older line' '${out1}/RELEASE-NOTES.md'"
check "the notes do not carry the long older section either" bash -c "! grep -q 'An older filler line' '${out1}/RELEASE-NOTES.md'"
check "the notes say the images were not built" grep -q "Container images: \*\*not built" "${out1}/RELEASE-NOTES.md"
check "the notes say the RPMs were not built" grep -q "RPMs: \*\*not built" "${out1}/RELEASE-NOTES.md"
check "the skipped RPMs are announced" has "SKIPPED: RPMs"
check "no RPM was built" bash -c "! grep -q '^rpm' '${KINGRES_TEST_LOG}'"
check "the notes carry both commits" bash -c "grep -q '${c18}' '${out1}/RELEASE-NOTES.md' && grep -q '${c19}' '${out1}/RELEASE-NOTES.md'"
check "the notes carry both PostgreSQL versions" grep -q "PostgreSQL 18.7 and 19.0" "${out1}/RELEASE-NOTES.md"
check "no placeholder is left in the notes" bash -c "! grep -q '@[A-Z0-9_]*@' '${out1}/RELEASE-NOTES.md'"
check "the notes carry the checks table" grep -q "| 19 | package-deb | pass |" "${out1}/RELEASE-NOTES.md"
# the real template of the release notes (the test repository has its own): it says the checksums are signed and how to check them
tpl="${pkg}/../docs/release-notes-template.md"
check "the release-notes template tells how to check the signed checksums (kingres-verify release verify, the note, VERIFIED, the key from the verifier README)" bash -c 'grep -q "kingres-verify release verify --sums \"\${part}\" --note \"\${part}.note\"" "$1" && grep -q "in several parts" "$1" && grep -q VERIFIED "$1" && grep -q "The release key" "$1" && grep -q "kingres/verifier/README.md" "$1"' _ "${tpl}"
check "the release-notes template no longer says the checksums are unsigned" bash -c '! grep -qi "not signed in this release" "$1"' _ "${tpl}"
# the EXIT trap of a test script: finish_check must not stop the cleanup after it (under set -e a non-zero return would),
# and the exit status of the script must stay non-zero when a check failed or the run ended early
cat >"${run}/standin-cleanup.sh" <<'STANDIN'
set -euo pipefail
. "${LIB}"
cleanup() { finish_check; echo "cleanup ran" >>"${MARKER}"; }
trap cleanup EXIT
check "a check that passes" true
case "${MODE}" in
    failed-check) check "a check that fails" sh -c 'echo why-it-failed; exit 1'; summary ;;
    early-end) false; echo not-reached ;;
esac
STANDIN
for mode in failed-check early-end; do
    rm -f "${run}/standin-marker"
    set +e
    standin_out="$(LIB="${here}/lib.sh" MARKER="${run}/standin-marker" MODE="${mode}" bash "${run}/standin-cleanup.sh" 2>&1)"
    standin_rc=$?
    set -e
    check_eq "a script with a ${mode}: its exit status stays non-zero" 1 "${standin_rc}"
    check_eq "a script with a ${mode}: the cleanup after finish_check ran" "cleanup ran" "$(cat "${run}/standin-marker" 2>/dev/null || true)"
    case "${mode}" in
        failed-check) check "a failed check shows its output under the FAIL line" bash -c 'grep -q "why-it-failed" <<<"$1"' _ "${standin_out}" ;;
        early-end) check "an early end prints the counts and why it ended" bash -c 'grep -q "RUN ENDED EARLY" <<<"$1" && grep -q "1 passed, 0 failed" <<<"$1"' _ "${standin_out}" ;;
    esac
done
check_eq "the tag of pg18 is on kingres-18" "${c18}" "$(tg rev-parse 'kingres-0.1.0-pg18^{commit}')"
check_eq "the tag of pg19 is on kingres-19" "${c19}" "$(tg rev-parse 'kingres-0.1.0-pg19^{commit}')"
check "the tags are annotated" bash -c "[ \"\$(git -c safe.directory='*' -C '${repo}' cat-file -t kingres-0.1.0-pg18)\" = tag ]"
check "the build was made from the commit of each branch" bash -c "grep -q 'build ${c18} ' '${KINGRES_TEST_LOG}' && grep -q 'build ${c19} ' '${KINGRES_TEST_LOG}'"
check "no image was built" bash -c "! grep -q '^image' '${KINGRES_TEST_LOG}'"
check "the manual steps are printed" has "gh release create kingres-0.1.0-pg19"
check "the Docker Hub step is printed, with the version and no push by the script" has "docker push kingres/kingres:0.1.0-pg18 && docker push kingres/kingres:0.1.0-pg19"
check "the operator image step is printed, with the three tags and no push by the script" has "docker push kingres/operator:0.1.0-amd64 && docker push kingres/operator:0.1.0-arm64"
check "the operator image step names the tag it is built from" has "git worktree add <scratch>/operator-src kingres-0.1.0-pg18"
check "the GitHub Packages step copies the images by manifest" has "docker buildx imagetools create -t ghcr.io/kingresdb/kingres:0.1.0-pg18 kingres/kingres:0.1.0-pg18"
check "the GitHub Packages step moves latest-pg19 by manifest" has "docker buildx imagetools create -t ghcr.io/kingresdb/kingres:latest-pg19 kingres/kingres:0.1.0-pg19"
check "the GitHub Packages step copies the operator image" has "docker buildx imagetools create -t ghcr.io/kingresdb/operator:0.1.0 kingres/operator:0.1.0"
check "the GitHub Packages step pushes the charts as OCI" has "helm push kingres-cluster-0.1.0.tgz oci://ghcr.io/kingresdb/charts"
check "the GitHub Packages step logs out" has "docker logout ghcr.io"
check "the operator image step makes the multi-architecture tag" has "docker buildx imagetools create -t kingres/operator:0.1.0 kingres/operator:0.1.0-amd64 kingres/operator:0.1.0-arm64"
check "the runner image step builds and pushes kingres/cdc-runner" has "docker push kingres/cdc-runner:0.1.0"
check "the runner image step builds from a checkout of the tag with its revision" has "build-cdc-runner-image.sh --deb"
check "the runner image step says where the revision label comes from" has "the revision label is the HEAD of this checkout"
check "the GitHub Packages step copies the runner image" has "docker buildx imagetools create -t ghcr.io/kingresdb/cdc-runner:0.1.0 kingres/cdc-runner:0.1.0"
check "nothing was pushed" remote_empty

note "a second run into the same directory, and with the tags present"
release "${good_args[@]}" --out "${run}/release-again" --skip-images --dry-run
check "the tags of the first run stop a second release" bash -c "[ ${rc} -ne 0 ]"
check "the message names the tag" has "kingres-0.1.0-pg18 exists already"

# ---- a release with images --------------------------------------------------------
note "release with images (stand-in docker)"
tg tag -d kingres-0.1.0-pg18 kingres-0.1.0-pg19 >/dev/null 2>&1 || true
rm -f "${KINGRES_TEST_LOG}"
out2="${run}/release-img"
release "${good_args[@]}" --out "${out2}" --revision 2 --date "${today}"
check_eq "the run exits 0" 0 "${rc}"
un2="${run}/union2"; sums_union "${out2}" >"${un2}"
check "the image of each major is built first, its extension tree taken out of it, and the package built from that tree" bash -c "
  for m in 18 19; do
    i=\$(grep -n \"^image .* kingres:${version}-pg\$m\" '${KINGRES_TEST_LOG}' | head -1 | cut -d: -f1)
    e=\$(grep -n \"^extract kingres:${version}-pg\$m \" '${KINGRES_TEST_LOG}' | head -1 | cut -d: -f1)
    b=\$(grep -n \"^build .*pg\$m prebuilt .*pg\$m-ext\" '${KINGRES_TEST_LOG}' | head -1 | cut -d: -f1)
    [ -n \"\$i\" ] && [ -n \"\$e\" ] && [ -n \"\$b\" ] && [ \"\$i\" -lt \"\$e\" ] && [ \"\$e\" -lt \"\$b\" ] || exit 1
  done"
check "the pg18 image file exists and is not empty" test -s "${out2}/pg18/kingres-${version}-pg18-image.tar.gz"
check "the pg19 image file exists and is not empty" test -s "${out2}/pg19/kingres-${version}-pg19-image.tar.gz"
check "the revision 2 package exists" test -f "${out2}/pg18/kingres_${version}+pg18-2_amd64.deb"
check "the revision 2 RPM of each major and target exists, next to the package" bash -c 'for d in el9 el10 fc45; do test -f "$1/pg18/kingres-pg18-$2-2.$d.x86_64.rpm" && test -f "$1/pg19/kingres-pg19-$2-2.$d.x86_64.rpm" || exit 1; done' _ "${out2}" "${version}"
check "the RPM builder was called for every target with the commit of each branch, a work directory of its own and the revision" bash -c 'for d in el9 el10 fc45; do grep -q "rpm 18 2 $3 $4/work/pg18-rpm-$d $d" "$1" && grep -q "rpm 19 2 $5 $4/work/pg19-rpm-$d $d" "$1" || exit 1; done' _ "${KINGRES_TEST_LOG}" "" "${c18}" "${run}" "${c19}"
check "what the RPM builder writes besides the package does not reach the release" bash -c "! ls '${out2}'/pg*/ | grep -q 'rpmlint.txt\|dependencies.txt\|^SHA256SUMS' && test ! -e '${out2}/pg18/SHA256SUMS'"
check_eq "the signed checksums have 79 lines in all (of each major: the package and four optional packages on Ubuntu, two Debian targets and three RPM targets, the change data capture package for each of them, three images; and the upgrade manifest)" 79 "$(wc -l <"${un2}" | tr -d ' ')"
check_eq "the parts and the lines of each: per major 18 Debian files (Ubuntu and two Debian targets, six each), 18 RPMs (three targets, six each), three images; one for the manifest" "manifest:1 pg18-deb:18 pg18-image:3 pg18-rpm:18 pg19-deb:18 pg19-image:3 pg19-rpm:18" "$(part_counts "${out2}")"
check "every file of the release is in exactly one part (the 79 files, no part lists one twice)" every_file_in_one_part "${out2}"
check "every part has a signed note that the real verifier of this tree accepts, at most 32 lines each (signednote.MaxTextLines is not raised)" verify_every_part "${out2}"
check "the loop of the verifier README verifies the seven parts (six of the packages and images, and the manifest) with the real verifier, every file of the folder checked against its part" readme_loop "${out2}"
check "the old single kingres-SHA256SUMS and its note are not produced" bash -c "test ! -e '${out2}/kingres-SHA256SUMS' && test ! -e '${out2}/kingres-SHA256SUMS.note'"
check "the legacy sums of pg18 (the manifest and the main packages the manifest names, at most 32 lines) verify with the real verifier" legacy_ok "${out2}" 18
check "the legacy sums of pg19 verify with the real verifier" legacy_ok "${out2}" 19
check_eq "the legacy sums have 5 lines each (the manifest, the Ubuntu package and one RPM of each of the three targets; the Debian target packages are not in the manifest)" "5 5" "$(wc -l <"${out2}/legacy/pg18/kingres-SHA256SUMS" | tr -d " ") $(wc -l <"${out2}/legacy/pg19/kingres-SHA256SUMS" | tr -d " ")"
check "the manifest names the main package of each platform and no optional package (0.5.0)" bash -c "! grep -q -e plpython -e plperl -e '-jit' -e '-dev' -e devel -e cdc '${out2}/'kingres-upgrade-*.json"
check "the manual steps send each page its own legacy sums" bash -c "printf '%s\\n' \"\$1\" | grep -q 'pg18/\\* .*legacy/pg18/\\*' && printf '%s\\n' \"\$1\" | grep -q 'pg19/\\* .*legacy/pg19/\\*'" _ "${text}"
check "the sums name the RPMs of every target by their plain names" bash -c 'for d in el9 el10 fc45; do grep -q " kingres-pg18-$2-2.$d.x86_64.rpm$" "$1" && grep -q " kingres-pg19-$2-2.$d.x86_64.rpm$" "$1" || exit 1; done' _ "${un2}" "${version}"
for d in el9 el10 fc45; do check "the verifier accepts the ${d} RPM with the public key" verify_files "${out2}" "${out2}/pg18/kingres-pg18-${version}-2.${d}.x86_64.rpm"; done
check "the notes list the RPMs of every target, with what each is for" bash -c 'grep -q "kingres-pg19-$2-2.el9.x86_64.rpm. (RHEL 9 family" "$1" && grep -q "kingres-pg19-$2-2.el10.x86_64.rpm. (RHEL 10 family" "$1" && grep -q "kingres-pg19-$2-2.fc45.x86_64.rpm. (Fedora 45" "$1"' _ "${out2}/RELEASE-NOTES.md" "${version}"
check "the Debian package of each target and major exists, next to the others, with the suffix of the target" bash -c 'for d in deb12 deb13; do test -f "$1/pg18/kingres_$2+pg18-2+${d}_amd64.deb" && test -f "$1/pg19/kingres_$2+pg19-2+${d}_amd64.deb" || exit 1; done' _ "${out2}" "${version}"
check "the Debian builder was called for every target with the commit of each branch, a work directory of its own and the revision" bash -c 'for d in deb12 deb13; do grep -q "debt 18 2 $3 $4/work/pg18-deb-$d $d" "$1" && grep -q "debt 19 2 $5 $4/work/pg19-deb-$d $d" "$1" || exit 1; done' _ "${KINGRES_TEST_LOG}" "" "${c18}" "${run}" "${c19}"
check "what the Debian builder writes besides the package does not reach the release" bash -c "! ls '${out2}'/pg*/ | grep -q 'dependencies.txt\|BUILD-INFO\|^SHA256SUMS'"
check "the sums name the Debian packages of every target by their plain names" bash -c 'for d in deb12 deb13; do grep -q " kingres_$2+pg18-2+${d}_amd64.deb$" "$1" && grep -q " kingres_$2+pg19-2+${d}_amd64.deb$" "$1" || exit 1; done' _ "${un2}" "${version}"
for d in deb12 deb13; do check "the verifier accepts the ${d} Debian package with the public key" verify_files "${out2}" "${out2}/pg18/kingres_${version}+pg18-2+${d}_amd64.deb"; done
check "the notes list the Debian packages of every target with the apt command" bash -c 'grep -q "kingres_$2+pg19-2+deb12_amd64.deb. (Debian 12; .apt install ./kingres_$2+pg19-2+deb12_amd64.deb" "$1" && grep -q "kingres_$2+pg18-2+deb13_amd64.deb. (Debian 13; .apt install" "$1"' _ "${out2}/RELEASE-NOTES.md" "${version}"
check "the Debian packages are not in the upgrade manifest (ADR 0076)" bash -c "! grep -q 'deb12\|deb13' '${out2}'/kingres-upgrade-*.json"
check "the checksums are accepted by sha256sum -c in a folder that holds the files" bash -c "d='${run}/flat2' && mkdir -p \"\$d\" && cp '${out2}'/pg*/* \"\$d\"/ && cp '${out2}'/kingres-upgrade-*.json \"\$d\"/ && cd \"\$d\" && sha256sum -c '${un2}'"
check "the verifier accepts an image file with the public key" verify_files "${out2}" "${out2}/pg19/kingres-${version}-pg19-image.tar.gz"
check "the date given with --date is in the notes" grep -q "^Date ${today}." "${out2}/RELEASE-NOTES.md"
check "the image of pg18 carries the major in its tag" grep -q "image ${c18} kingres:${version}-pg18" "${KINGRES_TEST_LOG}"
check "the image of pg19 carries the major in its tag" grep -q "image ${c19} kingres:${version}-pg19" "${KINGRES_TEST_LOG}"
check "the saved image is the image of that tag" bash -c "gzip -dc '${out2}/pg19/kingres-${version}-pg19-image.tar.gz' | grep -q 'kingres:${version}-pg19'"
check "the notes list the image files" grep -q "docker load" "${out2}/RELEASE-NOTES.md"
check "the notes do not say the images were not built" bash -c "! grep -q 'not built' '${out2}/RELEASE-NOTES.md'"
check "the change data capture package of each major exists on Ubuntu, for each Debian target (the suffix of the target) and as an RPM of each RPM target" bash -c 'for m in 18 19; do test -f "$1/pg$m/kingres-cdc_$2+pg$m-2_amd64.deb" || exit 1; for d in deb12 deb13; do test -f "$1/pg$m/kingres-cdc_$2+pg$m-2+${d}_amd64.deb" || exit 1; done; for d in el9 el10 fc45; do test -f "$1/pg$m/kingres-pg$m-cdc-$2-2.$d.x86_64.rpm" || exit 1; done; done' _ "${out2}" "${version}"
check "the Debian target packages were made with the revision and the suffix of the target (the exact dependency on the main package)" bash -c 'for d in deb12 deb13; do grep -q "^cdcdeb 18 2+$d\$" "$1" && grep -q "^cdcdeb 19 2+$d\$" "$1" || exit 1; done' _ "${KINGRES_TEST_LOG}"
check "the runner was built once for the whole release" bash -c "[ \"\$(grep -c '^cdcrunner' '${KINGRES_TEST_LOG}')\" = 1 ]"
check "the -cdc image of each major is built on the plain image from the cdc package of that major" bash -c "grep -q '^cdcimage kingres:${version}-pg18-cdc kingres:${version}-pg18 kingres-cdc_${version}+pg18-2_amd64.deb\$' '${KINGRES_TEST_LOG}' && grep -q '^cdcimage kingres:${version}-pg19-cdc kingres:${version}-pg19 kingres-cdc_${version}+pg19-2_amd64.deb\$' '${KINGRES_TEST_LOG}'"
check "the -cdc image files exist and are in the signed sums" bash -c 'for m in 18 19; do test -s "$1/pg$m/kingres-$2-pg$m-image-cdc.tar.gz" && grep -q " kingres-$2-pg$m-image-cdc.tar.gz\$" "$3" || exit 1; done' _ "${out2}" "${version}" "${un2}"
check "the verifier accepts the change data capture files with the public key" verify_files "${out2}" "${out2}/pg18/kingres-cdc_${version}+pg18-2_amd64.deb" "${out2}/pg19/kingres-pg19-cdc-${version}-2.el9.x86_64.rpm" "${out2}/pg18/kingres-${version}-pg18-image-cdc.tar.gz"
check "the change data capture packages are not in the upgrade manifest" bash -c "! grep -q -e 'kingres-cdc' -e '-cdc-' '${out2}'/kingres-upgrade-*.json"
check "the notes list the change data capture packages and images" bash -c 'grep -q "kingres-cdc_$2+pg18-2_amd64.deb" "$1" && grep -q "kingres-pg19-cdc-$2-2.el10.x86_64.rpm" "$1" && grep -q "image-cdc.tar.gz" "$1"' _ "${out2}/RELEASE-NOTES.md" "${version}"
check "the manual steps push the -cdc images" has "docker push kingres/kingres:${version}-pg18-cdc"
check "the manual steps copy the -cdc images to GitHub Packages" has "for t in pg18-full pg19-full pg18-cdc pg19-cdc"
check "nothing was pushed" remote_empty

note "release with the RPMs and without images (no docker needed for the images)"
tg tag -d kingres-0.1.0-pg18 kingres-0.1.0-pg19 >/dev/null 2>&1 || true
rm -f "${KINGRES_TEST_LOG}"
out3="${run}/release-rpm"
release "${good_args[@]}" --out "${out3}" --skip-images
check_eq "the run exits 0" 0 "${rc}"
un3="${run}/union3"; sums_union "${out3}" >"${un3}"
check "the RPMs of every target, the package and no image exist" bash -c 'for d in el9 el10 fc45; do test -f "$1/pg18/kingres-pg18-$2-1.$d.x86_64.rpm" || exit 1; done; test -f "$1/pg19/kingres_$2+pg19-1_amd64.deb" && ! ls "$1"/pg*/*image* 2>/dev/null' _ "${out3}" "${version}"
check_eq "kingres-SHA256SUMS has 73 lines (the same without the three images of each major)" 73 "$(wc -l <"${un3}" | tr -d ' ')"
check_eq "the parts without images: no image part is written" "manifest:1 pg18-deb:18 pg18-rpm:18 pg19-deb:18 pg19-rpm:18" "$(part_counts "${out3}")"
check "every file is in exactly one part" every_file_in_one_part "${out3}"
check "every part verifies with the real verifier, at most 32 lines" verify_every_part "${out3}"
check "the checksums are accepted by sha256sum -c in a folder that holds the files" bash -c "d='${run}/flat3' && mkdir -p \"\$d\" && cp '${out3}'/pg*/* \"\$d\"/ && cp '${out3}'/kingres-upgrade-*.json \"\$d\"/ && cd \"\$d\" && sha256sum -c '${un3}'"
check "the notes say the images were not built, and not that the RPMs were not" bash -c "grep -q 'Container images: \*\*not built' '${out3}/RELEASE-NOTES.md' && ! grep -q 'RPMs: \*\*not built' '${out3}/RELEASE-NOTES.md'"
tg tag -d kingres-0.1.0-pg18 kingres-0.1.0-pg19 >/dev/null 2>&1 || true

# ---- the identity of blanks, the date warning, a file that is too large, a late failure -------
note "blank identity, date warning, size limit, no half set"
tg tag -d kingres-0.1.0-pg18 kingres-0.1.0-pg19 >/dev/null 2>&1 || true
GIT_COMMITTER_NAME=" " GIT_COMMITTER_EMAIL="x@example.invalid" release "${good_args[@]}" --out "${run}/o30" --dry-run
if [ "${rc}" -ne 0 ] && has "no git committer identity"; then pass "refused: a GIT_COMMITTER_NAME of blanks (git would refuse it too)"; else fail "blank name env: rc ${rc}"; fi
tg config user.name " "
GIT_COMMITTER_NAME=" " GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null GIT_CONFIG_NOSYSTEM=1 release "${good_args[@]}" --out "${run}/o31" --dry-run
if [ "${rc}" -ne 0 ] && has "no git committer identity"; then pass "refused: a name of blanks only"; else fail "blank name: rc ${rc}"; fi
tg config user.name "Release Test"
tg config user.email "no-at-sign"
GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null GIT_CONFIG_NOSYSTEM=1 release "${good_args[@]}" --out "${run}/o32" --dry-run
if [ "${rc}" -ne 0 ] && has "no git committer identity"; then pass "refused: an e-mail without an @"; else fail "e-mail without at: rc ${rc}"; fi
tg config user.email "release-test@example.invalid"
release "${good_args[@]}" --out "${run}/o33" --dry-run --date 2020-01-01 # the date guard refuses it (the heading has another date); the warning comes first
if has "WARNING: the release date 2020-01-01 is not today"; then pass "a date that is not today is warned about"; else fail "date warning: rc ${rc}"; fi
release "${good_args[@]}" --out "${run}/o34" --dry-run
if ! has "WARNING: the release date"; then pass "no warning for the local date"; else fail "warning for today"; fi
tg tag -d kingres-0.1.0-pg18 kingres-0.1.0-pg19 >/dev/null 2>&1 || true
rm -f "${KINGRES_TEST_LOG}"
KINGRES_TEST_BIGDEB=1 release "${good_args[@]}" --out "${run}/o35" --skip-images
if [ "${rc}" -ne 0 ] && has "refuses a file above 1073741824 bytes" && no_tags; then pass "refused: a package above the limit of release verify, found right after its build"; else fail "big package: rc ${rc}"; fi
check "no sums were written for the refused package" test -z "$(ls "${run}"/o35/kingres-SHA256SUMS* 2>/dev/null)"
tg tag -d kingres-0.1.0-pg18 kingres-0.1.0-pg19 >/dev/null 2>&1 || true
rm -f "${KINGRES_TEST_LOG}"
KINGRES_TEST_BIGRPM=1 release "${good_args[@]}" --out "${run}/o35r" --skip-images
if [ "${rc}" -ne 0 ] && has "kingres-pg18-${version}-1.el9.x86_64.rpm has 1073741825 bytes" && no_tags; then pass "refused: an RPM above the limit of release verify, found right after its build"; else fail "big rpm: rc ${rc}"; fi
check "no sums were written for the refused RPM" test -z "$(ls "${run}"/o35r/kingres-SHA256SUMS* 2>/dev/null)"
tg tag -d kingres-0.1.0-pg18 kingres-0.1.0-pg19 >/dev/null 2>&1 || true
printf '#!/bin/sh\nexit 1\n' >"${stubs}/verify-fail"
chmod +x "${stubs}/verify-fail"
KINGRES_REL_VERIFY="${stubs}/verify-fail" release "${good_args[@]}" --out "${run}/o36" --skip-images
if [ "${rc}" -ne 0 ] && has "does not verify" && no_tags; then pass "refused: a note that does not verify, nothing tagged"; else fail "verify failure: rc ${rc}"; fi
check "no sums and no note are left in the output after the failed verify" bash -c "test -z \"\$(ls '${run}/o36'/kingres-SHA256SUMS* 2>/dev/null)\""
# a key that signs the release must be in the key directory that the packages ship (a server that installs the release would not trust what signed it)
other_key="${run}/other-release.key"
"${KINGRES_REL_TOOL}" keygen --out "${other_key}" >/dev/null
release "${good_args[@]}" --key-file "${other_key}" --out "${run}/o37" --skip-images
if [ "${rc}" -ne 0 ] && has "that signs this release is not in" && has "does not pass keys-check" && no_tags; then pass "refused: a signing key that no package ships, nothing tagged"; else fail "signing key not shipped: rc ${rc}"; fi
check "nothing is left in the output after the refused key" bash -c "test -z \"\$(ls '${run}/o37' 2>/dev/null)\""
# a part of more than 32 lines is refused (the limit of a signed note is not raised): with the limit LOWERED to 10 the Debian part of 18 files does not fit, and the plan is refused before anything is built or tagged
tg tag -d kingres-0.1.0-pg18 kingres-0.1.0-pg19 >/dev/null 2>&1 || true
rm -f "${KINGRES_TEST_LOG}"
KINGRES_REL_MAX_PART_LINES=10 release "${good_args[@]}" --out "${run}/o38" --skip-images
if [ "${rc}" -ne 0 ] && has "18 files in each kingres-SHA256SUMS-pgNN-deb part" && has "at most 10 lines of text" && no_tags; then pass "refused: a part that does not fit in a signed note, before any build, nothing tagged"; else fail "part over the limit: rc ${rc}"; fi
check "nothing was built and nothing is in the output for the refused plan" bash -c "! grep -q '^deb\|^rpm\|^build' '${KINGRES_TEST_LOG}' && test -z \"\$(ls '${run}/o38' 2>/dev/null)\""
KINGRES_REL_MAX_PART_LINES=33 release "${good_args[@]}" --out "${run}/o39" --skip-images
if [ "${rc}" -ne 0 ] && has "KINGRES_REL_MAX_PART_LINES must be a number from 1 to 32" && no_tags; then pass "refused: the limit of a part cannot be raised above the 32 lines of a signed note"; else fail "limit raised: rc ${rc}"; fi
# the real default (32) holds the plan of the fixture: the Debian part has 18 files
KINGRES_REL_MAX_PART_LINES=18 release "${good_args[@]}" --out "${run}/o40" --dry-run
check_eq "a limit of exactly the largest part (18) is accepted" 0 "${rc}"



# ---- an image whose extensions are unpinned is not a release -------------------------
note "an image labelled unpinned is refused"
tg tag -d kingres-0.1.0-pg18 kingres-0.1.0-pg19 >/dev/null 2>&1 || true
rm -f "${KINGRES_TEST_LOG}"
KINGRES_TEST_UNPINNED_LABEL=true release "${good_args[@]}" --out "${run}/o-unpinned" --revision 3 --date "${today}"
if [ "${rc}" -ne 0 ] && has "org.kingres.extensions.unpinned=true"; then pass "refused: the image says its extensions are unpinned"; else fail "unpinned image accepted: rc ${rc}"; fi
check "nothing was extracted from it, no package was built from it" bash -c "! grep -q '^extract\|^deb' '${KINGRES_TEST_LOG}'"
check "no tag was made" bash -c "test -z \"\$(git -C '${repo}' tag -l 'kingres-0.1.0-pg*')\""
for suffix in -full -cdc; do
    tg tag -d kingres-0.1.0-pg18 kingres-0.1.0-pg19 >/dev/null 2>&1 || true
    rm -f "${KINGRES_TEST_LOG}"
    KINGRES_TEST_UNPINNED_LABEL=true KINGRES_TEST_UNPINNED_ONLY="${suffix}" release "${good_args[@]}" --out "${run}/o-unpinned${suffix}" --revision 3 --date "${today}"
    if [ "${rc}" -ne 0 ] && has "pg18${suffix} says its extensions are unpinned"; then pass "refused: the ${suffix} image says its extensions are unpinned"; else fail "unpinned ${suffix} image accepted: rc ${rc}"; fi
    check "no tag was made for the ${suffix} image" bash -c "test -z \"\$(git -C '${repo}' tag -l 'kingres-0.1.0-pg*')\""
done
# without the change data capture packages the check of them is not required, and nothing of them is built
tg tag -d kingres-0.1.0-pg18 kingres-0.1.0-pg19 >/dev/null 2>&1 || true
grep -v ' package-cdc ' "${checks}" >"${checks}.nocdc"
release "${good_args[@]}" --checks-file "${checks}.nocdc" --out "${run}/o-skipc-dry" --dry-run
if [ "${rc}" -ne 0 ] && has "check package-cdc on PostgreSQL 18: missing" && has "check package-cdc on PostgreSQL 19: missing"; then pass "refused: the package-cdc check is not recorded"; else fail "package-cdc missing: rc ${rc}"; fi
rm -f "${KINGRES_TEST_LOG}"
release "${good_args[@]}" --checks-file "${checks}.nocdc" --out "${run}/o-skipc" --revision 4 --skip-images --skip-cdc --date "${today}"
check_eq "a run with --skip-cdc exits 0 without the package-cdc check" 0 "${rc}"
check "with --skip-cdc no change data capture build was called" bash -c "! grep -q '^cdc' '${KINGRES_TEST_LOG}'"
check "with --skip-cdc no change data capture file is in the release" bash -c "! ls '${run}/o-skipc'/pg*/ | grep -q cdc"
check "with --skip-cdc no change data capture file is in the signed sums" bash -c "! grep -q -e '-cdc' -e 'cdc_' '${run}/o-skipc/'kingres-SHA256SUMS-*"
check "the notes say the change data capture packages were not built" grep -q "Change data capture packages and images.*not built" "${run}/o-skipc/RELEASE-NOTES.md"
tg tag -d kingres-0.1.0-pg18 kingres-0.1.0-pg19 >/dev/null 2>&1 || true
# without images the package build stages nothing from an image
rm -f "${KINGRES_TEST_LOG}"
KINGRES_REL_DOCKER="${stubs}/no-such-docker" release "${good_args[@]}" --out "${run}/o-noimg" --revision 3 --skip-images --skip-rpm --date "${today}"
check_eq "the run without images exits 0" 0 "${rc}"
check "without images the build gets no extension tree" bash -c "grep -q '^build ' '${KINGRES_TEST_LOG}' && ! grep -q 'prebuilt\|^extract' '${KINGRES_TEST_LOG}'"

# ---- the source archives of the extensions are fetched before the first build ----------------------------------
note "the source archives of the bundled extensions"
tg tag -d "kingres-${version}-pg18" "kingres-${version}-pg19" >/dev/null 2>&1 || true
rm -f "${KINGRES_TEST_LOG}"
KINGRES_REL_DOCKER="${stubs}/no-such-docker" release "${good_args[@]}" --out "${run}/o-fetch" --revision 5 --skip-images --skip-rpm --date "${today}"
check_eq "the run that fetches the sources exits 0" 0 "${rc}"
check "the first thing in the log is a fetch, for PostgreSQL 18 and then 19, before any build" bash -c "[ \"\$(grep -c '^fetch' '${KINGRES_TEST_LOG}')\" = 2 ] && [ \"\$(head -1 '${KINGRES_TEST_LOG}' | cut -c1-5)\" = fetch ] && [ \"\$(grep -n '^fetch' '${KINGRES_TEST_LOG}' | tail -1 | cut -d: -f1)\" -lt \"\$(grep -n '^build ' '${KINGRES_TEST_LOG}' | head -1 | cut -d: -f1)\" ]"
check "each fetch names the extension folder of the commit and the major" bash -c "grep -q -- '--major 18' '${KINGRES_TEST_LOG}' && grep -q -- '--major 19' '${KINGRES_TEST_LOG}' && grep -q -- '--ext-root .*/kingres/extensions' '${KINGRES_TEST_LOG}'"
rm -f "${KINGRES_TEST_LOG}"
tg tag -d "kingres-${version}-pg18" "kingres-${version}-pg19" >/dev/null 2>&1 || true
KINGRES_TEST_FETCH_FAIL=1 KINGRES_REL_DOCKER="${stubs}/no-such-docker" release "${good_args[@]}" --out "${run}/o-fetch2" --revision 6 --skip-images --skip-rpm --date "${today}"
if [ "${rc}" -ne 0 ] && has "could not be fetched" && has "offline"; then pass "refused: an archive cannot be fetched (the message of the fetch is shown)"; else fail "fetch failure: rc ${rc}"; fi
check "nothing was built after the failed fetch" bash -c "! grep -q '^build \|^deb\|^image' '${KINGRES_TEST_LOG}'"
check "no tag was made after the failed fetch" no_tags
rm -f "${KINGRES_TEST_LOG}"; touch "${KINGRES_TEST_LOG}"
KINGRES_TEST_FETCH_FAIL=1 release "${good_args[@]}" --out "${run}/o-fetch3" --dry-run
check_eq "a dry run is not stopped by a failing fetch" 0 "${rc}"
check "a dry run fetches nothing" bash -c "! grep -q '^fetch' '${KINGRES_TEST_LOG}'"
tg tag -d "kingres-${version}-pg18" "kingres-${version}-pg19" >/dev/null 2>&1 || true

# the switches of the discovery builds are refused by a release (a dry run runs every gate)
note "environment switches that a release refuses"
KINGRES_RPM_UNPINNED_BUILDER=1 release "${good_args[@]}" --out "${run}/o-env1" --dry-run
if [ "${rc}" -ne 0 ] && has "KINGRES_RPM_UNPINNED_BUILDER is set in the environment"; then pass "refused: the RPM builder may not be unpinned"; else fail "unpinned RPM builder accepted: rc ${rc}"; fi
KINGRES_RPM_UNPINNED_BUILDER=0 release "${good_args[@]}" --out "${run}/o-env1b" --dry-run
if [ "${rc}" -ne 0 ] && has "KINGRES_RPM_UNPINNED_BUILDER is set in the environment"; then pass "refused: the variable is refused with any value"; else fail "KINGRES_RPM_UNPINNED_BUILDER=0 accepted: rc ${rc}"; fi
KINGRES_EXT_FETCH=0 release "${good_args[@]}" --out "${run}/o-env2" --dry-run
if [ "${rc}" -ne 0 ] && has "KINGRES_EXT_FETCH=0 is set in the environment"; then pass "refused: the docker build may not download the extension sources"; else fail "KINGRES_EXT_FETCH=0 accepted: rc ${rc}"; fi
KINGRES_EXT_FETCH=1 release "${good_args[@]}" --out "${run}/o-env3" --dry-run
check_eq "KINGRES_EXT_FETCH=1 is the default and is not refused" 0 "${rc}"
release "${good_args[@]}" --out "${run}/o-env4" --dry-run
check "the gates that pass say so" has "PASS  KINGRES_RPM_UNPINNED_BUILDER is not set"

# ---- the platform rule of build.sh for the bundled extensions (skip-platform.sh) -----------------------------
note "which platforms build the third-party extensions"
skip="${pkg}/extensions/skip-platform.sh"
reg="${run}/skip-registry.yaml"
printf '    files:\n      - {major: 18, path: "$extdir/x/x.so", sha256: "%064d"}\n      - {major: 18, path: "$extdir/x/x.so", sha256: "%064d", platform: "el9"}\n' 0 1 >"${reg}"
check "the default platform builds them" bash -c "! '${skip}' ubuntu2404-amd64 '${reg}'"
check "a platform that has a set builds them" bash -c "! '${skip}' el9 '${reg}'"
check "a platform without a set builds none" "${skip}" el10 "${reg}"
check "a discovery build (KINGRES_EXT_ALLOW_UNPINNED=1) of a platform without a set builds them" bash -c "! KINGRES_EXT_ALLOW_UNPINNED=1 '${skip}' el10 '${reg}'"
check "the bypass does not matter for a platform that has a set" bash -c "! KINGRES_EXT_ALLOW_UNPINNED=1 '${skip}' el9 '${reg}'"
note "one rule for the digest sets of the registry (platform-sets.sh), quoted or not, and each entry needs a set"
ps="${pkg}/extensions/platform-sets.sh"
reg2="${run}/sets-registry.yaml"
cat >"${reg2}" <<'REG'
entries:
  - name: vector
    files:
      - {major: 18, path: "$extdir/pgvector/vector.so", sha256: "aa"}
      - {major: 18, path: "$extdir/pgvector/vector.so", sha256: "bb", platform: "el9"}
      - {major: 19, path: "$extdir/pgvector/vector.so", sha256: "cc", platform: el9}
      - {major: 18, path: "$extdir/pgvector/vector.so", sha256: "dd", platform: "el10"}
  - name: pg_cron
    files:
      - {major: 18, path: "$extdir/pg_cron/pg_cron.so", sha256: "ee", platform: el9}
      - {major: 19, path: "$extdir/pg_cron/pg_cron.so", sha256: "ff", platform: "el9"}
REG
check "a platform spelled with quotes is a set" "${ps}" has "${reg2}" el10
check "a platform spelled without quotes is a set" "${ps}" has "${reg2}" el9
check "a platform that is in no line is none" bash -c "! '${ps}' has '${reg2}' fc45"
check "the unquoted spelling is a set for skip-platform.sh as well (builds the extensions)" bash -c "! '${pkg}/extensions/skip-platform.sh' el9 '${reg2}'"
miss="$("${ps}" missing "${reg2}" el9 18 || true)"
check_eq "el9 PostgreSQL 18 lacks nothing" "" "${miss}"
miss="$("${ps}" missing "${reg2}" el10 18 || true)"
check_eq "el10 has a set of vector only: pg_cron is named as missing" "pg_cron" "${miss}"
miss="$("${ps}" missing "${reg2}" el9 19 || true)"
check_eq "el9 PostgreSQL 19 has both" "" "${miss}"

note "the registry digests of the release images (registry-digests.sh, run after the push; its own test)"
check "registry-digests.sh passes its test (digests of both registries, one signed list, the refusals)" bash "${here}/test-registry-digests.sh" --work "${run}"

summary
