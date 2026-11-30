<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0042: Authentication is in the main package; each language and JIT are optional packages of the same version; `kingres-dev` is separate

- Status: Accepted
- Date: 2026-11-29
- Source in architecture.md: "Phase 16: build options of the released packages and extension packages", decision D2; decided by the project owner on 2026-11-29

## Context

GSSAPI, LDAP and PAM are compiled into the server binary and into `libpq`, so they cannot be a separate package of the same binary. PL/Python, PL/Perl
and the JIT provider are separate shared objects that PostgreSQL loads on first use; a missing `llvmjit` library disables JIT silently for the session
(`src/backend/jit/jit.c`). The packages today are one Debian package `kingres` (the major in the version) and `kingres-pg18`/`kingres-pg19` on each of
four RPM targets ([../../packaging/deb/build-deb.sh](../../packaging/deb/build-deb.sh), [../../packaging/rpm/kingres.spec](../../packaging/rpm/kingres.spec)).
`build.sh` deletes the headers and the PGXS kit, so no package lets anyone build an extension.

## Decision

1. The **main package** holds the server, the clients, `kingresd` and the extensions, with GSSAPI, LDAP and PAM.
2. **PL/Python, PL/Perl and JIT** are three optional packages, each of the **same version and revision** as the main package, each depending on the main
   package at that exact version.
3. **`kingres-dev`** (headers, `pkgconfig`, the PGXS kit, `pg_config`) is a separate package, also at the exact version.
4. Names: Debian `kingres-plpython`, `kingres-plperl`, `kingres-jit`, `kingres-dev` with the major in the version; RPM `kingres-pg<major>-plpython`,
   `-plperl`, `-jit`, `-devel` on each target, consistent with `kingres-pg<major>-<name>` that the spec already reserves for extension packages.
   The detail (the one build and the manifest that splits it, the RPM subpackages, the image tags) is in the design, sections 1 and 3.

## Consequences

- One build gives all packages; the main package's dependency list is computed from the main package's files only, so that it names no interpreter
  and no LLVM library (a build check and a package test).
- `release.sh`, the signed sums, the release notes and the package tests handle five packages per platform and per major (the design, section 7.1).
- A cluster needs the same optional packages on every server where a language is used (ADR 0045), and phase 19's helper installs a **set** of packages
  and not one file (the design, section 7.2).
- The RPM restart on upgrade moves to the end of the transaction so that new modules and the new server are in place together.
- The suffix of the RPM development package (`-devel`) follows the RPM convention and the Debian one follows D2's `kingres-dev`; the RPM also
  provides `kingres-dev` (open question Q4 of the design, with that default).

## Alternatives considered

- **One package with every option:** a large closure (Python, Perl, LLVM) on every server, which D2 declined.
- **A separate authentication package:** impossible without replacing the server binary and `libpq`.
- **One optional package for all three (languages and JIT together):** an operator who wants one language would pull Perl, Python and LLVM; the
  owner chose one package per language and one for JIT.

## Notes

- 2026-11-30: search and bind LDAP with a stored bind password ships in 0.3.0 (decision R-P16-1 of the design of phase 16). The password stays in `pg_hba.conf` as PostgreSQL requires, and the exposure (clear text in the access file, in base backups and standby copies, readable by a superuser through `pg_hba_file_rules`) is told plainly in the guide and the console. Authentication stays in the main package.
