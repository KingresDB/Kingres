#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/release/release.sh
#
# The product release script (docs/dev/releases.md, "What a release is"): from the
# two product branches it makes, per PostgreSQL major, the Debian package (Ubuntu 24.04), one Debian package per target of deb/targets.txt (Debian 12 and 13, ADR 0076), one RPM per target of
# rpm/targets.txt (RHEL 9 and 10 families, Fedora) and the container image, the checksums and the release notes, and it prepares
# the two tags
#
#   kingres-<version>-pg18   on the expected commit of kingres-18
#   kingres-<version>-pg19   on the expected commit of kingres-19
#
# It NEVER pushes anything. Pushing the branches and the tags and creating the GitHub
# release are manual steps; the script prints them at the end. No GitHub Actions are
# involved (the project forbids them).
#
# Usage:
#   release.sh --version V --commit18 SHA --commit19 SHA --out DIR
#              --key-file FILE [--date YYYY-MM-DD]
#              [--checks-file FILE] [--work DIR] [--revision N]
#              [--skip-images] [--skip-rpm] [--skip-cdc] [--sign-tags] [--first-release] [--dry-run]
#
#   --version V        the release version. It must equal kingres_version in meson.build
#                      on both branches; it is never guessed (source-info.sh reads it)
#   --commit18 SHA     the commit kingres-18 must be at (full id, or 12 or more digits)
#   --commit19 SHA     the commit kingres-19 must be at (the sync commit made from it)
#   --out DIR          where the artifacts, the signed checksums in parts (kingres-SHA256SUMS-<part>, each
#                      with its signed note) and RELEASE-NOTES.md are written;
#                      must not exist or must be empty (a release is never written over
#                      another)
#   --key-file FILE    the release key (the file kingres-release-tool keygen made; the key of
#                      kingres/verifier). The checksums of the packages and images are
#                      signed with it, in the signed note format the verifier reads
#                      (kingres-verify release verify). A real run is refused without it,
#                      before anything is built; a dry run needs none (it builds and signs
#                      nothing). The key is read by the signing step only and never copied
#   --date DATE        the date written in the release notes, YYYY-MM-DD (default: today by
#                      the clock of this machine, in its time zone, not UTC). It is printed
#                      at the start and again with the notes
#   --checks-file FILE the record of the final checks (format below). Without it every
#                      run is refused; a dry run reports the missing record as a failed gate
#   --work DIR         work area of the builds (default: $HOME/kingres-release-work);
#                      holds pg18/ and pg19/, each the work area of build/build.sh
#   --revision N       Debian revision (default 1)
# The extension files: with images, each image is built FIRST and the Debian package is staged from the extension tree taken out of it (build.sh --prebuilt-extensions), so that
# the package and the image carry the same bytes; an image labelled org.kingres.extensions.unpinned, or marked in its BUILD-INFO or SBOMs, is refused.
#   --skip-images      do not build the container images (the build machine has no
#                      Docker); the package-image and package-compose checks are then
#                      not required, and the notes say the images were not built
#   --rpm-without-extensions NAME  say that the RPM of this target ships without pgvector, pg_cron and pgaudit on purpose (the registry has no digest
#                      set for it); without it a target without a set is refused (repeatable; a warning is printed, the notes name it)
#   --drop-rpm-target NAME  say that a target of rpm/targets-minimum.txt that is missing from targets.txt is dropped on purpose (repeatable);
#                      without it the release is refused; with it a warning is printed and the notes name the drop
#   --drop-deb-target NAME  the same for deb/targets-minimum.txt and a Debian target (deb12, deb13): a target of the minimum list that is missing from deb/targets.txt
#                      is refused unless it is dropped on purpose with this option (repeatable; a warning is printed, the notes name the drop)
#   --deb-without-extensions NAME  the same for a Debian target (deb12, deb13) that has no digest set in the registry yet (repeatable)
#   --skip-deb-targets do not build the Debian packages of the targets of deb/targets.txt (Docker is needed for them); --skip-rpm implies it, because both are
#                      built in containers; the package-deb-<target> checks are then not required, and the notes say the packages were not built
#   --skip-cdc         do not build the change data capture packages and images (kingres-cdc deb and RPM, kingres:<version>-pgNN-cdc; Docker is needed for the runner build and the RPMs);
#                      the package-cdc check is then not required, and the notes say they were not built
#   --skip-rpm         do not build the RPMs (the build machine has no Docker, which the RPM
#                      build needs: it builds in a container of each target); the package-rpm-<target>
#                      check is then not required, and the notes say the RPMs were not built
#   --sign-tags        make the tags with git tag -s (a signing key is then needed);
#                      default: annotated, unsigned
#   --first-release    there is no earlier release tag, so the preload list cannot be compared with a previous release (without it a missing previous tag is an error)
#   --dry-run          run every gate and print the plan; build nothing, write nothing,
#                      create no tag. Exits non-zero when a gate fails
#
# What is checked before anything is built (every failure is listed, then the script
# stops):
#   - the working tree is clean (untracked files count)
#   - kingres-18 and kingres-19 are at the expected commits
#   - meson.build says the same kingres_version on both, equal to --version; the
#     PostgreSQL major is 18 on kingres-18 and 19 on kingres-19; both are final
#     releases of PostgreSQL (a pre-release such as 19rc2 is refused)
#   - the KingresDB directories (contrib/kingres_*, kingres) are identical on both
#     commits, the rule of releases.md
#   - neither tag exists yet
#   - kingres/CHANGELOG.md has a section for the version that no longer has a
#     "### Pending" part (the draft marker), and the release-notes template exists
#   - the heading of the version in kingres/CHANGELOG.md is "## [<version>] - <date>" with
#     the date of --date, and README.md, kingres/README.md, kingres/docs/guide/README.md and
#     kingres/docs/guide/install.md do not say "not released yet", on both commits (the date
#     is set by hand in the commit that is tagged)
#   - the record of checks says every required check passed on the expected commit
#   - a git committer identity is set (user.name and user.email in the git configuration of
#     the repository, or GIT_COMMITTER_NAME and GIT_COMMITTER_EMAIL), because the tags are
#     made as the very last step and a missing identity would fail them after the builds
#   - a key file is given and exists (not for a dry run); before the first build the tool
#     of kingres/verifier is built from the commit of kingres-18 and reads the key
#
# The record of checks is a text file with one line per run, written by whoever ran
# the check (the script never runs the multi-hour suites itself):
#
#   <commit> <major> <check> <pass|fail> [free text]
#
# <major> is 18 or 19, or "all" for a check that does not depend on the major. A
# later line for the same major and check replaces an earlier one. Lines that start
# with # and blank lines are ignored. Required checks, per major: tree-build,
# core-regress, extension-suites, integration, packaging-modes (test-modes.sh --rev <commit>), package-deb, package-deb-<target> for every target of
# kingres/packaging/deb/targets.txt of kingres-18 (deb12, deb13; not with --skip-deb-targets or --skip-rpm), package-rpm-<target> for every target of
# kingres/packaging/rpm/targets.txt of kingres-18 (el9, el10, fc44, fc45 at the time of writing; not with
# --skip-rpm), package-cdc (not with --skip-cdc), package-image, package-compose (the last two not with --skip-images); for
# "all": console. The
# commit must be the expected commit of kingres-18 for "all" and for 18, and of
# kingres-19 for 19.
#
# Test hooks (environment): KINGRES_REL_REPO (the repository, default: the one that
# holds this script), KINGRES_REL_BUILD_SH, KINGRES_REL_DEB_SH, KINGRES_REL_RPM_SH,
# KINGRES_REL_IMAGE_SH (replacements of build/build.sh, deb/build-deb.sh,
# rpm/build-rpm.sh, docker/build-image.sh), KINGRES_REL_FETCH_SH (extensions/fetch-sources.sh),
# KINGRES_REL_CDC_RUNNER_SH, KINGRES_REL_CDC_DEB_SH, KINGRES_REL_CDC_RPM_SH, KINGRES_REL_CDC_IMAGE_SH (cdc/runner/build-runner.sh and packaging/cdc/build-cdc-{deb,rpm,image}.sh),
# KINGRES_REL_CDC_JRE (a Java runtime archive that replaces the download of CDC_JRE_URL; it must still match CDC_JRE_SHA256_X64 unless the stand-in of the deb script does not check),
# KINGRES_REL_DOCKER (the docker command, default docker),
# KINGRES_REL_TOOL and KINGRES_REL_VERIFY (ready-made kingres-release-tool and
# kingres-verify programs; default: built with go from kingres/verifier of the commit of
# kingres-18, GOTOOLCHAIN=local),
# KINGRES_REL_ALLOW_PRERELEASE=1 (accept a PostgreSQL pre-release; for trials only).
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
pkg="$(cd "${here}/.." && pwd)"
repo="${KINGRES_REL_REPO:-$(cd "${pkg}/../.." && pwd)}"
build_sh="${KINGRES_REL_BUILD_SH:-${pkg}/build/build.sh}"
deb_sh="${KINGRES_REL_DEB_SH:-${pkg}/deb/build-deb.sh}"
debt_sh="${KINGRES_REL_DEBT_SH:-${pkg}/deb/build-deb-target.sh}"
rpm_sh="${KINGRES_REL_RPM_SH:-${pkg}/rpm/build-rpm.sh}"
modes_sh="${KINGRES_REL_MODES_SH:-${pkg}/test/test-modes.sh}"
image_sh="${KINGRES_REL_IMAGE_SH:-${pkg}/docker/build-image.sh}"
extract_sh="${KINGRES_REL_EXTRACT_SH:-${pkg}/extensions/extract-from-image.sh}"
fetch_sh="${KINGRES_REL_FETCH_SH:-${pkg}/extensions/fetch-sources.sh}"
cdc_runner_sh="${KINGRES_REL_CDC_RUNNER_SH:-${pkg}/../cdc/runner/build-runner.sh}"
cdc_deb_sh="${KINGRES_REL_CDC_DEB_SH:-${pkg}/cdc/build-cdc-deb.sh}"
cdc_rpm_sh="${KINGRES_REL_CDC_RPM_SH:-${pkg}/cdc/build-cdc-rpm.sh}"
cdc_image_sh="${KINGRES_REL_CDC_IMAGE_SH:-${pkg}/cdc/build-cdc-image.sh}"
docker_cmd="${KINGRES_REL_DOCKER:-docker}"
source_info="${pkg}/build/source-info.sh"

version=""
commit18=""
commit19=""
out=""
checks_file=""
key_file=""
release_date=""
work="${HOME}/kingres-release-work"
revision=1
skip_images=0
skip_rpm=0
skip_debt=0
skip_cdc=0
no_ext_deb_targets=()
noext_deb_notes=""
drop_rpm_targets=()
drop_deb_targets=()
dropped_deb_notes=""
no_ext_targets=()
noext_notes=""
dropped_notes=""
sign_tags=0
dry_run=0
first_release=0
key_files=()

die() { printf 'release.sh: error: %s\n' "$*" >&2; exit 1; }
need_value() { [ "$2" -ge 2 ] || die "$1 needs a value"; }

while [ "$#" -gt 0 ]; do
    case "$1" in
        --version)     need_value "$1" "$#"; version="$2"; shift 2 ;;
        --commit18)    need_value "$1" "$#"; commit18="$2"; shift 2 ;;
        --commit19)    need_value "$1" "$#"; commit19="$2"; shift 2 ;;
        --out)         need_value "$1" "$#"; out="$2"; shift 2 ;;
        --checks-file) need_value "$1" "$#"; checks_file="$2"; shift 2 ;;
        --key-file)    need_value "$1" "$#"; key_files+=("$2"); shift 2 ;;
        --date)        need_value "$1" "$#"; release_date="$2"; shift 2 ;;
        --work)        need_value "$1" "$#"; work="$2"; shift 2 ;;
        --revision)    need_value "$1" "$#"; revision="$2"; shift 2 ;;
        --skip-images) skip_images=1; shift ;;
        --skip-rpm)    skip_rpm=1; shift ;;
        --skip-cdc)    skip_cdc=1; shift ;;
        --skip-deb-targets) skip_debt=1; shift ;;
        --drop-deb-target) need_value "$1" "$#"; drop_deb_targets+=("$2"); shift 2 ;;
        --deb-without-extensions)need_value "$1" "$#"; no_ext_deb_targets+=("$2"); shift 2 ;;
        --drop-rpm-target) need_value "$1" "$#"; drop_rpm_targets+=("$2"); shift 2 ;;
        --rpm-without-extensions) need_value "$1" "$#"; no_ext_targets+=("$2"); shift 2 ;;
        --sign-tags)   sign_tags=1; shift ;;
        --dry-run)     dry_run=1; shift ;;
        --first-release) first_release=1; shift ;;
        *) die "unknown argument '$1' (see the header of this script)" ;;
    esac
done

[ "${skip_rpm}" -eq 0 ] || skip_debt=1   # the Debian targets and the RPMs are both built in containers: without Docker neither is
[ -n "${version}" ] || die "--version is required (the version is never guessed)"
case "${version}" in
    *[!0-9A-Za-z.+-]*|[!0-9]*) die "the version '${version}' must start with a digit and hold only letters, digits and . + -" ;;
esac
key_file="${key_files[0]:-}"   # the first key; every key of --key-file signs (a rotation signs with the old and the new key)
[ -n "${commit18}" ] || die "--commit18 is required"
[ -n "${commit19}" ] || die "--commit19 is required"
[ -n "${out}" ] || die "--out is required"
case "${revision}" in ''|*[!0-9]*) die "--revision must be a number" ;; esac
date_given=1
if [ -z "${release_date}" ]; then
    release_date="$(date +%Y-%m-%d)"   # the local date: the release is made in the time zone of the machine, not in UTC
    date_given=0
fi
case "${release_date}" in
    [0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]) [ "$(date -d "${release_date}" +%Y-%m-%d 2>/dev/null)" = "${release_date}" ] || die "--date ${release_date} is not a date" ;;
    *) die "--date must be YYYY-MM-DD" ;;
esac
for c in git sha256sum; do command -v "${c}" >/dev/null || die "${c} is not on the PATH"; done

g() { git -c safe.directory='*' -C "${repo}" "$@"; }

tag18="kingres-${version}-pg18"
tag19="kingres-${version}-pg19"

