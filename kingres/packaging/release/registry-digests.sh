#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/release/registry-digests.sh
#
# After the images of a release are pushed: read the registry digest of every release image from Docker Hub and from ghcr.io, check that both registries hold the same
# content for the same tag, write the list, sign it with the release key and write the lines for the release notes. A person who upgrades a cluster on Kubernetes puts the digest
# into spec.image.digest; this gives them a digest that they can check against a signed note instead of taking it from the registry they are checking (design
# kubernetes-upgrade-image-run.md, section 15; decided by the owner on 2026-12-06).
#
# It never logs in, never pushes and never contacts GitHub. It asks each registry only for the digest of a tag.
#
# Usage:
#   registry-digests.sh --version V --out DIR --key-file FILE --release-tool PATH --verify-tool PATH [--majors "18 19"] [--skip-cdc] [--dry-run]
#
#   --version V        the release version (for example 0.4.0); the tags are V-pgNN, V-pgNN-full, V-pgNN-cdc for each major, V (the operator) and V (kingres/cdc-runner, unless --skip-cdc)
#   --out DIR          where kingres-image-digests, kingres-image-digests.note and IMAGE-DIGESTS.md are written; must not contain them
#   --key-file FILE    the release key (the one release.sh signs with)
#   --release-tool P   kingres-release-tool, and --verify-tool P kingres-verify (built from the commit of kingres-18, as release.sh does)
#   --majors LIST      the PostgreSQL majors whose images exist (default "18 19")
#   --skip-cdc         the release was made with release.sh --skip-cdc: there are no -cdc images to read
#   --dry-run          read and check the digests, print the list, write nothing
#
# The command that reads a digest is KINGRES_REGISTRY_DIGEST_CMD (default: docker buildx imagetools inspect --format '{{json .Manifest.Digest}}', quotes removed:
# buildx 0.30 prints its whole default view for the plain template '{{.Manifest.Digest}}'); it is called with the image reference
# and prints "sha256:<64 hex>". The test replaces it.
#
# The first line of the list is a marker (kingres-image-digests-v1, the hash of the text "kingres image digests, format 1") that says what the list is, so that it is not taken for the checksums of
# the files of a release; kingres-verify release verify says so and refuses a --binary against it. The list is in the format of the sums files of a release (kingres-SHA256SUMS-<part>, "<64 hex>  <name>"), so the tools that sign and check the sums sign and check it: the hex is the registry digest without
# "sha256:", and the name is the reference with every character that is not a letter, digit, dot or dash turned into "_" (docker.io/kingres/kingres:0.4.0-pg18 is
# docker.io_kingres_kingres_0.4.0-pg18). IMAGE-DIGESTS.md gives the same digests with the references, for the release notes.
set -euo pipefail

die() { printf 'registry-digests.sh: %s\n' "$*" >&2; exit 1; }

version=""; out=""; keyfile=""; rel_tool=""; rel_verify=""; majors="18 19"; dry=0; cdc=1
while [ "$#" -gt 0 ]; do
    case "$1" in
        --version) version="${2:-}"; shift 2 ;;
        --out) out="${2:-}"; shift 2 ;;
        --key-file) keyfile="${2:-}"; shift 2 ;;
        --release-tool) rel_tool="${2:-}"; shift 2 ;;
        --verify-tool) rel_verify="${2:-}"; shift 2 ;;
        --majors) majors="${2:-}"; shift 2 ;;
        --skip-cdc) cdc=0; shift ;;
        --dry-run) dry=1; shift ;;
        *) die "unknown argument '$1'" ;;
    esac
