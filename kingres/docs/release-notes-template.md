<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# KingresDB @VERSION@

Released @DATE@, for PostgreSQL 18 and PostgreSQL 19 from one source.

| | PostgreSQL 18 | PostgreSQL 19 |
|---|---|---|
| Tag | `@TAG18@` | `@TAG19@` |
| PostgreSQL | @PG18_VERSION@ | @PG19_VERSION@ |
| Commit | `@COMMIT18@` | `@COMMIT19@` |

A cluster runs one major. Choose it, and install every server of the cluster from the same one. There is no move between majors yet.

## What is in this release

The links in this list are relative to the directory `kingres/` of the tagged tree.

@CHANGELOG@

## Files

All package and image files are listed in the parts `kingres-SHA256SUMS-<part>`, each signed (`kingres-SHA256SUMS-<part>.note`); see below.

@ARTIFACTS@

## Checks that were run before the tags were made

Each line is a check of the release process (docs/dev/releases.md, "What a release is"), recorded by whoever ran it, with the commit it ran on.

@CHECKS@

## Install and upgrade

The user guide is in `kingres/docs/guide/` of the tagged tree: start with `quickstart.md`, then `install.md` and `upgrade.md`. The limits of this release are in `limitations.md`; read it before you decide what to run on KingresDB.

## Verifying what you downloaded

The checksums of the packages and images of both majors are signed with the project's release key, in several parts: a signed note holds at most 32 lines, so there is no single sums file. Each part, `kingres-SHA256SUMS-<part>` (`pg18-deb`, `pg18-rpm`, `pg18-image`, the same for `pg19`, and `manifest`), lists the files of one major and one kind by their plain names, and `kingres-SHA256SUMS-<part>.note` is a signed note over it. Every file is in exactly one part. Put the files you downloaded in one folder with the parts and their notes, and check every part with the same command:

```
for part in kingres-SHA256SUMS-*; do
    case "${part}" in *.note) continue ;; esac
    sha256sum -c --ignore-missing "${part}"
    files=(); while read -r _ name; do [ -f "${name}" ] && files+=(--binary "${name}"); done <"${part}"
    kingres-verify release verify --sums "${part}" --note "${part}.note" \
        --key <the release key> "${files[@]}"
done
```

Look for `VERIFIED` once for each part. A single file is checked with `kingres-verify release verify --sums kingres-SHA256SUMS-<its part> --note kingres-SHA256SUMS-<its part>.note --key <the release key> --binary <the file>`. Take the release key from the project's documentation (`kingres/verifier/README.md` of the tagged tree, section "The release key"), not from this page, and use a `kingres-verify` built from the tag `@TAG18@` or `@TAG19@` (`kingres/verifier/scripts/build-one.sh`). The packages and images themselves are not signed; the notes over their checksums are. The standalone ledger verifier is built the same way, and an auditor must not use a verifier that came from the cluster they check.

## Licence

The code of KingresDB is released under the GNU Affero General Public License, version 3 only. PostgreSQL code keeps the PostgreSQL License. KingresDB is derived from PostgreSQL; it is not PostgreSQL and is not endorsed by the PostgreSQL project.
