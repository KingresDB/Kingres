#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/build/stage-ext-cache.sh
#
# Copy the source archives of the bundled extensions from the cache (KINGRES_EXT_CACHE, made by extensions/fetch-sources.sh) into a folder that the
# unprivileged user of the extension step can read, so that the step does not depend on who owns the home of the caller (a build as root has its cache in
# a 0700 home that the build user cannot enter).  The folder is owned by that user, mode 0500, the files 0400; each file is hashed again against its name.
# build.sh makes the folder inside its own work area and removes it after the step.
#
# Usage: stage-ext-cache.sh USER CACHE_DIR DEST_DIR      (DEST_DIR must not exist)

set -euo pipefail
die() { printf 'stage-ext-cache.sh: error: %s\n' "$*" >&2; exit 1; }
[ "$#" -eq 3 ] || die "usage: stage-ext-cache.sh USER CACHE_DIR DEST_DIR"
user="$1"; cache="$2"; dest="$3"
[ -d "${cache}" ] || die "the cache ${cache} is not a directory"
[ ! -e "${dest}" ] || die "${dest} exists"
mkdir -p "${dest}"
n=0
for f in "${cache}"/*.tar.gz; do
    [ -f "${f}" ] || continue
    name="$(basename "${f}")"
    [[ "${name}" =~ ^[0-9a-f]{64}\.tar\.gz$ ]] || continue
    cp -L "${f}" "${dest}/${name}"
    [ "$(sha256sum "${dest}/${name}" | cut -d' ' -f1)" = "${name%.tar.gz}" ] || die "${f} does not have the SHA-256 in its name; run extensions/fetch-sources.sh again"
    n=$((n + 1))
done
chmod 0400 "${dest}"/*.tar.gz 2>/dev/null || true
chown -R "${user}" "${dest}"
# 0500 when nothing may be downloaded (nothing is written there); otherwise the step may add the archive it downloads (it is discarded with the folder)
if [ "${KINGRES_EXT_NO_DOWNLOAD:-}" = 1 ]; then chmod 0500 "${dest}"; else chmod 0700 "${dest}"; fi
printf 'staged %s archives for %s in %s\n' "${n}" "${user}" "${dest}"
