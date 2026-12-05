#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-wal-mount.sh
#
# W-M1 of phase 20 (design section 17, ADR 0051): the real unit file of the package under systemd, with the sandbox it really has, and a file system mounted
# at the WAL root /var/lib/kingres/wal. Only the program differs: ExecStart and ExecStop are replaced by a probe that writes a file below the root every
# second and records what it sees, so that no package build and no PostgreSQL are needed. The checks:
#   before    a file system mounted before the service starts is writable by the service user after the ownership rule (ExecStartPre=+), which gives the
#             root of a new file system to the service user (0700)
#   running   a file system mounted WHILE the service runs: whether the running service sees it (the answer of the test is written to the output either way;
#             the design expects that the ownership rule needs a start of the service, and that the manager-only restart is enough)
#   rule      after the manager-only restart (kill of the main process, Restart=always) the ownership rule has run and the root is writable
#   none      with no device (a plain directory) the unit starts and RequiresMountsFor is harmless
#   failing   a device that fails to mount (a mount unit for the root that cannot succeed) keeps the service from starting
#   caps      the service has empty capability sets (CapEff, CapPrm, CapAmb, CapBnd all zero) and NoNewPrivileges
# The file systems are tmpfs, mounted inside the container (its own mount namespace); nothing is mounted on the host of the container and no loop device
# is used. The container needs --privileged and the host cgroup namespace to run systemd, like test-deb.sh; it is named by --name and removed at the end.
#
# Usage: test-wal-mount.sh [--image IMAGE] [--name NAME] [--keep]
#   --image  the systemd test image (default kingres-systemd-test:latest, built from Dockerfile.systemd)
#   --name   the container name (default kingres-wal-mount-test)
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
pkg="${here}/.."
image="kingres-systemd-test:latest"
name="kingres-wal-mount-test"
keep=0
while [ "$#" -gt 0 ]; do
    case "$1" in
        --image) image="$2"; shift 2 ;;
        --name) name="$2"; shift 2 ;;
        --keep) keep=1; shift ;;
        *) echo "test-wal-mount.sh: unknown argument '$1'" >&2; exit 2 ;;
    esac
done

docker rm -f "${name}" >/dev/null 2>&1 || true
cleanup() { [ "${keep}" -eq 1 ] || docker rm -f "${name}" >/dev/null 2>&1 || true; }
trap cleanup EXIT

docker run --detach --name "${name}" --privileged --cgroupns=host --tmpfs /run --tmpfs /run/lock "${image}" >/dev/null
for _ in $(seq 1 60); do
    s="$(docker exec "${name}" systemctl is-system-running 2>/dev/null || true)"
    case "${s}" in running | degraded) break ;; esac
    sleep 1
done

# The real unit and the real rule; the program is the probe.
unit="$(mktemp)"
sed -e 's|^ExecStart=.*|ExecStart=/usr/local/bin/wm1-probe|' -e '/^ExecStop=/d' -e '/^EnvironmentFile=/d' -e 's|^Type=notify|Type=simple|' -e '/^NotifyAccess=/d' \
    -e 's|^RuntimeDirectory=.*|RuntimeDirectory=kingres|' "${pkg}/deb/kingres.service" >"${unit}"
probe="$(mktemp)"
cat >"${probe}" <<'EOF'
#!/bin/bash
# records, once a second, what the service sees at the WAL root and whether it can write there
log=/var/lib/kingres/probe.log
while true; do
    w=denied
    if f="$(mktemp /var/lib/kingres/wal/.probe.XXXXXX 2>/dev/null)"; then rm -f "$f"; w=ok; fi
    m=$(awk '$5 == "/var/lib/kingres/wal" {print $9}' /proc/self/mountinfo | head -1)
    echo "$(date +%s) write=${w} fstype=${m:-none} uid=$(id -u) owner=$(stat -c %U /var/lib/kingres/wal 2>/dev/null)" >>"$log"
    sleep 1
done
EOF
docker cp "${unit}" "${name}:/etc/systemd/system/kingres.service"
docker cp "${pkg}/deb/kingres-wal.conf" "${name}:/usr/lib/tmpfiles.d/kingres-wal.conf"
docker cp "${probe}" "${name}:/usr/local/bin/wm1-probe"
rm -f "${unit}" "${probe}"
dx() { docker exec "${name}" bash -c "$1"; }
dx 'chmod 0755 /usr/local/bin/wm1-probe; chmod 0644 /etc/systemd/system/kingres.service /usr/lib/tmpfiles.d/kingres-wal.conf; useradd --system --home-dir /var/lib/kingres --shell /usr/sbin/nologin kingres; mkdir -p /var/lib/kingres; chown kingres:kingres /var/lib/kingres; chmod 0750 /var/lib/kingres; systemctl daemon-reload'

