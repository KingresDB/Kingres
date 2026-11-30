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

All package and image files are listed in `kingres-SHA256SUMS`, which is signed (`kingres-SHA256SUMS.note`); see below.

@ARTIFACTS@

## Checks that were run before the tags were made

Each line is a check of the release process (docs/dev/releases.md, "What a release is"), recorded by whoever ran it, with the commit it ran on.

@CHECKS@

## Install and upgrade

The user guide is in `kingres/docs/guide/` of the tagged tree: start with `quickstart.md`, then `install.md` and `upgrade.md`. The limits of this release are in `limitations.md`; read it before you decide what to run on KingresDB.

## Verifying what you downloaded

The checksums of the packages and images of both majors are signed with the project's release key. `kingres-SHA256SUMS` lists the files by their plain names and `kingres-SHA256SUMS.note` is a signed note over it. Put the files you downloaded in one folder with those two and check them:

```
sha256sum -c --ignore-missing kingres-SHA256SUMS
kingres-verify release verify --sums kingres-SHA256SUMS --note kingres-SHA256SUMS.note \
    --key <the release key> --binary <a file you downloaded>
```

Look for `VERIFIED`. Take the release key from the project's documentation (`kingres/verifier/README.md` of the tagged tree, section "The release key"), not from this page, and use a `kingres-verify` built from the tag `@TAG18@` or `@TAG19@` (`kingres/verifier/scripts/build-one.sh`). The packages and images themselves are not signed; the note over their checksums is. The standalone ledger verifier is built the same way, and an auditor must not use a verifier that came from the cluster they check.

## Licence

The code of KingresDB is released under the GNU Affero General Public License, version 3 only. PostgreSQL code keeps the PostgreSQL License. KingresDB is derived from PostgreSQL; it is not PostgreSQL and is not endorsed by the PostgreSQL project.
