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
v=0.4.0
h() { printf '%064x' "$1"; }
table="${run}/table"
make_table() {
    : >"${table}"
    local n=1
    for img in "kingres/kingres:${v}-pg18|kingres" "kingres/kingres:${v}-pg19|kingres" "kingres/operator:${v}|operator"; do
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
check_eq "six lines: three images on two registries" "6" "$(printf '%s\n' "${dry}" | grep -c .)"
check "the list names the operator and both majors on both registries" bash -c "printf '%s\n' '${dry}' | grep -q 'docker.io_kingres_operator_${v}\$' && printf '%s\n' '${dry}' | grep -q 'ghcr.io_kingresdb_kingres_${v}-pg19\$'"
check "nothing was written" test ! -e "${run}/dry"

note "a real run writes the list, the signed note and the lines for the notes"
out="${run}/out"
check "the run succeeds" "${script}" "${args[@]}" --out "${out}"
check "the three files exist" bash -c "test -s '${out}/kingres-image-digests' && test -s '${out}/kingres-image-digests.note' && test -s '${out}/IMAGE-DIGESTS.md'"
check "the signed note verifies with the release key (kingres-verify release verify)" "${KINGRES_REL_VERIFY}" release verify --sums "${out}/kingres-image-digests" --note "${out}/kingres-image-digests.note" --key "${pubkey}"
check "the notes carry the digest of the pg18 image and name both registries" bash -c "grep -q 'sha256:$(h 1)' '${out}/IMAGE-DIGESTS.md' && grep -q 'ghcr.io/kingresdb/kingres:${v}-pg18' '${out}/IMAGE-DIGESTS.md' && grep -q 'docker.io/kingres/kingres:${v}-pg18' '${out}/IMAGE-DIGESTS.md'"
check "the list is in the order of the names" bash -c "cut -c67- '${out}/kingres-image-digests' | LC_ALL=C sort -c"
check "a run into the same directory is refused" bash -c "! '${script}' ${args[*]} --out '${out}'"
sed -i 's/^0/1/' "${out}/kingres-image-digests"
check "a list that was edited after the signing does not verify" bash -c "! '${KINGRES_REL_VERIFY}' release verify --sums '${out}/kingres-image-digests' --note '${out}/kingres-image-digests.note' --key '${pubkey}'"

note "the refusals leave nothing behind"
cp "${table}" "${run}/table.good"
sed -i "s#^ghcr.io/kingresdb/operator:${v} .*#ghcr.io/kingresdb/operator:${v} sha256:$(h 99)#" "${table}"
check "two registries with different content for one tag are refused" bash -c "! '${script}' ${args[*]} --out '${run}/o2' 2>'${run}/err2'"
check "the refusal names the two references" grep -q "ghcr.io/kingresdb/operator:${v}" "${run}/err2"
check "no file was written by the refused run" bash -c "! test -e '${run}/o2/kingres-image-digests'"
cp "${run}/table.good" "${table}"
sed -i "s#^docker.io/kingres/kingres:${v}-pg19 .*#docker.io/kingres/kingres:${v}-pg19 sha256:xyz#" "${table}"
check "a digest that is not sha256 and 64 hex characters is refused" bash -c "! '${script}' ${args[*]} --out '${run}/o3'"
cp "${run}/table.good" "${table}"
grep -v "operator" "${run}/table.good" >"${table}"
check "a registry that does not answer is refused" bash -c "! '${script}' ${args[*]} --out '${run}/o4'"
cp "${run}/table.good" "${table}"
check "a version that is not three numbers is refused" bash -c "! '${script}' --version 0.4 --out '${run}/o5' --dry-run"
check "a real run needs the key" bash -c "! '${script}' --version ${v} --out '${run}/o6'"
check "a PostgreSQL 18 only release lists four lines" bash -c "test \"\$('${script}' --version ${v} --out '${run}/o7' --majors 18 --dry-run | grep -c .)\" = 4"

summary
