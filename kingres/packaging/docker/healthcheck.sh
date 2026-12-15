#!/bin/bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres-healthcheck: container health check of the KingresDB image.
#
# Asks the readiness endpoint of the local kingresd (GET /api/v1/readyz) and
# succeeds on HTTP 200.  An uninitialized node is ready (it serves the setup
# wizard), so a fresh container is healthy.  Uses bash's /dev/tcp so that the
# image needs no curl.  When the panel is served over TLS (KINGRES_TLS_CERT_FILE
# is set) the same request goes through openssl s_client; the certificate is not
# checked, the check only asks whether the local server answers.
#
# Usage: kingres-healthcheck        (port taken from $KINGRES_LISTEN)

set -euo pipefail

listen="${KINGRES_LISTEN:-127.0.0.1:8091}"
port="${listen##*:}"
request='GET /api/v1/readyz HTTP/1.0\r\nHost: localhost\r\nConnection: close\r\n\r\n'

if [ -n "${KINGRES_TLS_CERT_FILE:-}" ]; then
    status="$(printf "${request}" | timeout 3 openssl s_client -quiet -connect "127.0.0.1:${port}" 2>/dev/null | head -n 1 | tr -d '\r')" || true
else
    exec 3<>"/dev/tcp/127.0.0.1/${port}"
    printf "${request}" >&3
    IFS= read -r -t 3 status <&3 || status=""
    status="${status%$'\r'}"
fi
[ -n "${status}" ] || { echo "no answer from kingresd" >&2; exit 1; }
case "${status}" in
    "HTTP/1.0 200"* | "HTTP/1.1 200"*) exit 0 ;;
    *) printf 'not ready: %s\n' "${status}" >&2; exit 1 ;;
esac