failures=()
gate_pass() { printf 'PASS  %s\n' "$1"; }
gate_fail() { printf 'FAIL  %s\n' "$1"; failures+=("$1"); }

# ---- bundled extensions: no unpinned build (begin; docs/dev/building-extensions.md, "Pinning the digests") ----
# KINGRES_EXT_ALLOW_UNPINNED lets a build differ from the digests of the registry; it is for reading the digests of a new version, never for a release.
if [ -n "${KINGRES_EXT_ALLOW_UNPINNED:-}" ]; then
    gate_fail "KINGRES_EXT_ALLOW_UNPINNED is set in the environment: a release never builds its extensions unpinned (unset it)"
else
    gate_pass "KINGRES_EXT_ALLOW_UNPINNED is not set"
fi
# The builder of an RPM is pinned (rpm/pins) and the extension sources are fetched and checked before the builds: the variables that turn either off are for discovery builds only.
if [ -n "${KINGRES_RPM_UNPINNED_BUILDER:-}" ]; then
    gate_fail "KINGRES_RPM_UNPINNED_BUILDER is set in the environment: a release never builds an RPM in an unpinned builder (unset it)"
else
    gate_pass "KINGRES_RPM_UNPINNED_BUILDER is not set"
fi
if [ "${KINGRES_EXT_FETCH:-1}" = 0 ]; then
    gate_fail "KINGRES_EXT_FETCH=0 is set in the environment: a release never lets the Docker build download the extension sources (unset it)"
fi
# After a build: its BUILD-INFO must not say that the extensions are unpinned.
refuse_unpinned() { # refuse_unpinned WORKDIR
    if grep -qs '^UNPINNED extensions:' "$1/stage/opt/kingres/share/BUILD-INFO"; then
        die "the build in $1 has unpinned extensions (BUILD-INFO): this is not a release"
    fi
}
# ---- bundled extensions: no unpinned build (end) ----

# A full commit id, or a prefix of at least 12 hex digits, matches the commit.
same_commit() { # WANTED ACTUAL
    case "$1" in ''|*[!0-9a-f]*) return 1 ;; esac
    [ "${#1}" -ge 12 ] || return 1
    case "$2" in "$1"*) return 0 ;; *) return 1 ;; esac
}

tmp="$(mktemp -d)"
# shellcheck disable=SC2317  # run by the EXIT trap
cleanup() { rm -rf "${tmp}"; }
trap cleanup EXIT

if [ "${dry_run}" -eq 1 ]; then
    printf 'KingresDB release %s (dry run: nothing is built, written or tagged)\n\n' "${version}"
else
    printf 'KingresDB release %s\n\n' "${version}"
fi
if [ "${date_given}" -eq 1 ]; then
    printf 'Release date: %s (given with --date)\n\n' "${release_date}"
else
    printf 'Release date: %s (the local date of this machine; --date overrides it)\n\n' "${release_date}"
fi
if [ "${release_date}" != "$(date +%Y-%m-%d)" ]; then
    printf 'WARNING: the release date %s is not today (%s) by the clock of this machine; the notes will carry it as given\n\n' "${release_date}" "$(date +%Y-%m-%d)"
fi

# ---- gate 1: a clean working tree -------------------------------------------
status="$(g status --porcelain --untracked-files=all)"
if [ -z "${status}" ]; then
    gate_pass "the working tree is clean"
else
    gate_fail "the working tree is not clean (commit, stash or remove: $(printf '%s' "${status}" | head -3 | tr '\n' ';'))"
fi

# ---- gate 1b: a committer identity (the tags are the last step) ---------------
# git tag -a needs a committer identity; without one the tag step fails after every build. The identity is looked for where git looks
# for it explicitly: the environment, then the configuration of the repository (a name and an e-mail made up from the host name do not count).
ident_name="${GIT_COMMITTER_NAME:-$(g config --get user.name 2>/dev/null || true)}"
ident_email="${GIT_COMMITTER_EMAIL:-$(g config --get user.email 2>/dev/null || true)}"
# a name or an e-mail of blanks only is no identity (git refuses an empty ident name), and an e-mail has an @
ident_name_t="$(printf '%s' "${ident_name}" | tr -d '[:space:]')"
ident_email_t="$(printf '%s' "${ident_email}" | tr -d '[:space:]')"
if [ -n "${ident_name_t}" ] && [ -n "${ident_email_t}" ] && [ "${ident_email_t#*@}" != "${ident_email_t}" ]; then
    gate_pass "a git committer identity is set (${ident_name} <${ident_email}>)"
else
    gate_fail "no git committer identity: set user.name and user.email (not blank, the e-mail with an @) (git config) or GIT_COMMITTER_NAME and GIT_COMMITTER_EMAIL; the tags are made after the builds and would fail there"
fi

# ---- gate 1c: the release key -------------------------------------------------
if [ "${#key_files[@]}" -gt 0 ]; then
    for kf in "${key_files[@]}"; do
        if [ -f "${kf}" ] && [ -r "${kf}" ]; then
            gate_pass "the key file ${kf} exists and is readable"
        else
            gate_fail "the key file ${kf} does not exist or is not readable"
        fi
    done
elif [ "${dry_run}" -eq 1 ]; then
    printf 'SKIP  release key: no --key-file; a dry run builds and signs nothing (a real run is refused without a key)\n'
else
    gate_fail "no --key-file: the checksums of the packages and images are signed with the release key (kingres-release-tool keygen makes one; --dry-run needs none)"
fi

# ---- gate 2: the branches are at the expected commits -----------------------
actual18="$(g rev-parse --verify --quiet "refs/heads/kingres-18^{commit}" || true)"
actual19="$(g rev-parse --verify --quiet "refs/heads/kingres-19^{commit}" || true)"
if [ -n "${actual18}" ] && same_commit "${commit18}" "${actual18}"; then
    gate_pass "kingres-18 is at ${actual18:0:12}"
else
    gate_fail "kingres-18 is at '${actual18:-no such branch}', expected ${commit18}"
fi
if [ -n "${actual19}" ] && same_commit "${commit19}" "${actual19}"; then
    gate_pass "kingres-19 is at ${actual19:0:12}"
else
    gate_fail "kingres-19 is at '${actual19:-no such branch}', expected ${commit19}"
fi

# ---- gate 2b: what the upgrade from the console needs of the release (phase 19) --------------------------------
# The key directory that the packages ship, and the hand written part of the upgrade manifest, are in the commit of kingres-18 (the tool checks the
# directory and writes the manifest after it is built, in the real run; here only that they exist).
keys_dir_rel="kingres/packaging/release-keys"
manifest_in_rel="kingres/packaging/release/upgrade-manifest.in.json"
if [ -n "${actual18}" ]; then
    if g ls-tree -r --name-only "${actual18}" -- "${keys_dir_rel}" 2>/dev/null | grep -q '\.key$'; then
        gate_pass "kingres-18 ships release keys (${keys_dir_rel})"
    else
        gate_fail "kingres-18 has no key file in ${keys_dir_rel}: the packages ship the keys that servers trust (a file <fingerprint>.key for every key)"
    fi
    if [ -n "${actual19}" ]; then
        # the package of kingres-19 is built from its own commit, which a sync can leave without the directory or with other keys: it must be the same tree
        t18="$(g rev-parse --verify --quiet "${actual18}:${keys_dir_rel}" 2>/dev/null || true)"
        t19="$(g rev-parse --verify --quiet "${actual19}:${keys_dir_rel}" 2>/dev/null || true)"
        if [ -n "${t18}" ] && [ "${t18}" = "${t19}" ]; then
            gate_pass "kingres-19 ships the same release keys as kingres-18"
        else
            gate_fail "kingres-19 does not have the directory ${keys_dir_rel} of kingres-18 (the pg19 package would ship other keys or none): sync it and check that the sync took the additions and the deletions"
        fi
    fi
    if g cat-file -e "${actual18}:${manifest_in_rel}" 2>/dev/null; then
        gate_pass "kingres-18 has the hand written part of the upgrade manifest (${manifest_in_rel})"
    else
        gate_fail "kingres-18 has no ${manifest_in_rel}: the release publishes kingres-upgrade-${version}.json, which the upgrade from the console reads"
    fi
fi

# ---- gate 3: versions --------------------------------------------------------
pg_version18=""
pg_version19=""
for m in 18 19; do
    actual="actual${m}"
    sha="${!actual}"
    if [ -z "${sha}" ]; then continue; fi
    d="${tmp}/meson${m}"
    mkdir -p "${d}"
    if ! g show "${sha}:meson.build" >"${d}/meson.build" 2>/dev/null; then gate_fail "kingres-${m} has no meson.build"; continue; fi
    if ! info="$("${source_info}" "${d}" 2>&1)"; then gate_fail "kingres-${m}: ${info}"; continue; fi
    kv="$(printf '%s\n' "${info}" | sed -n 's/^kingres_version=//p')"
    pv="$(printf '%s\n' "${info}" | sed -n 's/^pg_version=//p')"
    pm="$(printf '%s\n' "${info}" | sed -n 's/^pg_major=//p')"
    if [ "${m}" = 18 ]; then pg_version18="${pv}"; else pg_version19="${pv}"; fi
    if [ "${kv}" = "${version}" ]; then
        gate_pass "kingres-${m}: kingres_version is ${kv}"
    else
        gate_fail "kingres-${m}: kingres_version is ${kv}, --version is ${version}"
    fi
    if [ "${pm}" = "${m}" ]; then
        gate_pass "kingres-${m}: PostgreSQL major is ${pm}"
    else
        gate_fail "kingres-${m}: PostgreSQL major is ${pm}, expected ${m}"
    fi
    case "${pv}" in
        *[!0-9.]*|*.*.*|*[!0-9])
            if [ "${KINGRES_REL_ALLOW_PRERELEASE:-}" = 1 ]; then
                printf 'WARN  kingres-%s is on PostgreSQL %s, a pre-release (accepted for a trial)\n' "${m}" "${pv}"
            else
                gate_fail "kingres-${m} is on PostgreSQL ${pv}, which is not a final release (releases.md: nothing is tagged from a pre-release)"
            fi ;;
        *) gate_pass "kingres-${m}: PostgreSQL ${pv} is a final release" ;;
    esac
done

