#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-registry-digests.sh
#
# Tests release/registry-digests.sh (the registry digests of the release images, signed) without a registry: the command that reads a digest is replaced by a stand-in that
# answers from a table. test-release.sh runs it too.
#
# Usage: test-registry-digests.sh [--work DIR]      (default $HOME/kingres-release-test)
# Needs: bash, sha256sum, and kingres-release-tool and kingres-verify (KINGRES_REL_TOOL and KINGRES_REL_VERIFY, or built with go from kingres/verifier).
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
pkg="$(cd "${here}/.." && pwd)"
script="${pkg}/release/registry-digests.sh"
work="${HOME}/kingres-release-test"
while [ "$#" -gt 0 ]; do
    case "$1" in
        --work) work="$2"; shift 2 ;;
        *) echo "test-registry-digests.sh: unknown argument '$1'" >&2; exit 2 ;;
    esac
done
# shellcheck source=lib.sh
. "${here}/lib.sh"
mkdir -p "${work}"
run="$(mktemp -d "${work}/digests.XXXXXX")"
case "${run}" in "${work}"/digests.*) ;; *) echo "unexpected directory ${run}" >&2; exit 2 ;; esac
# shellcheck disable=SC2317  # run by the EXIT trap
cleanup() { finish_check; rm -rf "${run}"; }
trap cleanup EXIT

if [ -z "${KINGRES_REL_TOOL:-}" ] || [ -z "${KINGRES_REL_VERIFY:-}" ]; then
    command -v go >/dev/null || { echo "test-registry-digests.sh: go is not on the PATH; give KINGRES_REL_TOOL and KINGRES_REL_VERIFY" >&2; exit 2; }
    mkdir -p "${run}/tools"
    ( cd "${pkg}/../verifier" && GOTOOLCHAIN=local go build -trimpath -o "${run}/tools/kingres-release-tool" ./cmd/kingres-release-tool \
        && GOTOOLCHAIN=local go build -trimpath -o "${run}/tools/kingres-verify" ./cmd/kingres-verify ) || { echo "cannot build the tools" >&2; exit 2; }
    KINGRES_REL_TOOL="${run}/tools/kingres-release-tool"; KINGRES_REL_VERIFY="${run}/tools/kingres-verify"
fi
keyfile="${run}/test.key"
keygen_out="$("${KINGRES_REL_TOOL}" keygen --out "${keyfile}")"
pubkey="$(printf '%s\n' "${keygen_out}" | sed -n 's/^public key:  //p')"

# the stand-in for the registry: answers from the table in $TABLE (reference, space, digest); a reference that is not in it is a registry that does not answer
cat >"${run}/fake-digest.sh" <<'STUB'
#!/usr/bin/env bash
grep -F -- "$1 " "${KINGRES_TEST_TABLE}" | head -n1 | cut -d' ' -f2 | grep . || exit 1
STUB
chmod +x "${run}/fake-digest.sh"
export KINGRES_REGISTRY_DIGEST_CMD="${run}/fake-digest.sh"
export KINGRES_REGISTRY_DIGEST_TEST=1
v=0.4.0
h() { printf '%064x' "$1"; }
table="${run}/table"
make_table() {
    : >"${table}"
    local n=1
    for img in "kingres/kingres:${v}-pg18|kingres" "kingres/kingres:${v}-pg19|kingres" "kingres/operator:${v}|operator" "kingres/kingres:${v}-pg18-full|kingres" "kingres/kingres:${v}-pg19-full|kingres" "kingres/kingres:${v}-pg18-cdc|kingres" "kingres/kingres:${v}-pg19-cdc|kingres" "kingres/cdc-runner:${v}|runner"; do
        for reg in docker.io ghcr.io; do
            local name="${img%%|*}"
            [ "${reg}" = docker.io ] || name="${name/kingres\//kingresdb/}"
            printf '%s/%s sha256:%s\n' "${reg}" "${name}" "$(h "${n}")" >>"${table}"
        done
        n=$((n + 1))
    done
}
export KINGRES_TEST_TABLE="${table}"
make_table
args=(--version "${v}" --key-file "${keyfile}" --release-tool "${KINGRES_REL_TOOL}" --verify-tool "${KINGRES_REL_VERIFY}")

note "a dry run reads and prints, and writes nothing"
dry="$("${script}" --version "${v}" --out "${run}/dry" --dry-run)"
check_eq "seventeen lines: the marker and eight images (plain, -full and -cdc of two majors, the operator, the runner image) on two registries" "17" "$(printf '%s\n' "${dry}" | grep -c .)"
check "the list names the operator and both majors on both registries" bash -c "printf '%s\n' '${dry}' | grep -q 'docker.io_kingres_operator_${v}\$' && printf '%s\n' '${dry}' | grep -q 'ghcr.io_kingresdb_kingres_${v}-pg19\$'"
check "the list names the runner image on both registries" bash -c "printf '%s\n' '${dry}' | grep -q 'docker.io_kingres_cdc-runner_${v}\$' && printf '%s\n' '${dry}' | grep -q 'ghcr.io_kingresdb_cdc-runner_${v}\$'"
check "nothing was written" test ! -e "${run}/dry"
check "the -full and -cdc images of both majors are listed" bash -c "for t in pg18-full pg19-full pg18-cdc pg19-cdc; do printf '%s\n' '${dry}' | grep -q \"docker.io_kingres_kingres_${v}-\$t\$\" || exit 1; done"
check_eq "--skip-cdc lists no -cdc image (eleven lines)" "11" "$("${script}" --version "${v}" --out "${run}/dry2" --skip-cdc --dry-run | grep -c .)"

