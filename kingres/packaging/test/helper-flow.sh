# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/helper-flow.sh
#
# Sourced by test-deb.sh and test-rpm.sh: the real tests of the upgrade helper (phase 19, H1 and M5), through its socket, under its systemd units, with the real package
# manager of the container.  The caller has the functions x, sh_, check, check_eq, note, wait_for, wait_ready and the variables name, tmp, here.
#
# What it does: it builds two programs for the container with the Go on the PATH (testclient: the client that kingresd's upgrade code uses, on the command line; and
# kingres-release-tool), makes a TEST key that only this container trusts (kingres-upgrade-helper keys add-local, never the release key) and a second key that it does
# not trust, signs the sums of each set of package files on the host, and sends the files as descriptors through /run/kingres-upgrade/helper.sock as the user kingres.
#
# Functions the caller gives (the package manager's side):
#   hp_installed          prints the installed version-release of the main package
#   hp_service_pid        prints the main pid of kingres.service

hp_dir=/var/tmp/hp

# hp_tools: the two programs and the keys.  A missing Go is a failure, not a skip: without the programs nothing is tested.
hp_tools() {
    mkdir -p "${tmp}/hp/tools"
    if ! command -v go >/dev/null; then
        printf 'FAIL  go is not on the PATH: the programs of the helper tests cannot be built\n'; failed=$((failed + 1)); return 1
    fi
    if ! ( cd "${here}/../../control-plane" && GOTOOLCHAIN=local CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "${tmp}/hp/tools/kw-testclient" ./internal/helperclient/testclient \
        && cd "${here}/../../verifier" && GOTOOLCHAIN=local CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "${tmp}/hp/tools/kw-release-tool" ./cmd/kingres-release-tool ) >"${tmp}/hp/build.log" 2>&1; then
        printf 'FAIL  the programs of the helper tests do not build\n'; cat "${tmp}/hp/build.log"; failed=$((failed + 1)); return 1
    fi
    local out
    for k in good bad; do
        out="$("${tmp}/hp/tools/kw-release-tool" keygen --out "${tmp}/hp/${k}.key")" || { printf 'FAIL  keygen\n'; failed=$((failed + 1)); return 1; }
        printf '%s\n' "${out}" | sed -n 's/^key string:  //p' >"${tmp}/hp/${k}.keystring"
        printf '%s\n' "${out}" | sed -n 's/^fingerprint: //p' >"${tmp}/hp/${k}.fp"
    done
    x mkdir -p "${hp_dir}" && x chmod 0755 "${hp_dir}"
    docker cp "${tmp}/hp/tools/kw-testclient" "${name}:/usr/local/bin/kw-testclient" && docker cp "${tmp}/hp/tools/kw-release-tool" "${name}:/usr/local/bin/kw-release-tool" \
        && docker cp "${tmp}/hp/good.keystring" "${name}:${hp_dir}/good.keystring" && x chmod 0755 /usr/local/bin/kw-testclient /usr/local/bin/kw-release-tool && x chmod 0644 "${hp_dir}/good.keystring" || return 1
}

# hp_make_set LABEL KEY FILE...: a directory of the files with their sums and the signed note, in the container at ${hp_dir}/LABEL
hp_make_set() {
    local label="$1" key="$2" d f names=()
    shift 2
    d="${tmp}/hp/set-${label}"
    rm -rf "${d}"; mkdir -p "${d}"
    for f in "$@"; do cp "${f}" "${d}/"; names+=("$(basename "${f}")"); done
    ( cd "${d}" && "${tmp}/hp/tools/kw-release-tool" sums --out SUMS "${names[@]}" ) >/dev/null || return 1
    ( cd "${d}" && "${tmp}/hp/tools/kw-release-tool" sign --key-file "${tmp}/hp/${key}.key" --sums SUMS --out NOTE ) >/dev/null || return 1
    docker cp "${d}" "${name}:${hp_dir}/${label}" && x chmod -R a+rX "${hp_dir}/${label}"
}

# hp_as USER ARGS...: kw-testclient as USER; prints the answer; the exit status is the client's
hp_as() { local u="$1"; shift; x runuser -u "${u}" -- kw-testclient "$@"; }
hp_code() { sed -n 's/^ok=[a-z]* code=\([A-Za-z_0-9]*\) .*/\1/p' | head -1; }

