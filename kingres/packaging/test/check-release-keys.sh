#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/check-release-keys.sh
#
# Static checks of the release keys that the packages ship (phase 19, increment P1), without building a package and without Docker:
#   - kingres/packaging/release-keys passes `kingres-release-tool keys-check` (the code of the helper reads it: names are fingerprints, no stray file, a live key)
#   - build/build.sh stages that directory into share/release-keys, which both the Debian package and the RPM take whole (the RPM lists /opt/kingres)
#   - test-deb.sh and test-rpm.sh check the installed files, and the RPM spec has no file list that would leave them out
#   - the staging block of build.sh run on a copy of the tree puts exactly the key files in the stage, and refuses a stray file or a directory without a key
# Usage: check-release-keys.sh      (needs bash, go or KINGRES_REL_TOOL)
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
pkg="$(cd "${here}/.." && pwd)"
# shellcheck source=lib.sh
. "${here}/lib.sh"
work="$(mktemp -d)"
trap 'rm -rf "${work}"' EXIT
tool="${KINGRES_REL_TOOL:-}"
if [ -z "${tool}" ]; then
    command -v go >/dev/null || { echo "check-release-keys.sh: go is not on the PATH; give KINGRES_REL_TOOL" >&2; exit 2; }
    ( cd "${pkg}/../verifier" && GOTOOLCHAIN=local go build -trimpath -o "${work}/tool" ./cmd/kingres-release-tool ) || { echo "cannot build the tool" >&2; exit 2; }
    tool="${work}/tool"
fi

note "the key directory of the tree"
check "keys-check accepts kingres/packaging/release-keys" "${tool}" keys-check --dir "${pkg}/release-keys"
check "the key file is not rewritten by a checkout (.gitattributes: -text)" grep -q 'release-keys/\* -text' "${pkg}/.gitattributes"

note "the staging in build.sh"
# the block is cut out of build.sh between its two comment lines and run on a stage of its own
block="${work}/block.sh"
awk '/^# -+ the release keys$/ {on=1} /^# -+ build info$/ {on=0} on' "${pkg}/build/build.sh" >"${block}"
check "build.sh has the staging block" test -s "${block}"
run_block() { # SRC STAGE
    ( set -euo pipefail; die() { echo "die: $*" >&2; exit 1; }; src="$1"; stage="$2"; prefix=/opt/kingres; info="${work}/info"; mkdir -p "${info}"; . "${block}" )
}
mkdir -p "${work}/t1/kingres/packaging"
cp -r "${pkg}/release-keys" "${work}/t1/kingres/packaging/"
check "the block stages the key files" run_block "${work}/t1" "${work}/s1"
check_eq "the stage has the same key files as the tree" "$(cd "${pkg}/release-keys" && ls *.key *.retired 2>/dev/null | sort | tr '\n' ' ')" "$(cd "${work}/s1/opt/kingres/share/release-keys" && ls | sort | tr '\n' ' ')"
cp -r "${work}/t1" "${work}/t2"
echo x >"${work}/t2/kingres/packaging/release-keys/notes.txt"
check "a stray file is refused" bash -c "! (set -euo pipefail; die() { exit 1; }; src='${work}/t2'; stage='${work}/s2'; prefix=/opt/kingres; info='${work}/info'; . '${block}') 2>/dev/null"
cp -r "${work}/t1" "${work}/t3"
rm -f "${work}"/t3/kingres/packaging/release-keys/*.key
check "a directory without a key is refused" bash -c "! (set -euo pipefail; die() { exit 1; }; src='${work}/t3'; stage='${work}/s3'; prefix=/opt/kingres; info='${work}/info'; . '${block}') 2>/dev/null"
cp -r "${work}/t1" "${work}/t4"
rm -rf "${work}/t4/kingres/packaging/release-keys"
check "a tree without the key directory is refused" bash -c "! (set -euo pipefail; die() { exit 1; }; src='${work}/t4'; stage='${work}/s4'; prefix=/opt/kingres; info='${work}/info'; . '${block}') 2>/dev/null"
check "... unless the build says on purpose that it is not a release" bash -c "(set -euo pipefail; die() { exit 1; }; src='${work}/t4'; stage='${work}/s5'; prefix=/opt/kingres; info='${work}/info'; export KINGRES_ALLOW_NO_RELEASE_KEYS=1; . '${block}') 2>/dev/null"

note "the package tests"
check "test-deb.sh checks the installed keys" grep -q 'share/release-keys' "${here}/test-deb.sh"
check "test-rpm.sh checks the installed keys" grep -q 'share/release-keys' "${here}/test-rpm.sh"
check "the RPM takes the whole /opt/kingres tree" grep -qx '/opt/kingres' "${pkg}/rpm/kingres.spec"
summary