note "a real run writes the list, the signed note and the lines for the notes"
out="${run}/out"
check "the run succeeds" "${script}" "${args[@]}" --out "${out}"
check "the three files exist" bash -c "test -s '${out}/kingres-image-digests' && test -s '${out}/kingres-image-digests.note' && test -s '${out}/IMAGE-DIGESTS.md'"
check "the signed note verifies with the release key (kingres-verify release verify)" "${KINGRES_REL_VERIFY}" release verify --sums "${out}/kingres-image-digests" --note "${out}/kingres-image-digests.note" --key "${pubkey}"
check "the notes carry the digest of the pg18 image and name both registries" bash -c "grep -q 'sha256:$(h 1)' '${out}/IMAGE-DIGESTS.md' && grep -q 'ghcr.io/kingresdb/kingres:${v}-pg18' '${out}/IMAGE-DIGESTS.md' && grep -q 'docker.io/kingres/kingres:${v}-pg18' '${out}/IMAGE-DIGESTS.md'"
first_line_is_marker() { [ "$(head -n1 "${out}/kingres-image-digests" | cut -c67-)" = "kingres-image-digests-v1" ]; }
check "the first line is the marker that says what the list is" first_line_is_marker
check "the other lines are in the order of the names" bash -c "tail -n +2 '${out}/kingres-image-digests' | cut -c67- | LC_ALL=C sort -c"
binary_refused() {
    printf x >"${run}/some.deb"
    local msg
    if msg="$("${KINGRES_REL_VERIFY}" release verify --sums "${out}/kingres-image-digests" --note "${out}/kingres-image-digests.note" --key "${pubkey}" --binary "${run}/some.deb" 2>&1)"; then return 1; fi
    printf '%s' "${msg}" | grep -q 'registry digests'
}
check "kingres-verify says it is a digest list and refuses a --binary against it" binary_refused
check "a run into the same directory is refused" bash -c "! '${script}' ${args[*]} --out '${out}'"
sed -i '2s/^./f/' "${out}/kingres-image-digests"
check "a list that was edited after the signing does not verify" bash -c "! '${KINGRES_REL_VERIFY}' release verify --sums '${out}/kingres-image-digests' --note '${out}/kingres-image-digests.note' --key '${pubkey}'"

note "the refusals leave nothing behind"
check "a command that replaces the registry read is refused without the test flag" bash -c "! env -u KINGRES_REGISTRY_DIGEST_TEST '${script}' --version ${v} --out '${run}/o0' --dry-run"
cp "${table}" "${run}/table.good"
sed -i "s#^ghcr.io/kingresdb/operator:${v} .*#ghcr.io/kingresdb/operator:${v} sha256:$(h 99)#" "${table}"
check "two registries with different content for one tag are refused" bash -c "! '${script}' ${args[*]} --out '${run}/o2' 2>'${run}/err2'"
check "the refusal names the two references" grep -q "ghcr.io/kingresdb/operator:${v}" "${run}/err2"
check "no file was written by the refused run" bash -c "! test -e '${run}/o2/kingres-image-digests'"
cp "${run}/table.good" "${table}"
# the registries may answer with the digest of the index (the manifest list) or of one platform manifest: the same tag must give the same one on both
sed -i "s#^ghcr.io/kingresdb/kingres:${v}-pg18 .*#ghcr.io/kingresdb/kingres:${v}-pg18 sha256:$(h 98)#" "${table}"
check "the digest of an index on one registry and of a single platform manifest on the other are refused" bash -c "! '${script}' ${args[*]} --out '${run}/o2b'"
cp "${run}/table.good" "${table}"
sed -i "s#^docker.io/kingres/kingres:${v}-pg19 .*#docker.io/kingres/kingres:${v}-pg19 sha256:xyz#" "${table}"
check "a digest that is not sha256 and 64 hex characters is refused" bash -c "! '${script}' ${args[*]} --out '${run}/o3'"
cp "${run}/table.good" "${table}"
grep -v "operator" "${run}/table.good" >"${table}"
check "a registry that does not answer is refused" bash -c "! '${script}' ${args[*]} --out '${run}/o4'"
cp "${run}/table.good" "${table}"
check "a version that is not three numbers is refused" bash -c "! '${script}' --version 0.4 --out '${run}/o5' --dry-run"
check "a real run needs the key" bash -c "! '${script}' --version ${v} --out '${run}/o6'"
check "a PostgreSQL 18 only release lists the marker and ten lines" bash -c "test \"\$('${script}' --version ${v} --out '${run}/o7' --majors 18 --dry-run | grep -c .)\" = 11"

summary