done
[[ "${version}" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "--version must be three numbers (for example 0.4.0)"
[ -n "${out}" ] || die "--out is required"
for m in ${majors}; do [[ "${m}" =~ ^[0-9]{2}$ ]] || die "--majors: '${m}' is not a PostgreSQL major"; done
if [ "${dry}" -eq 0 ]; then
    [ -n "${keyfile}" ] && [ -f "${keyfile}" ] || die "--key-file is required and must exist"
    [ -x "${rel_tool}" ] || die "--release-tool must be the kingres-release-tool program"
    [ -x "${rel_verify}" ] || die "--verify-tool must be the kingres-verify program"
    [ ! -e "${out}/kingres-image-digests" ] && [ ! -e "${out}/kingres-image-digests.note" ] && [ ! -e "${out}/IMAGE-DIGESTS.md" ] \
        || die "${out} already holds an image digest list: a release is never written over another"
fi

# a command that replaces the registry read is for the test only: a release must read the registries
if [ -n "${KINGRES_REGISTRY_DIGEST_CMD:-}" ] && [ "${KINGRES_REGISTRY_DIGEST_TEST:-}" != 1 ]; then
    die "KINGRES_REGISTRY_DIGEST_CMD is set: it is honoured only for the test (KINGRES_REGISTRY_DIGEST_TEST=1); unset it so that the digests are read from the registries"
fi

read_digest() {
    local ref="$1" d
    if [ -n "${KINGRES_REGISTRY_DIGEST_CMD:-}" ]; then
        d="$("${KINGRES_REGISTRY_DIGEST_CMD}" "${ref}")" || die "the registry did not answer for ${ref}"
    else
        d="$(docker buildx imagetools inspect "${ref}" --format '{{json .Manifest.Digest}}')" || die "the registry did not answer for ${ref}"
        d="${d//\"/}"
    fi
    [[ "${d}" =~ ^sha256:[0-9a-f]{64}$ ]] || die "the digest of ${ref} is not sha256:<64 hex characters>: '${d:0:80}'"
    printf '%s' "${d}"
}
# the images of a release: the server image of each major (plain, -full and, unless --skip-cdc, -cdc), the operator and, unless --skip-cdc, the runner image kingres/cdc-runner; each on both registries
declare -a pairs=()   # "<docker hub ref>|<ghcr ref>"
for m in ${majors}; do
    pairs+=("docker.io/kingres/kingres:${version}-pg${m}|ghcr.io/kingresdb/kingres:${version}-pg${m}")
    pairs+=("docker.io/kingres/kingres:${version}-pg${m}-full|ghcr.io/kingresdb/kingres:${version}-pg${m}-full")
    if [ "${cdc}" -eq 1 ]; then pairs+=("docker.io/kingres/kingres:${version}-pg${m}-cdc|ghcr.io/kingresdb/kingres:${version}-pg${m}-cdc"); fi
done
pairs+=("docker.io/kingres/operator:${version}|ghcr.io/kingresdb/operator:${version}")
if [ "${cdc}" -eq 1 ]; then pairs+=("docker.io/kingres/cdc-runner:${version}|ghcr.io/kingresdb/cdc-runner:${version}"); fi   # the sidecar image of change data capture on Kubernetes (ADR 0086)

list=""; md=""
for p in "${pairs[@]}"; do
    hub="${p%%|*}"; ghcr="${p##*|}"
    dh="$(read_digest "${hub}")"; dg="$(read_digest "${ghcr}")"
    [ "${dh}" = "${dg}" ] || die "Docker Hub and ghcr.io hold different content for the same tag: ${hub} is ${dh}, ${ghcr} is ${dg}. Push the same image to both and run this again"
    for r in "${hub}" "${ghcr}"; do
        list+="${dh#sha256:}  $(printf '%s' "${r}" | tr -c 'A-Za-z0-9.\n-' '_')"$'\n'
    done
    md+="| \`${hub}\` and \`${ghcr}\` | \`${dh}\` |"$'\n'
done
# the marker line first, then the same order every time, whatever the order of the reads
marker="$(printf 'kingres image digests, format 1\n' | sha256sum | cut -d' ' -f1)  kingres-image-digests-v1"
sorted="$(printf '%s' "${list}" | LC_ALL=C sort -k2)"
list="${marker}"$'\n'"${sorted}"$'\n'

if [ "${dry}" -eq 1 ]; then printf '%s' "${list}"; exit 0; fi

mkdir -p "${out}"
tmp="$(mktemp -d "${out}/.digests.XXXXXX")"
trap 'rm -rf "${tmp}"' EXIT
printf '%s' "${list}" >"${tmp}/kingres-image-digests"
"${rel_tool}" sign --key-file "${keyfile}" --sums "${tmp}/kingres-image-digests" --out "${tmp}/kingres-image-digests.note" || die "cannot sign the list"
pub="$("${rel_tool}" pub --key-file "${keyfile}" 2>/dev/null | sed -n 's/^public key:  //p' || true)"
[ -n "${pub}" ] || die "the key file is not a release key"
"${rel_verify}" release verify --sums "${tmp}/kingres-image-digests" --note "${tmp}/kingres-image-digests.note" --key "${pub}" >/dev/null \
    || die "the signed note that was just made does not verify with the release key"
{
    printf '### Image digests\n\n'
    printf 'The digest of every release image, read from the registries after the push (the same content on Docker Hub and on ghcr.io). Put it in `spec.image.digest` of a KingresCluster, or pull by it. The list is signed with the release key: `kingres-image-digests` and `kingres-image-digests.note` (check them with `kingres-verify release verify`).\n\n'
    printf '| Image | Digest |\n|---|---|\n%s' "${md}"
} >"${tmp}/IMAGE-DIGESTS.md"
mv "${tmp}/kingres-image-digests" "${tmp}/kingres-image-digests.note" "${tmp}/IMAGE-DIGESTS.md" "${out}/"
printf 'Wrote %s/kingres-image-digests, its signed note and IMAGE-DIGESTS.md\n' "${out}"
