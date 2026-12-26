#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/cdc/test/test-driver.sh: tests of kingres-cdc-driver in a scratch root (no root needed, no install).
# Usage: test-driver.sh        (prints one line per check, exits 1 on the first failure)
set -u
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
drv="${here}/../kingres-cdc-driver"
work="$(mktemp -d)" # set TMPDIR to a scratch folder
trap 'rm -rf "${work}"' EXIT
export KINGRES_CDC_ROOT="${work}/root" KINGRES_CDC_DRIVER_TEST=1
mkdir -p "${KINGRES_CDC_ROOT}"
pass=0
ok() { pass=$((pass + 1)); printf 'ok   %s\n' "$1"; }
fail() { printf 'FAIL %s\n' "$1" >&2; exit 1; }
expect_fail() { # description command...
    d="$1"; shift
    if "$@" >"${work}/out" 2>&1; then fail "${d} (succeeded)"; else ok "${d}"; fi
}
mkjar() { # file : a ZIP with a manifest (python3, so that no zip program is needed)
    python3 -c 'import sys, zipfile; z = zipfile.ZipFile(sys.argv[1], "w"); z.writestr("META-INF/MANIFEST.MF", "Manifest-Version: 1.0\nImplementation-Version: 9.9\n"); z.close()' "$1"
}
mkjar "${work}/good.jar"
sha="$(sha256sum "${work}/good.jar" | cut -d' ' -f1)"

"${drv}" add --kind mysql "${work}/good.jar" >"${work}/out" 2>&1 || fail "add a good jar"
ok "add a good jar"
[ -f "${KINGRES_CDC_ROOT}/drivers/mysql/good.jar" ] && ok "the file is in the kind's directory" || fail "file not installed"
grep -q "^mysql	good.jar	.*	${sha}	9.9	" "${KINGRES_CDC_ROOT}/drivers.manifest" && ok "the manifest has kind, name, size, digest, version" || fail "manifest line"
[ "$(stat -c %a "${KINGRES_CDC_ROOT}/drivers/mysql/good.jar")" = 644 ] && ok "mode 0644" || fail "mode"
"${drv}" add --kind mysql "${work}/good.jar" >/dev/null 2>&1
[ "$(grep -c "good.jar" "${KINGRES_CDC_ROOT}/drivers.manifest")" = 1 ] && ok "adding again replaces the manifest line" || fail "duplicate line"
"${drv}" add --kind db2 --sha256 "${sha}" "${work}/good.jar" >/dev/null 2>&1 && ok "a given digest that matches is accepted" || fail "digest accepted"
expect_fail "a given digest that differs is refused" "${drv}" add --kind oracle --sha256 0000 "${work}/good.jar"
expect_fail "an unknown kind is refused" "${drv}" add --kind postgres "${work}/good.jar"
printf 'not a zip' >"${work}/bad.jar"
expect_fail "a file that is not a ZIP is refused" "${drv}" add --kind mysql "${work}/bad.jar"
cp "${work}/good.jar" "${work}/x.txt"
expect_fail "a file that is not a .jar is refused" "${drv}" add --kind mysql "${work}/x.txt"
cp "${work}/good.jar" "${work}/we ird.jar"
expect_fail "a file name with a space is refused" "${drv}" add --kind mysql "${work}/we ird.jar"
ln -s "${work}/good.jar" "${work}/link.jar"
expect_fail "a symbolic link is refused" "${drv}" add --kind mysql "${work}/link.jar"
expect_fail "a directory is refused" "${drv}" add --kind mysql "${work}"
expect_fail "an unknown option is refused" "${drv}" add --kind mysql --evil "${work}/good.jar"
expect_fail "no command is refused" "${drv}"
"${drv}" list | grep -q "good.jar" && ok "list shows the manifest" || fail "list"
"${drv}" add --kind mysql "${work}/good.jar" >/dev/null 2>&1
cp "${work}/good.jar" "${work}/g.od.jar"; cp "${work}/good.jar" "${work}/gXod.jar"
"${drv}" add --kind mysql "${work}/g.od.jar" >/dev/null 2>&1; "${drv}" add --kind mysql "${work}/gXod.jar" >/dev/null 2>&1
"${drv}" remove --kind mysql g.od.jar >/dev/null 2>&1 || fail "remove a name with a dot"
grep -q "^mysql	gXod.jar	" "${KINGRES_CDC_ROOT}/drivers.manifest" && ! grep -qF "mysql	g.od.jar	" "${KINGRES_CDC_ROOT}/drivers.manifest" && ok "removing g.od.jar leaves the line of gXod.jar (a dot is not a pattern)" || fail "a dot in a name removed another line"
"${drv}" remove --kind mysql gXod.jar >/dev/null 2>&1
"${drv}" remove --kind mysql good.jar >/dev/null 2>&1 || fail "remove"
[ ! -e "${KINGRES_CDC_ROOT}/drivers/mysql/good.jar" ] && ! grep -q "^mysql	good.jar" "${KINGRES_CDC_ROOT}/drivers.manifest" && ok "remove deletes the file and its line" || fail "remove left something"
"${drv}" remove --kind mysql "../../etc/passwd" >/dev/null 2>&1
[ -e /etc/passwd ] && ok "a path in the name to remove is reduced to its base name" || fail "path traversal"
unset KINGRES_CDC_DRIVER_TEST
if [ "$(id -u)" != 0 ]; then expect_fail "without the test switch only root may run it" "${drv}" list; fi
# the sidecar of Kubernetes: not root, the manifest in the volume (KINGRES_CDC_MANIFEST)
mkdir -p "${work}/vol"
if [ "$(id -u)" != 0 ]; then
    KINGRES_CDC_MANIFEST="${work}/vol/.manifest" KINGRES_CDC_DRIVER_NONROOT=1 "${drv}" add --kind oracle --sha256 "${sha}" "${work}/good.jar" >/dev/null 2>&1 || fail "add with KINGRES_CDC_MANIFEST and NONROOT"
    grep -q "^oracle	good.jar	.*	${sha}	" "${work}/vol/.manifest" && ok "KINGRES_CDC_MANIFEST puts the manifest line in the named file" || fail "manifest in the volume"
    [ ! -e "${KINGRES_CDC_ROOT}/drivers.manifest" ] || ! grep -q "^oracle" "${KINGRES_CDC_ROOT}/drivers.manifest" && ok "the manifest of the root is not written when another is named" || fail "wrote the root manifest"
fi
printf '%s checks passed\n' "${pass}"