# ---- gate 3b: the Helm charts name this release ------------------------------
# The charts default the operator image to their appVersion (kingres/operator:<appVersion>, which is published with the release), so a chart that
# still says the previous version would install an operator image of the previous release. Only for a commit that has the charts.
if [ -n "${actual18}" ]; then
    for chart in kingres/deploy/helm/kingres-operator kingres/deploy/helm/kingres-cluster; do
        if ! g cat-file -e "${actual18}:${chart}/Chart.yaml" 2>/dev/null; then continue; fi
        cy="$(g show "${actual18}:${chart}/Chart.yaml")"
        cv="$(printf '%s\n' "${cy}" | sed -n 's/^version:[[:space:]]*"\{0,1\}\([^"[:space:]]*\)"\{0,1\}[[:space:]]*$/\1/p' | head -1)"
        ca="$(printf '%s\n' "${cy}" | sed -n 's/^appVersion:[[:space:]]*"\{0,1\}\([^"[:space:]]*\)"\{0,1\}[[:space:]]*$/\1/p' | head -1)"
        if [ "${cv}" = "${version}" ] && [ "${ca}" = "${version}" ]; then
            gate_pass "kingres-18: ${chart##*/} is version ${cv}, appVersion ${ca}"
        else
            gate_fail "kingres-18: ${chart}/Chart.yaml has version '${cv}' and appVersion '${ca}', expected ${version} for both (the chart defaults the operator image to kingres/operator:<appVersion>)"
        fi
    done
fi


# ---- gate 4: the KingresDB directories are identical ------------------------
if [ -n "${actual18}" ] && [ -n "${actual19}" ]; then
    if g diff --quiet "${actual18}" "${actual19}" -- 'contrib/kingres_*' kingres; then
        gate_pass "contrib/kingres_* and kingres are identical on both branches"
    else
        gate_fail "contrib/kingres_* and kingres differ between kingres-18 and kingres-19 (sync kingres-19 first; git diff kingres-18 kingres-19 -- 'contrib/kingres_*' kingres)"
    fi
fi

# ---- gate 4b: the packaging scripts are executable ---------------------------
# A script committed without the executable bit works on a Windows checkout and fails on every Linux clone and archive with
# "Permission denied". test-modes.sh reads the committed modes of a commit and of its git archive and names every file that is not 100755.
for m in 18 19; do
    actual="actual${m}"
    sha="${!actual}"
    if [ -z "${sha}" ]; then continue; fi
    if modes_out="$(bash "${modes_sh}" --repo "${repo}" --rev "${sha}" 2>&1)"; then
        gate_pass "kingres-${m}: every packaging script is executable (test-modes.sh)"
    else
        bad="$(printf '%s\n' "${modes_out}" | sed -n 's/^FAIL  \([^ ]*\) .*/\1/p' | tr '\n' ' ')"
        gate_fail "kingres-${m}: packaging scripts that are not executable: ${bad:-test-modes.sh failed: $(printf '%s' "${modes_out}" | tail -1)}"
    fi
done

# ---- gate 5: the tags are free ----------------------------------------------
for t in "${tag18}" "${tag19}"; do
    if g rev-parse --verify --quiet "refs/tags/${t}" >/dev/null; then
        gate_fail "the tag ${t} exists already"
    else
        gate_pass "the tag ${t} does not exist"
    fi
done

# ---- gate 6: the changelog and the template ---------------------------------
section=""
template=""
if [ -n "${actual18}" ]; then
    changelog_text="$(g show "${actual18}:kingres/CHANGELOG.md" 2>/dev/null || true)"
    # awk reads to the end (no exit): an early exit closes the pipe while printf still writes a changelog larger than the pipe
    # buffer, and printf then dies of SIGPIPE, which pipefail turns into the end of this script (seen in the release run of 0.2.1).
    section="$(printf '%s\n' "${changelog_text}" | awk -v v="${version}" '
        /^## \[/ { if (on) { on = 0; done = 1 } else if (!done && index($0, "## [" v "]") == 1) { on = 1; next } }
        on { print }')"
    if [ -n "$(printf '%s' "${section}" | tr -d '[:space:]')" ]; then
        gate_pass "kingres/CHANGELOG.md has a section for ${version}"
    else
        gate_fail "kingres/CHANGELOG.md has no section '## [${version}]' with content"
    fi
    if grep -q '^### Pending' <<<"${section}"; then
        gate_fail "the changelog section of ${version} still has a '### Pending' part: check it, move or remove it, and commit"
    fi
    template="$(g show "${actual18}:kingres/docs/release-notes-template.md" 2>/dev/null || true)"
    if [ -n "${template}" ]; then
        gate_pass "the release-notes template exists"
    else
        gate_fail "kingres/docs/release-notes-template.md does not exist on kingres-18"
    fi
fi

# ---- gate 6c: the date and the "not released yet" marker of each tagged commit ---------------------------------
# The date of a release is set by hand in the commit that is tagged (releases.md); 0.2.2 was tagged with the heading and the README files
# still "not released". Both commits are checked: the heading of the version in the CHANGELOG must be exactly "## [<version>] - <--date>"
# (a heading without a date, or with another date, is refused), and the README files and the install page must not say "<version> ... not released yet" on one line.
for m in 18 19; do
    actual="actual${m}"
    sha="${!actual}"
    if [ -z "${sha}" ]; then continue; fi
    cl_text="$(g show "${sha}:kingres/CHANGELOG.md" 2>/dev/null || true)"
    # no early exit of awk (see gate 6)
    heading="$(printf '%s\n' "${cl_text}" | awk -v v="${version}" '!done && index($0, "## [" v "]") == 1 { print; done = 1 }')"
    expected_heading="## [${version}] - ${release_date}"
    if [ "${heading}" = "${expected_heading}" ]; then
        gate_pass "kingres-${m}: the CHANGELOG heading of ${version} is '${expected_heading}'"
    else
        gate_fail "kingres-${m}: the CHANGELOG heading of ${version} is '${heading:-missing}', expected '${expected_heading}' (--date): set the date by hand in the commit that is tagged"
    fi
    # a line that names this version and says "not released yet" (another version, or a feature, may be unreleased); a heading of
    # the developer release notes of this version that says "(not released)"
    bad=0
    vre="${version//./\.}"
    for f in README.md kingres/README.md kingres/docs/guide/README.md kingres/docs/guide/install.md; do
        f_text="$(g show "${sha}:${f}" 2>/dev/null || true)"
        if grep -qi "${vre}.*not released yet" <<<"${f_text}"; then
            gate_fail "kingres-${m}: ${f} still says 'not released yet' of ${version}: set the date by hand in the commit that is tagged"
            bad=1
        fi
    done
    f_text="$(g show "${sha}:kingres/docs/dev/releases.md" 2>/dev/null || true)"
    if grep -qE "^#+ .*${vre}.*\(not released" <<<"${f_text}"; then
        gate_fail "kingres-${m}: a heading of kingres/docs/dev/releases.md still says '(not released)' of ${version}: set the date by hand in the commit that is tagged"
        bad=1
    fi
    if [ "${bad}" -eq 0 ]; then
        gate_pass "kingres-${m}: no README file, install page or release notes heading says ${version} is 'not released yet'"
    fi
done

# ---- gate 6b: the targets of the RPM -------------------------------------------
# The RPMs are built for every line of kingres/packaging/rpm/targets.txt of the commit of kingres-18 (gate 4 makes the file the same on
# kingres-19): one file per major and target, named with the dist tag of the target (.el9, .el10, .fc45).
rpm_targets=()
rpm_dists=()
if [ "${skip_rpm}" -eq 0 ] && [ -n "${actual18}" ]; then
    targets_text="$(g show "${actual18}:kingres/packaging/rpm/targets.txt" 2>/dev/null || true)"
    while read -r t d i _; do
        [ -n "${t}" ] || continue
        case "${t}" in
            *[!0-9a-z]*|'') gate_fail "kingres/packaging/rpm/targets.txt: '${t}' is not a target name"; continue ;;
        esac
        case "${d}" in
            .[a-z]*[0-9]) ;;
            *) gate_fail "kingres/packaging/rpm/targets.txt: the dist tag of ${t} is '${d}', expected a tag like .el9 or .fc45"; continue ;;
        esac
        case "${i}" in
            *@sha256:????????????????????????????????????????????????????????????????) ;;
            *) gate_fail "kingres/packaging/rpm/targets.txt: the base image of ${t} is not pinned by a sha256 digest: '${i}'"; continue ;;
        esac
        for known in "${rpm_targets[@]}"; do
            if [ "${known}" = "${t}" ]; then gate_fail "kingres/packaging/rpm/targets.txt names the target ${t} twice"; continue 2; fi
        done
        rpm_targets+=("${t}")
        rpm_dists+=("${d}")
    done < <(printf '%s\n' "${targets_text}" | grep -v -e '^[[:space:]]*#' -e '^[[:space:]]*$' || true)
    if [ "${#rpm_targets[@]}" -eq 0 ]; then
        gate_fail "kingres-18 (${actual18:0:12}) has no usable kingres/packaging/rpm/targets.txt: the RPMs cannot be built from it (or give --skip-rpm)"
    else
        gate_pass "the RPM targets of kingres-18: ${rpm_targets[*]}"
    fi
    # The minimum list of targets (rpm/targets-minimum.txt of kingres-18): a line deleted from targets.txt must not silently drop a
    # target from the release and from the required checks.  --drop-rpm-target NAME says the drop is meant; it is warned about loudly.
    min_text="$(g show "${actual18}:kingres/packaging/rpm/targets-minimum.txt" 2>/dev/null || true)"
    if [ -z "$(printf '%s' "${min_text}" | grep -v -e '^[[:space:]]*#' -e '^[[:space:]]*$' || true)" ]; then
        gate_fail "kingres-18 (${actual18:0:12}) has no usable kingres/packaging/rpm/targets-minimum.txt, the list of the targets a release must carry (or give --skip-rpm)"
    fi
    while read -r mt _; do
        [ -n "${mt}" ] || continue
        found=0
        for known in "${rpm_targets[@]}"; do [ "${known}" = "${mt}" ] && found=1; done
        [ "${found}" -eq 0 ] || continue
        dropped=0
        for dt in "${drop_rpm_targets[@]}"; do [ "${dt}" = "${mt}" ] && dropped=1; done
        if [ "${dropped}" -eq 1 ]; then
            printf 'WARNING  the RPM target %s is in targets-minimum.txt but not in targets.txt; --drop-rpm-target says that is meant: NO %s RPM is built and no %s check is required\n' "${mt}" "${mt}" "${mt}"
            dropped_notes="${dropped_notes}${mt} "
        else
            gate_fail "the RPM target ${mt} is in kingres/packaging/rpm/targets-minimum.txt but not in targets.txt of kingres-18: the release would silently lose it (restore the line, or give --drop-rpm-target ${mt} if dropping it is meant)"
        fi
    done < <(printf '%s\n' "${min_text}" | grep -v -e '^[[:space:]]*#' -e '^[[:space:]]*$' || true)
    for dt in "${drop_rpm_targets[@]}"; do
        found=0
        for known in "${rpm_targets[@]}"; do [ "${known}" = "${dt}" ] && found=1; done
        [ "${found}" -eq 0 ] || gate_fail "--drop-rpm-target ${dt}: ${dt} is still in targets.txt; remove the line first, or do not drop it"
    done
    # The bundled third-party extensions of each target (pgvector, pg_cron, pgaudit): the registry must have a set of digests for the target and
    # each major (files[].platform).  A target without one builds no extension and kingresd refuses to switch them on there, which is a package
    # with less than the Debian package and the image: the release is refused, unless --rpm-without-extensions NAME says that target ships
    # without them on purpose (a loud warning, and the notes say so).
    g show "${actual18}:kingres/extensions/extensions.yaml" >"${tmp}/registry18.yaml" 2>/dev/null || : >"${tmp}/registry18.yaml"
    for t in "${rpm_targets[@]}"; do
        for m in 18 19; do
            # one rule for every reader of the registry (extensions/platform-sets.sh, quoted platform or not): EACH bundled entry needs a set of the
            # target for the major, not just one of them; no pipe into grep -q (a pipe under pipefail can fail on SIGPIPE although the set exists)
            missing_entries="$(bash "${pkg}/extensions/platform-sets.sh" missing "${tmp}/registry18.yaml" "${t}" "${m}" 2>&1 | tr '\n' ' ' || true)"
            if [ -z "${missing_entries}" ]; then has_set=1; else has_set=0; fi
            allowed=0
            for nt in "${no_ext_targets[@]}"; do [ "${nt}" = "${t}" ] && allowed=1; done
            if [ "${has_set}" -eq 1 ] && [ "${allowed}" -eq 1 ]; then
                gate_fail "--rpm-without-extensions ${t}: the registry has a set of digests for ${t} and PostgreSQL ${m}; do not say it ships without extensions"
            elif [ "${has_set}" -eq 0 ] && [ "${allowed}" -eq 0 ]; then
                gate_fail "the registry (kingres/extensions/extensions.yaml of kingres-18) has no digests of the bundled extensions for the target ${t} and PostgreSQL ${m} (no set for: ${missing_entries:-nothing readable}): its RPM would ship without pgvector, pg_cron and pgaudit (make the discovery build and pin the set, or give --rpm-without-extensions ${t} if that is meant)"
            elif [ "${has_set}" -eq 0 ]; then
                [ "${m}" -ne 18 ] || { printf 'WARNING  the RPM target %s ships WITHOUT the bundled extensions (--rpm-without-extensions): no digest set in the registry\n' "${t}"; noext_notes="${noext_notes}${t} "; }
            fi
        done
    done
    for nt in "${no_ext_targets[@]}"; do
        found=0
        for known in "${rpm_targets[@]}"; do [ "${known}" = "${nt}" ] && found=1; done
        [ "${found}" -eq 1 ] || gate_fail "--rpm-without-extensions ${nt}: ${nt} is not a target of this release"
    done
fi

# ---- gate 6d: the Debian targets (ADR 0076) --------------------------------------
# One package per line of kingres/packaging/deb/targets.txt of the commit of kingres-18 and per major, built in a container of that Debian release and named
# with the suffix of the target (+deb12, +deb13); the Ubuntu 24.04 package is the one above and is not a line of that file.
debt_targets=()
debt_dists=()
if [ "${skip_debt}" -eq 0 ] && [ -n "${actual18}" ]; then
    debt_text="$(g show "${actual18}:kingres/packaging/deb/targets.txt" 2>/dev/null || true)"
    while read -r t d c i s _; do
        [ -n "${t}" ] || continue
        case "${t}" in
            deb[0-9]*) ;;
            *) gate_fail "kingres/packaging/deb/targets.txt: '${t}' is not a target name (deb<N>)"; continue ;;
        esac
        [ "${d}" = "+${t}" ] || { gate_fail "kingres/packaging/deb/targets.txt: the suffix of ${t} is '${d}', expected +${t}"; continue; }
        case "${i}" in
            *@sha256:????????????????????????????????????????????????????????????????) ;;
            *) gate_fail "kingres/packaging/deb/targets.txt: the base image of ${t} is not pinned by a sha256 digest: '${i}'"; continue ;;
        esac
        case "${s}" in [0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]T[0-9][0-9][0-9][0-9][0-9][0-9]Z) ;; *) gate_fail "kingres/packaging/deb/targets.txt: the snapshot of ${t} is '${s}', expected YYYYMMDDTHHMMSSZ"; continue ;; esac
        [ -n "${c}" ] || { gate_fail "kingres/packaging/deb/targets.txt: ${t} has no codename"; continue; }
        for known in "${debt_targets[@]}"; do
            if [ "${known}" = "${t}" ]; then gate_fail "kingres/packaging/deb/targets.txt names the target ${t} twice"; continue 2; fi
        done
        debt_targets+=("${t}")
        debt_dists+=("${d}")
    done < <(printf '%s\n' "${debt_text}" | grep -v -e '^[[:space:]]*#' -e '^[[:space:]]*$' || true)
    if [ "${#debt_targets[@]}" -eq 0 ]; then
        gate_fail "kingres-18 (${actual18:0:12}) has no usable kingres/packaging/deb/targets.txt: the Debian packages cannot be built from it (or give --skip-deb-targets)"
    else
        gate_pass "the Debian targets of kingres-18: ${debt_targets[*]}"
    fi
    # The minimum list of Debian targets (deb/targets-minimum.txt of kingres-18), as for the RPM targets: a line deleted from targets.txt must not silently drop
    # a target from the release and from the required checks.  --drop-deb-target NAME says the drop is meant; it is warned about loudly.
    debmin_text="$(g show "${actual18}:kingres/packaging/deb/targets-minimum.txt" 2>/dev/null || true)"
    if [ -z "$(printf '%s' "${debmin_text}" | grep -v -e '^[[:space:]]*#' -e '^[[:space:]]*$' || true)" ]; then
        gate_fail "kingres-18 (${actual18:0:12}) has no usable kingres/packaging/deb/targets-minimum.txt, the list of the Debian targets a release must carry (or give --skip-deb-targets)"
    fi
    while read -r mt _; do
        [ -n "${mt}" ] || continue
        found=0
        for known in "${debt_targets[@]}"; do [ "${known}" = "${mt}" ] && found=1; done
        [ "${found}" -eq 0 ] || continue
        dropped=0
        for dt in "${drop_deb_targets[@]}"; do [ "${dt}" = "${mt}" ] && dropped=1; done
        if [ "${dropped}" -eq 1 ]; then
            printf 'WARNING  the Debian target %s is in deb/targets-minimum.txt but not in targets.txt; --drop-deb-target says that is meant: NO %s package is built and no package-deb-%s check is required\n' "${mt}" "${mt}" "${mt}"
            dropped_deb_notes="${dropped_deb_notes}${mt} "
        else
            gate_fail "the Debian target ${mt} is in kingres/packaging/deb/targets-minimum.txt but not in targets.txt of kingres-18: the release would silently lose it (restore the line, or give --drop-deb-target ${mt} if dropping it is meant)"
        fi
    done < <(printf '%s\n' "${debmin_text}" | grep -v -e '^[[:space:]]*#' -e '^[[:space:]]*$' || true)
    for dt in "${drop_deb_targets[@]}"; do
        found=0
        for known in "${debt_targets[@]}"; do [ "${known}" = "${dt}" ] && found=1; done
        [ "${found}" -eq 0 ] || gate_fail "--drop-deb-target ${dt}: ${dt} is still in deb/targets.txt; remove the line first, or do not drop it"
    done
    # The bundled third-party extensions of each target: the registry must have a set of digests for the target and each major (files[].platform), as for the RPM
    # targets.  A target without one builds no extension, and the release is refused unless --deb-without-extensions NAME says that target ships without them.
    g show "${actual18}:kingres/extensions/extensions.yaml" >"${tmp}/registry18-deb.yaml" 2>/dev/null || : >"${tmp}/registry18-deb.yaml"
    for t in "${debt_targets[@]}"; do
        for m in 18 19; do
            missing_entries="$(bash "${pkg}/extensions/platform-sets.sh" missing "${tmp}/registry18-deb.yaml" "${t}" "${m}" 2>&1 | tr '\n' ' ' || true)"
            if [ -z "${missing_entries}" ]; then has_set=1; else has_set=0; fi
            allowed=0
            for nt in "${no_ext_deb_targets[@]}"; do [ "${nt}" = "${t}" ] && allowed=1; done
            if [ "${has_set}" -eq 1 ] && [ "${allowed}" -eq 1 ]; then
                gate_fail "--deb-without-extensions ${t}: the registry has a set of digests for ${t} and PostgreSQL ${m}; do not say it ships without extensions"
            elif [ "${has_set}" -eq 0 ] && [ "${allowed}" -eq 0 ]; then
                gate_fail "the registry (kingres/extensions/extensions.yaml of kingres-18) has no digests of the bundled extensions for the target ${t} and PostgreSQL ${m} (no set for: ${missing_entries:-nothing readable}): its package would ship without pgvector, pg_cron and pgaudit (make the discovery build and pin the set, or give --deb-without-extensions ${t})"
            elif [ "${has_set}" -eq 0 ]; then
                [ "${m}" -ne 18 ] || { printf 'WARNING  the Debian target %s ships WITHOUT the bundled extensions (--deb-without-extensions): no digest set in the registry\n' "${t}"; noext_deb_notes="${noext_deb_notes}${t} "; }
            fi
        done
    done
    for nt in "${no_ext_deb_targets[@]}"; do
        found=0
        for known in "${debt_targets[@]}"; do [ "${known}" = "${nt}" ] && found=1; done
        [ "${found}" -eq 1 ] || gate_fail "--deb-without-extensions ${nt}: ${nt} is not a Debian target of this release"
    done
