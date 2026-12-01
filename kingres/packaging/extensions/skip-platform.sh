#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/extensions/skip-platform.sh PLATFORM REGISTRY
#
# Exit status 0 when build/build.sh must NOT build the bundled third-party extensions for the platform: it is not the default platform, the registry has no digest set of it,
# and the build is not a discovery build (KINGRES_EXT_ALLOW_UNPINNED=1 is how the first set of a new platform is read, so it builds them and marks the result unpinned).
# Exit status 1 otherwise.
set -euo pipefail
platform="${1:?platform}"; registry="${2:?registry}"
[ "${platform}" != ubuntu2404-amd64 ] || exit 1
[ "${KINGRES_EXT_ALLOW_UNPINNED:-}" != 1 ] || exit 1
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if bash "${here}/platform-sets.sh" has "${registry}" "${platform}"; then exit 1; fi
exit 0
