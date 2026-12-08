#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-deb-targets.sh
#
# Checks the Debian targets (ADR 0076) without Docker, without a build and without a package manager: deb/targets.txt (the columns, the suffix "+" and
# the target, the image pinned by digest and named like the release, the date of the snapshot), the file name that deb/build-deb-target.sh would make
# for each target and major, that deb/build-deb.sh refuses a target that is not in the list, that the Dockerfile and the test host are wired to the
# same list, and what the registry of the bundled extensions has for each target (information only: a missing set is the state before the discovery
# build, and release.sh refuses the target then).  The real proof is the build and test-deb.sh per target (kingres/packaging/README.md).
#
# Usage: test-deb-targets.sh

set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
pkg="$(cd "${here}/.." && pwd)"
src="$(cd "${pkg}/../.." && pwd)"
# shellcheck source=lib.sh
. "${here}/lib.sh"

targets="${pkg}/deb/targets.txt"
rows="$(grep -v -e '^[[:space:]]*#' -e '^[[:space:]]*$' "${targets}" || true)"
check "targets.txt has at least deb12 and deb13" bash -c 'awk "{print \$1}" <<<"$1" | tr "\n" " " | grep -q "deb12 deb13"' _ "${rows}"

note "the columns of each target"
while read -r t dist codename image snapshot extra; do
    [ -n "${t}" ] || continue
    check "${t}: five columns, nothing more" test -n "${snapshot}" -a -z "${extra}"
    check_eq "${t}: the suffix is + and the target" "+${t}" "${dist}"
    check "${t}: the target is deb and a number" bash -c '[[ "$1" =~ ^deb[0-9]+$ ]]' _ "${t}"
    check "${t}: the image is debian:${t#deb} pinned by a sha256 digest" bash -c '[[ "$1" =~ ^debian:'"${t#deb}"'@sha256:[0-9a-f]{64}$ ]]' _ "${image}"
    check "${t}: the codename is a lower-case name" bash -c '[[ "$1" =~ ^[a-z]+$ ]]' _ "${codename}"
    check "${t}: the snapshot is YYYYMMDDTHHMMSSZ" bash -c '[[ "$1" =~ ^[0-9]{8}T[0-9]{6}Z$ ]]' _ "${snapshot}"
done <<<"${rows}"
check "no target is listed twice" bash -c '[ -z "$(awk "{print \$1}" <<<"$1" | sort | uniq -d)" ]' _ "${rows}"

note "the file names"
src_info="${pkg}/build/source-info.sh"
version="$("${src_info}" "${src}" kingres_version)"
major="$("${src_info}" "${src}" pg_major)"
while read -r t dist _; do
    [ -n "${t}" ] || continue
    want="kingres_${version}+pg${major}-3${dist}_amd64.deb"
    check_eq "${t}: build-deb-target.sh --print-name" "${want}" "$(bash "${pkg}/deb/build-deb-target.sh" --context "${src}" --target "${t}" --revision 3 --print-name)"
done <<<"${rows}"
check_eq "--list-targets lists the targets of the file" "$(awk '{print $1}' <<<"${rows}")" "$(bash "${pkg}/deb/build-deb-target.sh" --context "${src}" --list-targets)"
check "an unknown target is refused by build-deb-target.sh" bash -c 'bash "$1" --context "$2" --target deb99 --print-name 2>&1 | grep -q "is not in"' _ "${pkg}/deb/build-deb-target.sh" "${src}"
check "an unknown target is refused by build-deb.sh before it looks at the work area" bash -c 'out="$(bash "$1" --target deb99 --work /nonexistent-work 2>&1 || true)"; grep -q "target deb99 is not in" <<<"${out}"' _ "${pkg}/deb/build-deb.sh"
check "a target without the revision number is refused" bash -c '! bash "$1" --context "$2" --revision x --print-name >/dev/null 2>&1' _ "${pkg}/deb/build-deb-target.sh" "${src}"