fi

# ---- gate 7: the record of the final checks ---------------------------------
required18="tree-build core-regress extension-suites integration packaging-modes package-deb"
if [ "${skip_debt}" -eq 0 ]; then
    for t in "${debt_targets[@]}"; do required18="${required18} package-deb-${t}"; done
fi
if [ "${skip_rpm}" -eq 0 ]; then
    # one check per target: the install, upgrade, conflict, removal and reinstall life cycle (test-rpm.sh) and the SELinux policy
    # analysis (test-rpm-selinux.sh) on that target
    for t in "${rpm_targets[@]}"; do required18="${required18} package-rpm-${t} package-rpm-selinux-${t}"; done
fi
# the change data capture packages (phase 25): the install, upgrade and removal of the Debian package and the RPM and the start of the -cdc image
if [ "${skip_cdc}" -eq 0 ]; then required18="${required18} package-cdc"; fi
required19="${required18}"
if [ "${skip_images}" -eq 0 ]; then
    required18="${required18} package-image package-compose"
    required19="${required19} package-image package-compose"
fi
checks_lines=""
if [ -z "${checks_file}" ]; then
    gate_fail "no --checks-file: the final checks must be recorded (see the header of this script)"
elif [ ! -f "${checks_file}" ]; then
    gate_fail "the checks file ${checks_file} does not exist"
else
    checks_lines="$(grep -v -e '^[[:space:]]*#' -e '^[[:space:]]*$' "${checks_file}" || true)"
    check_state() { # MAJOR CHECK EXPECTED_COMMIT -> prints pass, fail, wrong-commit or missing
        local want_major="$1" want_check="$2" want_commit="$3" result="missing" c m k r _
        while read -r c m k r _; do
            [ "${m}" = "${want_major}" ] && [ "${k}" = "${want_check}" ] || continue
            if same_commit "${c}" "${want_commit}"; then
                case "${r}" in pass) result=pass ;; *) result=fail ;; esac
            else
                result="wrong-commit"
            fi
        done <<<"${checks_lines}"
        printf '%s' "${result}"
    }
    for m in 18 19; do
        want="actual${m}"
        req="required${m}"
        [ -n "${!want}" ] || continue
        for k in ${!req}; do
            s="$(check_state "${m}" "${k}" "${!want}")"
            if [ "${s}" = pass ]; then
                gate_pass "check ${k} on PostgreSQL ${m}"
            else
                gate_fail "check ${k} on PostgreSQL ${m}: ${s} in ${checks_file}"
            fi
        done
    done
    if [ -n "${actual18}" ]; then
        s="$(check_state all console "${actual18}")"
        if [ "${s}" = pass ]; then
            gate_pass "check console (all majors)"
        else
            gate_fail "check console (all majors): ${s} in ${checks_file}"
        fi
    fi
fi

# ---- gate 8: the machine and the output directory ---------------------------
if [ -e "${out}" ]; then
    if [ ! -d "${out}" ]; then
        gate_fail "${out} exists and is not a directory"
    elif [ -n "$(ls -A "${out}")" ]; then
        gate_fail "${out} is not empty: a release is never written over another"
    else
        gate_pass "the output directory ${out} is empty"
    fi
else
    gate_pass "the output directory ${out} does not exist yet"
fi
if [ "${skip_images}" -eq 1 ]; then
    printf 'SKIP  container images: --skip-images given; no image is built or tested, and the notes say so\n'
fi
if [ "${skip_rpm}" -eq 1 ]; then
    printf 'SKIP  RPMs: --skip-rpm given; no RPM is built or tested, and the notes say so\n'
fi
if [ "${skip_debt}" -eq 1 ]; then
    printf 'SKIP  Debian packages of the targets: --skip-deb-targets or --skip-rpm given; none is built or tested, and the notes say so\n'
fi
if [ "${skip_images}" -eq 1 ] && [ "${skip_rpm}" -eq 1 ]; then
    :
elif command -v "${docker_cmd}" >/dev/null 2>&1; then
    gate_pass "${docker_cmd} is available for the images, the RPMs and the Debian targets"
else
    gate_fail "${docker_cmd} is not on the PATH, so the container images and the RPMs cannot be built; run on a machine with Docker, or give --skip-images to release without images (and --skip-rpm to release without RPMs)"
fi
for f in "${build_sh}" "${deb_sh}" "${image_sh}"; do
    [ -f "${f}" ] || gate_fail "the build script ${f} does not exist"
done
if [ "${skip_rpm}" -eq 0 ] && [ ! -f "${rpm_sh}" ]; then gate_fail "the build script ${rpm_sh} does not exist"; fi
if [ "${skip_debt}" -eq 0 ] && [ ! -f "${debt_sh}" ]; then gate_fail "the build script ${debt_sh} does not exist"; fi
# The Debian packages of the targets are built from the commit of each branch too (build-deb-target.sh reads the target from the commit it builds): the files, and the same
# line of targets.txt (suffix and pinned image) as on kingres-18.
if [ "${skip_debt}" -eq 0 ]; then
    for m in 18 19; do
        want="actual${m}"
        [ -n "${!want}" ] || continue
        for f in kingres/packaging/deb/Dockerfile kingres/packaging/deb/build-deb.sh kingres/packaging/deb/build-deb-target.sh kingres/packaging/deb/targets.txt; do
            if ! g cat-file -e "${!want}:${f}" 2>/dev/null; then gate_fail "kingres-${m} (${!want:0:12}) has no ${f}: the Debian packages of the targets cannot be built from it (sync kingres-19 from kingres-18 first, or give --skip-deb-targets)"; fi
        done
        g show "${!want}:kingres/packaging/deb/targets.txt" 2>/dev/null | grep -v -e '^[[:space:]]*#' -e '^[[:space:]]*$' >"${tmp}/debt-targets-${m}" || : >"${tmp}/debt-targets-${m}"
        for i in "${!debt_targets[@]}"; do
            t="${debt_targets[$i]}"
            line="$(awk -v t="${t}" '$1 == t {print $1, $2, $4, $5; exit}' "${tmp}/debt-targets-${m}")"
            wantline="$(g show "${actual18}:kingres/packaging/deb/targets.txt" | awk -v t="${t}" '$1 == t {print $1, $2, $4, $5; exit}')"
            if [ -z "${line}" ]; then
                gate_fail "kingres-${m} (${!want:0:12}): kingres/packaging/deb/targets.txt has no target ${t}: its package cannot be built from it (sync kingres-19 from kingres-18 first, or give --skip-deb-targets)"
            elif [ "${line}" != "${wantline}" ]; then
                gate_fail "kingres-${m} (${!want:0:12}): the target ${t} differs from kingres-18 in kingres/packaging/deb/targets.txt ('${line}' and '${wantline}')"
            else
                gate_pass "kingres-${m}: the Debian packaging files of ${t} are in the commit"
            fi
        done
    done
fi
# The RPM is built from the commit of each branch, with the files of that commit: a commit that does not carry the RPM packaging
# (a kingres-19 sync made before it was added: it also needs build/man-pages.sh and the KINGRES_SKIP_SHLIBDEPS change of build.sh) would
# fail after the Debian package was built, so it is found here.
if [ "${skip_rpm}" -eq 0 ]; then
    for m in 18 19; do
        want="actual${m}"
        [ -n "${!want}" ] || continue
        for f in kingres/packaging/rpm/Dockerfile kingres/packaging/rpm/make-rpm.sh kingres/packaging/rpm/kingres.spec kingres/packaging/rpm/builder-packages.sh kingres/packaging/rpm/targets.txt kingres/packaging/build/man-pages.sh; do
            if ! g cat-file -e "${!want}:${f}" 2>/dev/null; then gate_fail "kingres-${m} (${!want:0:12}) has no ${f}: the RPM cannot be built from it (sync kingres-19 from kingres-18 first, or give --skip-rpm)"; fi
        done
        # every target is a line of the targets file of THIS commit (build-rpm.sh reads the target from the commit it builds), with the same
        # dist tag and the same pinned image as on kingres-18: a commit that does not know a target cannot build it
        g show "${!want}:kingres/packaging/rpm/targets.txt" 2>/dev/null | grep -v -e '^[[:space:]]*#' -e '^[[:space:]]*$' >"${tmp}/targets-${m}" || : >"${tmp}/targets-${m}"
        for i in "${!rpm_targets[@]}"; do
            t="${rpm_targets[$i]}"
            line="$(awk -v t="${t}" '$1 == t {print $1, $2, $3; exit}' "${tmp}/targets-${m}")"
            wantline="${t} ${rpm_dists[$i]} $(g show "${actual18}:kingres/packaging/rpm/targets.txt" | awk -v t="${t}" '$1 == t {print $3; exit}')"
            if [ -z "${line}" ]; then
                gate_fail "kingres-${m} (${!want:0:12}): kingres/packaging/rpm/targets.txt has no target ${t}: its RPM cannot be built from it (sync kingres-19 from kingres-18 first, or give --skip-rpm)"
            elif [ "${line}" != "${wantline}" ]; then
                gate_fail "kingres-${m} (${!want:0:12}): the target ${t} differs from kingres-18 in kingres/packaging/rpm/targets.txt ('${line}' and '${wantline}')"
            else
                gate_pass "kingres-${m}: the RPM packaging files of ${t} are in the commit"
            fi
        done
        g show "${!want}:kingres/packaging/build/build.sh" >"${tmp}/build-sh-${m}" 2>/dev/null || : >"${tmp}/build-sh-${m}"
        if ! grep -q KINGRES_SKIP_SHLIBDEPS "${tmp}/build-sh-${m}"; then
            gate_fail "kingres-${m} (${!want:0:12}): build.sh does not know KINGRES_SKIP_SHLIBDEPS, which the RPM build needs"
        fi
    done
fi

if [ "${#failures[@]}" -gt 0 ]; then
    printf '\n%s gate(s) failed:\n' "${#failures[@]}"
    printf '  - %s\n' "${failures[@]}"
    die "the release is refused; nothing was built, written or tagged"
fi

# ---- the plan -----------------------------------------------------------------
deb18="kingres_${version}+pg18-${revision}_amd64.deb"
deb19="kingres_${version}+pg19-${revision}_amd64.deb"
# An RPM version has no "-": 0.2.0-rc1 is 0.2.0~rc1 (rpm/make-rpm.sh does the same).
rpm_version="${version//-/\~}"
# the file of major M for target index I: rpm_file M I
rpm_file() { printf 'kingres-pg%s-%s-%s%s.x86_64.rpm' "$1" "${rpm_version}" "${revision}" "${rpm_dists[$2]}"; }
# the file of major M for Debian target index I: debt_file M I
debt_file() { printf 'kingres_%s+pg%s-%s%s_amd64.deb' "${version}" "$1" "${revision}" "${debt_dists[$2]}"; }
# the change data capture package (phase 25): one Debian package per major (its version carries +pgNN like the main package, and for a Debian target the same suffix); cdc_deb_file M [DIST]
cdc_deb_file() { printf 'kingres-cdc_%s+pg%s-%s%s_amd64.deb' "${version}" "$1" "${revision}" "${2:-}"; }
# the RPM of major M for target index I: cdc_rpm_file M I
cdc_rpm_file() { printf 'kingres-pg%s-cdc-%s-%s%s.x86_64.rpm' "$1" "${rpm_version}" "${revision}" "${rpm_dists[$2]}"; }
# a short description of a target for the notes: el9 is "RHEL 9 family (AlmaLinux 9, Rocky Linux 9, RHEL 9)", fc45 "Fedora 45"
target_label() {
    case "$1" in
        el[0-9]*) printf 'RHEL %s family: AlmaLinux %s, Rocky Linux %s, RHEL %s' "${1#el}" "${1#el}" "${1#el}" "${1#el}" ;;
        fc[0-9]*) printf 'Fedora %s' "${1#fc}" ;;
        deb[0-9]*) printf 'Debian %s' "${1#deb}" ;;
        *) printf '%s' "$1" ;;
    esac
}
# a short name of an optional package for the notes (phase 16)
optional_label() {
    case "$1" in
        plpython) printf "plpython (PL/Python, untrusted)" ;;
        plperl) printf "plperl (PL/Perl and PL/Perl untrusted)" ;;
        jit) printf "jit (LLVM JIT)" ;;
        dev | devel) printf "kingres-dev (headers and the PGXS kit)" ;;
        *) printf "%s" "$1" ;;
    esac
}
img18="kingres:${version}-pg18"
img19="kingres:${version}-pg19"
imgf18="${img18}-full"
imgf19="${img19}-full"
imgc18="${img18}-cdc"
imgc19="${img19}-cdc"
with_image18=""
with_image19=""
if [ "${skip_rpm}" -eq 0 ]; then
    for i in "${!rpm_targets[@]}"; do with_image18="${with_image18}, $(rpm_file 18 "${i}")"; with_image19="${with_image19}, $(rpm_file 19 "${i}")"; done
