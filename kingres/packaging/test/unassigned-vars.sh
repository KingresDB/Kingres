#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/unassigned-vars.sh SCRIPT
#
# Print the names of the lower-case variables that SCRIPT expands (${name}, ${name:-..}, ${name[@]}) and never assigns (name=, name+=, for name in, read -r name,
# local name, a function parameter named in a "name() {" line is not a variable).  A script under "set -u" dies at the first of them, and "bash -n" does not see it:
# (the dpkg-query field ${db:Status-Status} in single quotes is not a variable and is skipped); an edit that deleted the line tmp="$(mktemp -d)" passed every other check.  Exit 1 when there is one.
set -euo pipefail
f="${1:?usage: unassigned-vars.sh SCRIPT}"
bad=""
for v in $(grep -v '^[[:space:]]*#' "${f}" | sed 's/${db://g' | grep -oE '\$\{[a-z_][a-z_0-9]*[^a-z_0-9]' | sed -E 's/^\$\{//; s/.$//' | sort -u); do
    if ! grep -Eq "(^|[[:space:];(&|])${v}\+?=|for ${v} in|read (-[a-z]+ )*([a-z_]+ )*${v}( |;|\$)|local ${v}|declare [-a-zA-Z]* ?${v}" "${f}"; then bad="${bad} ${v}"; fi
done
if [ -n "${bad}" ]; then echo "${f}: expanded but never assigned:${bad}" >&2; exit 1; fi