passed=0; failed=0; notes=()
pass() { printf 'PASS  %s\n' "$1"; passed=$((passed + 1)); }
fail() { printf 'FAIL  %s\n' "$1"; failed=$((failed + 1)); }
note() { printf 'NOTE  %s\n' "$1"; notes+=("$1"); }
check() { local what="$1"; shift; if "$@" >/dev/null 2>&1; then pass "${what}"; else fail "${what}"; fi; }
last() { dx 'tail -n 1 /var/lib/kingres/probe.log' 2>/dev/null; }
wait_log() { # wait_log PATTERN SECONDS
    for _ in $(seq 1 "$2"); do last | grep -Eq "$1" && return 0; sleep 1; done
    return 1
}
newlog() { dx 'rm -f /var/lib/kingres/probe.log'; }

# --- none: no device; the plain directory below the data path
dx 'mkdir -p /var/lib/kingres/wal'
newlog
dx 'systemctl start kingres'
check "none: with no device the service starts (RequiresMountsFor is harmless)" wait_log 'write=ok fstype=none uid=[0-9]+ owner=kingres' 15
dx 'systemctl stop kingres'

# --- before: a file system mounted before the start
dx 'mount -t tmpfs -o size=64m tmpfs /var/lib/kingres/wal; stat -c "%U %a" /var/lib/kingres/wal'
echo "      the root of the new file system before the service: $(dx 'stat -c "%U:%G %a" /var/lib/kingres/wal')"
newlog
dx 'systemctl start kingres'
check "before: the service writes below a file system mounted before its start" wait_log 'write=ok fstype=tmpfs' 15
check "before: the ownership rule gave the root to kingres (0700)" test "$(dx 'stat -c "%U:%G %a" /var/lib/kingres/wal')" = "kingres:kingres 700"
pid="$(dx 'systemctl show -p MainPID --value kingres')"

# --- caps
caps="$(dx "grep -E '^(CapInh|CapPrm|CapEff|CapBnd|CapAmb):' /proc/${pid}/status | awk '{print \$2}' | sort -u")"
check "caps: every capability set of the service is empty" test "${caps}" = "0000000000000000"
check "caps: NoNewPrivileges is set" test "$(dx "grep -E '^NoNewPrivs:' /proc/${pid}/status | awk '{print \$2}'")" = "1"

# --- rule: the manager-only restart (kill of the main process, Restart=always)
newlog
dx 'chown root:root /var/lib/kingres/wal; chmod 0755 /var/lib/kingres/wal'
dx 'systemctl kill --kill-whom=main --signal=SIGTERM kingres'
check "rule: after the restart of the manager alone the rule has put the owner right and the service writes" wait_log 'write=ok fstype=tmpfs uid=[0-9]+ owner=kingres' 30
dx 'systemctl stop kingres; umount /var/lib/kingres/wal'

# --- running: a file system mounted while the service runs
newlog
dx 'systemctl start kingres'
check "running: the service runs on the plain directory first" wait_log 'write=ok fstype=none' 15
dx 'mount -t tmpfs -o size=64m tmpfs /var/lib/kingres/wal'
sleep 5
seen="$(last)"
if printf '%s' "${seen}" | grep -q 'fstype=tmpfs'; then
    note "running: a file system mounted while the service runs IS visible in its namespace (${seen#* })"
    if printf '%s' "${seen}" | grep -q 'write=ok'; then
        note "running: and it is writable without a restart"
    else
        note "running: and it is NOT writable until the ownership rule runs (${seen#* }); a start of the service applies the rule"
    fi
else
    note "running: a file system mounted while the service runs is NOT visible in its namespace (${seen#* }); a start of the service is needed"
fi
newlog
dx 'systemctl kill --kill-whom=main --signal=SIGTERM kingres'
check "running: after the restart of the manager alone the mount is visible and the rule has made it writable" wait_log 'write=ok fstype=tmpfs uid=[0-9]+ owner=kingres' 30
newlog
dx 'systemctl restart kingres'
check "running: after a restart of the service the mount is visible and writable" wait_log 'write=ok fstype=tmpfs uid=[0-9]+ owner=kingres' 30
dx 'systemctl stop kingres; umount /var/lib/kingres/wal'

# --- failing: a device that cannot be mounted keeps the service down
dx 'cat >/etc/systemd/system/var-lib-kingres-wal.mount <<EOF
[Unit]
Description=A device that is not there
[Mount]
What=/dev/kingres-no-such-device
Where=/var/lib/kingres/wal
Type=ext4
EOF
systemctl daemon-reload'
dx 'systemctl start kingres' || true
sleep 2
check "failing: the service is not active when the device fails to mount" test "$(dx 'systemctl is-active kingres || true')" != "active"
check "failing: the reason is the dependency on the mount" bash -c "docker exec ${name} journalctl -u kingres --no-pager | grep -q 'Dependency failed'"
dx 'rm -f /etc/systemd/system/var-lib-kingres-wal.mount; systemctl daemon-reload; systemctl reset-failed || true'

printf '\n%d passed, %d failed\n' "${passed}" "${failed}"
for n in "${notes[@]}"; do printf '  %s\n' "${n}"; done
[ "${failed}" -eq 0 ]
