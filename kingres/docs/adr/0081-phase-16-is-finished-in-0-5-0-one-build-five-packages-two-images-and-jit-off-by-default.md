<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0081: Phase 16 is finished in 0.5.0: one build, five packages, two images, the language entries, and JIT off by default

- Status: Accepted (the owner decided on 2026-12-13 that release 0.5.0 finishes phase 16; the choices inside the design were made on its recommendations)
- Date: 2026-12-13
- Source: [../design/build-options-phase16.md](../design/build-options-phase16.md) (sections 1, 3, 4.4, 7 and 11); ADR 0041 to 0046, ADR 0057.

## Context

Release 0.3.0 shipped GSSAPI, LDAP and PAM and the control plane for them; 0.3.1 shipped the stored LDAP bind password. PL/Python, PL/Perl and JIT, the split into packages, `kingres-dev`, the RPM extension packages and the language entries of the registry were moved to a later release. The control plane for them (the package state, `packageSetDiffers`, the confirmation and the audit of an untrusted language, the console card, the CLI flags) was already merged. This ADR records what finishing the build side decided.

## Decision

1. **One build with all six options on** (`-Dgssapi -Dldap -Dpam -Dplpython -Dplperl -Dllvm` `=enabled`), on both majors, from `build.sh`. `packages.manifest` splits the staged tree into the main package, `plpython`, `plperl`, `jit` and `dev`; `split-packages.sh` and `build-options.sh check-links` run inside `build.sh` and fail the build when a file of the main package links libpython, libperl or libLLVM. The files of the other packages are moved to `WORK/stage-<name>`, so `WORK/stage` is the main package as before.
2. **Names.** Debian: `kingres`, `kingres-plpython`, `kingres-plperl`, `kingres-jit`, `kingres-dev`. RPM: `kingres-pg<M>`, `-plpython`, `-plperl`, `-jit` and `-devel` (which also provides `kingres-dev`; question Q4, the recommended default). One spec makes all five RPMs.
3. **Dependencies.** Every other package depends on the main package at the exact version (Debian `= version`, RPM `= version-release`). The Debian main package `Breaks` the other four in both directions (`<<` and `>>`). The optional packages have no maintainer scripts and never restart the service. The Perl package also depends on the Perl interpreter (`perl`, `perl-interpreter`), because PL/Perl loads modules that no library dependency names. The RPM main package restarts the service in `%posttrans` from a state written by `%pre` to `/run/kingres-rpm-state` (install, active, stopped), only where systemd runs.
4. **`bin/pg_config` stays in the main package** (it is the `PG_CONFIG` of PGXS and of `kingres-pg_config`, and needs no header). `kingres-dev` owns the headers, `pkgconfig`, the PGXS kit, `libpq.so` and the static `libpgcommon` and `libpgport`. `ecpg`, its libraries and `libpq.a` are in no package.
5. **The bundled extensions are built with `with_llvm=no`**, so they carry no bitcode and their digests do not depend on the `jit` package. The digests of the registry did not change (checked by the build, which compares the staged files with the registry).
6. **The version in `share/packages/<name>.json` is `<version>+pg<major>`** without the packaging revision, so that `packageSetDiffers` compares source builds and not repackaging; the exact dependency of the packages already ties them to one revision.
7. **Two images per major** (Q3): `kingres:<v>-pg<M>` without interpreters and JIT, and `kingres:<v>-pg<M>-full` built FROM it with the three optional packages' files and libraries and Perl. `kingres-dev` is not in either image.
8. **The registry lists `plpython3u`, `plperlu` and `plperl`** (contrib-style entries with `package`; `untrustedLanguage` for the first two; `revokePublicUsage` for `plperl`, which is not `trustedOk`). The transform modules are not listed yet (Q8, the recommended default). PL/Tcl and NLS stay off.
9. **JIT is off by default in the managed configuration** (`jit = off` among the derived defaults of `RenderManaged`; any override wins, so an administrator switches it on at any level). Question Q5 allowed PostgreSQL's default only if the forced-JIT run of the `kingres_shard`, `kingres_columnar` and `kingres_ledger` suites passed on both majors; that run is a full suite run, which the owner's permanent test rule (2026-12-12) forbids as a precaution, so it was not made and the safer default is chosen. It is revisited with the measurements of phase 17. A server without the `jit` package ignores the setting, so a cluster that installs the package gets no change of behaviour until someone switches `jit` on.
10. **The RPM builder pins are renewed** with `rpm/pin-builder.sh` because the builder package set grew (python3-devel, perl-devel, perl-ExtUtils-Embed, llvm-devel, clang).

## Consequences

- A release carries five packages per platform and two images per major; `release.sh` lists them all in the signed sums and the notes.
- No REST change, so no contract revision: the catalogue gets three more entries, and the console and CLI already show the package state and ask the confirmation of an untrusted language.
- A server that runs from the plain image cannot create a language; the `-full` image can, after `kingres_admin` switches it on.
- JIT costs nothing until it is switched on; the guide says how, and says that LLVM keeps compiled code in the memory of a long-lived backend.

## Findings of the build and the tests (2026-12-13)

- **No bitcode.** The meson build of PostgreSQL 18 and 19 makes no bitcode of the server or of any module (its own build file says "TODO: requires bitcode generation to be implemented for meson"). The `jit` package is therefore `llvmjit.so`, `llvmjit_types.bc` and its package record; JIT compiles expressions and tuple deforming but does not inline server functions. The manifest still lists `lib/postgresql/bitcode/*` for a build that makes it. JIT was measured to work: a scan with `jit_above_cost = 0` shows the JIT summary of EXPLAIN ANALYZE (it is hidden by `COSTS OFF`).
- **Libraries of the optional modules.** Debian: `dpkg-shlibdeps` per package (`libllvm18`, `libpython3.12`, `libperl5.38t64`, ...). RPM: rpm makes library requirements only for executables, so `make-rpm.sh` reads the `NEEDED` sonames of the modules of each package and writes them as `Requires` (the C library and the private libpq are left out); `kingres-pg<N>-plperl` also requires `perl-interpreter`.
- **RPM directories.** The main package excludes the directories that only another package has (`/opt/kingres/include`, `/opt/kingres/share/packages`), so it owns no empty directory of theirs.
- **`libpgfeutils.a`** goes to `kingres-dev` (rpmlint called it a development file in the main package).
- **Extension digests did not change.** With the six options on and `with_llvm=no`, the staged extensions equal the digests of the registry on Ubuntu 24.04, Debian 12 and 13, and, for the RPM targets, on el9 with PostgreSQL 18 (the other RPM builds were made with the discovery switch and their logs were not read before the build machine ran out of disk); nothing was re-pinned. The RPM extension digests must be checked again with the renewed pins before the release. The renewal of the RPM builder pins (new packages joined the builder, and the pin tool installs the packages of the day) is the reason to check this again at integration with the pins of the 0.4.1 line, which were renewed separately: run `rpm/pin-builder.sh` once more on the integrated tree and compare the extension digests.
- **The Ubuntu package** is built here like the others in a container (the image build stage with the upgrade helper left in), because the build host's tools are not those of a release build.
