#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-flow-login.sh
#
# Tests flow_login of flow.sh without a node and without Docker: a stand-in for curl answers the
# sign-in request from a script of answers. It checks that a 200 gives the token, that a 429 is
# tried again after its Retry-After (the sleep is replaced, nothing waits), that a 429 that does not
# end is given up after three retries, and that any other answer (401) leaves the token empty,
# prints the HTTP code and returns non-zero at once.
#
# Usage: test-flow-login.sh
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "${here}/lib.sh"
# shellcheck source=flow.sh
. "${here}/flow.sh"

work="$(mktemp -d)"
trap 'finish_check; rm -rf "${work}"' EXIT
# The stand-in: answer number N of the file ${FAKE_ANSWERS} (one answer per line: CODE[:RETRY-AFTER]),
# in the format of curl -s -D - -w '\n%{http_code}'.
cat >"${work}/curl" <<'STUB'
#!/usr/bin/env bash
n="$(cat "${FAKE_COUNT}" 2>/dev/null || echo 0)"
n=$((n + 1))
echo "${n}" >"${FAKE_COUNT}"
line="$(sed -n "${n}p" "${FAKE_ANSWERS}")"
[ -n "${line}" ] || line="$(tail -1 "${FAKE_ANSWERS}")"
code="${line%%:*}"
retry=""
case "${line}" in *:*) retry="${line#*:}" ;; esac
printf 'HTTP/1.1 %s X\r\nContent-Type: application/json\r\n' "${code}"
[ -z "${retry}" ] || printf 'Retry-After: %s\r\n' "${retry}"
printf '\r\n'
if [ "${code}" = 200 ]; then printf '{"token":"tok-%s","username":"root_admin"}' "${n}"; else printf '{"title":"no"}'; fi
printf '\n%s' "${code}"
STUB
chmod +x "${work}/curl"
export FAKE_COUNT="${work}/count" FAKE_ANSWERS="${work}/answers"
API_CURL=("${work}/curl")
API_BASE=http://127.0.0.1:1/api/v1
slept=""
flow_sleep() { slept="${slept}$1 "; }

run_login() { # ANSWER... : sets lrc, calls, lout (what flow_login printed) and FLOW_TOKEN; the counters of this test are not touched
    local p="${passed}" f="${failed}"
    printf '%s\n' "$@" >"${FAKE_ANSWERS}"
    rm -f "${FAKE_COUNT}"
    slept=""
    lrc=0
    FLOW_TOKEN=""
    flow_login >"${work}/out" 2>&1 || lrc=$?
    lout="$(cat "${work}/out")"
    calls="$(cat "${FAKE_COUNT}")"
    passed="${p}"
    failed="${f}"
}

note "a 200 gives the token"
run_login 200
check_eq "flow_login returns 0" 0 "${lrc}"
check_eq "the token is the one of the answer" tok-1 "${FLOW_TOKEN}"
check_eq "one call" 1 "${calls}"
check "the output says PASS" bash -c 'grep -q "^PASS  sign in as" <<<"$1"' _ "${lout}"

note "a 429 is tried again after its Retry-After"
run_login 429:7 429:2 200
check_eq "flow_login returns 0" 0 "${lrc}"
check_eq "the token is the one of the third call" tok-3 "${FLOW_TOKEN}"
check_eq "three calls" 3 "${calls}"
check_eq "it waited the Retry-After of each 429" "7 2 " "${slept}"
run_login 429 200
check_eq "a 429 without Retry-After waits 5 s" "5 " "${slept}"
run_login 429:900 200
check_eq "a very long Retry-After is cut to 65 s" "65 " "${slept}"

note "a 429 that does not end is given up"
run_login 429:1
check_eq "flow_login returns 1" 1 "${lrc}"
check_eq "the token stays empty" "" "${FLOW_TOKEN}"
check_eq "one call and three retries" 4 "${calls}"
check "the failure names the HTTP code" bash -c 'grep -q "^FAIL  sign in as root_admin: HTTP 429" <<<"$1"' _ "${lout}"

note "another answer is not tried again"
run_login 401
check_eq "flow_login returns 1" 1 "${lrc}"
check_eq "the token stays empty" "" "${FLOW_TOKEN}"
check_eq "one call, no wait" "1 " "${calls} ${slept}"
check "the failure names the HTTP code" bash -c 'grep -q "^FAIL  sign in as root_admin: HTTP 401" <<<"$1"' _ "${lout}"
summary