fi
if [ "${skip_debt}" -eq 0 ]; then
    for i in "${!debt_targets[@]}"; do with_image18="${with_image18}, $(debt_file 18 "${i}")"; with_image19="${with_image19}, $(debt_file 19 "${i}")"; done
fi
if [ "${skip_images}" -eq 0 ]; then
    with_image18="${with_image18}, image ${img18}"
    with_image19="${with_image19}, image ${img19}"
    if [ "${skip_cdc}" -eq 0 ]; then with_image18="${with_image18}, image ${imgc18}"; with_image19="${with_image19}, image ${imgc19}"; fi
fi
if [ "${skip_cdc}" -eq 0 ]; then
    with_image18="${with_image18}, $(cdc_deb_file 18)"; with_image19="${with_image19}, $(cdc_deb_file 19)"
    if [ "${skip_debt}" -eq 0 ]; then
        for i in "${!debt_targets[@]}"; do with_image18="${with_image18}, $(cdc_deb_file 18 "${debt_dists[$i]}")"; with_image19="${with_image19}, $(cdc_deb_file 19 "${debt_dists[$i]}")"; done
    fi
    if [ "${skip_rpm}" -eq 0 ]; then
        for i in "${!rpm_targets[@]}"; do with_image18="${with_image18}, $(cdc_rpm_file 18 "${i}")"; with_image19="${with_image19}, $(cdc_rpm_file 19 "${i}")"; done
    fi
fi
# The checksums are signed in PARTS. A signed note holds at most 32 lines of text (signednote.MaxTextLines of kingres/verifier, a limit that is not raised), so the sums of
# the files of a release are split by major and by kind: kingres-SHA256SUMS-pgNN-deb, -pgNN-rpm and -pgNN-image (see sums_part_of below), each with its own signed note,
# and the upgrade manifest is the one line of kingres-SHA256SUMS-manifest. Count what this plan lists in each part and refuse now, not after the builds, a plan that does not fit.
max_part_lines=32
# a test may LOWER the limit (KINGRES_REL_MAX_PART_LINES, 1 to 32) to see the refusal without a release of more than 32 files; it can never raise it
if [ -n "${KINGRES_REL_MAX_PART_LINES:-}" ]; then
    case "${KINGRES_REL_MAX_PART_LINES}" in *[!0-9]*|"") die "KINGRES_REL_MAX_PART_LINES must be a number from 1 to 32" ;; esac
    [ "${KINGRES_REL_MAX_PART_LINES}" -ge 1 ] && [ "${KINGRES_REL_MAX_PART_LINES}" -le 32 ] || die "KINGRES_REL_MAX_PART_LINES must be a number from 1 to 32: a signed note holds at most 32 lines of text and that limit is not raised"
    max_part_lines="${KINGRES_REL_MAX_PART_LINES}"