note "the wiring"
check "the Dockerfile builds on the target's platform and computes the dependencies with dpkg-shlibdeps" bash -c 'grep -q "KINGRES_PLATFORM=\"\${TARGET}\"" "$1" && ! grep -v "^[[:space:]]*#" "$1" | grep -q "KINGRES_SKIP_SHLIBDEPS"' _ "${pkg}/deb/Dockerfile"
check "the Dockerfile gets the base image, the codename and the snapshot from the arguments" bash -c 'grep -q "^ARG BASE_IMAGE=scratch" "$1" && grep -q "^ARG CODENAME" "$1" && grep -q "^ARG SNAPSHOT" "$1"' _ "${pkg}/deb/Dockerfile"
check "the Dockerfile calls build-deb.sh with the target" bash -c 'grep -q -- "--target \"\${TARGET}\"" "$1"' _ "${pkg}/deb/Dockerfile"
check "the systemd test host takes the base image of the target" bash -c 'grep -q "^ARG BASE_IMAGE=ubuntu:24.04@sha256:" "$1" && grep -q "^FROM \${BASE_IMAGE}" "$1"' _ "${here}/Dockerfile.systemd"
check "test-deb.sh reads the image of the target from targets.txt" grep -q 'deb/targets.txt' "${here}/test-deb.sh"
check "the changelog template names the release by a placeholder" bash -c 'head -1 "$1" | grep -q "@CODENAME@"' _ "${pkg}/deb/changelog"
check "the Ubuntu build is still the default: build-deb.sh names noble and the empty suffix" bash -c 'grep -q "^codename=noble$" "$1" && grep -q "^dist_suffix=\"\"$" "$1"' _ "${pkg}/deb/build-deb.sh"
check "every script of the Debian targets passes bash -n" bash -c 'for f in "$@"; do bash -n "$f" || exit 1; done' _ "${pkg}/deb/build-deb.sh" "${pkg}/deb/build-deb-target.sh" "${here}/test-deb.sh" "${here}/test-deb-targets.sh"

check "test-deb.sh runs under set -u" grep -q '^set -euo pipefail' "${here}/test-deb.sh"
check "test-deb.sh assigns tmp, name and image once each at the top level" bash -c 'for v in tmp name image; do [ "$(grep -c "^$v=" "$1")" -eq 1 ] || exit 1; done' _ "${here}/test-deb.sh"
check "test-deb.sh expands no variable that it never assigns (set -u would stop every run; bash -n does not see it)" bash "${here}/unassigned-vars.sh" "${here}/test-deb.sh"
check "the same for test-release.sh and release.sh" bash -c 'bash "$1" "$2" && bash "$1" "$3"' _ "${here}/unassigned-vars.sh" "${here}/test-release.sh" "${pkg}/release/release.sh"
# A literal backslash and n where a line continuation was meant (a merge of 0.3.1 left "sh_", a backslash, an n and the indented argument on one line):
# bash reads it as the word n, so the check runs the command n and tests nothing it names.
check "no test script of the packages has a literal backslash-n before an indented argument" bash -c '! grep -nE " [\\]n {2,}" "$@"' _ "${here}"/test-*.sh

note "the minimum list of targets"
minfile="${pkg}/deb/targets-minimum.txt"
minrows="$(grep -v -e '^[[:space:]]*#' -e '^[[:space:]]*$' "${minfile}" || true)"
check "targets-minimum.txt exists, carries the licence header and names deb12 and deb13" bash -c 'head -1 "$1" | grep -q "SPDX-License-Identifier: AGPL-3.0-only" && grep -qx deb12 "$1" && grep -qx deb13 "$1"' _ "${minfile}"
check "every line of targets-minimum.txt is one target name" bash -c 'while read -r l; do [[ "$l" =~ ^deb[0-9]+$ ]] || exit 1; done <<<"$1"' _ "${minrows}"
check "no target is listed twice in targets-minimum.txt" bash -c '[ -z "$(sort <<<"$1" | uniq -d)" ]' _ "${minrows}"
check "every target of the minimum list is a line of targets.txt (a drop is made with release.sh --drop-deb-target and the list is changed in the same commit)" bash -c 'while read -r l; do awk "{print \$1}" <<<"$2" | grep -qx "$l" || exit 1; done <<<"$1"' _ "${minrows}" "${rows}"
check "release.sh reads the minimum list from kingres-18 and has --drop-deb-target" bash -c 'grep -q "deb/targets-minimum.txt" "$1" && grep -q -e "--drop-deb-target)" "$1" && grep -q "drop_deb_targets" "$1"' _ "${pkg}/release/release.sh"
note "the registry (information)"
while read -r t _; do
    [ -n "${t}" ] || continue
    for m in 18 19; do
        if missing="$(bash "${pkg}/extensions/platform-sets.sh" missing "${src}/kingres/extensions/extensions.yaml" "${t}" "${m}" 2>&1 | tr '\n' ' ')" && [ -z "${missing}" ]; then
            printf 'INFO  %s, PostgreSQL %s: the registry has the digest sets of all bundled extensions\n' "${t}" "${m}"
        else
            printf 'INFO  %s, PostgreSQL %s: no digest set yet for: %s(run the discovery build, then pin; release.sh refuses the target until then)\n' "${t}" "${m}" "${missing}"
        fi
    done
done <<<"${rows}"

summary
