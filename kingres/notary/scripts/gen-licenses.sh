#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# Copies the licence files (LICENSE, COPYING, NOTICE, PATENTS) of every third-party module that links into kingres-notary into licenses/<module>/,
# and writes licenses/MODULES.txt (module, version, licence kind, sha256 of the licence file). The package ships the directory. Run it from kingres/notary after every
# change of go.mod; a test (licenses/licenses_test.go) fails when a linked module has no licence file here.
set -euo pipefail
cd "$(dirname "$0")/.."
out=licenses
find "$out" -mindepth 1 -maxdepth 1 ! -name '*.go' ! -name README.md -exec rm -rf {} +
: > "$out/MODULES.txt"
go list -deps -f '{{with .Module}}{{.Path}}|{{.Version}}|{{.Dir}}{{end}}' ./cmd/kingres-notary | sort -u | while IFS='|' read -r path ver dir; do
  case "$path" in github.com/KingresDB/*) continue ;; esac
  if command -v cygpath >/dev/null 2>&1; then dir=$(cygpath -u "$dir"); fi
  dest="$out/$path"
  mkdir -p "$dest"
  chmod -R u+w "$dest"
  kind=UNKNOWN
  for f in "$dir"/*; do
    b=$(basename "$f")
    case "$b" in
      LICENSE*|LICENCE*|COPYING*|NOTICE*|PATENTS*|UNLICENSE*) cp "$f" "$dest/$b" ;;
    esac
  done
  lf=$(ls "$dest" | grep -i -E '^(LICEN[SC]E|COPYING|UNLICENSE)' | head -1 || true)
  if [ -n "$lf" ]; then
    if grep -qi "Mozilla Public License" "$dest/$lf"; then kind=MPL-2.0
    elif grep -qi "apache license" "$dest/$lf"; then kind=Apache-2.0
    elif grep -qi "Permission is hereby granted, free of charge" "$dest/$lf"; then kind=MIT
    elif grep -qi "Redistribution and use in source and binary" "$dest/$lf"; then kind=BSD
    elif grep -qi "^ISC License" "$dest/$lf"; then kind=ISC
    fi
  fi
  sum=none
  if [ -n "$lf" ]; then sum=$(sha256sum "$dest/$lf" | cut -d" " -f1); fi
  printf "%s %s %s %s
" "$path" "$ver" "$kind" "$sum" >> "$out/MODULES.txt"
done
echo "wrote $(wc -l < "$out/MODULES.txt") modules to $out/MODULES.txt"