# hp_call USER COMMAND LABEL FILE [REQUESTKEY]: the command (check, verify or install) on the set LABEL as USER
hp_call() {
    local u="$1" cmd="$2" label="$3" file="$4" key="${5:-}"
    hp_as "${u}" "${cmd}" ${key:+-key "${key}"} -sums "${hp_dir}/${label}/SUMS" -note "${hp_dir}/${label}/NOTE" "${hp_dir}/${label}/${file}"
}

# hp_expect DESCRIPTION EXPECTEDCODE USER COMMAND LABEL FILE [KEY]: the helper answers with exactly that code, and nothing was installed
hp_expect() {
    local what="$1" want="$2" before out
    shift 2
    before="$(hp_installed)"
    out="$(hp_call "$@" 2>&1 || true)"
    check_eq "${what}: the code" "${want}" "$(printf '%s\n' "${out}" | hp_code)"
    if [ "${want}" != ok ]; then
        check_eq "${what}: nothing was installed" "${before}" "$(hp_installed)"
    fi
}

# hp_run_install_flow CURFILE GOODFILE BADDEPFILE GOODVERSION (host paths; GOOD is newer than the installed package, BADDEP is newer still and has a dependency that nothing satisfies,
# CUR is the installed one): the install through the socket, the self-upgrade, the restart of kingres.service during it, the refusals.
hp_run_install_flow() {
    local cur="$1" good="$2" baddep="$3" goodver="$4" after gname bname cname out before pid0 pid1 rk since0 since1
    gname="$(basename "${good}")"; bname="$(basename "${baddep}")"; cname="$(basename "${cur}")"
    note "the upgrade helper installs through its socket (H1, M5)"
    hp_tools || return 0
    x useradd -M -s /usr/sbin/nologin kwnobody >/dev/null 2>&1 || true
    x useradd -M -s /usr/sbin/nologin -G kingres kwmember >/dev/null 2>&1 || true
    check "the test key is added with the local command (the fingerprint typed back), and the helper reports it" sh_ \
        "/opt/kingres/bin/kingres-upgrade-helper keys add-local --key-file ${hp_dir}/good.keystring --fingerprint $(cat "${tmp}/hp/good.fp") && /opt/kingres/bin/kingres-upgrade-helper keys list | grep -q $(cat "${tmp}/hp/good.fp")"
    hp_make_set good good "${good}" && hp_make_set goodcur good "${cur}" && hp_make_set baddep good "${baddep}" && hp_make_set badsig bad "${good}" \
        || { printf 'FAIL  the signed sets could not be made\n'; failed=$((failed + 1)); return 0; }

    # who may connect (M3)
    out="$(hp_as kingres status 2>&1 || true)"
    check_eq "control: the user kingres gets ok from status" ok "$(printf '%s\n' "${out}" | hp_code)"
    check "the answer to status names the installed package and the test key and the shipped key" bash -c 'grep -q "\"source\":\"shipped\"" <<<"$1" && grep -q "$2" <<<"$1" && grep -q "\"installed\"" <<<"$1"' _ "${out}" "$(cat "${tmp}/hp/good.fp")"
    out="$(hp_as kwnobody status 2>&1 || true)"
    check "a user outside the group kingres is refused at connect: Permission denied (the same command as kingres is answered)" bash -c 'grep -qi "permission denied" <<<"$1" && ! grep -q "^ok=" <<<"$1"' _ "${out}"
    out="$(hp_as kwmember status 2>&1 || true)"
    check_eq "a member of the group kingres that is not the user kingres connects and is refused by the helper: E_PEER" E_PEER "$(printf '%s\n' "${out}" | hp_code)"
    out="$(hp_as kwmember install -key rk-peer0001 -sums "${hp_dir}/good/SUMS" -note "${hp_dir}/good/NOTE" "${hp_dir}/good/${gname}" 2>&1 || true)"
    check_eq "... and an install of that user is refused the same way, before anything is read" E_PEER "$(printf '%s\n' "${out}" | hp_code)"

    # refusals that change nothing
    hp_expect "a set whose note is signed by a key that the server does not trust" E_NOTE_SIGNATURE kingres install badsig "${gname}" rk-badsig01
    hp_expect "a set that is not newer than the installed package (the installed one again)" E_NOT_NEWER kingres install goodcur "${cname}" rk-notnewer1
    hp_expect "the check of the good set (verify with the dry run) passes" ok kingres check good "${gname}"
    hp_expect "the dependency check refuses a set that needs a package nothing provides" E_DEPENDENCIES kingres check baddep "${bname}"
    hp_expect "an install of that set is refused the same way" E_DEPENDENCIES kingres install baddep "${bname}" rk-baddep01

    # the install: the set contains the helper's own package (the main package carries the helper), and kingres.service is restarted by the package while the helper runs
    since0="$(x systemctl show -p ActiveEnterTimestampMonotonic --value kingres-upgrade.socket)"
    pid0="$(hp_service_pid)"; before="$(hp_installed)"; rk="rk-install-$$"
    out="$(hp_call kingres install good "${gname}" "${rk}" 2>&1 || true)"
    echo "info: install answer: $(printf '%s' "${out}" | head -c 4000)"
    printf '%s
' "${out}" | grep -q "^ok=true" || x journalctl -u "kingres-upgrade@*" --no-pager -n 60 2>&1 | cut -c1-300
    check_eq "the install through the socket is answered ok, after the restart of kingres.service" ok "$(printf '%s\n' "${out}" | hp_code | sed 's/^ok$/ok/')"
    check "the package manager installed the set: another version-release than before" test "${before}" != "$(hp_installed)"
    check_eq "the installed version is the one of the file (the helper replaced its own package, which carries the helper)" "${goodver}" "$(hp_installed)"
    check_eq "the new helper runs and says its version" yes "$(x /opt/kingres/bin/kingres-upgrade-helper version >/dev/null 2>&1 && echo yes)"
    pid1="$(hp_service_pid)"
    check "kingres.service was restarted by the package during the install (another main pid) and runs" bash -c '[ -n "$1" ] && [ "$1" != "$2" ] && [ "$3" = active ]' _ "${pid1}" "${pid0}" "$(x systemctl is-active kingres || true)"
    since1="$(x systemctl show -p ActiveEnterTimestampMonotonic --value kingres-upgrade.socket)"
    check_eq "the install did not restart the socket of the helper (an instance was active: the script left a note instead)" "${since0}" "${since1}"
    check "... and left the note that the new unit applies later" x test -e /run/kingres-upgrade-socket-restart-pending
    out="$(hp_as kingres status -key "${rk}" 2>&1 || true)"
    check "status of the request key says done" bash -c 'grep -q "\"state\":\"done\"" <<<"$1"' _ "${out}"
    after="$(hp_installed)"
    hp_expect "the same request again is answered from its record (done)" ok kingres install good "${gname}" "${rk}"
    check_eq "... and installs nothing again" "${after}" "$(hp_installed)"
    hp_expect "the same request key with another set is refused" E_REQUEST_KEY kingres install baddep "${bname}" "${rk}"
    hp_expect "the first set again, now not newer, is refused" E_NOT_NEWER kingres install good "${gname}" rk-again001
    check "the audit log and the install log are root's and 0600" sh_ \
        'for f in audit.log install.log; do [ "$(stat -c %U:%a /var/lib/kingres-upgrade/$f)" = root:600 ] || { stat -c "%n %U:%a" /var/lib/kingres-upgrade/$f; exit 1; }; done'
    check "the install log has the started line and the end line of the install" sh_ 'grep -q "\"op\":\"install-start\"" /var/lib/kingres-upgrade/install.log && grep -q "\"op\":\"install\",\"request_key\":\"'"${rk}"'\"" /var/lib/kingres-upgrade/install.log'
    check "no helper process and no private copy are left" sh_ '! pgrep -f "[k]ingres-upgrade-helper serve" && [ -z "$(ls -A /var/lib/kingres-upgrade/incoming 2>/dev/null)" ]'
    x userdel kwnobody >/dev/null 2>&1; x userdel kwmember >/dev/null 2>&1; true
    wait_ready
}

# hp_socket_stop_experiment (M6): does stopping the socket kill an accepted instance?  Prints what happened and starts the socket again.
hp_socket_stop_experiment() {
    local alive
    docker exec -d "${name}" runuser -u kingres -- kw-testclient hold 14 || true
    sleep 3
    check "an instance of the helper is active while a connection is held open" sh_ 'systemctl list-units --no-legend --state=active "kingres-upgrade@*.service" | grep -q .'
    x systemctl stop kingres-upgrade.socket || true
    sleep 2
    alive="$(x systemctl list-units --no-legend --state=active,activating 'kingres-upgrade@*.service' | wc -l)"
    echo "info: M6 experiment: instances still active after systemctl stop kingres-upgrade.socket: ${alive}"
    hp_m6_alive="${alive}"
    sleep 14
    x systemctl start kingres-upgrade.socket || true
}
