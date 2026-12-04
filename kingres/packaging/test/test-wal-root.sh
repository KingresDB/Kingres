#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-wal-root.sh
#
# The inputs of the packages that carry the WAL root of the instances (phase 20, ADR 0051), checked without a package build and without Docker:
#   rule      the tmpfiles.d rule is the one constant line "d /var/lib/kingres/wal 0700 kingres kingres -" and nothing else; it names no other path
#   unit      the unit names the root in RequiresMountsFor and applies the rule at every start by the one constant ExecStartPre=+ command; the sandbox is
#             not widened (ProtectSystem=strict stays, ReadWritePaths does not name the root, no capability is added, no AmbientCapabilities)
#   files     the .deb build and the .rpm build install the rule at /usr/lib/tmpfiles.d/kingres-wal.conf and the spec file lists it
#   no helper no setuid or capability helper for the root exists in the packaging (K: kingresd gets nothing new)
# The run of the real unit under systemd (W-M1: a device that is not mounted keeps the service from starting, and the rule puts the ownership right
# after a mount) needs the container of test-deb.sh and test-rpm.sh and is NOT RUN here.
#
# Usage: test-wal-root.sh
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
pkg="${here}/.."
fail=0
ok() { echo "ok: $*"; }
bad() { echo "FAIL: $*"; fail=1; }
has() { grep -Eq -- "$1" "$2"; }

rule="${pkg}/deb/kingres-wal.conf"
unit="${pkg}/deb/kingres.service"

# --- the rule
lines="$(grep -Ev '^[[:space:]]*(#|$)' "${rule}")"
[ "${lines}" = "d /var/lib/kingres/wal 0700 kingres kingres -" ] && ok "the rule is the one constant line" || bad "the rule is not the one constant line: ${lines}"
[ "$(printf '%s\n' "${lines}" | wc -l)" -eq 1 ] && ok "the rule has exactly one line" || bad "the rule has more than one line"

# --- the unit
has '^RequiresMountsFor=/var/lib/kingres /var/lib/kingres/wal$' "${unit}" && ok "the unit names the root in RequiresMountsFor" || bad "RequiresMountsFor of the root is missing"
n="$(grep -c '^ExecStartPre=' "${unit}")"
[ "${n}" -eq 1 ] && has '^ExecStartPre=\+/usr/bin/systemd-tmpfiles --create /usr/lib/tmpfiles\.d/kingres-wal\.conf$' "${unit}" && ok "the one ExecStartPre applies the rule with a constant command" || bad "ExecStartPre is not the one constant command (${n} lines)"
has '^ProtectSystem=strict$' "${unit}" && ok "ProtectSystem=strict stays" || bad "ProtectSystem=strict is gone"
if grep -E '^ReadWritePaths=' "${unit}" | grep -q 'kingres/wal'; then bad "ReadWritePaths names the WAL root"; else ok "ReadWritePaths does not name the WAL root (the root is below a path that the service may already write)"; fi
if grep -Eq '^(AmbientCapabilities|CapabilityBoundingSet)=.' "${unit}"; then bad "the unit adds a capability"; else ok "no capability is added"; fi
has '^NoNewPrivileges=yes$' "${unit}" && ok "NoNewPrivileges=yes stays" || bad "NoNewPrivileges=yes is gone"

# --- the builds
has 'kingres-wal\.conf.*usr/lib/tmpfiles\.d/kingres-wal\.conf' "${pkg}/deb/build-deb.sh" && ok "build-deb.sh installs the rule" || bad "build-deb.sh does not install the rule"
has 'kingres-wal\.conf.*usr/lib/tmpfiles\.d/kingres-wal\.conf' "${pkg}/rpm/make-rpm.sh" && ok "make-rpm.sh installs the rule" || bad "make-rpm.sh does not install the rule"
has '^%\{_tmpfilesdir\}/kingres-wal\.conf$' "${pkg}/rpm/kingres.spec" && ok "the spec file lists the rule" || bad "the spec file does not list the rule"

# --- no helper
if grep -rEn 'setcap|CAP_CHOWN|chmod [ug]\+s|u\+s' "${pkg}/deb" "${pkg}/rpm" "${pkg}/host" 2>/dev/null | grep -v '^[^:]*:[0-9]*:[[:space:]]*#' | grep -q .; then
  bad "a capability or setuid helper is in the packaging"
else
  ok "no capability and no setuid helper is in the packaging"
fi

[ "${fail}" -eq 0 ] && echo "all WAL root package checks passed" || { echo "WAL root package checks FAILED"; exit 1; }