fi
planned_cdc=0
[ "${skip_cdc}" -eq 1 ] || planned_cdc=1
planned_deb_targets=0
[ "${skip_debt}" -eq 1 ] || planned_deb_targets=${#debt_targets[@]}
planned_deb=$(( (5 + planned_cdc) * (1 + planned_deb_targets) ))
planned_rpm=0
[ "${skip_rpm}" -eq 1 ] || planned_rpm=$(( (5 + planned_cdc) * ${#rpm_targets[@]} ))
planned_img=0
[ "${skip_images}" -eq 1 ] || planned_img=$((2 + planned_cdc))
for planned in "deb:${planned_deb}" "rpm:${planned_rpm}" "image:${planned_img}"; do
    if [ "${planned#*:}" -gt "${max_part_lines}" ]; then
        die "this plan lists ${planned#*:} files in each kingres-SHA256SUMS-pgNN-${planned%%:*} part; a signed note holds at most ${max_part_lines} lines of text (kingres/verifier, signednote.MaxTextLines, which is not raised): split that kind in sums_part_of of release.sh first (nothing was built or tagged)"
    fi
done
printf '\nPlan:\n'
printf '  pg18  commit %s  ->  %s%s\n' "${actual18:0:12}" "${deb18}" "${with_image18}"
printf '  pg19  commit %s  ->  %s%s\n' "${actual19:0:12}" "${deb19}" "${with_image19}"
printf '  then the signed checksums in parts (kingres-SHA256SUMS-<part>, one signed note each), RELEASE-NOTES.md (dated %s) in %s, and the local tags %s and %s\n' "${release_date}" "${out}" "${tag18}" "${tag19}"

manual_steps() {
    cat <<STEPS

Manual steps (this script never pushes and never contacts GitHub):
  1. Look at ${out}/RELEASE-NOTES.md and the parts ${out}/kingres-SHA256SUMS-*. The signed note of each part (${out}/kingres-SHA256SUMS-<part>.note) is checked with the public key of the release key (kingres-verify release verify; the loop is in kingres/verifier/README.md).
  2. Push the branches, then the two tags (replace <remote> by the remote of the project):
       git push <remote> kingres-18 kingres-19
       git push <remote> ${tag18} ${tag19}
  3. Create the GitHub release of each tag with its files and the notes, for example:
       gh release create ${tag18} --title "KingresDB ${version} on PostgreSQL 18" --notes-file ${out}/RELEASE-NOTES.md ${out}/pg18/* ${out}/kingres-SHA256SUMS-* ${out}/legacy/pg18/*
       gh release create ${tag19} --title "KingresDB ${version} on PostgreSQL 19" --notes-file ${out}/RELEASE-NOTES.md ${out}/pg19/* ${out}/kingres-SHA256SUMS-* ${out}/legacy/pg19/*
  4. The checksums are signed, in parts (each kingres-SHA256SUMS-<part> has a .note); the page of each tag also gets the legacy kingres-SHA256SUMS and its note of its own major (${out}/legacy/pgNN/, the same name with different contents on the two pages: the console upgrade of a 0.4.x node reads only that file); the packages and images themselves are not signed, and publishing them in an apt or dnf repository is a separate decision of the project owner.
  5. Push the images to Docker Hub (printed text only; this script never logs in or pushes). Load each published archive after checking its SHA-256 against the kingres-SHA256SUMS-pgNN-image part, tag it kingres/kingres:${version}-pg18 and kingres/kingres:${version}-pg19, push both, then move latest-pg18 and latest-pg19 to them. Log in only with --password-stdin and log out right after:
       docker load -i ${out}/pg18/kingres-${version}-pg18-image.tar.gz && docker tag kingres:${version}-pg18 kingres/kingres:${version}-pg18
       docker load -i ${out}/pg19/kingres-${version}-pg19-image.tar.gz && docker tag kingres:${version}-pg19 kingres/kingres:${version}-pg19
       docker push kingres/kingres:${version}-pg18 && docker push kingres/kingres:${version}-pg19
       docker load -i ${out}/pg18/kingres-${version}-pg18-image-full.tar.gz && docker tag kingres:${version}-pg18-full kingres/kingres:${version}-pg18-full   # the image with PL/Python, PL/Perl and JIT (phase 16); likewise pg19
       docker push kingres/kingres:${version}-pg18-full && docker push kingres/kingres:${version}-pg19-full
       docker load -i ${out}/pg18/kingres-${version}-pg18-image-cdc.tar.gz && docker tag kingres:${version}-pg18-cdc kingres/kingres:${version}-pg18-cdc   # the image with the change data capture runner (phase 25); likewise pg19 (not with --skip-cdc)
       docker push kingres/kingres:${version}-pg18-cdc && docker push kingres/kingres:${version}-pg19-cdc
       docker tag kingres/kingres:${version}-pg18 kingres/kingres:latest-pg18 && docker push kingres/kingres:latest-pg18   # likewise latest-pg19
       docker tag kingres/kingres:${version}-pg18-full kingres/kingres:latest-pg18-full && docker push kingres/kingres:latest-pg18-full   # likewise latest-pg19-full
       docker tag kingres/kingres:${version}-pg18-cdc kingres/kingres:latest-pg18-cdc && docker push kingres/kingres:latest-pg18-cdc   # likewise latest-pg19-cdc
     The archive stays on the release page. There is no tag without the major.
  6. Push the operator image (from 0.3.1 with every release; printed text only, this script builds and pushes nothing of it). It is one image for both PostgreSQL majors and the Helm charts default to it (kingres/operator:<appVersion>), so build it once from the tagged source of the pg18 tag, in a clean checkout of the tag, with the Go that kingres/packaging/build/versions.env pins on the PATH (no Go on the machine: kingres/packaging/build/toolchain.sh installs it) and Docker, and check what it made before you push:
       git worktree add <scratch>/operator-src ${tag18} && cd <scratch>/operator-src
       bash kingres/operator/scripts/build-image.sh --print-tags       # kingres/operator:${version}-amd64, -arm64 and kingres/operator:${version}
       bash kingres/operator/scripts/build-image.sh                    # builds kingres/operator:${version}-amd64 and -arm64 from the commit (--rev ${tag18} from any clone)
       docker image inspect kingres/operator:${version}-amd64 --format '{{ index .Config.Labels "org.opencontainers.image.revision" }}'   # the commit of ${tag18}
     Then push the two architectures and the multi-architecture tag (log in only with --password-stdin and log out right after). There is no latest tag of the operator image:
       docker push kingres/operator:${version}-amd64 && docker push kingres/operator:${version}-arm64
       docker buildx imagetools create -t kingres/operator:${version} kingres/operator:${version}-amd64 kingres/operator:${version}-arm64
     Check it from another machine (docker pull kingres/operator:${version}), and remove the scratch checkout with git worktree remove. A chart of the release that names an operator image that is not on Docker Hub does not work (found for 0.3.0, whose operator image was published afterwards), so do this before you announce the release.
     Then the runner image of change data capture on Kubernetes (the sidecar of every server pod; ADR 0086; not with --skip-cdc). It is one amd64 image for both majors, built from the kingres-cdc package of this release and the tagged source, with the Go that versions.env pins on the PATH and Docker:
       git worktree add <scratch>/runner-src ${tag18} && cd <scratch>/runner-src      # build from a checkout of the tag (the script labels the image with the HEAD it is in)
       bash kingres/packaging/cdc/build-cdc-runner-image.sh --deb ${out}/pg18/kingres-cdc_${version}+pg18-<revision>_amd64.deb --version ${version} --deb-sha256 <sha256 of that .deb from ${out}/kingres-SHA256SUMS-pg18-deb> # the revision label is the HEAD of this checkout (the commit of the tag); the plain package, not one of a Debian target; checks the pinned Go and the package against the SHA-256 that you copy from ${out}/kingres-SHA256SUMS-pg18-deb; makes kingres/cdc-runner:${version}
       docker image inspect kingres/cdc-runner:${version} --format '{{ index .Config.Labels "org.opencontainers.image.revision" }}'   # the commit of ${tag18}
       docker push kingres/cdc-runner:${version}      # log in only with --password-stdin; there is no latest tag and no -pgNN in the name
     The Helm chart and the operator name this image together with its digest (cdc.runner.image, cdc.runner.digest), so the digest of step 8 is the one an administrator puts into the values.
  7. Publish the same images and the Helm charts to GitHub Packages (printed text only; this script never logs in or pushes; owner decision of 2026-12-06). The images are copied from Docker Hub BY MANIFEST, so that the digests are identical there and here (never rebuilt or re-tagged by hand). Log in with a token that may write packages only with --password-stdin, and log out right after:
       docker login ghcr.io -u <user> --password-stdin   # the token on standard input
       docker buildx imagetools create -t ghcr.io/kingresdb/kingres:${version}-pg18 kingres/kingres:${version}-pg18 && docker buildx imagetools create -t ghcr.io/kingresdb/kingres:${version}-pg19 kingres/kingres:${version}-pg19
       docker buildx imagetools create -t ghcr.io/kingresdb/kingres:latest-pg18 kingres/kingres:${version}-pg18 && docker buildx imagetools create -t ghcr.io/kingresdb/kingres:latest-pg19 kingres/kingres:${version}-pg19
       for t in pg18-full pg19-full pg18-cdc pg19-cdc; do docker buildx imagetools create -t ghcr.io/kingresdb/kingres:${version}-$t kingres/kingres:${version}-$t && docker buildx imagetools create -t ghcr.io/kingresdb/kingres:latest-$t kingres/kingres:${version}-$t; done
       docker buildx imagetools create -t ghcr.io/kingresdb/operator:${version} kingres/operator:${version}     # the multi-architecture tag
       docker buildx imagetools create -t ghcr.io/kingresdb/cdc-runner:${version} kingres/cdc-runner:${version}     # the runner image (not with --skip-cdc)
       helm package kingres/deploy/helm/kingres-operator kingres/deploy/helm/kingres-cluster && helm push kingres-operator-${version}.tgz oci://ghcr.io/kingresdb/charts && helm push kingres-cluster-${version}.tgz oci://ghcr.io/kingresdb/charts
       docker logout ghcr.io
     The images carry the label org.opencontainers.image.source, so a new package connects to the repository by itself; make each new package public in its settings, and compare the digests (docker buildx imagetools inspect) with Docker Hub.
  8. After the push (also of the operator image and of the ghcr.io copies), record the registry digest of every image and sign the list (decided by the owner on 2026-12-06): the digests exist only once the images are in the registries, so this is a second signed list beside the parts of kingres-SHA256SUMS, not a line of one:
       packaging/release/registry-digests.sh --version ${version} --out ${out} --key-file <the release key> --release-tool <kingres-release-tool> --verify-tool <kingres-verify>
     It reads the digest of each tag from Docker Hub and from ghcr.io, refuses a tag whose content differs, and writes kingres-image-digests, kingres-image-digests.note (signed) and IMAGE-DIGESTS.md. Attach the first two to both GitHub releases and add IMAGE-DIGESTS.md to their notes (gh release edit <tag> --notes-file ...).
STEPS
}

if [ "${dry_run}" -eq 1 ]; then
    printf '\nDry run: every gate passed. The real run would build both majors, write %s and create the two tags locally.\n' "${out}"
    manual_steps
    exit 0
fi

# ---- the tool that signs and checks the sums, and the key, before the first build -------------------------
# The tool and the verifier of kingres/verifier are built from the commit of kingres-18 (not from the working tree); the key is read once, so that a
# key that cannot be used is found now and not after the builds.
tool_dir="${tmp}/tools"
mkdir -p "${tool_dir}"
rel_tool="${KINGRES_REL_TOOL:-}"
rel_verify="${KINGRES_REL_VERIFY:-}"
if [ -z "${rel_tool}" ] || [ -z "${rel_verify}" ]; then
    command -v go >/dev/null || die "go is not on the PATH: it builds kingres-release-tool and kingres-verify, which sign and check the checksums (nothing was built or tagged)"
    g archive --format=tar "${actual18}" kingres/verifier | tar -x -C "${tool_dir}" || die "cannot take kingres/verifier from ${actual18:0:12}"
    ( cd "${tool_dir}/kingres/verifier" && GOTOOLCHAIN=local GOFLAGS=-mod=readonly CGO_ENABLED=0 go build -trimpath -o "${tool_dir}/kingres-release-tool" ./cmd/kingres-release-tool \
        && GOTOOLCHAIN=local GOFLAGS=-mod=readonly CGO_ENABLED=0 go build -trimpath -o "${tool_dir}/kingres-verify" ./cmd/kingres-verify ) \
        || die "cannot build the release tool and the verifier from kingres/verifier (nothing was built or tagged)"
    rel_tool="${rel_tool:-${tool_dir}/kingres-release-tool}"
    rel_verify="${rel_verify:-${tool_dir}/kingres-verify}"
fi
pubkeys=()
for kf in "${key_files[@]}"; do
    pk="$("${rel_tool}" pub --key-file "${kf}" 2>/dev/null | sed -n 's/^public key:  //p' || true)"
    [ -n "${pk}" ] || die "the key file ${kf} is not a release key (the file that kingres-release-tool keygen made, mode 0600; nothing was built or tagged)"
    printf 'Release key: %s\n' "${pk}"
    pubkeys+=("${pk}")
done
pubkey="${pubkeys[0]}"
pubkey_list="$(printf '%s, ' "${pubkeys[@]}" | sed 's/, $//')"
key_args=()
for kf in "${key_files[@]}"; do key_args+=(--key-file "${kf}"); done

# What the upgrade from the console needs of this release (phase 19, increment R1), read from the commit of kingres-18 and not from the working tree: the key directory that
# the packages ship (checked with the code of the helper: a directory that passes is one that the helper loads, and every key that signs is in it and not retired), the
# schema version of the system database (the highest migration), the version of the internal API and the preload list of this release and of the previous one.
src_dir="${tmp}/src"
mkdir -p "${src_dir}"
g archive --format=tar "${actual18}" "${keys_dir_rel}" "${manifest_in_rel}" kingres/control-plane/internal/sysdb/migrations kingres/control-plane/internal/internalapi/internalapi.go \
    kingres/control-plane/internal/instance/render.go | tar -x -C "${src_dir}" 2>/dev/null \
    || die "cannot take the key directory, the manifest input and the version files from ${actual18:0:12} (nothing was built or tagged)"
"${rel_tool}" keys-check --dir "${src_dir}/${keys_dir_rel}" "${key_args[@]}" || die "the key directory ${keys_dir_rel} does not pass keys-check, or a key that signs this release is not in it (nothing was built or tagged)"
sysdb_version="$(ls "${src_dir}/kingres/control-plane/internal/sysdb/migrations" | sed -n 's/^\([0-9]\{4\}\)_.*/\1/p' | sort -n | tail -1)"
[ -n "${sysdb_version}" ] || die "no migration found in kingres/control-plane/internal/sysdb/migrations (nothing was built or tagged)"
sysdb_version=$((10#${sysdb_version}))
internal_version="$(sed -n 's/^const Version = "\([0-9]\{1,4\}\)"$/\1/p' "${src_dir}/kingres/control-plane/internal/internalapi/internalapi.go")"
[ -n "${internal_version}" ] || die "internalapi.Version is not a number in internalapi.go (nothing was built or tagged)"
# the previous release: the newest tag kingres-<X.Y.Z>-pg18 below this version (version order); none on the first release
prev_tag=""
while read -r t; do
    v="${t#kingres-}"; v="${v%-pg18}"
    if [ "$(printf '%s\n%s\n' "${v}" "${version}" | sort -V | head -1)" = "${v}" ] && [ "${v}" != "${version}" ]; then prev_tag="${t}"; fi
done < <(g tag --list 'kingres-[0-9]*-pg18' | sort -V)
preload_changes=false
preload_old=""
if [ -n "${prev_tag}" ]; then
    preload_old="${tmp}/render-previous.go"
    if g show "${prev_tag}:kingres/control-plane/internal/instance/render.go" >"${preload_old}" 2>/dev/null; then
        dir="$("${rel_tool}" preload-diff --old "${preload_old}" --new "${src_dir}/kingres/control-plane/internal/instance/render.go")" || die "cannot compare the preload list with ${prev_tag} (nothing was built or tagged)"
        if [ "${dir}" != none ]; then preload_changes=true; fi
        printf 'Preload list against %s: %s\n' "${prev_tag}" "${dir}"
    else
        preload_old=""
        die "${prev_tag} has no preload list in kingres/control-plane/internal/instance/render.go: the comparison cannot be made (nothing was built or tagged)"
    fi
elif [ "${first_release}" -eq 1 ]; then
    printf 'NOTE: --first-release: there is no earlier release tag, so the preload list is not compared; the manifest says it does not change\n'
else
    die "no earlier release tag kingres-<x.y.z>-pg18 below ${version} was found, so the preload list cannot be compared with the previous release: fetch the tags, or give --first-release if this is the first release (nothing was built or tagged)"
fi

# ---- the source archives of the bundled extensions, before the first build ---------------------------------
# The pinned archives (the url and the SHA-256 of kingres/extensions/<project>/source.yaml of each commit) are fetched ONCE here into a cache outside the repository
# (KINGRES_EXT_CACHE, default ${XDG_CACHE_HOME:-$HOME/.cache}/kingres/ext-sources) and checked, so that no build below depends on a download at the moment it runs: the
# image and RPM builds get them through their build context, the host build of build.sh reads the cache and may not download (KINGRES_EXT_NO_DOWNLOAD=1).  When the
# network is down and an archive is missing, the release stops here, before anything is built, and says which file to put where (docs/dev/building-extensions.md,
# "Fetching the sources before the build").
printf '\n==> the source archives of the bundled extensions\n'
for m in 18 19; do
    want="actual${m}"
    rm -rf "${tmp}/extsrc-${m}"
    mkdir -p "${tmp}/extsrc-${m}/kingres/extensions"
    if [ -n "$(g ls-tree --name-only "${!want}" -- kingres/extensions)" ]; then
        g archive --format=tar "${!want}" kingres/extensions | tar -x -C "${tmp}/extsrc-${m}" || die "cannot take kingres/extensions from the commit of PostgreSQL ${m} (nothing was built or tagged)"
    fi
    ext_cache_dir="$("${fetch_sh}" --ext-root "${tmp}/extsrc-${m}/kingres/extensions" --major "${m}" ${KINGRES_EXT_CACHE:+--cache "${KINGRES_EXT_CACHE}"} | tail -n 1)" ||
        die "the source archives of the bundled extensions for PostgreSQL ${m} are not in the cache and could not be fetched (nothing was built or tagged)"
done
export KINGRES_EXT_CACHE="${ext_cache_dir}" KINGRES_EXT_NO_DOWNLOAD=1

# release verify and the sums tool refuse a file above this size (release.MaxFile of kingres/verifier): a file that large is found right after it is
# built, not after the signing, and the message says why.
max_file_bytes=1073741824
check_size() { # FILE
    local n
    n="$(wc -c <"$1" | tr -d ' ')"
    if [ "${n}" -gt "${max_file_bytes}" ]; then
        die "$1 has ${n} bytes: kingres-verify release verify refuses a file above ${max_file_bytes} bytes, so it could not be listed in the signed sums (nothing was tagged)"
    fi
}

# ---- the builds ---------------------------------------------------------------
mkdir -p "${out}" "${work}"
out="$(cd "${out}" && pwd)"
work="$(cd "${work}" && pwd)"
sums_files=()
artifact_lines=""
# The change data capture packages (phase 25): the runner (a Java program with the jars of cdc/runner/cdc-runner.lock) is built ONCE, the Java runtime is one pinned
# archive (CDC_JRE_URL and its SHA-256 in build/versions.env), and every package of every major and target carries the same runner and the same runtime.
cdc_runner_dir=""
cdc_jre=""
if [ "${skip_cdc}" -eq 0 ]; then
    printf '\n==> change data capture: the runner and the Java runtime (shared by every cdc package and image)\n'
    cdc_runner_dir="${work}/cdc-runner"
    rm -rf "${cdc_runner_dir}" "${work}/cdc-runner-work"
    "${cdc_runner_sh}" --out "${cdc_runner_dir}" --work "${work}/cdc-runner-work" || die "the runner of the change data capture package was not built (nothing was tagged)"
    [ -f "${cdc_runner_dir}/kingres-cdc-runner.jar" ] || die "build-runner.sh did not produce ${cdc_runner_dir}/kingres-cdc-runner.jar (nothing was tagged)"
    cdc_jre="${KINGRES_REL_CDC_JRE:-}"
    if [ -z "${cdc_jre}" ]; then
        cdc_url="$(sed -n 's/^CDC_JRE_URL=//p' "${pkg}/build/versions.env")"
        cdc_sha="$(sed -n 's/^CDC_JRE_SHA256_X64=//p' "${pkg}/build/versions.env")"
        [ -n "${cdc_url}" ] && [ -n "${cdc_sha}" ] || die "build/versions.env has no CDC_JRE_URL or CDC_JRE_SHA256_X64"
        mkdir -p "${work}/cdc-jre"
        cdc_jre="${work}/cdc-jre/$(basename "${cdc_url}")"
        if [ ! -f "${cdc_jre}" ] || [ "$(sha256sum "${cdc_jre}" | cut -d' ' -f1)" != "${cdc_sha}" ]; then
            command -v curl >/dev/null || die "curl is not on the PATH: it downloads the Java runtime of the change data capture package (or give KINGRES_REL_CDC_JRE)"
            curl -fsSL --retry 3 -o "${cdc_jre}.part" "${cdc_url}" || die "the Java runtime ${cdc_url} cannot be downloaded (nothing was tagged)"
            mv "${cdc_jre}.part" "${cdc_jre}"
        fi
    fi
    [ -f "${cdc_jre}" ] || die "the Java runtime archive ${cdc_jre} does not exist"
fi
for m in 18 19; do
    want="actual${m}"
    sha="${!want}"
    deb="deb${m}"
    img="img${m}"
    mkdir -p "${out}/pg${m}"
    # The bundled third-party extensions are built ONCE, in the image (the pinned builder: dated Ubuntu snapshot, unprivileged user, registry digests), and the Debian package
    # carries those same files. So with images the image is built first, its extension tree is taken out of it, and build.sh stages that tree (--prebuilt-extensions) instead of
    # building the extensions on this machine, whose compiler could differ. An image that says it is unpinned (the label, or the marker in its BUILD-INFO or SBOMs) is refused.
    ext_args=()
    if [ "${skip_images}" -eq 0 ]; then
        printf '\n==> PostgreSQL %s: container image %s (first: its extension files go into the other packages)\n' "${m}" "${!img}"
        "${image_sh}" --rev "${sha}" --tag "${!img}"
        imgf="imgf${m}"
        "${image_sh}" --rev "${sha}" --tag "${!imgf}" --variant full
        labelf="$("${docker_cmd}" inspect --format '{{ index .Config.Labels "org.kingres.extensions.unpinned" }}' "${!imgf}")" || die "cannot read the labels of ${!imgf}"
        [ -z "${labelf}" ] || die "the image ${!imgf} says its extensions are unpinned (label org.kingres.extensions.unpinned=${labelf}): it is not a release (nothing was tagged)"
        label="$("${docker_cmd}" inspect --format '{{ index .Config.Labels "org.kingres.extensions.unpinned" }}' "${!img}")" || die "cannot read the labels of ${!img}"
        [ -z "${label}" ] || die "the image ${!img} says its extensions are unpinned (label org.kingres.extensions.unpinned=${label}): it is not a release (nothing was tagged)"
        rm -rf "${work}/pg${m}-ext"
        "${extract_sh}" "${!img}" "${work}/pg${m}-ext" || die "the extension files cannot be taken out of ${!img} (nothing was tagged)"
        ext_args=(--prebuilt-extensions "${work}/pg${m}-ext")
    else
        printf '\nNOTE: without images the extensions are built on this machine and must match the digests of the registry (a different compiler than the image'"'"'s fails the check).\n'
    fi
    # HOOK for the RPM: it needs its own build of the extensions on EL9 (KINGRES_PLATFORM=el9-x86_64) and its own digest set in the registry (docs/dev/building-extensions.md,
    # "One set of digests per platform"); the files of the image cannot be copied into it (another glibc). rpm/build-rpm.sh does that build; nothing here changes for it.
    printf '\n==> PostgreSQL %s: build from %s\n' "${m}" "${sha:0:12}"
    "${build_sh}" --rev "${sha}" --work "${work}/pg${m}" "${ext_args[@]}"
    refuse_unpinned "${work}/pg${m}"
    printf '\n==> PostgreSQL %s: Debian package\n' "${m}"
    "${deb_sh}" --work "${work}/pg${m}" --out "${out}/pg${m}" --revision "${revision}"
    [ -f "${out}/pg${m}/${!deb}" ] || die "build-deb.sh did not produce ${out}/pg${m}/${!deb}"
    check_size "${out}/pg${m}/${!deb}"
    sums_files+=("pg${m}/${!deb}")
    artifact_lines="${artifact_lines}- \`pg${m}/${!deb}\`"$'\n'
    for n in plpython plperl jit dev; do
        of="kingres-${n}_${version}+pg${m}-${revision}_amd64.deb"
        [ -f "${out}/pg${m}/${of}" ] || die "build-deb.sh did not produce ${out}/pg${m}/${of} (the optional packages of phase 16)"
        check_size "${out}/pg${m}/${of}"
        sums_files+=("pg${m}/${of}")
        artifact_lines="${artifact_lines}- \`pg${m}/${of}\` (the optional package $(optional_label "${n}"); install it with the main package, see the upgrade guide)"$'\n'
    done
    if [ "${skip_cdc}" -eq 0 ]; then
        printf '\n==> PostgreSQL %s: change data capture package (Debian)\n' "${m}"
        cdcf="$(cdc_deb_file "${m}")"
        rm -rf "${work}/pg${m}-cdc"
        "${cdc_deb_sh}" --runner "${cdc_runner_dir}" --jre-archive "${cdc_jre}" --version "${version}" --pg-major "${m}" --revision "${revision}" --out "${work}/pg${m}-cdc" || die "build-cdc-deb.sh failed for PostgreSQL ${m}"
        [ -f "${work}/pg${m}-cdc/${cdcf}" ] || die "build-cdc-deb.sh did not produce ${work}/pg${m}-cdc/${cdcf}"
        cp "${work}/pg${m}-cdc/${cdcf}" "${out}/pg${m}/${cdcf}"
        check_size "${out}/pg${m}/${cdcf}"
        sums_files+=("pg${m}/${cdcf}")
        artifact_lines="${artifact_lines}- \`pg${m}/${cdcf}\` (change data capture from MySQL, MariaDB, SQL Server, Oracle and Db2: the package \`kingres-cdc\`, with its own Java runtime; install it with the main package of the same version)"$'\n'
    fi
    if [ "${skip_debt}" -eq 0 ]; then
        for i in "${!debt_targets[@]}"; do
            t="${debt_targets[$i]}"
            debf="$(debt_file "${m}" "${i}")"
            printf '\n==> PostgreSQL %s: Debian package for %s (%s), built in a container of that release\n' "${m}" "${t}" "${debt_dists[$i]}"
            # The builder writes more than the package (the dependency list, its own checksums): into a work directory of its own, so that only the package reaches the release.
            rm -rf "${work}/pg${m}-deb-${t}"
            "${debt_sh}" --target "${t}" --rev "${sha}" --out "${work}/pg${m}-deb-${t}" --revision "${revision}"
            [ -f "${work}/pg${m}-deb-${t}/${debf}" ] || die "build-deb-target.sh did not produce ${work}/pg${m}-deb-${t}/${debf}"
            cp "${work}/pg${m}-deb-${t}/${debf}" "${out}/pg${m}/${debf}"
            check_size "${out}/pg${m}/${debf}"
            sums_files+=("pg${m}/${debf}")
            artifact_lines="${artifact_lines}- \`pg${m}/${debf}\` ($(target_label "${t}"); \`apt install ./${debf}\`)"$'\n'
            for n in plpython plperl jit dev; do
                of="kingres-${n}_${version}+pg${m}-${revision}${debt_dists[$i]}_amd64.deb"
                [ -f "${work}/pg${m}-deb-${t}/${of}" ] || die "build-deb-target.sh did not produce ${work}/pg${m}-deb-${t}/${of}"
                cp "${work}/pg${m}-deb-${t}/${of}" "${out}/pg${m}/${of}"
                check_size "${out}/pg${m}/${of}"
                sums_files+=("pg${m}/${of}")
                artifact_lines="${artifact_lines}- \`pg${m}/${of}\` ($(target_label "${t}"); the optional package $(optional_label "${n}"))"$'\n'
            done
            if [ "${skip_cdc}" -eq 0 ]; then
                # the package has no code of the target, but its version must be the main package's (the exact dependency), so it is made again with the suffix of the target
                cdcf="$(cdc_deb_file "${m}" "${debt_dists[$i]}")"
                rm -rf "${work}/pg${m}-cdc-${t}"
                "${cdc_deb_sh}" --runner "${cdc_runner_dir}" --jre-archive "${cdc_jre}" --version "${version}" --pg-major "${m}" --revision "${revision}${debt_dists[$i]}" --out "${work}/pg${m}-cdc-${t}" || die "build-cdc-deb.sh failed for PostgreSQL ${m} and ${t}"
                [ -f "${work}/pg${m}-cdc-${t}/${cdcf}" ] || die "build-cdc-deb.sh did not produce ${work}/pg${m}-cdc-${t}/${cdcf}"
                cp "${work}/pg${m}-cdc-${t}/${cdcf}" "${out}/pg${m}/${cdcf}"
                check_size "${out}/pg${m}/${cdcf}"
                sums_files+=("pg${m}/${cdcf}")
                artifact_lines="${artifact_lines}- \`pg${m}/${cdcf}\` ($(target_label "${t}"); the change data capture package \`kingres-cdc\`)"$'\n'
            fi
        done
    fi
    if [ "${skip_rpm}" -eq 0 ]; then
        for i in "${!rpm_targets[@]}"; do
            t="${rpm_targets[$i]}"
            rpmf="$(rpm_file "${m}" "${i}")"
            printf '\n==> PostgreSQL %s: RPM for %s (%s), built in a container of that target\n' "${m}" "${t}" "${rpm_dists[$i]}"
            # The builder writes more than the package (the dependency list, the rpmlint output, its own
            # checksums): into a work directory of its own, so that only the package reaches the release.
            rm -rf "${work}/pg${m}-rpm-${t}"
            "${rpm_sh}" --target "${t}" --rev "${sha}" --out "${work}/pg${m}-rpm-${t}" --revision "${revision}"
            [ -f "${work}/pg${m}-rpm-${t}/${rpmf}" ] || die "build-rpm.sh did not produce ${work}/pg${m}-rpm-${t}/${rpmf}"
            cp "${work}/pg${m}-rpm-${t}/${rpmf}" "${out}/pg${m}/${rpmf}"
            check_size "${out}/pg${m}/${rpmf}"
            sums_files+=("pg${m}/${rpmf}")
            artifact_lines="${artifact_lines}- \`pg${m}/${rpmf}\` ($(target_label "${t}"); \`dnf install ./${rpmf}\`)"$'\n'
            for n in plpython plperl jit devel; do
                of="kingres-pg${m}-${n}-${rpm_version}-${revision}${rpm_dists[$i]}.x86_64.rpm"
                [ -f "${work}/pg${m}-rpm-${t}/${of}" ] || die "build-rpm.sh did not produce ${work}/pg${m}-rpm-${t}/${of}"
                cp "${work}/pg${m}-rpm-${t}/${of}" "${out}/pg${m}/${of}"
                check_size "${out}/pg${m}/${of}"
                sums_files+=("pg${m}/${of}")
                artifact_lines="${artifact_lines}- \`pg${m}/${of}\` ($(target_label "${t}"); the optional package $(optional_label "${n}"))"$'\n'
            done
            if [ "${skip_cdc}" -eq 0 ]; then
                cdcf="$(cdc_rpm_file "${m}" "${i}")"
                rm -rf "${work}/pg${m}-cdc-rpm-${t}"
                "${cdc_rpm_sh}" --target "${t}" --runner "${cdc_runner_dir}" --jre-archive "${cdc_jre}" --version "${version}" --pg-major "${m}" --revision "${revision}" --out "${work}/pg${m}-cdc-rpm-${t}" || die "build-cdc-rpm.sh failed for PostgreSQL ${m} and ${t}"
                [ -f "${work}/pg${m}-cdc-rpm-${t}/${cdcf}" ] || die "build-cdc-rpm.sh did not produce ${work}/pg${m}-cdc-rpm-${t}/${cdcf}"
                cp "${work}/pg${m}-cdc-rpm-${t}/${cdcf}" "${out}/pg${m}/${cdcf}"
                check_size "${out}/pg${m}/${cdcf}"
                sums_files+=("pg${m}/${cdcf}")
                artifact_lines="${artifact_lines}- \`pg${m}/${cdcf}\` ($(target_label "${t}"); the change data capture package \`kingres-pg${m}-cdc\`)"$'\n'
            fi
        done
    fi
    if [ "${skip_images}" -eq 0 ]; then
        tarball="kingres-${version}-pg${m}-image.tar.gz"
        "${docker_cmd}" save "${!img}" | gzip -n >"${out}/pg${m}/${tarball}"
        [ -s "${out}/pg${m}/${tarball}" ] || die "docker save wrote nothing for ${!img}"
        check_size "${out}/pg${m}/${tarball}"
        sums_files+=("pg${m}/${tarball}")
        artifact_lines="${artifact_lines}- \`pg${m}/${tarball}\` (\`docker load\`, image \`${!img}\`)"$'\n'
        tarball_full="kingres-${version}-pg${m}-image-full.tar.gz"
        "${docker_cmd}" save "${!imgf}" | gzip -n >"${out}/pg${m}/${tarball_full}"
        [ -s "${out}/pg${m}/${tarball_full}" ] || die "docker save wrote nothing for ${!imgf}"
        check_size "${out}/pg${m}/${tarball_full}"
        sums_files+=("pg${m}/${tarball_full}")
        artifact_lines="${artifact_lines}- \`pg${m}/${tarball_full}\` (\`docker load\`, image \`${!imgf}\` with PL/Python, PL/Perl and JIT)"$'\n'
        if [ "${skip_cdc}" -eq 0 ]; then
            imgc="imgc${m}"
            printf '\n==> PostgreSQL %s: change data capture image %s (on top of %s)\n' "${m}" "${!imgc}" "${!img}"
            "${cdc_image_sh}" --deb "${out}/pg${m}/$(cdc_deb_file "${m}")" --base "${!img}" --tag "${!imgc}" || die "build-cdc-image.sh failed for ${!imgc}"
            label="$("${docker_cmd}" inspect --format '{{ index .Config.Labels "org.kingres.extensions.unpinned" }}' "${!imgc}")" || die "cannot read the labels of ${!imgc}"
            [ -z "${label}" ] || die "the image ${!imgc} says its extensions are unpinned (label org.kingres.extensions.unpinned=${label}): it is not a release (nothing was tagged)"
            tarball_cdc="kingres-${version}-pg${m}-image-cdc.tar.gz"
            "${docker_cmd}" save "${!imgc}" | gzip -n >"${out}/pg${m}/${tarball_cdc}"
            [ -s "${out}/pg${m}/${tarball_cdc}" ] || die "docker save wrote nothing for ${!imgc}"
            check_size "${out}/pg${m}/${tarball_cdc}"
            sums_files+=("pg${m}/${tarball_cdc}")
            artifact_lines="${artifact_lines}- \`pg${m}/${tarball_cdc}\` (\`docker load\`, image \`${!imgc}\` with the change data capture runner)"$'\n'
        fi
    fi
done
if [ -n "${dropped_deb_notes}" ]; then
    printf '\nWARNING: Debian targets dropped on purpose (--drop-deb-target): %s\n' "${dropped_deb_notes}"
    artifact_lines="${artifact_lines}- Debian targets **dropped on purpose** for this release (--drop-deb-target): ${dropped_deb_notes}"$'\n'
fi
if [ -n "${noext_deb_notes}" ]; then
    artifact_lines="${artifact_lines}- Debian targets that ship **without** pgvector, pg_cron and pgaudit for this release (--deb-without-extensions): ${noext_deb_notes}"$'
'
fi
if [ -n "${noext_notes}" ]; then
    artifact_lines="${artifact_lines}- RPM targets that ship **without** pgvector, pg_cron and pgaudit for this release (--rpm-without-extensions): ${noext_notes}"$(printf "
_")
    artifact_lines="${artifact_lines%_}"
fi
if [ -n "${dropped_notes}" ]; then
    printf '
WARNING: RPM targets dropped on purpose (--drop-rpm-target): %s
' "${dropped_notes}"
    artifact_lines="${artifact_lines}- RPM targets **dropped on purpose** for this release (--drop-rpm-target): ${dropped_notes}"$'
'
fi
if [ "${skip_rpm}" -eq 1 ]; then
    printf '\nSKIPPED: RPMs (--skip-rpm). Nothing in %s is an RPM.\n' "${out}"
    artifact_lines="${artifact_lines}- RPMs: **not built** for this release (the build machine has no Docker)."$'\n'
fi
if [ "${skip_debt}" -eq 1 ]; then
    printf '\nSKIPPED: Debian packages of the targets (--skip-deb-targets, or --skip-rpm). Nothing in %s is a Debian 12 or 13 package.\n' "${out}"
    artifact_lines="${artifact_lines}- Debian packages for Debian 12 and 13: **not built** for this release (the build machine has no Docker, or --skip-deb-targets)."$'\n'
fi
if [ "${skip_cdc}" -eq 1 ]; then
    printf '\nSKIPPED: change data capture (--skip-cdc). Nothing in %s is a kingres-cdc package or a -cdc image.\n' "${out}"
    artifact_lines="${artifact_lines}- Change data capture packages and images (\`kingres-cdc\`, \`kingres-pgNN-cdc\`, \`-cdc\` images): **not built** for this release (--skip-cdc)."$'\n'
fi
if [ "${skip_images}" -eq 1 ]; then
    printf '\nSKIPPED: container images (--skip-images). Nothing in %s is an image.\n' "${out}"
    artifact_lines="${artifact_lines}- Container images: **not built** for this release (the build machine has no Docker)."$'\n'
fi

# ---- the upgrade manifest (phase 19) -----------------------------------------------
# kingres-upgrade-<version>.json is made from the files that were just built and from the hand written part in the tree, listed in the signed sums (so the
# signature covers it), and checked: the tool reads it back as a program that upgrades from it would, and the preload flag is compared with the lists of the
# previous release. It reaches the output directory together with the sums.
manifest_dir="${tmp}/manifest"
mkdir -p "${manifest_dir}"
manifest_name="kingres-upgrade-${version}.json"
manifest_path="${manifest_dir}/${manifest_name}"
pkg_paths=()
for f in "${sums_files[@]}"; do
    # The change data capture packages (phase 25) are not part of the set the console upgrade installs. From 0.5.0 the manifest names the MAIN package of each platform only (the
    # optional packages of phase 16 are new in 0.5.0, so no earlier node has one installed): the legacy sums file that a 0.4.x node reads (below) must stay within 32 lines of a signed note.
    # The Debian packages of the targets (+debNN) are not listed in the upgrade manifest of 0.4.0 (ADR 0076): a 0.3.x node reads a manifest strictly and refuses one with a platform
    # key it does not know (deb12-amd64), so listing them would break the console upgrade of every 0.3.x node to 0.4.0, and a Debian node of 0.4.0 has no earlier Debian
    # release to upgrade from.  The parsers, the platform detection and this tool already know the keys; remove this filter in the first release after 0.4.0.
    case "${f}" in */kingres-cdc_*|*/kingres-pg[0-9][0-9]-cdc-*) ;; *+deb[0-9]*_amd64.deb) ;; */kingres-plpython_*|*/kingres-plperl_*|*/kingres-jit_*|*/kingres-dev_*|*/kingres-pg[0-9][0-9]-plpython-*|*/kingres-pg[0-9][0-9]-plperl-*|*/kingres-pg[0-9][0-9]-jit-*|*/kingres-pg[0-9][0-9]-devel-*) ;; *.deb|*.rpm) pkg_paths+=("${out}/${f}") ;; esac
done
"${rel_tool}" manifest --in "${src_dir}/${manifest_in_rel}" --out "${manifest_path}" --version "${version}" --sysdb-version "${sysdb_version}" \
    --internal-version "${internal_version}" --preload-changes "${preload_changes}" "${pkg_paths[@]}" \
    || die "cannot write the upgrade manifest ${manifest_name} (nothing was tagged)"
if [ -n "${preload_old}" ]; then
    "${rel_tool}" preload-check --manifest "${manifest_path}" --old "${preload_old}" --new "${src_dir}/kingres/control-plane/internal/instance/render.go" \
        || die "the upgrade manifest and the preload lists disagree (nothing was tagged)"
fi

# ---- checksums, signed, in parts --------------------------------------------------
# A signed note holds at most 32 lines of text (signednote.MaxTextLines of kingres/verifier; the verifiers that are published check with that limit, so it is not
# raised), so the checksums are not one list: they are split into parts, each a self-contained sums file with its own signed note, verified with the unchanged command
# `kingres-verify release verify --sums <part> --note <part>.note`. The parts, by the plain names of the files (both majors keep their own, so a part stays short):
#   kingres-SHA256SUMS-pgNN-deb     every .deb of the major (Ubuntu, the Debian targets, the optional packages, kingres-cdc)
#   kingres-SHA256SUMS-pgNN-rpm     every .rpm of the major (every RPM target, the optional packages, the cdc package)
#   kingres-SHA256SUMS-pgNN-image   every image archive of the major (plain, -full, -cdc)
#   kingres-SHA256SUMS-manifest     the upgrade manifest kingres-upgrade-<version>.json
# Every file of the release is in exactly one part (a file that fits no part is refused), a part that would hold more than 32 lines is refused before anything is signed,
# and a part without files is not written. The names differ from the verifier's (kingres-verify-SHA256SUMS), which is on the same page. There is no single
# kingres-SHA256SUMS any more.
sums_part_of() {  # the part of a release file ($1: pgNN/<name>, or the name of the manifest)
    case "$1" in
        "${manifest_name}") printf 'manifest' ;;
        pg[0-9][0-9]/*.deb) printf '%s-deb' "${1%%/*}" ;;
        pg[0-9][0-9]/*.rpm) printf '%s-rpm' "${1%%/*}" ;;
        pg[0-9][0-9]/*.tar.gz) printf '%s-image' "${1%%/*}" ;;
        *) die "the file ${1} fits no part of the signed checksums (kingres-SHA256SUMS-pgNN-deb, -rpm, -image, -manifest): add it to sums_part_of of release.sh" ;;
    esac
}
sums_prefix="kingres-SHA256SUMS"
sums_tmp="${tmp}/sums"
mkdir -p "${sums_tmp}"
check_dir="${tmp}/check"
mkdir -p "${check_dir}"
for f in "${sums_files[@]}"; do ln -s "${out}/${f}" "${check_dir}/$(basename "${f}")"; done
ln -s "${manifest_path}" "${check_dir}/${manifest_name}"
# group the files: part_members[<part>] holds the paths, one per line
declare -A part_members=()
part_order=()
for f in "${sums_files[@]}" "${manifest_name}"; do
    p="$(sums_part_of "${f}")"
    if [ -z "${part_members[${p}]:-}" ]; then part_order+=("${p}"); fi
    if [ "${f}" = "${manifest_name}" ]; then path="${manifest_path}"; else path="${out}/${f}"; fi
    part_members[${p}]+="${path}"$'\n'
done
parts_total=0
for p in "${part_order[@]}"; do
    n="$(printf '%s' "${part_members[${p}]}" | grep -c '')"
    [ "${n}" -le "${max_part_lines}" ] || die "the part ${sums_prefix}-${p} would list ${n} files; a signed note holds at most ${max_part_lines} lines of text (kingres/verifier, signednote.MaxTextLines, which is not raised): split that kind in sums_part_of of release.sh (nothing was signed or tagged)"
    parts_total=$((parts_total + n))
done
[ "${parts_total}" -eq $(( ${#sums_files[@]} + 1 )) ] || die "the parts list ${parts_total} files, the release has $(( ${#sums_files[@]} + 1 )): a file is in no part or in two (nothing was signed or tagged)"
all_sums="${tmp}/all-sums"   # the parts together, only to check the manifest against every package it names; it is not signed and not published
: >"${all_sums}"
for p in "${part_order[@]}"; do
    sums_name="${sums_prefix}-${p}"
    mapfile -t members < <(printf '%s' "${part_members[${p}]}")
    "${rel_tool}" sums --out "${sums_tmp}/${sums_name}" "${members[@]}" || die "cannot write the checksums ${sums_name}"
    ( cd "${check_dir}" && sha256sum -c "${sums_tmp}/${sums_name}" >/dev/null ) || die "sha256sum does not accept the sums ${sums_name} that were just written"
    "${rel_tool}" sign "${key_args[@]}" --sums "${sums_tmp}/${sums_name}" --out "${sums_tmp}/${sums_name}.note" || die "cannot sign the checksums ${sums_name}"
    verify_args=()
    for path in "${members[@]}"; do verify_args+=(--binary "${path}"); done
    for pk in "${pubkeys[@]}"; do
        "${rel_verify}" release verify --sums "${sums_tmp}/${sums_name}" --note "${sums_tmp}/${sums_name}.note" --key "${pk}" "${verify_args[@]}" >/dev/null \
            || die "the signed note ${sums_name}.note that was just made does not verify with the key ${pk}"
    done
    cat "${sums_tmp}/${sums_name}" >>"${all_sums}"
done
[ "$(cut -d' ' -f3- "${all_sums}" | sort | uniq -d | wc -l)" -eq 0 ] || die "a file is listed in two parts of the checksums (nothing was signed or tagged)"
"${rel_tool}" manifest-verify --manifest "${manifest_path}" --sums "${all_sums}" >/dev/null || die "the upgrade manifest does not verify against the sums that were just written"
# The legacy sums of each major, for the nodes of 0.4.x. Their console upgrade (the code of 0.4.1) reads ONE file, kingres-SHA256SUMS, with its note, from the release page of its own
# major, verifies the note (at most 32 lines), checks the manifest against it and then needs every file the manifest names for that major to be listed there. So for each major
# the script also writes a kingres-SHA256SUMS of its own: the manifest and exactly the packages the manifest names for that major (the main packages: that is why the manifest of
# 0.5.0 lists no optional package). The two files have the same name and different contents, so they are written into ${out}/legacy/pgNN/ and go to the page of that major only;
# a node of 0.5.0 or later ignores them when the page has the parts. Refused when one would exceed 32 lines.
legacy_dirs=()
for m in 18 19; do
    ldir="${sums_tmp}/legacy/pg${m}"
    mkdir -p "${ldir}"
    lmembers=("${manifest_path}")
    for path in "${pkg_paths[@]}"; do case "${path}" in "${out}/pg${m}/"*) lmembers+=("${path}") ;; esac; done
    [ "${#lmembers[@]}" -le "${max_part_lines}" ] || die "the legacy ${sums_prefix} of PostgreSQL ${m} would list ${#lmembers[@]} files; a signed note holds at most ${max_part_lines} lines of text (nothing was signed or tagged)"
    "${rel_tool}" sums --out "${ldir}/${sums_prefix}" "${lmembers[@]}" || die "cannot write the legacy checksums of PostgreSQL ${m}"
    ( cd "${check_dir}" && sha256sum -c "${ldir}/${sums_prefix}" >/dev/null ) || die "sha256sum does not accept the legacy sums of PostgreSQL ${m}"
    "${rel_tool}" sign "${key_args[@]}" --sums "${ldir}/${sums_prefix}" --out "${ldir}/${sums_prefix}.note" || die "cannot sign the legacy checksums of PostgreSQL ${m}"
    verify_args=()
    for path in "${lmembers[@]}"; do verify_args+=(--binary "${path}"); done
    for pk in "${pubkeys[@]}"; do
        "${rel_verify}" release verify --sums "${ldir}/${sums_prefix}" --note "${ldir}/${sums_prefix}.note" --key "${pk}" "${verify_args[@]}" >/dev/null \
            || die "the legacy signed note of PostgreSQL ${m} that was just made does not verify with the key ${pk}"
    done
    legacy_dirs+=("${m}")
done
# the sums and the notes reach the output directory only now: a failure above leaves no set that looks complete
for p in "${part_order[@]}"; do mv "${sums_tmp}/${sums_prefix}-${p}" "${sums_tmp}/${sums_prefix}-${p}.note" "${out}/"; done
mv "${manifest_path}" "${out}/"
for m in "${legacy_dirs[@]}"; do mkdir -p "${out}/legacy/pg${m}" && mv "${sums_tmp}/legacy/pg${m}/${sums_prefix}" "${sums_tmp}/legacy/pg${m}/${sums_prefix}.note" "${out}/legacy/pg${m}/"; done
for p in "${part_order[@]}"; do
    printf '\n%s-%s (signed in %s-%s.note by the release key %s):\n' "${sums_prefix}" "${p}" "${sums_prefix}" "${p}" "${pubkey_list}"
    cat "${out}/${sums_prefix}-${p}"
done

# ---- release notes --------------------------------------------------------------
changelog_file="${tmp}/changelog-section"
printf '%s\n' "${section}" >"${changelog_file}"
checks_out="${tmp}/checks"
{
    printf '| Major | Check | Result | Commit |\n|---|---|---|---|\n'
    while read -r c m k r _; do
        [ -n "${c}" ] || continue
        printf '| %s | %s | %s | %s |\n' "${m}" "${k}" "${r}" "${c:0:12}"
    done <<<"${checks_lines}"
} >"${checks_out}"
artifacts_file="${tmp}/artifacts"
{
    printf '%s\n' "${artifact_lines}"
    sums_list=""
    for p in "${part_order[@]}"; do sums_list="${sums_list}\`${sums_prefix}-${p}\` and \`${sums_prefix}-${p}.note\`, "; done
    sums_list="${sums_list%, }"
    printf '%s\n' "- The checksums of all the files above by their plain names, signed in **parts** (a signed note holds at most 32 lines): ${sums_list}. Each part is a sums file with its own signed note, made with the release key \`${pubkey}\`, and lists the files of one major and one kind (\`-pgNN-deb\`, \`-pgNN-rpm\`, \`-pgNN-image\`) or the upgrade manifest (\`-manifest\`); every file is in exactly one part. \`sha256sum -c --ignore-missing kingres-SHA256SUMS-<part>\` in the folder that holds the files checks a part, and \`kingres-verify release verify --sums kingres-SHA256SUMS-<part> --note kingres-SHA256SUMS-<part>.note --key <the public key> --binary <file>\` checks a file of that part (the loop for all parts is in the verifier README). There is no single \`kingres-SHA256SUMS\` for the whole release: the page of each major also carries a \`kingres-SHA256SUMS\` and \`kingres-SHA256SUMS.note\` of its own, the legacy file that the console upgrade of a 0.4.x node reads (it lists the manifest and the main packages of that major only; it is not the checksum of the whole release). The packages and images themselves are not signed."
} >"${artifacts_file}"
notes="${out}/RELEASE-NOTES.md"
today="${release_date}"
{
    while IFS= read -r line || [ -n "${line}" ]; do
        case "${line}" in
            '@CHANGELOG@') cat "${changelog_file}" ;;
            '@ARTIFACTS@') cat "${artifacts_file}" ;;
            '@CHECKS@')    cat "${checks_out}" ;;
            *)
                line="${line//@VERSION@/${version}}"
                line="${line//@PG18_VERSION@/${pg_version18}}"
                line="${line//@PG19_VERSION@/${pg_version19}}"
                line="${line//@COMMIT18@/${actual18}}"
                line="${line//@COMMIT19@/${actual19}}"
                line="${line//@TAG18@/${tag18}}"
                line="${line//@TAG19@/${tag19}}"
                line="${line//@DATE@/${today}}"
                printf '%s\n' "${line}" ;;
        esac
    done <<<"${template}"
} >"${notes}"
printf '\nRelease notes written to %s\n' "${notes}"

# ---- the tags (local only) ------------------------------------------------------
tag_cmd=(tag -a)
if [ "${sign_tags}" -eq 1 ]; then tag_cmd=(tag -s); fi
g "${tag_cmd[@]}" "${tag18}" -m "KingresDB ${version} on PostgreSQL ${pg_version18}" "${actual18}"
g "${tag_cmd[@]}" "${tag19}" -m "KingresDB ${version} on PostgreSQL ${pg_version19}" "${actual19}"
printf 'Prepared the local tags %s (%s) and %s (%s). Nothing was pushed.\n' "${tag18}" "${actual18:0:12}" "${tag19}" "${actual19:0:12}"
manual_steps
