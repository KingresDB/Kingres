#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-deb-postinst-conffile.sh
#
# The postinst of the Debian package on a system where the administrator deleted /etc/kingres/kingresd.env.  The file is a conffile, and dpkg
# does not put back a conffile that was deleted, so an upgrade reaches the postinst without it: the postinst must finish (exit 0) and must not
# make the file again (an empty file made here would be a conffile that the administrator deleted on purpose).  With the file there, it is
# still made root-owned and mode 0600.
#
# Runs the real deb/postinst as root in a throw-away ubuntu:24.04 container (no systemd, no package of KingresDB: every command that the
# script allows to fail does fail; addgroup and adduser are replaced by stand-ins).  Needs docker.
#
#   --image IMAGE   the base image (default ubuntu:24.04)
#   --name NAME     name of the container (default kxpk-postinst-$$)
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib.sh
. "${here}/lib.sh"

image=ubuntu:24.04
name="kxpk-postinst-$$"
while [ "$#" -gt 0 ]; do
    case "$1" in
        --image) image="$2"; shift 2 ;;
        --name) name="$2"; shift 2 ;;
        *) echo "test-deb-postinst-conffile.sh: unknown argument '$1'" >&2; exit 2 ;;
    esac
done
postinst="${here}/../deb/postinst"
check "the postinst is there" test -s "${postinst}"

# The script is passed on standard input (no bind mount: the host path may not be one the daemon can see).
run_case() { # state: present | deleted | first
    local state="$1"
    MSYS_NO_PATHCONV=1 docker run --rm -i --name "${name}" "${image}" sh -c '
        set -u
        state="$1"
        cat >/tmp/postinst; chmod 0755 /tmp/postinst
        # the base image has no adduser: stand-ins that make the same group and user (the postinst only needs them to exist)
        printf "#!/bin/sh\ngroupadd -r kingres\n" >/usr/sbin/addgroup
        printf "#!/bin/sh\nuseradd -r -g kingres -M -d /var/lib/kingres -s /usr/sbin/nologin kingres\n" >/usr/sbin/adduser
        chmod 0755 /usr/sbin/addgroup /usr/sbin/adduser
        mkdir -p /etc/kingres /opt/kingres/bin
        case "${state}" in
            present) printf "#KINGRES_METRICS_TOKEN=x\n" >/etc/kingres/kingresd.env; chmod 0644 /etc/kingres/kingresd.env ;;
        esac
        old=""; [ "${state}" = first ] || old=0.4.0
        /tmp/postinst configure ${old} >/tmp/out 2>&1; rc=$?
        cat /tmp/out
        echo "rc=${rc}"
        if [ -e /etc/kingres/kingresd.env ]; then echo "env=$(stat -c "%U:%G %a" /etc/kingres/kingresd.env)"; else echo env=absent; fi
    ' sh "${state}" <"${postinst}"
}

note "the file is there: it is made root-owned, mode 0600"
out="$(run_case present)"
check "postinst exits 0" grep -qx 'rc=0' <<<"${out}"
check "kingresd.env is root:root 600" grep -qx 'env=root:root 600' <<<"${out}"

note "the administrator deleted the conffile (an upgrade)"
out="$(run_case deleted)"
check "postinst exits 0" grep -qx 'rc=0' <<<"${out}"
check "the deleted conffile is not made again" grep -qx 'env=absent' <<<"${out}"

summary
