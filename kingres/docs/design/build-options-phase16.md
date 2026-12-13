<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Build options of the released packages: design of phase 16

Status: finished in release 0.5.0 (ADR 0081); the text below is the design as decided by the project owner (2026-11-29 and 2026-11-30) and ready for implementation. **Built in 0.3.0 (authentication) and 0.5.0 (the rest).** Read the text as the design; ADR 0081 records the final choices.
Phase 16 was planned for release 0.3.0 with phases 19, 20 and 21 ([ADR 0057](../adr/0057-the-release-plan-after-0-2-0.md)).

The owner decided D1, D2 and D3 on 2026-11-29 ([ADR 0041](../adr/0041-the-released-packages-switch-on-gssapi-ldap-pam-pl-python-pl-perl-and-jit.md),
[ADR 0042](../adr/0042-authentication-in-the-main-package-languages-and-jit-as-optional-packages-and-kingres-dev-separate.md),
[ADR 0043](../adr/0043-the-authentication-libraries-become-hard-dependencies-after-their-size-and-dependencies-are-measured.md)). D4, D5, D6 and
the questions Q1, Q2, Q3, Q6, Q7 and LDAP9B were decided on 2026-11-30 (the table below). What this design added is now **Accepted**:
[ADR 0044](../adr/0044-untrusted-languages-are-registry-entries-that-need-their-package-and-are-audited.md),
[ADR 0045](../adr/0045-every-server-of-a-cluster-has-the-same-package-set-and-a-difference-is-an-alert.md) and
[ADR 0046](../adr/0046-the-unit-of-a-package-installation-is-a-set-and-phase-19s-helper-must-take-one.md). The early security review of 4.3 (0 critical, 3 high, 10 medium, 6 low) is answered in section 4.3a and tabled in section 13. What stays a **[Recommendation]** of the design
are the sizes in section 9, Q4, Q5 and Q8 (section 11). **Search and bind with a stored bind password (increment 9b) is held out of 0.3.0 and planned for 0.3.1** (owner decision of 2026-12-04, revising R-P16-1; [ADR 0062](../adr/0062-the-stored-ldap-bind-password-is-held-out-of-0-3-0.md)); the code is kept behind one gate.

The three kinds of statement of architecture.md are kept apart: sourced facts cite a file, **[Recommendation]** items are proposals,
**[Needs verification]** items are figures or behaviours that nothing in the repository settles and that a build will measure (the plan is
section 6).

## Scope of release 0.3.0 (owner decision of 2026-12-03)

GSSAPI, LDAP and PAM are turned on in the main build of every package and image (`build.sh`: `-Dgssapi=enabled -Dldap=enabled -Dpam=enabled`; `share/BUILD-OPTIONS` is written and `bin/postgres` is checked to link the three libraries). The packages depend on `libgssapi-krb5`, `libldap` and `libpam`, which `dpkg-shlibdeps` and `rpm` find by themselves; the builders get the development packages. Everything already built in the control plane, the console and the command line ships: the methods in the network rules, `externalAuth` roles, the keytab check, the package state and its alerts, the stored LDAP bind password and its rotation, and the console and CLI parts.

**Moved to a later release:** the split into packages (`packages.manifest`, `split-packages.sh` and `build-options.sh` stay as tested scripts; no package is built from them), `kingres-dev`, PL/Python, PL/Perl and JIT (the options stay off, `BUILD-OPTIONS` says so), the extension packages for the RPM targets, the G1 measurement of increment 1, and the language entries of the registry (the mechanics exist; the list needs the owner). Increments 1, 3, 5 (for the languages and JIT), 7, 8 and the parts of 2 and 9 that belong to the split are not part of 0.3.0.

**What users get:** LDAP, Kerberos and PAM sign-in for SQL clients (the console sign-in stays by password), on every platform. **What they do not get yet:** PL/Python, PL/Perl, JIT, `kingres-dev`, a package set to check (there is one package), and third-party extension packages on the RPM targets.

The rest of this document describes the whole phase; where it says that something ships in 0.3.0 (D6, section 9), read it with this section.

## Owner decisions of 2026-11-30

| Question | Decision | Where it applies |
|---|---|---|
| D4 | Untrusted languages are allowed in a cluster managed from the console, with the package check and the audit (ADR 0044 accepted as written) | 4.4, ADR 0044 |
| Q2 | `kingres_admin` may switch on an untrusted language, after a confirmation text that names the risk and with a reason that goes into the audit | 4.4 item 2 |
| D5 | SELinux, libcurl and libxslt stay off until a customer asks; phase 16 does not touch them | Part A table, 1.1 |
| D6 | Phase 16 ships in release 0.3.0 with phases 19, 20 and 21 (not in its own release after 0.3.0) | Status, 7.2, 9, ADR 0057 |
| ADR0045 | The alert on a different package set is accepted as proposed; a mixed set is not refused at `add_node` beyond the existing KE004 path | 3.4, 4.5, ADR 0045 |
| ADR0046 | Installation by set and the ordering rule are accepted as proposed | 3.3, 7.2 item 8, ADR 0046 |
| LDAP9B | LDAP **simple bind and search and bind both ship in the first release** (decided; read with R-P16-1 below: the stored bind password is included) | 4.1, 4.3, 7.3, 8, 9 |
| R-P16-1 | **Built in 0.3.1 as option (c): [ldap-password-hook-0.3.1.md](ldap-password-hook-0.3.1.md).** **Revised on 2026-12-04 by the owner: the stored bind password is held out of 0.3.0 and the real fix, option (c) (`ldap_password_hook` with an encrypted value), is planned for 0.3.1, because PostgreSQL writes the matched `pg_hba.conf` line, password included, to its log on a failed login (review finding H1); the operations refuse with `unsupported_operation`, a rule that names a reference is refused, the renderer never writes `ldapbindpasswd`, and the code stays behind `secretstore.StoredPasswordAvailable()`.** Original decision of 2026-11-30, kept as history: **Accept it and document it** (the owner chose this, not the recommendation): the LDAP bind password of search and bind stays in `pg_hba.conf` as PostgreSQL requires; the exposure (clear text in the access file, in base backups and standby copies, readable by a superuser through `pg_hba_file_rules`) is written plainly in the guide and the console and confirmed before the password is stored; increment 9b ships in 0.3.0 and builds the shared credential store; the binding of the secret to its servers, TLS and bind DN, and the refusal of plain `ldap://`, stay | 4.3, 7.3, 8, 9 |
| R-P16-2 | **Accept, as decided, with the power stated**: switching on an untrusted language by `kingres_admin` stays; the console, the guide and ADR 0044 say plainly that it gives the power of the server's service user, which can read the certificate authority key, the ledger keys and the credential files; audited with its reason | 4.4 items 2 and 4, ADR 0044 |
| Q1 | The limits of the rule for "unusual" are accepted as proposed (20 packages, 50 MB, 10 percent, 10 MB download, twice the median, no repository outside the distribution's own, a compatible licence) | 6.2 |
| Q3 | Two images per major: the plain tag without interpreters and JIT, and `-full` with the three optional packages | 3.5 |
| Q6 | LDAP, PAM and Kerberos work for SQL clients only; the sign-in of the console is unchanged | 4.1 items 6 and 7 |
| Q7 | The keytab is a file the administrator places on each server as root; the console shows the state of the file only | 4.2 |

**What the owner's choices cost, plainly.**

- *D6 and ADR 0046 together.* Phase 16 does not stand alone in 0.3.0. Its packages cannot ship unless the helper of phase 19 (built by another team) installs a
  set, so a late helper delays phase 16 and the release; the release also carries five packages for each of five platforms per major and two images per
  major, `kingres-dev`, three new authentication methods with their tests on five platforms, and increment 9b with the shared credential store, on top of phases 19, 20 and 21. The date of
  0.3.0 is that of the slowest of the four phases.
- *LDAP9B and R-P16-1.* Search and bind with a stored bind password puts a directory password in clear in the access file (section 4.3 says exactly where it can be read: the file, base backups and standby copies, and
  `pg_hba_file_rules` for a superuser). The owner accepted it on 2026-11-30 and increment 9b ships in 0.3.0; the cost is the exposure, a longer security review and the building of the shared credential store by this phase.
- *D4 and Q2.* An administrator account of the console can switch on a language that runs code as the database user; the audit shows who and why.
- *Q3.* One more image tag per major to build, test and push at each release.
- *D5 and Q6.* A customer who needs `sepgsql`, OAuth login in libpq, XSLT, or Kerberos/LDAP/PAM sign-in to the console itself waits for a later release.

## Sources read

| Source | What it settled |
|---|---|
| `kingres/packaging/build/build.sh` | The meson options today (`-Dllvm=disabled`, `-Dgssapi/ldap/pam/selinux/libcurl/libxslt/nls/plperl/plpython/pltcl=disabled`), the removal of headers, `pkgconfig`, `pgxs`, `libpq.so`, `ecpg`; `dpkg-shlibdeps` is run over **every** ELF file in `bin/` and `lib/` (the `find` includes `lib/postgresql/*.so`), so one dependency list covers all modules; `share/BUILD-INFO` carries the meson options as one text line |
| `kingres/packaging/build/versions.env` | Go and Node are pinned with checksums; no library of the build is pinned (Ubuntu packages are the security updates of the release) |
| `kingres/packaging/deb/build-deb.sh`, `control` text inside it, `lintian-overrides`, `kingres.service` | One package `kingres`, the major in the version (`+pg18`), `Depends: <shlibs>, adduser, init-system-helpers, tzdata`; the unit runs `kingresd` as `kingres` with `NoNewPrivileges=yes`, empty capabilities, `ProtectSystem=strict`, `ProtectHome=yes`, `PrivateTmp=yes`, `RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6`, `ReadWritePaths=/var/lib/kingres` |
| `kingres/packaging/rpm/kingres.spec`, `make-rpm.sh`, `builder-packages.sh`, `targets.txt`, `targets-minimum.txt`, `README.md` | `kingres-pg18` and `kingres-pg19` (they conflict), `Provides: kingres-pg-major = N`, automatic run-time dependencies, the private libpq excluded from provides and requires, the builder's `-devel` packages, the four targets `el9 el10 fc44 fc45`, the HOOKS for `kingres-cli` and for extension packages `kingres-pg<major>-<name>` with per-platform digests |
| `kingres/packaging/docker/Dockerfile`, `build-image.sh` | The run-time stage installs the packages named by `shlibs.depends`; the tag is `kingres:<version>-pg<major>`, "there is no tag without the major" |
| `kingres/packaging/release/release.sh`, `docs/dev/releases.md` | One Debian package, one RPM per target and one image per major go into `kingres-SHA256SUMS` (signed note); required checks `package-deb`, `package-rpm-<target>`, `package-rpm-selinux-<target>`, `package-image`, `package-compose`; a 1 GiB limit per file; the tags `kingres-<version>-pg18/pg19` |
| `kingres/extensions/extensions.yaml`, `docs/design/extension-management-phase15.md` | `plpgsql` and `pg_stat_statements` are the only supported entries; the fields `placement`, `classes`, `trustedOk`, `bundled`, `contrib`, `files`; the first revision of the refused list names `plpython3u`, `plperlu`, `pltclu`, `plsh`; `extension.package-check` and the codes KE003, KE004, KE009; digests are of KingresDB-built files |
| `kingres/control-plane/internal/instance/render.go`, `internal/api/network.go`, `internal/ops/network.go` | The managed `pg_hba.conf`: methods `scram-sha-256`, `cert`, `reject` only; `HBARule.Map` only for `cert`; the fixed rules first; `wouldLockOut` |
| `kingres/control-plane/internal/pgconfig/policy.go`, `internal/instance/managed.go` | `krb_server_keyfile` and `jit_provider` are refused ("set it on the server"); `hba_file` and `password_encryption` are managed; no `jit*` parameter other than `jit_provider` is listed anywhere, so they can be set at every level today |
| `kingres/control-plane/internal/auth/postgres.go`, `api/openapi.yaml` (`RoleCreateRequest`, `NetworkAccessRule`) | The console signs in by opening a PostgreSQL connection with the role's password; a role with `canLogin` needs a password; the method enum of a rule is `[scram-sha-256, cert, reject]` |
| `meson_options.txt` and `meson.build` of the tree (PostgreSQL 18.7) and of the worktree of `kingres-19` (read only, PostgreSQL 19.0) | The option names are identical on both majors (the two files differ in the copyright year only); `gssapi`, `ldap`, `pam`, `plperl`, `plpython`, `pltcl`, `llvm` are `feature` options; `llvm` defaults to `disabled`; `llvm` needs version 14 or later and `clang` |
| `src/backend/jit/jit.c`, `src/backend/libpq/hba.c`, `src/include/libpq/libpq-be.h`, `src/makefiles/pgxs.mk` | A missing `llvmjit` library disables JIT silently for the session; a `gss`, `ldap` or `pam` line in `pg_hba.conf` of a server built without the method is a parse error; the struct `Port` keeps the same offsets with or without GSSAPI "for extension ABI compatibility"; PGXS builds bitcode when `with_llvm` is `yes` |

## What exists today (verified)

1. Both majors are built from one recipe (`build.sh`) with the six options of this phase off. The server therefore has no `gss`, `ldap` or `pam`
   method, no `plpython3u`, no `plperl`/`plperlu` and no JIT. A user cannot see the difference except by a refusal (`pg_hba.conf` is generated
   by `kingresd`, and no rule can name those methods).
2. The packages carry no header, no PGXS kit and no `pg_config` link other than `kingres-pg_config` ([guide/limitations.md](../guide/limitations.md);
   `build.sh` deletes them).
3. The registry of phase 15 is merged and holds `plpgsql` and `pg_stat_statements`; its refused list names the untrusted languages (the first
   revision, extension-management-phase15.md, "Refused list").
4. `kingresd` already has a per-server package check (`extension.package-check`, `internal/ops/ext_tasks.go`): a file missing from a server is
   KE004, a file with another digest is KE003.
5. The server and `libpq` (the private one in `/opt/kingres/lib`, which `kingres_shard` also uses to connect to other nodes) are built
   without GSSAPI and LDAP, so `psql` of the package cannot do a Kerberos login.

## Decisions

| Id | Decision | Status | Record |
|---|---|---|---|
| D1 | Switched on: GSSAPI, LDAP, PAM, PL/Python, PL/Perl, JIT. PL/Tcl and NLS only on request (not built now) | Decided 2026-11-29 | ADR 0041 |
| D2 | Several packages: authentication (GSSAPI, LDAP, PAM) in the main package; PL/Python, PL/Perl and JIT as optional packages of the same version; `kingres-dev` separate | Decided 2026-11-29 | ADR 0042 |
| D3 | The authentication libraries become hard dependencies of the main package after size and dependency lists are measured on the deb and the four RPM targets; an unusual figure goes back to the owner | Decided 2026-11-29 | ADR 0043 |
| D4 | Untrusted languages in a cluster managed from the console: allowed only when the package is installed, with a warning, a reason and extra audit actions | Decided 2026-11-30 (with Q2: `kingres_admin`); design in section 4.4 | ADR 0044 (Accepted) |
| D5 | SELinux, libcurl, libxslt: not in this phase | Decided 2026-11-30: off until a customer asks | none |
| D6 | The release in which phase 16 ships | Decided 2026-11-30: release 0.3.0 with phases 19, 20 and 21 | [ADR 0057](../adr/0057-the-release-plan-after-0-2-0.md) |
| ADR 0045, ADR 0046 | The alert on a different package set; installation by set and the ordering rule | Decided 2026-11-30: accepted as proposed | ADR 0045, ADR 0046 (Accepted) |
| LDAP9B, R-P16-1 | LDAP search and bind | Decided 2026-11-30: in the first release; the stored bind password stays in the access file as PostgreSQL requires, told plainly to the administrator | section 4.3, increment 9b |

## 1. The build

### 1.1 One build, several packages

**[Recommendation]** `build.sh` builds **once** with all six options on and splits the staged tree into packages afterwards. The alternative, one build per
package, is wrong for the server: the options change the server binary and `libpq` (section 2), and two builds of the same source would give two
`postgres` binaries that must not be mixed. Because the language modules and the JIT provider are separate shared objects loaded on first use, the
main package's `postgres` binary runs without them (verified for JIT in `jit.c`; the same holds for `plpython3.so` and `plperl.so`, which PostgreSQL
loads by name when a language is created).

The meson options (both majors; the names are the same in the two `meson_options.txt`):

```
-Dgssapi=enabled -Dldap=enabled -Dpam=enabled -Dplpython=enabled -Dplperl=enabled -Dllvm=enabled
```

`enabled` and not `auto`, so that a builder that lacks a development package fails instead of silently producing a package without the feature.
`-Dpltcl`, `-Dnls`, `-Dselinux`, `-Dlibcurl`, `-Dlibxslt`, `-Dbonjour`, `-Ddtrace` and `-Dbsd_auth` stay `disabled` (SELinux, libcurl and libxslt by decision D5: until a customer asks).

The split is a manifest, `kingres/packaging/build/packages.manifest` (new): for each package the globs of the staged files it owns. `build.sh` checks
that every staged file belongs to exactly one package, that the main package owns none of the optional patterns, and that an optional package is
not empty. The dependency list is then computed **per package**: the `find` of `build.sh` (which today includes `lib/postgresql/*.so`) is run
over the files of one package at a time. Without that, `plpython3.so` would put `libpython` into the dependencies of the main package.

`build.sh` also writes a machine-readable `share/BUILD-OPTIONS` (key and value per line: the six options, the PostgreSQL major, the versions of
`libkrb5`, `libldap`, `libpam`, `python`, `perl` and `llvm` used) in addition to the text line of `BUILD-INFO`, and every optional package ships
`share/packages/<name>.json` (name, version, the files with SHA-256). `kingresd` reads these (section 4.5).

### 1.2 Per option

Library and package names are **[Needs verification]** unless said otherwise: the build measures them (section 6) from `dpkg-shlibdeps`, `rpm -qp
--requires` and `ldd`/`readelf -d` of the built files, and the builder packages are recorded in `builder-packages.sh` and the Debian build stage of the
Dockerfile when the increment is built.

| Option | Meson option (18 and 19) | Build dependencies, Ubuntu 24.04 | Build dependencies, RPM targets (`el9 el10 fc44 fc45`) | Run-time libraries (names found by the build) | In which package |
|---|---|---|---|---|---|
| GSSAPI | `-Dgssapi=enabled` (looks for `krb5-gssapi` by pkg-config, then the libraries and `gssapi/gssapi.h`; `meson.build`) | `libkrb5-dev` | `krb5-devel` | `libgssapi_krb5`, `libkrb5` (Debian `libgssapi-krb5-2`, `libkrb5-3`; RPM `krb5-libs`) | main |
| LDAP | `-Dldap=enabled` (`ldap.pc`, then `libldap`; needs `ldap_initialize`; `libldap_r` only below OpenLDAP 2.5) | `libldap-dev` | `openldap-devel` | `libldap` (Debian `libldap2` or the 2.5 name; RPM `openldap`) | main |
| PAM | `-Dpam=enabled` (`pam.pc`, `security/pam_appl.h` or `pam/pam_appl.h`) | `libpam0g-dev` | `pam-devel` | `libpam` (Debian `libpam0g`; RPM `pam` or `pam-libs`) | main |
| PL/Python | `-Dplpython=enabled` (python3 and `Python.h`) | `python3-dev` | `python3-devel` | `libpython3.N` of the target (Debian `libpython3.12t64` on 24.04, RPM `python3-libs`) | `plpython` |
| PL/Perl | `-Dplperl=enabled` (`perl`, `ExtUtils::Embed`) | `libperl-dev` | `perl-devel`, `perl-ExtUtils-Embed` (on el9 and el10 from CRB, which `builder-packages.sh` already enables) | `libperl` (Debian `libperl5.38t64`, RPM `perl-libs`), and the Perl modules PL/Perl loads when it runs (see below) | `plperl` |
| JIT | `-Dllvm=enabled` (needs a C++ compiler, `llvm-config` 14 or later and `clang`; `meson.build`) | `llvm-dev`, `clang` (LLVM 18 on 24.04) | `llvm-devel`, `clang` (the LLVM of the target) | `libLLVM` of the version it was built with (Debian `libllvm18`, RPM `llvm-libs`) | `jit` |

Facts that the table's last two columns rest on, and that need a build to confirm: that the server binary and `libpq` link `libgssapi_krb5` and
`libldap` and the server links `libpam` (they do in upstream builds; the build prints `readelf -d`); that `plpython3.so` is the only file that
links `libpython`; that `llvmjit.so` is the only file that links `libLLVM`. The build **fails** if a file of the main package links one of the
interpreter or LLVM libraries (a check in `build.sh`, section 8).

What each option changes, per option:

**GSSAPI.** The server gains the `gss` method (`ENABLE_GSS`); without the option a `gss` line of `pg_hba.conf` is a parse error and **a server that
restarts with such a file does not start** (`hba.c`, `unsupauth`). Therefore a rule with `gss`, `ldap` or `pam` is never written to a server whose
build does not have the method (section 4.1). `libpq` gains GSSAPI login and GSS encryption. `Port` keeps its offsets either way, so extensions are
not affected (`libpq-be.h`; section 7.4). `kingres_shard`'s connections between nodes use certificates (`NodeConninfo`), and a server process has no
credential cache, so libpq does not try GSS encryption on them; **[Recommendation]** `gssencmode=disable` is added to the node connection string
anyway, so that a credential cache that appears on a server cannot change how nodes talk to each other. The same keyword goes into the
`primary_conninfo` of a standby (the walreceiver, `standby/agent_ops.go`) and into the connection of a base backup, which also use libpq. The service name of the principal stays the
upstream default `postgres` (`krb_srvnam`); changing it would break every driver that uses the default.

**LDAP.** The server gains `ldap`; `libpq` gains the LDAP lookup of the service file (`ldap://` in `pg_service.conf`), which nothing in KingresDB uses.
TLS to the directory (`ldaptls` or `ldaps`) uses the operating system's `ldap.conf` for the trust anchors, not the cluster's CA; this is stated in the
guide, and `kingresd` checks the effective setting (section 4.3). `ca-certificates` is a `Recommends` in the Debian package and in the RPM spec
today; **[Recommendation]** both stay `Recommends` and both become a `Depends` together if the `ldaps` test fails on a minimal image without it.

**PAM.** The server gains `pam`. With `NoNewPrivileges=yes`, an empty capability set and no `AF_NETLINK` in `RestrictAddressFamilies` (the unit,
verified), `pam_unix` against `/etc/shadow` cannot work for users other than the service user (the setuid helper `unix_chkpwd` cannot elevate), and
modules that need netlink fail; `SystemCallFilter=@system-service` is another possible blocker. FIPS mode on `el9` and `el10` (Kerberos encryption
types, the TLS of libldap, Python's `hashlib`) is not tested and is a stated limit of the guide. PAM is useful for modules that talk to a daemon or the network (SSSD, a RADIUS module, a one-time-password module)
**[Needs verification: which of them work under the hardening of the unit, measured with SSSD and a RADIUS stub]**. The guide says so, and the package
does not loosen the unit. The package ships `/etc/pam.d/kingres` as a conffile that denies everything: `auth required pam_deny.so` **and** `account required pam_deny.so` (PostgreSQL calls `pam_authenticate` and then
`pam_acct_mgmt`, so both stacks are given), because
`kingresd` runs as `kingres` with `ProtectSystem=strict` and cannot write `/etc/pam.d`; an administrator edits it as root on each server. The
service name in the rule is therefore fixed: the renderer **always writes `pamservice=kingres`** (PostgreSQL's own default is `postgresql`, which
would look for another file), and the `pamservice` option is not offered.

**PL/Python.** One language, `plpython3u`, which is untrusted: only a superuser creates functions in it. The package also holds the transform modules
that the build makes for it (`hstore_plpython3u`, `jsonb_plpython3u`, `ltree_plpython3u`; the directories `contrib/hstore_plpython`,
`contrib/jsonb_plpython`, `contrib/ltree_plpython` exist in the tree; the extension names are **[Needs verification]**). The Python of the target is
used; its version differs between the targets, so the package test (section 7) runs on each. The server is not changed.

**PL/Perl.** `plperl` (trusted) and `plperlu` (untrusted), and the transforms (`bool_plperl`, `hstore_plperl`, `jsonb_plperl`, with `u` variants;
directories exist in the tree). `libperl` is found by `dpkg-shlibdeps` and by RPM, but PL/Perl also loads Perl **modules** at run time (`strict`,
`warnings`, `utf8`, and for the trusted language `Safe` and `Opcode`), which no shared-library dependency names. **[Recommendation]** the package
carries an explicit dependency on the Perl interpreter package (Debian `perl`, RPM `perl-interpreter` and the module packages the build finds missing),
and the package test creates a trusted and an untrusted function in a minimal image so that a missing module fails the test and not the customer.

**JIT.** The `llvmjit` provider (`lib/postgresql/llvmjit.so`), `lib/postgresql/llvmjit_types.bc` and the bitcode of the server and of every extension that meson builds, in
`lib/postgresql/bitcode/` (the manifest names all three, and its "every file in exactly one package" check finds anything missed). If `llvmjit.so`
is absent, `jit = on` is harmless: `provider_init` in `jit.c` sees that the file does not exist and disables JIT for the session. If it is present but
`libLLVM` is not installed, loading it is an error (the comment in `jit.c`), which is why the package must depend on the exact LLVM library. JIT
changes the speed of long, expensive queries and nothing else that the application sees; on a cluster it is decided by each server for the
fragment it runs. It is not an extension, so it is not in the registry. Whether `jit` should be on by default is open question Q5.

### 1.3 `kingres-dev`

Today `build.sh` deletes `include/`, `lib/pkgconfig`, `lib/postgresql/pgxs`, `lib/libpq.so`, the static libraries, `ecpg` and its libraries. The new
recipe **moves** them to a second staging tree instead of deleting them, and `kingres-dev` is made from it: the server and `libpq` headers,
`pkgconfig`, the PGXS kit (`Makefile.global`, `pgxs.mk`, the makefile fragments, `install-sh`), `lib/libpq.so`, and a link `pg_config`. `ecpg` stays
out (nothing in KingresDB needs it). Rules:

1. `kingres-dev` depends on the main package at the **exact** version. One machine has one major, so one package name per family is enough, as for the
   main package.
2. It does not depend on a compiler; it recommends one (`build-essential` / `gcc make`). Debian's `kingres-dev` and the RPM's `kingres-pg18-devel` are
   the same content under the naming of each family; the RPM also provides `kingres-dev`.
3. `Makefile.global` records `with_llvm = yes` when JIT is built, and `pgxs.mk` then builds bitcode for an extension and needs `clang` of the same
   LLVM version. **[Needs verification]** whether the installed `Makefile.global` carries the builder's paths of `llvm-config` and `clang`. The
   documented way to build an extension is `make with_llvm=no PG_CONFIG=... && make install`, and the recipes of phase 15's `build-extension.sh` pass
   `with_llvm=no`, so that the bundled extensions have no bitcode and their digest sets do not depend on the JIT package (section 7.4).
4. The package test builds a small extension against the package in a container with only the compiler installed, loads it, and uses it.

## 2. What the options change in the server and in libpq

| Option | Server | libpq (private, `/opt/kingres/lib`) | Visible to extensions |
|---|---|---|---|
| GSSAPI | `gss` in `pg_hba.conf`; `krb_server_keyfile`, `gss_accept_delegation` (both are in `guc_tables.c` of 18 and in `guc_parameters.dat` of 19) | GSS login and encryption; `gssencmode`, `krbsrvname` | `Port` unchanged in layout |
| LDAP | `ldap` method and its options | LDAP service lookup | none |
| PAM | `pam` method | none | none |
| PL/Python, PL/Perl | none in `postgres`; separate modules | none | none |
| JIT | `llvmjit.so` and bitcode, loaded on demand | none | none in structs; bitcode only for modules built by meson or by PGXS with `with_llvm=yes` |

## 3. Package split of D2

### 3.1 Names

| Content | Debian (Ubuntu 24.04) | RPM, each of `el9 el10 fc44 fc45` |
|---|---|---|
| Server, clients, `kingresd`, extensions, **GSSAPI, LDAP, PAM** | `kingres_<v>+pg<M>-<rev>_amd64.deb` (unchanged name) | `kingres-pg<M>-<v>-<rev><dist>.x86_64.rpm` (unchanged name) |
| PL/Python | `kingres-plpython_<v>+pg<M>-<rev>_amd64.deb` | `kingres-pg<M>-plpython-<v>-<rev><dist>.x86_64.rpm` |
| PL/Perl | `kingres-plperl_<v>+pg<M>-<rev>_amd64.deb` | `kingres-pg<M>-plperl-<v>-<rev><dist>.x86_64.rpm` |
| JIT | `kingres-jit_<v>+pg<M>-<rev>_amd64.deb` | `kingres-pg<M>-jit-<v>-<rev><dist>.x86_64.rpm` |
| Headers and PGXS | `kingres-dev_<v>+pg<M>-<rev>_amd64.deb` | `kingres-pg<M>-devel-<v>-<rev><dist>.x86_64.rpm` (also `Provides: kingres-dev`) |

The Debian names follow the existing rule (one name, the major in the version); the RPM names follow `kingres-pg<major>-<name>`, which phase 15's
spec header reserves for extension packages (`kingres.spec`, HOOKS); the merged extension packaging carries pgvector and pgaudit (pg_cron was taken out of 0.2.0 on 2026-11-29) inside the main package instead, so this pattern is used by the optional packages of this phase. **[Recommendation]** the RPM subpackages are made by the **same spec** as
subpackages (`%package plpython` gives `kingres-pg18-plpython` without a second `Name`), so that one `rpmbuild` run gives all of them with one release
and one dist tag, and `make-rpm.sh` stays one script. On Debian `build-deb.sh` makes the five `.deb` files from the staged trees of 1.1 and 1.3 in one
run.

### 3.2 Dependencies between them

- Every optional package: `Depends: kingres (= <v>+pg<M>-<rev>)` (Debian) and `Requires: kingres-pg<M> = %{version}-%{release}` (RPM; the release
  includes the dist tag). **Exact version**, so that the module and the server it loads into are the same build. A package of the wrong major or
  revision cannot be installed.
- Each optional package also carries the computed library dependencies of its own files (section 1.1) and the explicit ones (Perl).
- Each optional package owns only files that the main package does not; it owns no directory that the main package owns. Their maintainer scripts
  **do not restart the service**: PostgreSQL loads a module on first use, so installing, upgrading or removing an optional package needs no restart.
- The main package has no dependency on any optional package, and a test fails if its dependency list names `python`, `perl` or `llvm` (section 7).
- Removing an optional package that a database uses leaves functions that cannot be called. A maintainer script cannot look into databases, so the
  protection is in `kingresd` (section 4.5: the alert and the registry state), and the guide says to drop the extension first.

### 3.3 The set is the unit of upgrade, and the restart

**The rule.** An upgrade installs the main package and every optional package that is installed on that server, all of the new version, in **one
transaction**. This is the unit everywhere: by hand, in the guide, in the release notes and in phase 19's helper (section 7.2, ADR 0046).

**The commands depend on phase 19.** The commands in the table are the ones this design assumes (ADR 0046 names `apt-get`/`dnf`). The helper of phase 19, as designed on its own branch, installs with `dpkg` and `rpm` and its own question about that is still open; this phase does not change phase 19. The rule of the set (all files of the set, the same version, no optional package missing from it, none removed as a side effect, the result checked after the install) holds with either command line, but **this section, the `Breaks` and `%posttrans` rules below and the tests of item 5 depend on the commands that phase 19 decides**, and are written again to match them when it decides. A dated note on ADR 0046 says the same.

**The first upgrade to a release with the three hard dependencies.** A server that does not have `libldap`, `libgssapi_krb5` and `libpam` (a minimal server image) cannot take the main package by a console upgrade that refuses unmet dependencies, whichever command line the helper uses. The guide and the release notes of 0.3.0 give a step to do first on such a server (install the three libraries from the distribution), and the preflight of phase 19 reports an unmet dependency before anything is installed; the same figure is condition 5 of section 6.2.

| System | Command | What a single file does |
|---|---|---|
| Debian | `apt install --no-remove ./kingres_... ./kingres-plpython_... ./kingres-jit_...` (the main file and the optional files that are installed) | `apt install ./main.deb` alone: the installed optional packages need `kingres (= old)`, apt has no newer candidate (the files are local) and **proposes to remove them; with `-y` it does so**. `--no-remove` turns that into a refusal |
| RPM | `dnf upgrade ./kingres-pg18-... ./kingres-pg18-plpython-...` | `dnf upgrade ./main.rpm` alone fails on the unmet `Requires` unless `--allowerasing` is given; `rpm -U` of one file fails |

What stops a single-file upgrade from breaking an installed optional package, and what cannot be stopped:

1. **Debian.** The main package has `Breaks: kingres-plpython (<< <v>+pg<M>-<rev>), kingres-plpython (>> <v>+pg<M>-<rev>)` and the same for
   `kingres-plperl`, `kingres-jit` and `kingres-dev`, so that dpkg does not leave a configured optional package under a replaced main package in
   **either direction**: `<<` catches an older optional package under a newer main, `>>` catches an older main (a downgrade, or the wrong file of
   a set) over a newer optional package. A `preinst` check of the main package
   cannot do the job alone: when apt resolves the `Breaks` by removing the old optional package, it does so **before** the main package's `preinst`
   runs, so the `preinst` sees nothing installed; when the set is complete apt unpacks the new optional package first and the check would pass. This is
   reasoned from how apt and dpkg order a transaction and is **[Needs verification]** by the package test below. What does protect: `--no-remove` in
   every command of the guide, the release notes and the helper; the `Breaks`; and detection after the fact (the critical alert `packageSetDiffers`,
   section 4.5, when an installed extension lost its package).
2. **RPM.** The exact `Requires` already makes dnf and rpm refuse by default; nothing more is needed.
3. **An optional package alone.** One of another version than the installed main package cannot be installed (the exact dependency), and installing
   or removing one never touches the service.
4. `docs/guide/upgrade.md` is rewritten for this in increment 11: the set command for each system, how to list the installed optional packages
   (`dpkg -l 'kingres*'`, `rpm -qa 'kingres*'`), the effect of a single file, and "drop the extension in the databases before you remove an optional
   package".
5. **Tests** (`test-deb.sh`, `test-rpm.sh`, increment 3): an upgrade with one optional package installed, by the full set (passes, the language still
   works), by the main file alone (with `--no-remove` it fails and nothing changes; without it the optional package is removed and `packageSetDiffers` is
   critical; on RPM it fails), by `dpkg -i` in both file orders, an **older main package over a newer optional package** (the `>>` direction of the `Breaks`: dpkg refuses), and an optional package of the other major or revision (refused; the exact version
   already contains `+pg<M>`, so no extra `Conflicts` is added, and the test proves it).
6. **From a release without the split.** The first release with the split is upgraded from one that has only the main package: no optional package is
   installed, so the main file alone works, and optional packages are added afterwards by choice. From then on the set rule applies. The test installs
   the previous release's package, upgrades it with the new main file alone, then adds an optional package.

**The restart.** The main package restarts the service in its `postinst` (Debian, with the state in `/run/kingres-upgrade-state`) and in `%post`
(RPM). With dpkg and apt all packages of the set are unpacked before any is configured, so the restart sees the new optional files. With rpm the `%post`
of the main package runs before the optional packages of the same transaction are installed, which would restart the server with new binaries and
old modules for a short time. `%posttrans` runs once after the transaction but has no install/upgrade count (`$1`), so it cannot tell a first
installation from an upgrade, or a running service from one stopped on purpose (today `%post` uses `$1` equal to 1 to start and `$1` of 2 or more to
`try-restart`). **[Recommendation]** a marker file, as the Debian side has:

- `%pre` of the **main** package writes `/run/kingres-rpm-state` with one word: `install` (`$1` is 1), `active` (`$1` is 2 and
  `systemctl is-active kingres.service` succeeds) or `stopped` (`$1` is 2 and it does not). The probe and the write are **gated on
  `[ -d /run/systemd/system ]`**: in a container build or an `--installroot` there is no systemd, no marker is written, and nothing is started.
- `%post` keeps what it does today except the start: `enable` on a first install and `daemon-reload`.
- `%posttrans` reads the marker and **removes it, also when systemd is absent**; it starts the service on `install`, runs `try-restart` on `active`, and does nothing on `stopped`.
  No marker (a transaction of optional packages only) means it does nothing: **an optional package alone never touches the service**, on install,
  upgrade or erase. A reinstall after an erase has `$1` equal to 1 in `%pre`, so it is `install`, as today.
- `test-rpm.sh` gets the cases: first install, upgrade of a running service, upgrade of a stopped one (stays stopped), reinstall after erase, an
  optional package installed and erased alone (the service is not restarted), a failed transaction (the next `%pre` rewrites the marker), **a failed transaction followed by an optional-only transaction** (a stale marker must not
  start or restart the service: the optional-only transaction removes or ignores it), and a build root without systemd.

### 3.4 Cluster rule: the same set on every server

The extensions that need a package are `everywhere` extensions (a function in a language must exist on every node of the placement, and on every
standby, which can be promoted). So **the set of optional packages must be the same on every server of a cluster** for PL/Python and PL/Perl; for
JIT a difference is harmless to results and is only reported (ADR 0045). Where it is enforced:

1. **At install:** a language is a **contrib-style** registry entry (section 4.4) with the informational field `package`; `extension.package-check`
   (it exists) refuses before any SQL when a server of the placement does not have the extension available (KE004, "the package of server S does
   not contain X"). There is no per-file digest (section 4.4 says why), so KE003 does not apply to languages; that the packages are the same build
   is checked by the package-set comparison of section 4.5 (same names and versions).
2. **At `add_node` and at registering a standby:** the existing KE004 path (the commit `kingres_shard: README and test texts say KE004 for extension
   files missing on a new node or a standby`) refuses a new server that cannot create an extension the cluster has. Section 3.6 adds the preflights
   for the cases that path does not reach.
3. **While running:** `kingresd` reports the package set of every server (section 4.5) and raises the alert `packageSetDiffers`.
4. **In SQL:** `check_cluster()` is in `kingres_shard`, which is changed by one line of work at a time; this design adds **no SQL finding**.
   The kinds `extension_missing`, `extension_files_differ` and `extension_library_not_loaded` of phase 15 already cover a language that is created
   and whose library is missing.

### 3.5 The image

The image takes its libraries from `shlibs.depends` of the build (`Dockerfile`, runtime stage). With the split, **decided (Q3, 2026-11-30)**: two tags per major, so that the plain image has no untrusted language and no interpreter; the cost is one more tag to build, test and push per major at each release:

| Tag | Content |
|---|---|
| `kingres:<v>-pg<M>` | The main package's files and its libraries. Authentication is in; no language, no JIT. This is the image of the first release plus the three authentication methods |
| `kingres:<v>-pg<M>-full` | The same plus the three optional packages' files and libraries (Python, Perl, LLVM). `kingres-dev` is not in it |

The rule "there is no tag without the major" is kept (the suffix follows the major). The `full` image is built `FROM` the plain image, so the common
layers are shared and the main package's files are the same bytes in both. The run-time libraries of the `full` stage come from **its own** list: the
`shlibs.depends` of the build is computed from the main package's files only (section 1.1), so the build also writes one list per optional package, and
the `full` stage installs those plus the explicit Perl packages (the interpreter and the modules PL/Perl loads). The Docker Hub steps of
`release.sh` move `latest-pg<M>` and a new `latest-pg<M>-full` with the plain and the `full` tag of a release. D4 holds for images: the plain image has no untrusted language.
**Phase 21 must know the two images.** The chart and the operator of phase 21 select the tag by a value `image.variant` (`plain` or `full`, default `plain`); the operator's update keeps the variant and never changes it; a cluster whose servers run different variants is shown by the existing package-set comparison (section 4.5), which this phase extends to compare the variant of the image. This design relies on phase 21 adding that value; the integrator checks both sides.

The image for building extensions that phase 15 mentions (`-build`) is that phase's decision; it needs `kingres-dev` and a compiler and is not added here.

### 3.6 Preflights for operations that move objects or servers

A language object moves with data (a dump, an export archive, a restore) and with servers (`add_node`, a standby, a promotion). **[Recommendation]**
the package set is checked **before** anything moves, with the same KE004 text:

1. **Import of an export archive** (phase 14b/14c) and **restore**: the validation of the archive (phase 14b validates an archive without touching a
   database) lists the languages and transform extensions it contains **[Needs verification: whether the archive records extensions]**; the task
   refuses before data moves when any server of the placement lacks the package of one of them. The code is in the control plane
   (`internal/importdb`), so this adds no SQL.
2. **`add_node` and standby registration:** besides the KE004 of the extension path, a comparison of the new server's package set (and build options,
   section 4.1) with the cluster's **required** set (the packages that installed extensions need) before the server is added; a missing optional
   package is named in the refusal.
3. **A dump taken with `kingres-pg_dump` and restored by hand** is the administrator's: the guide says to install the same packages first. Nothing
   can stop it, and the restore fails at `CREATE EXTENSION`/`CREATE FUNCTION` with the PostgreSQL error.
4. **Removal order:** `extension.remove` of a language comes before removing its package; the removal task refuses while functions in the language
   exist (KE008, the dependents list that phase 15 has), and the guide states the order for the package.

## 4. What the control plane must do

### 4.1 Authentication methods in the network rules

Today (`render.go`, `api/network.go`): the method of a rule is one of `scram-sha-256`, `cert`, `reject`; `cert` needs `hostssl` and may carry a
`map`; a rule has no other options; the fixed rules for the service role and the node certificates come before every managed rule.

**New methods** `gss`, `ldap`, `pam`:

1. **Contract.** The `method` enum gets the three values and the rule gets an optional object `options` whose schema depends on the method
   (`oneOf` with the method as discriminator, `additionalProperties: false`). One additive contract revision (the number is taken at merge). The
   matching `kingres-cli` commands (`network-access` get/set with the options) and the console form come with it, as the project requires.

   | Method | Options (names are the console's; the file receives the PostgreSQL names) |
   |---|---|
   | `gss` | `includeRealm` (default true, as PostgreSQL's), `krbRealm`, `map` (a `pg_ident.conf` map name, as for `cert`); `includeRealm: false` is refused without `krbRealm` or `map` (4.3a A.6) |
   | `ldap` | `scheme` (`ldap` or `ldaps`), `servers` (list), `port`, `startTls` (`ldaptls`), and one of two modes (decision LDAP9B: both are in the first release). **Simple bind:** `prefix` and `suffix`. **Search and bind:** `baseDn`, `scope` (`base`, `one`, `sub`), either `searchAttribute` (default `uid`) or `searchFilter` (the two are exclusive in PostgreSQL), and `bindDn` with `bindPasswordRef` (a stored bind password, section 4.3: `acknowledgeClearPassword` is required with it; without `bindDn` the search is anonymous and needs no secret). A `searchFilter` must contain `$username` (4.3a A.6); `bindDn` and `bindPasswordRef` are accepted only together (4.3a A.2); `externalAuth` role names are limited (4.3a A.6). Option names and their exclusivity on 18 and 19 are **[Needs verification]** by the rule-rendering tests of increment 4 |
   | `pam` | none (the renderer always writes `pamservice=kingres`; PostgreSQL's own default would be `postgresql`) |

2. **A rule with a method is never written to a server whose build lacks it.** This is enforced where the file is written, not only when the rules
   change. The rules are cluster-wide and are rendered on each server by `RenderHBA` (`instance/render.go`), `WriteHBA` (`instance/manager.go`) and at
   standby sync (`instance/standby.go`), and a server built without the method does not start with such a line (`hba.c`; `load_hba()` fails in
   `postmaster.c` at start). So:
   1. `RenderHBA` takes the **capability set of the instance it renders for** (read from that install's `share/BUILD-OPTIONS` at the time of the call) and,
      for a rule whose method the build lacks, writes a **`reject` line for the same type, databases, users and address** instead (fail closed: the
      users of that rule are refused on that server, and do not fall through to a weaker later rule), never the method. The call reports that it did so.
      **Requirement of increment 4:** every start of an instance renders the file with the same function (if the start path only reads the file today,
      increment 4 adds the render), so a package downgrade or a reinstall of an older package is covered at the next start.
   1a. **Where the capability set comes from.** From `share/BUILD-OPTIONS` of that install (section 1.1) and not from `pg_config --configure`: the
      meson build records the options in `BUILD-OPTIONS` and `BUILD-INFO` but the `CONFIGURE` value of `pg_config` is the autoconf command line, which a
      meson build does not fill **[Needs verification]**, and a file of the package is something the build can check. A **missing or unparsable file
      means no external methods** (the safe answer for a hand-built or repackaged install). `build.sh` compares the file with the binary: the `NEEDED`
      entries of `postgres` must contain `libgssapi_krb5`, `libldap` and `libpam` exactly when `BUILD-OPTIONS` says the method is on (the same check as
      the one that keeps interpreter libraries out of the main package), and the build fails otherwise. A package replaced while the old postmaster
      runs is a start-time matter: the next start reads the new file.
   2. A rule set that **uses** a method is refused at the request when a server of the cluster lacks it (a validation problem that names the server);
      the per-server `applyStatus` carries the "rendered as reject" case, and the alert `authMethodUnavailable` (additive) names the server and the rules.
   3. `add_node`, standby registration, a restore onto a server and the promotion of a standby on another host run the same comparison first
      (section 3.6): a server whose build lacks a method that an existing rule uses is **refused as a new member** (it would join with those rules
      rejected), unless the administrator confirms; an existing member whose package is replaced by an older one keeps running with the rules rendered as
      `reject` and the alert is raised.
   4. **What the cluster does with an existing rule when such a server appears:** nothing is written that the server cannot read; the rule is `reject` on
      that server only; the other servers are unchanged; the alert says which server and which rule. The alert `authMethodUnavailable` is
      **critical**, because the users of the rule are refused on that server with no change of the rules.
      **After a failover or promotion onto such a server** the users of that rule are locked out on the new primary with no rule change at all, and
      the sign-in of console roles that match a broad rule is refused there too. So: the preflight of a **planned switchover** refuses a target whose
      build lacks a method that a rule uses; **automatic failover** prefers a candidate that has every method in use where one exists, and otherwise
      proceeds (an unavailable database is worse than a refused login) and raises the alert at once. The candidate choice is the existing failover
      code's, which gains one ordering key; the plan is in increment 4.
   5. Test: write an `ldap` rule to a server of the old build (a 0.1.x package or an instance started with the options off): the instance starts, the
      file has the `reject` line, the alert is raised; the keytab test (section 7.3) is separate.
3. **Types.** The password reaches the server in clear for `ldap` and `pam`, so they need `hostssl`. `gss` may use `hostssl` **or `hostgssenc`**
   (the connection is encrypted by GSSAPI, no TLS needed; `host` matches both kinds but is refused by `tlsRequired`, and plain `host` is refused for
   `gss`, `ldap` and `pam`): `hostssl` alone would reject a GSS-encrypted connection (`hba.c` keeps them as separate types), and libpq with GSSAPI tries
   GSS encryption first when it has a ticket (`gssencmode=prefer`, the default). The renderer and the contract get the type `hostgssenc` for `gss`
   only, and `tlsRequired` accepts it (the channel is encrypted). **[Needs verification]** what libpq 18 and 19 do after the server rejects the
   GSS-encrypted attempt; the test uses a client with a ticket under `gssencmode=prefer`, `require` and `disable` against rules of each type, and the
   guide says what clients should use. `ldap` with `ldaps` or `startTls` is **required**; plain `ldap` is refused (section 4.3 for the check of the
   directory's certificate). SSPI clients (Windows) are not in the phase.
4. **The fixed rules are not affected.** The rules of the service role, `local ... peer map=kingres_proxy` and the node certificate rules come first
   and match first, so replication, node-to-node traffic and `kingresd`'s own connections never reach a new method.
5. **`wouldLockOut`** (`ops/network.go`) judges only whether the first matching rule rejects, and it compares the **HTTP client's address** with the
   rules. That is not the address the console signs in from: the sign-in authenticator connects to PostgreSQL from the server itself with
   `ServiceDSN` (`cluster/cluster.go`, host `127.0.0.1` over TCP, `sslMode()` of the cluster) and the role's password (`auth/postgres.go`). So a rule for
   the browser's network does not affect the console at all, and a first rule `127.0.0.1/32 ... gss` or `ldap` for a role breaks the console sign-in
   of that role while today's check looks at the browser's address. **[Recommendation]** the check is run **twice**: for the client's address (what
   it does today, for the administrator's own SQL clients) and for `127.0.0.1` with the console's password login; for the second run only a first match
   by `scram-sha-256` counts as admitting, `gss` never does, and `ldap` or `pam` count only for a role marked `externalAuth` (item 7), which cannot
   sign in to the console anyway (item 6), so a first match by them for the administrator's role is refused as lock-out. The existing treatment of
   `cert` is an approximation of the same kind and is not changed here.
6. **The console's own sign-in** opens a connection with the password (`auth/postgres.go`), from `127.0.0.1` (item 5). `gss` cannot be used for the
   console (no SPNEGO in the HTTP layer). **Decided (Q6):** the console sign-in of external-authentication roles is **not** part of this phase: it
   stays password-based with the SCRAM verifier, and a role with external authentication uses SQL clients only. This is a stated limit, decided by the owner
   (Q6, 2026-11-30).
7. **Roles.** `RoleCreateRequest` requires a password when `canLogin` is true, and `password_encryption` is managed because verifiers are copied
   between servers. A role that is authenticated outside needs a `LOGIN` role **without** a verifier. **[Recommendation]** a new field
   `externalAuth: true` on the request and on the role view: no password is accepted or stored, the console shows "authenticated by an external
   method", and the method used is the rule that matches. A role with `externalAuth` cannot be used to sign in to the console (item 6).

### 4.2 Kerberos keytab

`krb_server_keyfile` is refused today ("it names a key file; set it on the server", `policy.go`, reason `ReasonNamesFile`), and the unit
(`ProtectSystem=strict`, `ReadWritePaths=/var/lib/kingres`) lets `kingresd` write only under `/var/lib/kingres`. A keytab holds the long-term key of the
service principal `postgres/<fqdn>@REALM`: it is per server (the host name differs) and it is a secret.

**Decided (Q7, 2026-11-30):** `kingresd` is **not** a courier for keytabs. The administrator places the file on each server as root:
`/etc/kingres/krb5.keytab`, owner `root`, group `kingres`, mode `0640`. `kingresd` then:

- sets `krb_server_keyfile` to that path (the parameter moves from the refused list to the managed list of `instance/managed.go`; the path is fixed,
  so an operator cannot point the server at another file), and always sets it explicitly, because the compiled default of `krb_server_keyfile` depends
  on the build's `sysconfdir` and is built by `meson.build` as `'FILE:/@0@/krb5.keytab)'` with a stray `)` (the same line in both trees), which
  with the package's prefix gives a path nobody would choose; a test asserts, on both majors, that the instance's value is the managed one;
- checks the file on every server (exists, owner, mode not wider than `0640`, readable by `kingres`, not empty) and shows the result per server on
  the Servers page; it never reads the keys, never returns the file, and never stores it;
- raises the alert `kerberosKeytabMissing` when a `gss` rule exists and a server has no usable keytab.

**A restart takes every staged change of the instance.** The managed `krb_server_keyfile` is written to the instance's settings like any managed value, and an instance that starts again reads the whole file, so a restart that an administrator starts for another reason (for example the restart that takes up a staged memory change of phase 20, or the restart of a preload change) also takes up a changed keytab path, and the reverse. The confirmation of **every** restart in the console and in `kingres-cli` therefore lists all the changes that the instance will take up, not only the one that the restart was started for; this phase adds its managed settings to that list, and relies on phases 20 and 22 listing theirs in the same card.

**Amended by the early review (4.3a A.10):** the keytab is a dedicated one (only `postgres/<fqdn>`), the check also refuses a symlink and a writable `/etc/kingres`, never reads the file, and the guide gives the consequences of a leak and the rekey step.

The alternative, an upload through the console, would put the key into the REST API, the task engine and the system database; it is rejected in
section 10.

### 4.3 LDAP secrets and the PAM service file

- **What the owner decided and what the review found (LDAP9B).** The owner answered "both in the first release" to a question that said search and bind
  adds a stored secret, three design decisions and more review. **Simple bind** (`ldapprefix` and `ldapsuffix`, for example `uid=` and
  `,ou=people,dc=example,dc=org`) stores no secret: the user's own password is the bind. **Search and bind** looks the user up first, either anonymously, or
  with a service account (`ldapbinddn` and `ldapbindpasswd`). Only the second holds a secret, and its exposure was not in the question.
- **The exposure, said plainly** (read in the tree, `src/backend/libpq/hba.c`, `src/backend/utils/adt/hbafuncs.c`, `src/backend/libpq/auth.c`, PostgreSQL 18;
  **[Needs verification]** on 19). PostgreSQL reads the bind password from the option `ldapbindpasswd` of a line of `pg_hba.conf`: `hba.c` stores the text as
  it is and `auth.c` passes it to the directory. So **the password stands in clear in a file that the server reads**, and no other way exists in the core: there
  is no file, environment variable or secret store that the option can name. Where it can then be read:
  1. in `pg_hba.conf` on the disk of every server (mode 0600, owner `kingres`; any code that runs as `kingres` reads it, an untrusted-language function included);
  2. in every base backup and in the data directory of every standby, because `hba_file` is managed inside the data directory (`instance/managed.go`) and the
     standby sync copies the rendered file (`instance/standby.go`, `SyncAccess`), and in the quiesce copy `pg_hba.conf.kingres-quiesced` (`instance/quiesce.go`);
  3. **through SQL**: the view `pg_hba_file_rules` shows `ldapbindpasswd=<the password>` (`hbafuncs.c`), to a superuser (the view and its function are revoked from
     PUBLIC, `system_views.sql`), which is "shown again" in the sense of the product's rule that credentials are never shown again.
  Sealing the record that the control plane keeps does **not** change any of these three: they are copies of the rendered file. The password is therefore a
  deliberate exception to "credentials are stored encrypted" for this one credential, and **the owner accepted it on 2026-11-30 (R-P16-1)**.
- **Ways to reduce it, found in the tree** (the owner chose (a); the others are kept as the record of what was considered):
  - (a) **Accept it** and document it (**chosen, R-P16-1**): the three places above, with the guide telling the administrator to give the bind account read access to the user entries and nothing else.
  - (b) **A separate file outside the data directory**: the managed `pg_hba.conf` carries a line `include_if_exists` (the tokeniser of `hba.c` supports `include`
    and `include_if_exists` in this tree; **[Needs verification]** on 19) to a file below `/var/lib/kingres/secrets` that holds only the LDAP rules with the password. Base
    backups, the standby copies and the quiesce copy then carry no password (each server renders its own file), but the password still stands in clear on the disk
    of every server and in `pg_hba_file_rules`.
  - (c) **A decryption hook**: PostgreSQL has a hook that is applied to `ldapbindpasswd` before it is used (`ldap_password_hook`, `auth.h`, `auth.c`; no core patch
    is needed). A small library of KingresDB loaded at start could decrypt a value that the file holds encrypted, so that the file, the backups and
    `pg_hba_file_rules` carry only the ciphertext. The cost: new code in the server process, a new preload library and one restart of every instance, a key that the
    server process reads (on the same disk as the file, so it protects copies and views, not the host), and a review of the library.
  - (d) **Leave search and bind with a stored password out of 0.3.0**; ship simple bind and the anonymous search.
- **Decided (R-P16-1, 2026-11-30): accept it and document it.** The bind password of search and bind stays in the access file as PostgreSQL requires. The exposure is told plainly
  to the administrator **before** the password is stored: in the console (the form of a rule that holds a bind password shows the text and needs a confirming check box, and the
  field `acknowledgeClearPassword` is a required field of the REST request and a flag of `kingres-cli`, as for the untrusted languages), in the guide (the chapter on LDAP) and in the
  audit record of the rule. The text: "The bind password is written in clear text in the access file pg_hba.conf of every server, so it is also in every base backup and every standby copy,
  and any database superuser can read it with the view pg_hba_file_rules. Give the bind account read access to the user entries and nothing else, and change its password when a server is removed."
  This is a deliberate exception to "credentials are stored encrypted", accepted by the owner for this one credential. The cost the owner accepted: a copy of a backup yields a directory
  password. Increment 9b is no longer held; it ships in 0.3.0 and builds the shared credential store (item 2 below). The options (b) a separate include file, (c) a decryption hook and (d) a later release
  were considered and not chosen; (b) and (c) stay possible later without a change of the contract.
- **The requirements that apply to the stored password** (the design of each is below and is **to be reviewed before the code of 9b is merged**, an early review of this section and not the last increment, section 9):
  1. **The secret is tied to what it may be sent to** (checked on every server at render, from the authenticated sealed file: 4.3a A.2; the text of this item that said the TLS check "becomes a refusal at the request" is replaced by A.9: a refusal at the request **and** a `reject` at render and at the reconcile interval, for every `ldap` rule). The write-only call that stores the password records the tuple (scheme, servers, port, `startTls`, `bindDn`,
     `baseDn`). A rule that names `bindPasswordRef` must carry the same tuple or it is refused with 422; any change of the tuple needs a new write-only call with the
     password; the renderer never substitutes a secret into a rule whose tuple differs from the record's. Without this, anyone who can edit an access rule (a stolen
     administrator session) could point the stored password at a server they control. **A rule that uses a stored password is refused unless it uses `ldaps` or `startTls`**
     and no server reports an effective `ldap.conf` that does not verify the certificate (`never`, `allow`, `try`; the alert `ldapTlsUnverified` below becomes a refusal at the request
     for such a rule, and a critical alert if it turns so later). Every change of such a rule, and every use of the write-only call, is in the audit log with the
     reference name (never the password).
  2. **One mechanism for secrets, not a fifth** (correction of the review, finding F3: the anchor credential store seals only with an operator passphrase file and has no per-server key, so 9b builds a new store modelled on it: 4.3a A.1; the sentences below that say the reused code seals under a per-server key are wrong for what exists today; read 4.3a A.1). The repository has the sealed credential file per secret on every server with a **generation** and a distribution by
     generation (`internal/ledgeranchor/creds.go` and `credsync.go`, the anchor credentials; phase 22 section 8.5 for the repositories; phase 24 rule R4 for the
     credentials of another server), sealed under a **per-server key** (phase 22: `backup.key`; the escrow of the CA key, `internal/pki/escrow.go`, uses a per-recipient key
     for the same reason). Phase 16 uses **that** mechanism (called here "the shared credential store"): a sealed file per secret on every server, a per-server key, a generation, distribution by generation over
     the mutual-TLS server-to-server API, and **no record in the system database** (the leader holds the reference, the tuple and the generation only), so a restored
     system database cannot disclose the password. **Who builds it.** Phases 22 and 24 ship in release 0.4.0, after this phase's 0.3.0, and the owner let the stored password ship in 0.3.0 (R-P16-1), so **this phase builds the store, in increment 9b**, for all three (the sealed file per secret, the per-server key, the generation, the distribution by generation, the reconcile loop, the redaction); phases 22 and 24 add their own kinds of secret to it and describe only what they store; the integration plan of releases 0.3 and 0.4 lists it as one item. This replaces the per-cluster symmetric key of the earlier text, which was a fifth mechanism and weaker
     (one key identical on every server).
  3. **Key creation, join, removal.** Each server makes its own key file the first time it receives a secret (no cluster-wide key, so a change of the manager leader
     cannot create a second one). A new server obtains the secrets by generation from the holders when it joins (`FetchFirst` of the same code), a standby that is
     promoted already holds them. **`remove_node` removes nothing from the removed server**: the guide and the task say that the directory password must be changed
     after a server is removed, and the removal records a reminder in its result.
  4. **Reconciliation and failover** (state, per-server generation and the alert: 4.3a A.4; a missing, stale or wrong-tuple secret renders a reject rule, never an empty bind: A.2; the sentence below that a stale promoted server "keeps using its copy" is replaced by A.3: it renders `reject` and the alert is critical). A server that was down when the secret was stored or rotated brings itself up to date by generation at its start and at an
     interval (the credsync loop); the alert `ldapBindSecretStale` is raised while the generation is behind. A **stale server that is promoted** keeps using its copy,
     which works until the directory password changes; so the rotation (item 5) does not change the password in the directory until every server of the cluster holds
     the new generation, which the task checks and shows. The failover code is not changed and never waits for this.
  5. **Rotation** is two-phase and the two-account route is the default (finding F1): see 4.3a A.3. The text that stood here (render the new generation, then tell the administrator to change the directory) made every login fail until the directory was changed and is withdrawn.
  6. **Disaster recovery.** A system database restored into a new cluster carries no secret (item 2): the administrator stores the password again. The guide says so.
  7. **The render and the reload.** The password is rendered only into the file of its server (`0600`), and a change of the file needs a reload of every instance of the server
     (the instances of other groups included): the task names the step, and an instance that fails to reload is shown. The path of a secret's file is built from a **safe
     name** (letters, digits, `-` and `_`, at most 64 characters; a name with a separator is refused), never from free text.
  8. **Characters.** The password is always written as a quoted token. In the tokeniser of this tree (`hba.c`) a literal double quote is written as two double quotes, a `#` inside
     quotes is not a comment and a comma inside quotes is kept; **[Needs verification]** on 19. The write-only call nevertheless **refuses** a password that contains a double quote,
     a backslash, a newline, a carriage return, a NUL or another control character, so that no version can read it as the end of a token or of a line or as an extra option,
     and the guide says so and gives the cost (some passwords cannot be used). The same refusal applies to `bindDn`, `baseDn` and the filter. Test: a password with each refused
     character is refused; an accepted one is rendered, read back by `pg_hba_file_rules` in a test and found to be exactly one rule with exactly the expected options.
  9. **The request path.** The REST handler, the task engine (input and step records), the failover journal and the logs never carry the password: it enters through the
     write-only call (one additive contract revision, with the matching `kingres-cli` command that reads the password from a prompt or a file only, as `login` does) and
     the request body is never logged; a rule carries only `bindPasswordRef`; a step carries the reference and the generation. A test greps the task tables, the journal, the audit and
     the logs after a rule is applied, after a rotation and after a failed request.
- **LDAP TLS trust.** `ldaps` and `ldaptls` use the trust settings of the operating system's `ldap.conf`, not the cluster's CA. `TLS_REQCERT never` or
  `allow` (or `LDAPTLS_REQCERT` in the environment of the service, or `~/.ldaprc` of the user `kingres`, whose home is `/var/lib/kingres`) turns a rule
  that "requires TLS" into an unauthenticated channel. **[Recommendation]** `kingresd` reads the effective files read-only (`/etc/ldap/ldap.conf` on
  Debian, `/etc/openldap/ldap.conf` on the RPM targets, the `.ldaprc` and the service environment) and raises the alert `ldapTlsUnverified` when
  the request is `never`, `allow` or `try`, and shows the result next to the rule. The guide states the limit: the CA of the directory is installed in
  the operating system's store, and the console does not manage it. The libraries differ between Debian and the RPM targets in the TLS stack they link
  **[Needs verification]**, so the `ldaps` test (section 7.3) runs on both with a certificate whose name does not match and must see a refusal.
- **PAM:** the file `/etc/pam.d/kingres` is the package's conffile (section 1.2). The console shows "PAM service file: present, default (denies all)"
  or "modified" per server and cannot change it; the guide gives example stacks (SSSD, a RADIUS module).

### 4.3a Amendments of the early security review (binding on increment 9b and on the rules of 4.1)

An independent early review of 4.1, 4.2, 4.3, 7.3 and 8 (0 critical, 3 high, 10 medium, 6 low) found that the text above under-specified the secret. **Decision R-P16-1 is not reopened**: the bind password stays in clear in `pg_hba.conf`, and the exposure is told plainly. Everything below narrows *how* the control plane handles the secret and the rules around it; where an item below differs from an item of 4.3 above, **this subsection wins**. Items 4.3 requirements 1, 2, 4 and 5 are corrected in place; the table at the end of the document (section 13) lists every finding with its resolution.

**A.1 The store is a new store (F3).** "One mechanism, not a fifth" is kept in the sense of one mechanism for phases 16, 22 and 24, but the text above was wrong about what it reuses. The anchor credential store (`internal/ledgeranchor/creds.go`) seals only with an operator passphrase file (clear text without one), keys its files by `int64` target id, parses anchor-specific members and is driven by the anchor job; `backup.key` of phase 22 does not exist. **9b builds a new store, `internal/secretstore`, modelled on it**: it reuses the generation and stamp rules, the bounded jump, the refusal of an older or a rival generation, the atomic write (A.5) and the mode rules, and nothing else. Specification:

- **Key.** One key per server, 32 random bytes from the operating system, made by the server itself the first time it receives a secret, in `/var/lib/kingres/secrets/store.key`, mode `0600`, owner `kingres`; the directory `/var/lib/kingres/secrets` is `0700`. The directory is **outside** every instance directory (so a base backup and `pg_basebackup` of a standby never carry it), outside the standby sync (`SyncAccess` copies only `pg_hba.conf` and `pg_ident.conf`), outside `/var/lib/kingres/ledger-keys`, and outside the backup of the system database (the system database holds no secret at all). A test lists the files of a base backup, of a standby copy and of the quiesce copy and finds none of them under the secret directory.
- **File: two slots per secret (N1).** `secrets/<id>.active.sealed` and `secrets/<id>.staged.sealed`, `<id>` a safe name (letters, digits, `-`, `_`, at most 64 characters). **The render uses the active slot only**; staging writes the staged slot only; each slot carries its own generation **and its slot kind (`active` or `staged`)** in its associated data, so a staged file copied to the active name does not open, and promotion is a **re-seal** (open the staged slot, write the active slot under the active kind, remove the staged one), not a rename (P4). Each slot is an authenticated encryption (AES-256-GCM, a fresh 96-bit nonce per write, key from `store.key` by HKDF with the context `kingres-secret-v1`). **The associated data is the secret id, the slot kind, the generation and the tuple (A.2)**, so a file cannot be renamed to another reference, an older generation cannot be put in place of a newer one without the stamp check, and a changed tuple fails the open. The plaintext holds the password only.
- **What the sealing protects, said plainly (in the guide).** The key is on the same disk as the file, so the sealing protects the copy of the control plane and the leader's view (the system database, a copy of one tree taken without the other), **not** the rendered `pg_hba.conf` next to it, which holds the password in clear by decision R-P16-1, nor the base backups that carry that file. It is not a defence against a user who can read both directories (the service user, an untrusted-language function).
- **Mechanics (N9).** `store.key` is created with `O_CREATE|O_EXCL`, mode `0600`, fsynced with its directory; two first writes at once end with the loser re-reading the winner's key. Every write of a file of the store takes one lock of the store; the removal of a stale `*.tmp` comes first and is under that same lock, because `writeAtomic` is shared by several callers that all use `path + ".tmp"` (`instance/manager.go`) and an `O_EXCL` temp file fails on a stale one. Tombstones are kept for ever (they are small); a secret made again after a delete continues **above** the tombstone generation. Fresh random 96-bit GCM nonces are used (the number of writes is small). A rollback of one local file to an older valid file is **not** detected by the sealing alone: it is detected by the comparison with the other holders (the stale alert), and the guide says so. Non-ASCII role names are refused by A.6 (a stated usability limit).
- **Key lost or unreadable.** The server never regenerates the key silently over existing files (that would make every sealed file unreadable without telling anyone). A missing key with existing files, or a file that does not open, marks the secret *unreadable* on that server: it reports itself stale (A.4), fetches the secret again from a holder by generation over the mutual-TLS server-to-server API, and writes it under a **new** key only after the old files are moved aside with a name that the cleanup of A.5 removes. A fresh server (no files) makes its key and proceeds.

**A.2 The tuple is enforced on every server, from the authenticated file (F2, F4).**

- The **tuple** is (`secretId`, `servers` as the ordered list, lower-cased, `scheme`, `port` with the default made explicit (389 for `ldap`, 636 for `ldaps`), `startTls`, `bindDn`, `baseDn`). `bindDn` and `baseDn` are compared as exact text. `searchAttribute`, `searchFilter`, `prefix` and `suffix` are **not** in it: they decide which entry is found, not where the password is sent. (The filter is checked by A.6.) The tuple is stored inside the sealed file as authenticated data (A.1), and the leader keeps only the tuple's SHA-256 digest and the generation in the system database.
- **Where it is checked.** Not at the leader only: **every server checks, at render time**, the rule it is about to write against the tuple of the file it holds for `bindPasswordRef`. The rule reaches the follower as a task parameter without the password; the follower opens its own file and compares. On a mismatch, a missing file, an active generation that differs from the record's active generation (never a comparison with the staged one, which would lock out a server that is merely waiting for the activation: N1), a server that holds a staged slot but no active one, an unreadable key or file, or a failed open, the rule is written as a **`reject` line for the same type, databases, users and address** (the pattern of the missing method of 4.1 item 2), `applyStatus[].rejectedRules` lists it, the alert `ldapBindSecretStale` names the server, and **`ldapbindpasswd` is never written empty or with a placeholder** (an empty bind password is an unauthenticated bind that many directories treat as anonymous). A render error of one rule no longer fails the whole write of the file for the secret cases.
- **A tuple never changes on an existing reference (N2).** A call on an existing reference whose tuple differs from the active one is **422 "use a new reference name"**, with or without a password: staging changes the password only. A tuple change is always a new reference, a new password and a rule change (the two-account route of A.3). The render check compares with the tuple of the **active** slot. The reference name is cluster-wide. A rule whose tuple differs from the record's is refused with 422 at the request and refused again by the server at render. `bindDn` and `baseDn` are rendered **from the sealed tuple**, not from the rule text (the rule carries them for comparison only, N10), and the guide notes that the tuple holds host names, so only the TLS check of A.9 protects against a changed DNS answer.
- **The render needs no database (P4).** The render uses the **local** active slot and its tuple; the comparison with the record of the system database is done only when the record is reachable. With the database down, the file already on disk stays in force (the restart code filters the text of the existing file and does not re-render) and nothing is compared until the record is back. **Who holds the active pointer (N1).** The active generation of each server is the generation in its own `active` slot: local, authenticated (the associated data), so a write to the system database cannot flip it, and available to a follower that restarts with the system database down. The leader records the **activated generation** in the system database for the status and for the stale comparison only (the record of 4.3 requirement 2: reference, tuple digest, active generation, staged generation).
- **`bindDn` and `bindPasswordRef` are required together (F4):** the validation refuses either one alone. A search without `bindDn` is anonymous and carries neither.

**A.3 Two-phase rotation (F1).** Replaces requirement 5 of 4.3. Rendering the new password while the directory still has the old one would reject every login (`auth.c`: a failed initial bind rejects, with no fall-through) for an unbounded time. So:

1. **Stage.** The write-only call stores the new generation in every server's store **and renders nothing**. The old generation keeps being rendered. The task ends when every server holds the staged generation; a server that cannot be reached blocks the task and is named.
2. **The administrator changes the directory** (or creates the second account).
3. **Activate.** A second call (`activateLdapBindSecret`) renders and reloads on every server from the staged generation. It is refused unless every server holds the staged generation. The servers reload at slightly different moments: there is a stated window of seconds in which a server still uses the old password; it is zero only on the documented default route.
4. **The default route is two accounts.** The guide documents it as the default for an unbroken window: the new account is created in the directory first, the rule is changed to name the new reference (a new write-only call under a new reference name, a new tuple with the new `bindDn`), and the old account is removed afterwards. Rotating the password of one account is the second-best route and has the window of item 3.

**Activation promotes the staged slot to the active slot on each server by an authenticated step** that carries the generation (a server promotes only the generation it holds staged and that the call names; the call carries `generation` as a required member and is **409** when the staged generation of any server differs: stage 7, stage 8, activate 7 is refused, P1). A re-render, an instance restart and a follower restart between stage and activation keep logging in with the old password; a server that was down at stage time still logs in with the old password (it renders its active slot) and is named as behind.

**Resumable and exclusive (N3).** (a) The stage state (which servers hold the staged generation) is **re-derived from the servers** by whichever leader runs next, never from the task of the old leader; a leader killed between stage and activation, or between activation and the last reload, leaves a state that the next call completes (the repeated call computes a generation above any half-distributed one, and every server converges on the highest: N11). (b) **Activation fixes the member list when it starts and re-reads it before the first render; if the membership changed it re-checks and refuses, naming the server.** A server added between stage and activation fetches **both slots** from a holder by generation (4.3 requirement 3); a fetch of the highest generation only would leave it without an active password. (c) `setLdapBindSecret`, `activateLdapBindSecret`, `deleteLdapBindSecret` and the confirmation take the task engine's **subject exclusion** with the subject `ldap-secret:<id>` (`ErrSubjectBusy`), and the number of the next generation is taken under a lock of the leader, so two concurrent set calls cannot make two generations. (d) Activation while another server is down is refused and names it. **(e) Order and idempotency (P2).** Inside activation: promote on all servers, then write the activated generation to the record, then render and reload (the record is never written first, or a server that re-renders before its own promotion would render `reject`); each step is idempotent, so the next call completes a half-done activation. **(f) Catch-up (P2).** A server that joins or comes back after the promotion fetches both slots and holds staged N+1 and active N; the **reconcile loop promotes** its staged slot, without a new call, when the record says the active generation equals the staged generation it holds and the stamp matches, and renders. **(g) A permanently dead server (P2)** blocks stage and activation (they are refused naming it): the way out is `removeServer` first (which leaves the reminder of A.5), after which the rotation completes; the guide says so.

A **promoted stale server** (an active slot older than the record, or none) renders **`reject` for the rule** and the critical alert `ldapBindSecretStale` names it (N8): after the directory changed, the old copy fails to bind anyway, and `reject` is the honest statement; the failover code is not changed and never waits for this. Activation is what moves the cluster, and it refuses while a server is behind.

**A.4 Reconciliation, state and the alert.** A server brings itself up to date by generation at its start and at an interval (the loop of the store); `ldapBindSecretStale` is raised for a server whose generation, tuple or file does not match the record, and clears when it does. The alert is raised by the leader from the per-server state that `getLdapBindSecretStatus` returns (A.7).

**A.5 Deletion, copies and cleanup (F5).**

- **Delete.** `deleteLdapBindSecret` (`kingres_admin`) is refused while any rule references the reference. It writes a **tombstone generation** (the id and the generation, no secret) to every server and removes the sealed file there; a server that was down gets the tombstone by generation and does not bring the old file back; the call shows the servers that still hold the secret. A `leaveCluster` or `remove_node` removes nothing from the removed server, and **the reminder is not the control**: the delete call, `removeServer` and `leaveCluster` each leave a reminder alert of **its own kind, `ldapBindPasswordChangeDue`** (subject `server:<id>`, message "change the directory password of the service account"; `warning`), with the subject **`secret:<id>|server:<id>`** (so the confirmation can tell which reference it clears), which stays until the administrator confirms with `confirmLdapBindPasswordChanged` (A.7; the route does **not** require the secret to exist, because the reminder is created by the delete) in the console or in `kingres-cli` that the password was changed in the directory. It is a different kind from `ldapBindSecretStale` because its clearing rule is different: stale clears when the server catches up, the reminder only on the confirmation.
- **Writing a file that can hold a secret.** The temp file is created in the same directory with `O_EXCL` and mode `0600`, written, fsynced, renamed, and the directory is fsynced. This applies to the sealed files and to `pg_hba.conf` and its quiesce copy when a rule carries a secret. A pre-existing temp file is removed first, never written over (`WriteFile` would keep the mode of a stale `0644` file). Every start of an instance and every render **removes a stale `*.tmp`** next to those files (a crash between write and rename must not leave `pg_hba.conf.tmp` with the password for a base backup to carry).
- **Which copies are rewritten at the next render:** the active `pg_hba.conf`, the quiesce copy `pg_hba.conf.kingres-quiesced`, and the standby copies by `SyncAccess`. After a rotation (activation) or a delete, a test greps the whole data directory of every instance and finds the old password nowhere, also after a simulated crash between the write and the rename. The old password stays, by decision, in base backups that were taken earlier and on a removed server.

**A.6 Rules of the rule (F6, F7, F11, F14, F15, F19).**

- **F6.** A `searchFilter` must contain `$username` at least once and at most eight times; one without it would match one entry for every user, and every role matched by the rule would log in with that one person's password. The guide says the filter must restrict the entry to the requested user.
- **F7, N4.** Role names that can change the LDAP DN or filter: the allow list (applied to roles with `rolcanlogin` only: a `NOLOGIN` group role cannot be matched by a login and must not stop a rule) is letters, digits and `. _ - @` (no `, + = " < > ; \ * ( ) / # | & ! ~`, no control character, no non-ASCII; a stated usability limit). The rule matches by **name, not by the `externalAuth` flag**, so it is applied to **every role that an `ldap` rule can match** (all roles for `users: all`, the listed names otherwise): the rule is refused (422, naming the role) when one of them is outside the list, and `externalAuth` is never set on such a role. Roles made or renamed later by SQL (a superuser, or a role with `CREATEROLE`) are covered by a **monitor check** that raises the alert `ldapRoleNameUnsafe` (subject `role:<name>`; **`critical` when the rule is a simple bind**, where PostgreSQL checks nothing and the name is a live injection path, `warning` for search and bind, which rejects `* ( ) \ /` itself) while an `ldap` rule can match a login role outside the list. The job runs on the manager leader every 60 seconds and reads the roles of the cluster (roles are synchronised to every server). For simple bind (PostgreSQL checks nothing) the guide recommends listing users or a group role instead of `all`. PostgreSQL's own asymmetry is recorded: search and bind refuses `* ( ) \ /` in the user name (`auth.c`), simple bind puts the name between prefix and suffix with no check at all.
- **F11.** `gss` with `includeRealm: false` is refused unless `krbRealm` or `map` is given (a principal `bob@OTHER.REALM` would otherwise be the role `bob`).
- **F14.** In PostgreSQL a rule that matches (type, database, user, address) and whose method fails **rejects** the connection; there is no fall-through after a failed authentication. Fall-through happens only to the next rule when a rule does not match. The real risks are an earlier, broader rule that shadows a later one, and an `externalAuth` role that an earlier `scram-sha-256` rule matches. The console shows, for each role, the first rule that matches it. (Section 8 item 1 is corrected accordingly.)
- **F15.** `ldapscheme=ldaps` with `ldaptls=1` is accepted by the reload (`hba.c` parses the options independently) and fails at **login** (`auth.c` starts TLS whenever `ldaptls` is set). The renderer refuses the pair for that reason; the comment of the code says so, and a test shows what the server does.
- **F19.** `servers` takes host names and IPv4 addresses; an IPv6 literal or a `host:port` is refused (the port has its own member). This is a stated usability limit, not a security change.

**A.7 The calls, who may use them, and what is audited (F10).** All of these are `kingres_admin` only (not `kingres_ops`):

| Operation id | Method and path | Body | Answer | Audit action and details |
|---|---|---|---|---|
| `setLdapBindSecret` | `PUT /settings/ldap-bind-secrets/{secretId}` | `password` (write-only), `servers`, `scheme`, `port`, `startTls`, `bindDn`, `baseDn`, `acknowledgeClearPassword` (required, true) | the task | `setLdapBindSecret`: secret id, new generation, tuple digest, `acknowledged`, the servers reached; never the value |
| `activateLdapBindSecret` | `POST /settings/ldap-bind-secrets/{secretId}/activation` | `generation` (required: the staged generation the administrator changed the directory for) | the task; **409 when the staged generation on any server differs from it** | `activateLdapBindSecret`: id, generation, servers |
| `deleteLdapBindSecret` | `DELETE /settings/ldap-bind-secrets/{secretId}` | none | the task | `deleteLdapBindSecret`: id, generation of the tombstone, servers still holding it |
| `confirmLdapBindPasswordChanged` | `POST /settings/ldap-bind-secrets/{secretId}/directory-confirmation` | `serverId` (optional: one reminder, or all of the reference) | 200 | `confirmLdapBindPasswordChanged`: id, servers; clears the reminders `ldapBindPasswordChangeDue` |
| `listLdapBindSecrets` | `GET /settings/ldap-bind-secrets` | none | the same metadata for every reference | not audited (a read) |
| `getLdapBindSecretStatus` | `GET /settings/ldap-bind-secrets/{secretId}` | none | **metadata only**: id, active and staged generation, tuple, per-server state and generation, who and when last set | not audited (a read) |

There is **no read-back of the value, ever**; the contract test asserts that no response schema of any operation has a password member and that the request schema's `password` is `writeOnly`. All six operations are added to **`kingres-cli`** (commands and tests; the project rule that every REST change also updates it, and `kingres-cli` reads the password from a prompt or a file only) and to the closed audit action list (`contract/operations_gen.go`) and the two alert kinds `ldapBindPasswordChangeDue` and `ldapRoleNameUnsafe` to the contract (0.40.0 placeholder). `acknowledgeClearPassword` lives on the write-only call (once for each write) and is also required on a rule that first references an existing secret (the rule schema gets the member `acknowledgeClearPassword`; the check knows which references a stored revision already used from the revision rows of `network_rule`), so a later `replaceNetworkAccess` that resends all the rules does not need to resend it for unchanged rules. The request body is never logged; the audit `details` are added with `addDetails` and are limited to the fields above.

**A.8 Echo and the path of the body (F9, F17, F18).**

- The validator of the write-only call returns **fixed texts that name the rule that was broken** ("contains a character that is not allowed", "is too long") and **never any part of the value**; the existing helpers (`invalid("name %q ...", trunc(n))`) must not be used for a secret field. The field has the type of `anchor.Secret` so that `%v`, `%q` and JSON print `[redacted]`, and error texts that come from other layers pass through `credRedactor`. A test sends each refused character and a long password and greps the problem body, the audit record and the log.
- **The forwarding layer** (`httpapi/forward.go` reads the whole body into memory and sends it over the mutual-TLS server-to-server API) is part of the path: the body is not kept in any relay or replay cache, and the secret is **never put into a task input** (`task/task.go` stores the whole input as JSON): the call completes on one leader, the secret goes straight to the stores through the server-to-server calls, and the task input carries the id and the generation only. If the leader changes during a store, the caller repeats the call (the repeat takes the next generation above any half-distributed one and the cluster converges on the highest: every server ends on one generation and none holds a rival of the same generation). A test greps the task rows after a call that was forwarded from a follower.
- **The console and the command line.** The console form: a password field with `autocomplete="new-password"`, cleared after the submit, never in the URL, never in browser storage, no echo in the confirmation text. `kingres-cli` takes the password from a prompt or a file only (never from an argument, which would show in the process list) and checks that the file's mode is `0600` or stricter.

**A.9 LDAP TLS trust, fail closed (F8).** The check of 4.3 is per server and **fails closed at render for every `ldap` rule** (N5): a simple-bind rule and an anonymous search send every user's own password to the directory, the same class of loss as the bind password but for everybody. A server whose effective `TLS_REQCERT` is `never`, `allow` or `try` renders the rule as `reject` (the pattern of A.2) and raises `ldapTlsUnverified`; a server for which the check cannot be completed renders it as `reject` too. **The check is repeated every 60 seconds (P3; the figure is the length of the window with unverified TLS), by the reconcile loop of the store and of the rules:** when the setting changes after the rule was rendered, the server re-renders the rule as `reject` and reloads, and restores it when the setting is verified again. Rules for the re-check: (a) **source.** The turn to `reject` is a textual change of the file already on disk (`FilterHBAForBuild`-style), so it needs no database and fails closed with the system database down; the restore needs the rule list (`kingres_cp.network_rule`) and the active slot, so with the database down the file stays `reject` until the record is back (fail closed wins). (b) **Same function, same lock.** It writes through the function and under the lock of `WriteHBA`, respects the hold (`quiesce.go`: while an instance is held it changes the copy of the real rules, as `writeRulesAt` does, never the hold file), and shows itself in `applyStatus` (`rejectedRules`), so a revision never shows as applied while the file differs. (c) **Hysteresis.** A failed read of `ldap.conf` (an I/O error, not a value) turns a rule to `reject` only after **two consecutive failures**, 60 seconds apart, so one transient error does not reject every LDAP login on a server; a value of `never`, `allow` or `try` turns it at once. The check reads, in addition to the files of 4.3: the environment variables `LDAPCONF` and `LDAPRC`, `ldaprc` and `.ldaprc` in the home of the service user, and **`ldaprc` in the data directory of the instance**, because a PostgreSQL backend runs with the data directory as its current directory and OpenLDAP also reads a file of that name from the current directory. **[Needs verification]** the exact set of files and the default of `TLS_REQCERT` per library (OpenSSL build on the RPM targets, GnuTLS on Debian), and whether the name of the host is checked: settled by the `ldaps` tests of 7.3 on each platform with a wrong name and with each source of the setting. If no CA is configured, `ldaps` fails closed; the guide says so. The guide also states that the sealed store does not make an untrusted directory safe.

**A.10 The keytab (F12) and brute force (F13).**

- **The keytab is dedicated:** it holds only `postgres/<fqdn>`, never a host keytab with other service keys. The check of 4.2 is stronger: a regular file (not a symlink), owner root, group the service group, mode not wider than `0640`, `/etc/kingres` owned by root and not writable by the service user, repeated before `krb_server_keyfile` is set, and it never reads the file. **What a leak means, said plainly:** any SQL path that reads server files (a superuser with `pg_read_binary_file`, `COPY ... FROM`, `file_fdw`, a member of `pg_read_server_files`) and any code that runs as the service user reads the keytab. A stolen keytab lets the holder forge tickets for this service principal (any user to this server) and impersonate the server to clients, and it stays valid until the principal is **rekeyed**. The guide gives the rekey step after a suspected leak and after the removal of a server.
- **Brute force through the port.** An `ldap` or `pam` rule on a reachable address lets any client try passwords for directory accounts through the PostgreSQL port, and the directory's lockout policy can then lock real accounts. The guide and the console tell the administrator to restrict the address of such rules to the networks that need them and to the roles that need them; PostgreSQL logs failed attempts; `auth_delay` is a preload library of the contrib tree whose presence in the build is **[Needs verification]** (settled by `ls` of the staged tree); if it is in the build it is mentioned in the guide and is not switched on by the product.

**A.12 The review of 2026-12-03 (no critical or high finding).** Fixed: a `gss` rule with `includeRealm` false needs `krbRealm`, and a `map` is refused for `gss` (the maps of the file are the product's own; `TestGssRealmRule`); the postinst and the RPM `%pre` never follow a symbolic link at `/var/lib/kingres/secrets` (the directory is made by the service user, a link is removed); the password rules are those of the access file (`instance.HBAValueAllowed`: invalid UTF-8, C1 controls, U+2028 and U+2029; `TestPasswordRulesAreThoseOfTheAccessFile`); a real write with no resolver of secrets renders a rule with a bind DN as `reject`, never a bind without a password (`TestARealWriteWithoutAResolverIsAReject`; the zero `RenderPolicy` stays the validation); an `ldap` simple-bind rule must name its roles one by one (no `all`, `+group`, `@file`; `TestSimpleBindNamesItsRoles`), the smaller of the two changes that were offered for `ldapRoleNameUnsafe`; the command line reads the password file through one open descriptor and checks its mode with `fstat`. **Documented, not changed:** the TLS check is detective (a file that the LDAP library reads can change between two checks; setting `LDAPNOINIT` or `LDAPRC` in the environment of the postmaster was not done because it changes which configuration every library call sees and has not been tried on a build with LDAP); the secrets stay on a server that is removed (the guide says how to wipe them); the key of the store is next to the sealed files, so the store gives integrity and binding, not confidentiality against a reader of that directory. **Left:** `removeDatabaseExtension` takes `reason` as a query parameter (a change of the contract; noted for the next revision); the Docker image makes the directory at build time as root, where no one can plant a link.

**A.11 Smaller points.** (F16) The rendered LDAP rule is built in one function (`ldapOptions`), so that option (b), an include file, can be chosen later without a change of the contract. (The review also asked for `pg_hba_file_rules` and the server-file functions to be refused by the workbench as belt and braces. **Decided 2026-12-01 by the coordinator under the owner's standing rule and built:** `ops/serverfiles.go` refuses a workbench statement that names `pg_hba_file_rules`, `pg_ident_file_mappings`, `pg_file_settings`, `pg_read_file`, `pg_read_binary_file`, `pg_stat_file`, any `pg_ls_*`, `pg_shadow`, `pg_authid`, `pg_ident_file`, `pg_hba_file`, `lo_import` or `lo_export`, by a lexical check of the whole text with comments removed (strings and quoted names included). It cannot stop a name built at run time and is not the first line of defence, which stays the refusal of a role that may read server files; test `TestWorkbenchRefusesServerFileNames` with its mutant.)

### 4.4 Languages in the extension registry, and D4

`extensions.yaml` has the field set of phase 15 (extension-management-phase15.md, "Allowlist and registry"). **[Recommendation]** one new field,
`package`, the name of the optional package that carries the entry's files (informational; absent means the main package), and these entries replace the refusal of
the untrusted languages of the first revision:

| Entry | `status` | `package` | `classes` | `placement` | `trustedOk` | Notes |
|---|---|---|---|---|---|---|
| `plpython3u` | supported | `plpython` | pureTypes | everywhere | false | untrusted: a superuser only |
| `plperlu` | supported | `plperl` | pureTypes | everywhere | false | untrusted |
| `plperl` | supported | `plperl` | pureTypes | everywhere | **false** (a reviewed decision, not the control file's `trusted`) | The trusted Perl runs in a `Safe` compartment, which is a weaker boundary than the registry's other class A entries; a database owner does not install it |
| the transform modules (`hstore_plpython3u`, `jsonb_plpython3u`, `ltree_plpython3u`, the `*_plperl[u]` ones) | supported | the language's package | pureTypes | everywhere | false | later step; refused with KE001 until listed |
| `pltcl`, `pltclu`, `plsh` | refused (unchanged) | - | refused | - | - | PL/Tcl is not built; `plsh` is third-party |

`classes`: a language adds no hook, no preload entry and no worker, so it is class A as far as the registry is concerned; its functions are never
shipped to the shard groups ("a function of a user is never shipped", architecture.md, phase 16 table), which is stated in the entry's `limits`.
**The entries are contrib-style (`contrib: true`), with no list of files and no digest**, as `pg_stat_statements` is. The reason is how the registry
works today: a bundled entry that is not contrib lists its files with a SHA-256 **per platform and major** (`extregistry/bundle.go`, `files[].platform`), the default platform being the Debian package and the image, and `extensions.yaml`
says a `contrib: true` entry "needs no list of files". `plpython3.so` and `plperl.so` are modules of the PostgreSQL tree compiled per platform (another
Python, Perl, glibc and compiler on the deb and on each of four RPM targets), so their bytes differ between platforms, and a single digest set would
not fit all of them. The mechanism is
therefore **availability**: `extension.package-check` finds the extension unavailable on a server without the package (`st.Available`, KE004 "the
package of server S does not contain X"), and that all servers run the same build of the package is checked by the package-set comparison of section
4.5 (names and versions, which are exact because of the dependency). A swapped file inside an optional package is not detected by the registry; it is
the operating system's package verification (`dpkg -V`, `rpm -V`) that detects it, and the guide says so. The field `package` is informational: it
names the package in the console and in the refusal text. This also holds for the `jit` package, which is not a registry entry at all.

**What D4 means in the code** (ADR 0044, Accepted on 2026-11-30):

1. **Only when the package is installed.** The entry's state in the console is `needs package <name>` on a server without it (a new state next to
   today's catalogue states), the switch is disabled, and a request through REST or SQL fails at the package check with KE004 (the code exists).
   No setting, escape hatch or role can make an untrusted language appear without its package files; the escape hatch
   (`kingres_shard.allow_unlisted_extensions`) still never overrides a refused entry.
2. **Who may switch it on.** **Decided (Q2, 2026-11-30):** `kingres_admin` only (phase 15's rule for every entry that is not `trustedOk`), with a
   confirmation that names the risk in the console's own words, and the reason typed in a field that goes into the audit record. There are two
   texts: for an untrusted language, "functions in this language run with the operating-system rights of the database user"; for `plperl`, "PostgreSQL
   grants USAGE on a trusted language to every role (PUBLIC) when it is created, so every role that may create functions could run Perl code inside
   the server, in a `Safe` compartment that is a weaker boundary than the rest of the registry; the console revokes USAGE from PUBLIC and you grant it
   per role". **The install task does that**: after `CREATE EXTENSION plperl` a step runs `REVOKE USAGE ON LANGUAGE plperl FROM PUBLIC` in each database
   (a registry flag `revokePublicUsage: true` on the entry, so that the generator and the test know about it), the console lists the roles that have
   USAGE, and the audit records the revoke. Test: after the install, a role without an explicit grant cannot create a `plperl` function.
   **Which database role runs the install.** `CREATE EXTENSION plpython3u` and `plperlu` need a superuser, and no console role is a superuser (`RoleCreateRequest` has no
   such field, `internal/api/security.go`). Today the install of an entry that is not `trustedOk` runs as the role that sent the request, so for these entries a
   normal `kingres_admin` would be refused by PostgreSQL and the decision Q2 would do nothing. **To make Q2 work, the install task runs `CREATE EXTENSION` for an untrusted
   language as the service role** (a superuser, in the safe session that checks the schema first, the mechanism of `extguard`), after the checks above. That is the
   step up the owner was told of in Q2 (a console role switches on a language that runs code as the database user), and it is stated as a privilege in ADR 0044 and in
   the guide: **a `kingres_admin` can thereby cause code to run as the operating-system user of `kingresd`**.
   **The confirmation and the reason are part of the request, not only of the console.** `installDatabaseExtension` and the removal take `acknowledgeUntrustedLanguage`
   (the identifier of the confirmation text, so that a script confirms the same words) and `reason` (1 to 500 characters), both required for these entries and checked by the
   server (400 `validation_failed` when missing or wrong); `kingres-cli` has the matching flags (`--acknowledge-untrusted-language`, `--reason`), which print the text and
   ask unless `--yes` is given.
3. **The audit.** The audit action enum is closed. New actions (additive): `extension.install` already exists and is kept; **Decided with D4:**
   `language.untrusted.enable` and `language.untrusted.disable` are written **in addition**, so that the audit page can filter on them, with the
   language, the database, the role, the reason and the list of servers. A change of the package set seen by `kingresd` (a package that appears or
   disappears on a server) is an audit event of the system actor, `package.set.changed`, with the server and the names (section 4.5). The Security
   view of the console lists, per database, every untrusted language that is installed, so that the question "where can code run as the database user"
   has one answer.
4. **What the language adds, said plainly.** What an untrusted language lets a superuser do, a superuser can already do in stock PostgreSQL with `COPY ... TO
   PROGRAM` and the file functions, so for a superuser the language adds a larger surface (an interpreter and its libraries in the backend, an unrestricted network
   client) and not a new capability. For a **`kingres_admin`** it is a step up (item 2): the install runs as the service role. The operating-system user of the
   database is the user of `kingresd`, so code in the language can read what that user reads under `/var/lib/kingres`: the key of the certificate authority, the ledger
   signing keys, the anchor and repository credentials and their sealed files and keys, the keytab if group-readable, and the rendered LDAP rule with its bind password. The
   confirmation text of the console, the guide and ADR 0044 say this in those words (decision R-P16-2): "Functions in this language run with the rights of the server's service user, which can read the key of the certificate authority, the ledger signing keys and the credential files of this cluster." The owner accepted it, as decided, with the power stated; the confirmation and the reason are audited. This step is not new in kind: a `kingres_admin` can already cause code to run as the service role by switching on the
   cluster setting `analytics.allowNonSuperuserOwners` and owning a table with an index expression (`internal/ops/owners.go`, the operator guide), and the guide and the
   security review say so. **What a reviewer tests** is therefore not whether the console can create a superuser (it cannot) but whether any other cluster role than
   `kingres_admin` can reach the install path, and whether the audit and the request fields of item 2 cannot be bypassed. **[Needs verification]** by a test on a superuser role
   and on `COPY ... PROGRAM` today (nothing in `kingresd` or the unit blocks it). D4 is reopened to the owner if the test finds that a role other than `kingres_admin` reaches the
   install path (the condition is also in ADR 0044).

### 4.5 Package state, the alert, `jit`

- **State.** `kingresd` reports, per server, the installed optional packages with their versions and file digests (from
  `share/packages/<name>.json`) and the build options (`share/BUILD-OPTIONS`) in the server record (`internal/serverinfo` and the internal API),
  and the Servers page shows them. No new SQL.
- **Alert `packageSetDiffers`** (additive alert kind, the style of `extensionDiffers`): a warning when two servers of a cluster have different
  optional packages or versions; **critical** when an installed extension needs a package that a server lacks (what a promoted standby without
  `plpython` would do). A difference in `jit` alone is `info`. The alert and the audit event `package.set.changed` come from the same comparison.
- **Alert `serverFactsUnreadable`** (added with the fail-closed check of the LDAP TLS state): `warning`, subject `server:<id>`. The facts that every alert of this section rests on are read by the manager leader at each check; a server whose facts cannot be read (down, unreachable, or an older release without `POST /host/facts`) keeps its other alerts as they are. When that lasts **ten minutes** of checks in a row the alert is raised, with the remedy (is the server running and reachable, does it run 0.3.0 or later); it is cleared by the first check that reads the server again, or when the server leaves the cluster. The bound is a constant (`FactsUnreadableAfter`), the count is kept in the memory of the leader and starts again after a change of leader or a gap of more than thirty minutes between checks. Why: without it, a peer that fails closed (its `ldap` rules rendered `reject`, a rule set refused with 422) was visible only in the refusal itself.
- **`jit` settings in the configuration policy.** Verified: only `jit_provider` is refused (it loads code); `jit`, `jit_above_cost`,
  `jit_inline_above_cost`, `jit_optimize_above_cost`, `jit_expressions`, `jit_tuple_deforming` and `jit_debugging_support`/`jit_dump_bitcode` are
  not listed in `policy.go`, so they can be set at every level and are not cluster-only. Needed: (a) the Configuration page says, next to those
  parameters, "JIT is not installed on server X" when the package state says so (the value is accepted and has no effect, which is the PostgreSQL
  behaviour); (b) `jit_debugging_support` and `jit_dump_bitcode` are developer settings that write files or register code with a debugger; they join
  the developer-option refusals; (c) the default is PostgreSQL's (`jit = on`) **only if** the forced-JIT run of increment 5 passes on both majors (Q5); otherwise the managed default
  of `render.go` becomes `jit = off` until phase 17's measurements, and the guide says how to switch it on. The settings reload without a restart.
  LLVM keeps compiled code in the memory of a long-lived backend, which makes backends larger once JIT has run; the guide says so and the guidance on
  `jit_above_cost` for pooled connections.

## 5. Part B of the phase: what phase 15 leaves open

The design of those two items is short because the mechanism is in the sections above.

**What of phase 15 is merged.** Checked against `kingres-18` at 56bd580015: merged are the registry (`kingres/extensions/extensions.yaml`) with the
supported entries `plpgsql`, `pg_stat_statements`, `pgvector` and `pgaudit` (`pg_cron` is a refused entry of 0.2.0, taken out on 2026-11-29), its generator and `internal/extregistry`, the cluster-wide install and
the tasks (`internal/ops/ext_tasks.go`, with `extension.package-check`), the preload allowlist, the console pages, the KE codes of `kingres_shard` 0.10, and
the **extension packaging** (`kingres/packaging/extensions/`: the recipes, `build-extension.sh`, `build-all.sh`, the ABI guard `abi-digest.sh` with
its pinned files under `abi/`, the digests, `skip-platform.sh`). The three extensions ship in the Debian package and in the image. **Not merged or not
done:** the RPM packages carry them on the branch `rpm-ext` (a digest set for each of el9, el10, fc44 and fc45; `docs/dev/building-extensions.md`, "One set of digests per
platform"), and phase 15's pushdown and PostGIS increments. This design names what it needs from the packaging line and puts the increments that need
it (7 and 8) after it; the language entries (section 4.4) and the package state need nothing of it.

1. **Extension packages for the RPM targets.** The registry now has **one digest set per platform and major** (`files[].platform`, default
   `ubuntu2404-amd64`; the keys of the RPM targets are `el9`, `el10`, `fc44`, `fc45`), `build/build.sh` builds the extensions into the staged tree of a target
   that has a set and checks them against it, and a target without a set builds none and `kingresd` refuses to switch them on there (`skip-platform.sh`,
   the HOOK of `make-rpm.sh`). So the work left is to give each RPM target its set (a discovery build reads it, a reviewed commit pins it), to build the
   extensions with `with_llvm=no` (section 1.3), and to run the install test of each target with the extension created in a database. The merged mechanism
   **carries the extension files in the main package** of the platform (the Debian package does too), and this design keeps that: no separate
   `kingres-pg<M>-<name>` package is made for pgvector and pgaudit (the spec header's earlier idea of one is superseded by what is merged).
   `release.sh` refuses a release whose target has no set while the registry lists bundled files (increment 8).
2. **`kingres-dev`.** Section 1.3 and increment 7.

## 6. D3: the measurement plan

The hard dependency (ADR 0043) is decided **after** this is measured. Nothing is changed in `build.sh` or the packages until it is. Every
measurement runs in the pinned containers the release uses (the Ubuntu digest of the Dockerfile and the four digests of `targets.txt`), on one day,
so that the figures are comparable. All of it needs Docker and therefore waits until the 0.2.0 release gate is over.

### 6.1 What is measured, and where

| Id | Measurement | How | Where |
|---|---|---|---|
| M1 | The current packages (baseline) | `Installed-Size` and file size of the `.deb`, `rpm -qp --queryformat %{SIZE}` and file size of each RPM, `Depends`/`rpm -qp --requires` lists, the image size (`docker image inspect`) of a build of the commit as it is | deb build container, the four target builders, the image |
| M2 | The same commit built with the three authentication options on | The same numbers, the diff of the dependency lists, `readelf -d` of `postgres`, `libpq`, every file of `lib/postgresql` (which file links which library), the diff of the file lists | the same five containers |
| M3 | The **closure**: what a minimal installation would pull in | In a clean container of each target's **base image** (the one that is not the builder): `apt-get install -s ./kingres.deb` and `dnf install --assumeno ./kingres.rpm`, before and after; count the new packages, their installed size and download size, and the repositories they come from | five clean base containers; also on the image of the test hosts of `test/` |
| M4 | Each optional package | File size, installed size, dependency list, closure on the clean base image, with the main package already installed | five containers |
| M5 | The images | `kingres:<v>-pg<M>` and `-pg<M>-full` against the 0.1.x image: size, layers, the compressed archive that `release.sh` would put on the page (and the 1 GiB limit of the signed sums) | the image build |
| M6 | Start and run | The time to start an idle instance and the resident memory of an idle server, before and after (the libraries are loaded at start); a `pgbench` select-only run of fixed length on the same machine, before and after | one machine, both majors |
| M7 | Which library each package pulls, one by one | The dependency lists from M2/M4 split per option: attribute each new package to GSSAPI, LDAP, PAM, Python, Perl or LLVM by the `NEEDED` entries of the file that links it | derived |

Per-option **builds** are needed only for the three authentication options, because they change `postgres` and `libpq` (M2 builds baseline, each
option alone, and all three together, per target and per major: 5 targets x 2 majors x 5 builds is the expensive part and is run once). The
languages and JIT are separate files, so their cost is read from the one all-on build (M4, M7).

### 6.2 The rule for "unusual"

**Decided (Q1, 2026-11-30):** the owner accepted these limits as proposed (they were a starting point; there are no figures in the repository to base
better ones on). What is still to be confirmed is the measurement against them. The measurement is **unusual**, and the question goes back to the owner **before** the dependency is made hard, when any of these is
true for the **main** package (the authentication options) on any target, as measured by M2 and M3:

1. a new package in the closure on the clean base image that is not from the target's default repositories (CRB, EPEL, a third party, `universe` on
   Ubuntu if the base image does not enable it);
2. the closure adds more than **20 packages** or more than **50 MB of installed size** on any target, or adds a package that carries a daemon or a
   service unit (the libraries must not pull a service);
3. the installed size of the main package grows by more than **10 %**, or its download size by more than **10 MB**;
4. one target's closure is more than **twice** the median of the others' (a distribution that packages the library in an odd way);
5. the dependency is not met by the base image of a **supported server image** of a target (so that `dpkg -i` or `rpm -U` of the file alone fails
   where today it does not), which also matters for phase 19's helper (section 7.2);
6. `ldd` shows a library outside the distribution's own repositories, or the licence of a new package is not compatible with shipping it with an
   AGPL-3.0-only product (the review of the licences of the new packages is part of the record).

For the optional packages there is no gate: their size is accepted by D2, and the figures are published in the guide so that an operator knows what
installing one costs. If none of the six conditions holds, the dependency is made hard, the record says so, and the owner is told in the report of the
increment. If one holds, the work stops at that step, nothing else of the phase waits on it except increments 3 and 5, and the owner is asked with
the figures.

### 6.3 Where the result is recorded

`kingres/packaging/measure/measure-options.sh` (new; one script that runs M1 to M7 in the containers and writes a text record per target and major)
and a table in this document (a "Measured figures" section, filled when the measurement has run), with the dates, the image digests and the commit.
The raw outputs go under `kingres/packaging/measure/results/<date>/` (text files). No figure of this document is a measurement until then.

## 7. Effects on the rest

### 7.1 The release script and the signed sums

- `release.sh` builds, for each major, **one Debian set** (5 files), **one RPM set per target** (5 files each) and the two images, and lists every file
  in `kingres-SHA256SUMS` by its plain name (names are unique, section 3.1). A release page of one major has 5 + 4 x 5 = 25 packages and 2 image
  archives. `sums_files` and the artifact lines of the notes are filled from one list per platform, which `build-deb.sh` and `make-rpm.sh` print.
- New gates before anything is built: the optional packages exist for every platform that has the main one; each optional package depends on the
  **exact** version of its main package (`dpkg-deb -f` and `rpm -qp --requires` of the built files); the main package's dependencies name no
  interpreter or LLVM library; every optional package's `packages/<name>.json` matches its files. These checks run on the built files, inside the
  build scripts, and `release.sh` re-checks them on the files it copies into `--out`.
- Required checks of the record stay `package-deb`, `package-rpm-<target>`, `package-rpm-selinux-<target>`, `package-image`, `package-compose`; the
  scripts behind them test all packages of the platform (an option test that is missing makes the script fail, and its summary line names every
  option it ran). One new required check, `package-dev`, covers `kingres-dev`.
- The size check (1 GiB per file) is expected to hold; the `full` image archive is measured (M5) and, if it is above 800 MB, the notes say so and
  the question of a smaller image is raised.
- `test-release.sh` (the stand-ins for the build scripts) is extended with the second set of file names.

### 7.2 Reproducibility, upgrade, and phase 19

**Packaging in 0.3.0 takes turns.** Four phases change the packaging of 0.3.0: phase 19 (the helper, its socket and service units), this phase (five packages, the `%posttrans` restart, the `-full` image), phase 20 (two lines of the unit, a `tmpfiles.d` rule) and phase 21 (`Dockerfile`, `release.sh`). The order is: the helper of phase 19 takes a set, then this phase's packages are built (ADR 0046), then phase 20's unit lines go inside the new package set, then phase 21's image. The first upgrade to 0.3.0 is made **by hand** (the helper of 0.2.x cannot install the helper that carries the set), and because the unit gains lines (`RequiresMountsFor`), the service and its instances **restart with it**: the release notes say so, and the packaging test covers the unit lines and the restart.

- **Reproducibility.** The main package's inputs now include the `libkrb5`, `libldap` and `libpam` development packages; the optional packages
  include the Python, Perl and LLVM versions of the builder. The RPM builders are pinned by digest. The Ubuntu stage pins the base image but not the
  apt packages ("apt packages are not pinned" in the Dockerfile), so the Debian build is reproducible only with the same package versions, which
  `BUILD-OPTIONS` records. `check-reproducible.sh` is extended to build every package of a platform twice and compare each file; the bitcode files of
  JIT may carry build paths, **[Needs verification]**, and if they do the recipe adds the prefix-map flags so that the file does not change.
- **Upgrade from a release without these options** (0.1.x to the first release that has them). The main package changes in exactly one way a user
  can see: it now needs the three authentication libraries. Installing from a local file with `apt install ./x.deb` or `dnf install ./x.rpm`
  resolves them from the system's repositories; `dpkg -i` or `rpm -U` of the single file fails if they are not installed. The optional packages
  are **not** installed by an upgrade of the main package (their absence is the 0.1.x state). The guide's upgrade chapter and the release notes
  say so. Whether the libraries are already on a minimal server image is part of M3; if not, that is condition 5 of section 6.2.
- **What phase 19 must know** (nothing is changed in its files; this is for its design). Its helper installs **a package file** whose checksum is
  in the signed sums (ADR 0036). Several packages change that:
  1. The unit of installation is a **set**: the main package and every optional package that is installed on that server, all of the new version, in
     **one** `dpkg -i a b c` or `dnf install ./a ./b ./c` call. A single file cannot be installed alone, because the old optional packages require the
     old main version exactly, so the transaction would fail or remove them.
  2. The helper must refuse a set that would add or remove an optional package without the administrator asking for it, and must refuse a set
     whose files are not all in the signed sums.
  3. The asset names of a release now have a pattern per package (section 3.1); the fetcher chooses by platform and by the installed set, and the
     "newer release" view offers the optional packages that the server has.
  4. The preflight gains: the dependencies of the set can be resolved on each server (`apt-get install -s`, `dnf install --assumeno` of the set);
     this needs the system repositories or the libraries already installed, which may not hold on a server without outbound access (the upload case,
     U6).
  5. The restart is after the whole set (section 3.3); the run's per-server step is one step for the set.
  6. After the upgrade, `packageSetDiffers` must be clear before the run is called done; a server that did not receive its optional packages
     shows it.
  7. A container deployment is replaced by image, with the same rule as today; the image tag now includes the `-full` variant.
  8. **Ordering with phase 16** ([ADR 0046](../adr/0046-the-unit-of-a-package-installation-is-a-set-and-phase-19s-helper-must-take-one.md), Accepted on 2026-11-30): ADRs
     0035 to 0037 are Accepted and speak of "a package file". Phase 19 is built in parallel and may ship first. **Whichever ships second must
     already work with the set**: the helper's design takes a set from the start, so that a release with optional packages never meets a
     helper that installs one file; if the helper ships first and is not set-aware, no release carries optional packages until it is. The helper
     installs the set with the commands that phase 19 decides (section 3.3 says why the commands are not fixed here), never one file of a set alone. **Phase 16 increment 3 does not start until the helper on the phase 19 branch takes a set**; ADR 0046 lists what the helper must do for a set. Since both phases ship in release 0.3.0 (decision D6, [ADR 0057](../adr/0057-the-release-plan-after-0-2-0.md)), the rule is now inside one release: the release is not made unless the helper installs a set, and phase 19, built by another team, is told this in its design review.
- **The extension digest sets.** Do the options change the ABI of an extension? The facts: (a) `ENABLE_GSS` changes `libpq-be.h`, but upstream keeps
  `Port` the same size "to keep struct offsets the same (for extension ABI compatibility)"; (b) `USE_LLVM` guards only the JIT headers, which no
  extension includes; (c) the language and the authentication options change no other header-visible struct (**[Needs verification]** by the ABI guard).
  So the ABI of a compiled extension does not change, and a binary built without these options would load. The digests still need care: the
  `pg_config.h` macros differ, so an extension that includes `libpq-be.h` can produce other bytes. **[Recommendation]** (1) the digest set of an
  extension is keyed by platform **and** by the option set, identified by the hash of `BUILD-OPTIONS` (all six on is the one set that is ever
  released, so in practice the key does not grow); (2) the ABI guard of phase 15 (`kingres/packaging/extensions/abi-digest.sh`, with the pinned files `abi/pg<M>-release.abi` and `-assert.abi`, merged) does not list the struct `Port` today; increment 7 adds it, regenerates the pinned files from the **all-on** headers (the options define macros in `pg_config.h`), and the
  guard is then run against those headers, so that a core change or a build option that moves a field fails there;
  (3) bundled extensions are built with `with_llvm=no` (section 1.3) so that no bitcode exists for them and their digests do not depend on the JIT
  package.

### 7.3 Tests

One package test per option, in the scripts that already test packages, on every platform (deb, el9, el10, fc44, fc45) and both majors, in the
containers and the throw-away servers of `kingres/packaging/test/`. Each fails on the packages of the first release (it must not pass vacuously).

| Option | The test that the feature works |
|---|---|
| GSSAPI | A throw-away KDC and a keytab for the instance's principal in a container (MIT `krb5-kdc`); a rule `hostssl ... gss` written by the control plane; `kingres-psql` with a ticket logs in as the mapped role; a wrong realm, an expired ticket and a missing keytab are refused; the instance still starts with the rule when the keytab is wrong (it must not fail to start) |
| LDAP | A throw-away OpenLDAP (`slapd`) in a container with TLS; the simple-bind rule logs in a user, refuses a wrong password and an unknown user, and `ldaps` with a wrong certificate name fails; the search-and-bind rule with an anonymous search does the same, a user missing from the directory and a filter that matches two entries are refused. **Stored bind password (4.3, decision R-P16-1):** the password is in no task, audit record, REST answer, journal or log, also after a rotation and a failed request; a rule with another server list, port, bind DN or base DN and the old reference is refused (422) and the secret is never rendered into it; a rule with a stored password and plain `ldap://` or without `startTls` is refused; each refused character is refused; the rendered file parses back to one rule; a restart with the system database down renders the same file; the leader changes during a store and during a rotation; a stale server is promoted and the rotation did not change the directory early; `remove_node` leaves the reminder |
| PAM | A stack in `/etc/pam.d/kingres` with `pam_exec` or a test module that accepts one known password; login works, a wrong password is refused, the default file denies; one test says what `pam_unix` does under the unit's hardening, so the limit of section 1.2 is a measured statement |
| PL/Python | `CREATE EXTENSION plpython3u` as a superuser, a function that uses the standard library and SPI, a call through a distributed table's trigger path; the extension's transforms; refusal by a non-superuser; the package's removal leaves the server up; the main package alone has no interpreter dependency |
| PL/Perl | The same for `plperl` and `plperlu`, on an image with only the packages' dependencies (the Perl module dependency of section 1.2 is the thing under test) |
| JIT | `jit_above_cost = 0` and a query whose `EXPLAIN` shows `JIT: Functions`; the same server without the `jit` package runs the same query and shows no JIT and no error; a server with `llvmjit.so` and without `libLLVM` is made on purpose to show the error is the one that the package dependency prevents. **Forced-JIT run (a condition of Q5):** the `kingres_shard`, `kingres_columnar` and `kingres_ledger` regression and TAP suites run on both majors with `jit = on`, `jit_above_cost = 0`, `jit_inline_above_cost = 0` and `jit_optimize_above_cost = 0` and must pass as they do without JIT (columnar scans, custom scans, the router's hooks and the ledger's triggers are the code that plan costs and JIT meet); `jit` defaults on only if this passes |
| Old build, new rules | A rule with each new method written to a server of the first release's build (or an instance started with the options off): the instance starts, the file has the `reject` line, `authMethodUnavailable` is raised; `add_node` of such a server is refused with the names; a downgrade to the old package and a restart do the same |
| `gss` types | A client with a ticket under `gssencmode=prefer`, `require` and `disable` against `hostssl`, `hostgssenc` and plain `host` rules for `gss`; plain `host` is refused by the validator |
| LDAP TLS | `ldaps` and `ldaptls` with a certificate whose name does not match, on Debian and on an RPM target: login is refused; with `TLS_REQCERT never` in the effective `ldap.conf` the alert `ldapTlsUnverified` is raised |
| `plperl` USAGE | After the install a role with no explicit grant cannot create a `plperl` function; the audit has the revoke |
| Lock-out | A first rule `127.0.0.1/32 ... ldap` or `gss` for the administrator's role is refused as lock-out; a rule for the browser's network only does not change the answer for the console |
| Upgrade by set | Section 3.3 item 5, and the RPM `%posttrans` cases |
| Import and restore | An archive with a `plpython3u` function is refused before data moves on a cluster that lacks the package; `add_node` of such a server is refused |
| `kingres-dev` | A small extension is built with `make PG_CONFIG=... with_llvm=no` and `make install` in a container that has only a compiler and the package, then created and used |
| Package set | A cluster of three servers where one lacks `plpython`: the install is refused with KE004 before any SQL, `add_node` of a server without it is refused, `packageSetDiffers` is raised and clears when the package is installed |
| Control plane | Unit tests of the rule rendering and validation (every option, injection characters, the method absent on a server, TLS rules), the contract tests, the lock-out cases, the role without a verifier; a cluster test that a rule with each method reaches every server |


**The security rules of 4.3a as named tests** (increment 9b and the rules of 4.1; every row has a mutant: break the rule in the code, the test must fail, restore). "slapd" is the throw-away OpenLDAP of the table above.

| Test | What it proves | Mutant |
|---|---|---|
| `TestRotationKeepsTheOldPasswordUntilActivation`, `TestActivationRefusals`, `TestRotationResumes`, `TestActivationNamesAGeneration`, `TestCatchUpPromotion` (F1, N1, N3, P1, P2; one test of the former name is split into these) | after the write-only call the old password still logs in and no rendered file holds the new one; **a re-render, an instance restart and a follower restart between stage and activation still log in with the old password; a server that was down at stage time still logs in with the old password**; after activation the new one logs in; activation is refused while one server lacks the staged generation and names it; **a server added between stage and activation fetches both slots; a leader killed between stage and activation and between activation and the last reload is completed by the next call; two concurrent set calls make one generation (the second gets the busy answer); the membership changed at activation is refused**; a rotation under a new reference has no failed login | render at stage time; compare the file with the staged generation; fetch the highest generation only; **no subject exclusion; no membership re-check; take the generation number without the lock; ignore the body of the activation (stage 7, stage 8, activate 7 must be 409); no catch-up promotion; write the record before the promotion** |
| `TestTupleIsCheckedOnEveryServer` (F2) | a follower that receives a rule differing in each tuple member (each of servers, scheme, port, startTls, bindDn, baseDn, secret id) writes a `reject` line and never the password, even when the leader sent the rule; the canonical forms (upper-case host, another order of servers, an explicit default port) compare equal | skip the follower's comparison; compare the secret id only |
| `TestNoTupleChangeOnAReference` (F2, N2) | the same reference with another tuple (for example other `servers`) is 422 "use a new reference name", **with and without a password** | allow it with a password |
| `TestSealedFileBindsNameKindAndTuple` (F2, F3, P4) | a sealed file copied to another reference name, **a staged file renamed to the active name**, and a file with a changed tuple do not open | take the name, the slot kind or the tuple out of the associated data |
| `TestStoreRefusesAnOlderInstall` and `TestRecordComparisonMarksStale` (F3, P7) | the install path of the store refuses an older or a rival generation; a direct write that puts back an older valid file **does** open (the sealing cannot tell), and is caught only by the comparison with the record (stale alert and `reject`), not at all while the database is down | accept an older generation in the install; skip the comparison |
| `TestStoreFilesAndKey` (F3, N9) | **with the process umask set to 0000 before the write**, the key is `0600`, the files `0600`, the directory `0700`; two first writes at once make one key; a lost key with files present marks the secret unreadable and does not regenerate silently | make the key with the default permissions |
| `TestSecretDirectoryIsOutsideEveryCopy` (F3) | a base backup, a standby copy and the quiesce copy contain no file of the secret directory (true by construction; a regression test that catches no logic mutant) | none |
| `TestMissingStaleOrUnreadableSecretRendersReject` (F4, N1, N8) | a server with no active slot, an active generation behind the record, only a staged slot, another tuple, an unreadable key or a file that does not open writes `reject` for the rule, never `ldapbindpasswd=""`, lists the position in `rejectedRules` and raises the critical `ldapBindSecretStale`; a promoted stale server does the same; the rest of the file is written | write an empty password; compare with the staged generation |
| `TestBindDnAndReferenceTogether` (F4) | `bindDn` without a reference and a reference without `bindDn` are 422 | accept one alone |
| `TestDeleteLeavesATombstone` (F5, N7, N9) | both slots are gone on every server; a server that was down does not bring them back; delete is refused while a rule references the secret; **a secret made again continues above the tombstone generation, also on a server that was down during the delete and the recreate**; the reminder `ldapBindPasswordChangeDue` stays until `confirmLdapBindPasswordChanged` (also after `removeServer` and `leaveCluster`) | no tombstone; restart the generation at 1 |
| `TestNoFileHoldsTheOldPassword` (F5, N6) | after an activation and after a delete, a search of the whole data directory of every instance finds the old password nowhere; **a stale `.tmp` of mode `0644` that holds the old password is pre-created: the write removes it and writes a `0600` file, and the next start removes a stale `.tmp`** (a crash test alone cannot tell the safe write from a plain one: both leave a temp file) | write with a plain `WriteFile` over the stale file; skip the cleanup at start |
| `TestAcceptedCopiesStillHoldTheClearPassword` (R-P16-1) | the base backup, the standby copy and the quiesce copy contain the clear password (the accepted exposure, so that the guide stays true) and contain no `.tmp` | none (it asserts the documentation) |
| `TestFilterNeedsUsername` (F6) | a filter without `$username`, and one with more than eight, is refused; slapd: a filter that matches one entry for everybody is not accepted by the validator | drop the check |
| `TestExternalRoleNames` (F7, N4) | a role with a name outside `[A-Za-z0-9._@-]` is not made `externalAuth`; an `ldap` rule for `users: all` is refused while **any** role has such a name (flag or not); **a role created by SQL with such a name under an existing rule raises `ldapRoleNameUnsafe` (critical for a simple bind), and so does a rename; a `NOLOGIN` role with such a name does not stop a rule**; slapd, both modes: a role named `bob,ou=admins` cannot log in as another entry | check `externalAuth` roles only; skip the monitor |
| `TestLdapTlsFailsClosedAtRender` (F8, N5) | for each source of the setting (system `ldap.conf`, `.ldaprc` of the service user, `ldaprc` in the data directory, `LDAPTLS_REQCERT`, `LDAPCONF`, `LDAPRC`) with `never`, `allow` and `try`, **every `ldap` rule (a stored password, a simple bind and an anonymous search)** is written as `reject` and `ldapTlsUnverified` is raised; with `demand` it is written; a check that cannot complete renders `reject`; **the setting changes after the rule was rendered and the next re-check (60 seconds) re-renders `reject` and reloads, and restores the rule when it is verified again; with the system database down the file turns to `reject` and stays; a hold in force changes the copy of the rules, not the hold file; one failed read of `ldap.conf` does not reject and two in a row do; `applyStatus` lists the rejected position**; on Debian and on an RPM target; a wrong certificate name is refused | ignore one source; apply to stored-password rules only; check at render only; write without the lock; write the hold file during a hold; reject on one failed read |
| `TestNoEchoOfASecret` (F9) | each refused character and a very long password: the problem body, the audit record and every log line contain no part of the value; the type prints `[redacted]` with `%v`, `%q` and JSON | use `invalid("%q", value)` |
| `TestAuditAndPermissionsOfTheSecretCalls` (F10) | each call is `kingres_admin` only (`kingres_ops` and below get 403); each writes its audit action with id, generation and tuple digest and never a value; the status answer has metadata only; no response schema of the contract has a password member and the request member is `writeOnly` | audit the body |
| `TestSecretNeverInATaskRow` (F17, N11) | after a call forwarded from a follower, after a rotation and after a failed call, the task rows, step records, journal, logs **and the logs of the server-to-server fan-out calls** hold no password; the leader changes during a store and the repeated call ends with **every server on one generation and none holding a rival of the same generation** | put the body in the task input |
| `TestConsoleAndCliHandlingOfThePassword` (F18) | the console form (vitest with testing-library, as the other forms): the field is `autocomplete="new-password"`, is cleared after the submit, is not in the URL or in browser storage and is not echoed; `kingres-cli` refuses a password argument and a password file with a mode wider than `0600` | accept an argument; skip the mode check of the file |
| `TestGssRealmRule` (F11) | `includeRealm: false` without `krbRealm` or `map` is refused; with one it is accepted | drop the check |
| `TestFailedLdapRuleRejects` (F14) | an `ldap` rule with a wrong filter rejects and does not reach a later `scram-sha-256` rule for the same user; the console shows the first matching rule of a role | none (it asserts the upstream behaviour) |
| `TestLdapSchemeAndTlsPair` (F15) | the renderer refuses `ldaps` with `startTls`; the server accepts the line at reload and fails at login (the proof that the refusal is needed) | allow the pair |
| `TestKeytabCheck` (F12, N6) | one case for each check: a symlink, a wrong owner, a mode wider than `0640`, a wrong group, a group-writable `/etc/kingres`, an empty file; and a case that proves the check never opens the file to read its content (a fake that fails the test on a read) | one mutant for each check: accept a symlink; skip the owner; skip the mode; skip the group; skip the parent; open the file for reading |

The KDC and LDAP containers are test infrastructure and are never part of a package. They run in Docker and wait for the release gate (section 9).

**Where the tests are (written 2026-12-02, run owed).** The containers are made by `packaging/test/auth-fixtures.sh` (`ldap-up`, `kdc-up`, `down`). The cluster tests are in `control-plane/internal/clustertest`: `p16_factsalert_test.go` (the alert for an unreadable peer, needs no build option), `p16_ldapsecret_test.go` (rotation, restart, a server down, a leader change and the copies of the stored bind password; needs an installation built with LDAP, `KINGRES_TEST_LDAP_BUILD=1`), `p16_ldap_linux_test.go` (real logins through the directory, the rotation against it, the TLS check; needs the same build and `KINGRES_TEST_LDAP_ENV`) and `p16_gss_linux_test.go` (Kerberos logins; needs a build with GSSAPI, `KINGRES_TEST_GSS_BUILD=1`, `KINGRES_TEST_KDC_ENV` and the keytab at its fixed path, placed as root). Each skips with a message that says what is missing. The unit tests of the named table above are in `ops`, `secretstore`, `instance`, `httpapi` and `cli`.

### 7.4 What does not change

Distributed tables, the ledger, the complete scan (ADR 0022), the contract of the existing rules and every extension's SQL. The product built with the
options off is not a supported configuration after this phase; a developer who wants it passes the options to `build.sh` by hand.

## 8. Security review points

These are the points the review of the implementation (an independent reader, as the project requires for security-relevant work) must cover:

1. **New authentication code paths in the server** (`gss`, `ldap`, `pam`): they are upstream code; the new things are the rules `kingresd` writes
   (injection into `pg_hba.conf` through a name, a base DN, a filter, a realm: every value is validated and quoted, with tests for the characters
   that `hbaName` already refuses and for the LDAP filter and DN syntax), the lock-out logic, and what a failed method does (a rule that does not
   match is skipped for the next rule; a rule that matches and whose method then fails **rejects** the connection and there is no fall-through to a weaker
   rule (review finding F14, 4.3a A.6): the real risks are an earlier, broader rule that shadows a later one and an `externalAuth` role that an earlier
   `scram-sha-256` rule matches, so the console shows for each role the first rule that matches it).
2. **Secrets:** the keytab (never read, stored or returned by `kingresd`); the PAM stack (root-owned). No secret in logs: `log_statement` and the parameter logging are
   already forced off by the managed list. The LDAP bind password (decision R-P16-1) is reviewed against all of 4.3 and of 4.3a (the early review is answered there) (the exposure, the tuple, the TLS rule, the single mechanism, the characters, the request path).
3. **Cleartext password methods:** `ldap` and `pam` receive the password in clear; the types and TLS requirements of section 4.1, and a test that no
   rule with them can be written for `host` or `hostnossl`.
4. **The privilege of the service user:** PAM and Kerberos run as `kingres`; `NoNewPrivileges` stays; the keytab group read is the only widening
   (a keytab group-readable by `kingres` is readable by anything running as `kingres`, including an untrusted-language function; this is a stated
   consequence of D4 and of the keytab placement).
5. **Untrusted languages (D4):** the interpreter runs inside the backend with the database user's rights, which are those of `kingresd`; the install runs as the service role
   (4.4 item 2) so a `kingres_admin` can cause code to run as that user; which roles reach the install path; the required `acknowledgeUntrustedLanguage` and `reason` of the request; what is audited (4.4); what `COPY ... PROGRAM`
   and `analytics.allowNonSuperuserOwners` already allow.
6. **JIT:** LLVM compiles code at run time; the provider is a separate module, `jit_provider` stays refused, `jit_dump_bitcode` and
   `jit_debugging_support` are refused as developer settings, and JIT-compiled code is the same trust level as the server.
7. **The packages:** the optional packages' maintainer scripts do nothing that needs root beyond placing files; their files are root-owned;
   digests are in the registry; `kingres-dev` carries `Makefile.global` with build paths and nothing secret (checked by grep for the build user and
   host in the package).
8. **Supply chain:** the system libraries come from the distribution (security updates by the distribution, which is the reason to link them
   dynamically); a new dependency from a repository outside the distribution is a condition of section 6.2.
9. **SELinux on the RPM targets:** the existing tests (`test-rpm-selinux.sh`, policy analysis) are extended with the network and file accesses of
   Kerberos, LDAP and PAM from the service's domain. That domain is settled: `kingresd`, `pg_ctl` and `postgres` run in `unconfined_service_t`, there is
   no policy module, and SELinux enforcing has never been run (`rpm/README.md`, "SELinux"; `guide/limitations.md`). So the new accesses are not
   tested under enforcing either, and the guide says so.
10. **The LDAP password and the other copies of `pg_hba.conf`:** with simple bind and an anonymous search there is no secret in the file; with a stored bind password (4.3, decision R-P16-1)
    the password stands in clear in the file, and the checklist is the file, the quiesce copy, the standby copies, base backups and `pg_hba_file_rules`, and the review covers each and checks that the exposure is told in the guide and the console.
    **The review of 4.3 and 4.4 happens before the code that stores a bind password or runs an untrusted-language install is merged** (an early review of the design and of the first
    version of that code, the same independent reader), and again with the rest in increment 11; it is not left to the last increment.
11. **Package-removal order and the single-file upgrade** (3.3): the guide and the tests.
12. **LDAP-level injection (F6, F7):** the file-level injection is closed by the validation of 4.1 and by `hbaValue`; what remains is at the directory: a filter without `$username`, and a role name that changes the DN of a simple bind. Rules A.6; tests `TestFilterNeedsUsername` and `TestExternalRoleNames`.
13. **The SQL read paths of the secrets:** a superuser, a member of `pg_read_server_files` and any SQL file function (`pg_read_file`, `COPY ... FROM`, `file_fdw`) read `pg_hba.conf`, its copies and the keytab, and `pg_hba_file_rules` shows `ldapbindpasswd`. This is the accepted exposure of R-P16-1 for the password and a stated consequence for the keytab (A.10); the guide says so.
14. **Rotation order and the lifecycle of a secret (F1, F5):** two-phase rotation, the delete and tombstone, the cleanup of `.tmp` and of the quiesce and standby copies (A.3, A.5).
15. **Where the tuple is checked (F2):** on every server, from the authenticated file (A.2), not at the leader only.
16. **The store itself (F3):** the key, its place and mode, its exclusion from every copy, the lost-key behaviour (A.1).
17. **The keytab rekey and brute force through the port (F12, F13):** A.10.
18. **The calls and the audit (F10), the echo (F9) and the path of the body (F17, F18):** A.7 and A.8.

## 9. Increments

Sizes are relative, as in phase 15: S a few days of one writer, M about a week, L about two weeks or more with a review round. "Docker" marks an
increment that needs a Docker build or test run and therefore **waits until the 0.2.0 release gate is over**. The others can be written and unit
tested before.

| # | Increment | Size | Depends on | Docker |
|---|---|---|---|---|
| 1 | **The measurement.** `measure-options.sh`, the builder packages for the six options in `builder-packages.sh` and the Debian build stage, the build with all options on in each container, M1 to M7, the record, the verdict on section 6.2 (the owner is asked if "unusual") | M | none | yes |
| 2 | **The recipe and the split.** The options in `build.sh`, `packages.manifest`, per-package dependency lists, the checks of 1.1, `BUILD-OPTIONS`, `share/packages/*.json`, `kingres-dev` staged instead of deleted | M | 1 (the verdict) | yes |
| 3 | **Packages.** `build-deb.sh` for five packages, `kingres.spec` subpackages and the marker-file `%posttrans` restart, `make-rpm.sh`, lintian and rpmlint filters, the exact-version dependencies and the `Breaks`, the explicit Perl dependency, the PAM conffile, `test-deb.sh` and `test-rpm.sh` extended (the upgrade by set, the single file, the restart cases of 3.3), the package-set test. **No release carries an optional package before the helper of phase 19 takes a set (ADR 0046)** | L | 2 | yes |
| 4 | **Control plane: authentication.** The methods and options in rules, the contract, validation and the capability set in `RenderHBA` (a rule whose method the build lacks becomes `reject`, rendered at every write and at instance start), `hostgssenc` for `gss`, simple-bind LDAP and the options of search and bind (the stored bind password is increment 9b), `externalAuth` roles, the keytab check and the managed `krb_server_keyfile`, the two-address `wouldLockOut`, the LDAP TLS check, the alerts, the console forms, `kingres-cli`, unit and contract tests | L | none for the code (it needs the file `share/BUILD-OPTIONS` that increment 2 writes, and a fake of it for the unit tests); its cluster tests need 3 | partly (the cluster tests with KDC and LDAP) |
| 5 | **Feature tests per option.** KDC, OpenLDAP and PAM test infrastructure, the six tests of section 7.3, on all platforms and both majors, **and the forced-JIT run of the `kingres_shard`, `kingres_columnar` and `kingres_ledger` suites on both majors** (the condition for `jit` defaulting on, Q5) | M | 3 and 4 | yes |
| 6 | **Registry, languages and package state.** The `package` field, the entries of 4.4, the generator, the package state in the server record, `packageSetDiffers`, the audit actions, the `revokePublicUsage` step for `plperl`, the console, KE004 paths, the package-set preflights of 3.6 (`add_node`, standby registration, import and restore), tests | M | 2; phase 15's registry (merged) | no (unit) and a cluster test |
| 7 | **`kingres-dev` and the ABI guard.** The package, its test, `Port` in the ABI digest, `with_llvm=no` in the extension recipes, `building-extensions.md` | M | 3 | yes |
| 8 | **Extension packages for the RPM targets** (part B.1): the hook of `make-rpm.sh`, per-platform digest sets, the install test per target | M | 3 and the extension packaging line of phase 15 | yes |
| 9 | **The images.** `Dockerfile` for the two tags per major, `build-image.sh`, `test-image.sh`, `release.sh` and `test-release.sh` for the new files and gates, the release notes template, the Docker Hub steps | M | 3 | yes |
| 9b | **LDAP search and bind with a stored bind password** (decisions LDAP9B and R-P16-1: ships in 0.3.0, the password stays in the access file as PostgreSQL requires, with the exposure told in the guide and the console): **this increment builds the shared credential store** for phases 16, 22 and 24 (4.3 item 2), the tuple binding, the TLS rule, `bindPasswordRef`, the write-only call, delivery and rotation by generation, the alert `ldapBindSecretStale`, the exposure text in the console and the guide, the tests of 7.3 | L (a new store, a rotation state machine, four operations, the tests of 4.3a) | 4, and the **early security review of 4.3 before its code merges** | partly |
| 10 | **JIT in the console and the config policy** (`jit_*` notes, developer-option refusals) | S | 6 | no |
| 11 | **Documentation and the review.** The operator guide chapters (authentication, languages, JIT, package sets), `guide/limitations.md`, `packaging/README.md` ("What is not included"), the wiki, the independent security review of section 8 and its fixes | M | all | no |

**Release.** All increments ship in release 0.3.0 (decision D6, [ADR 0057](../adr/0057-the-release-plan-after-0-2-0.md)), 9b included (decision R-P16-1); 3 starts only when the helper of phase 19 takes a set (ADR 0046), so the end of 3, and of 5, 7, 8 and 9 that wait for it, depends on phase 19 too. Increment 6 (registry, languages and package state) has the early security review of 4.4 item 2 before the untrusted-language install is merged, and 9b has the early review of 4.3 before its code merges.

Order: 1 first (it decides D3's condition and costs nothing in the product); 4, 6 and 10 can be written in parallel with 2 and 3, because they do not
need a package to exist (their unit and contract tests use fakes); 3 before 5, 7, 8 and 9; 11 last. The line of work on `contrib/kingres_shard` is
not touched by any increment (no SQL object is added), so the "one line at a time" rule of that extension does not apply.

## 10. Alternatives considered and left

- **One package with everything on.** The main package would depend on Python, Perl and LLVM, with a large closure on every server that never uses
  them; D2 decided against it.
- **One build per package.** Section 1.1.
- **Uploading the keytab through the console.** A Kerberos key would pass through the REST API, the task engine and the system database; the file is per
  server and rarely changes, so placing it as root costs little, and `kingresd` stays out of the path.
- **Console sign-in with `gss`.** Needs SPNEGO in the HTTP layer of `kingresd`, which is a separate feature with its own review (Q6).
- **Making `pam_unix` work** by loosening the unit (capabilities, a setuid helper): rejected, the hardening of the unit is the product's
  stance (ADR 0036 builds on it).
- **LDAP simple bind first, search and bind in a later release (the recommendation).** A smaller phase with no stored secret; the owner chose both in the first
  release (LDAP9B) because many directories (Active Directory) need search and bind. The cost is in the Owner decisions section.
- **A separate `kingres-auth` package** for the three authentication options: they change `postgres` and `libpq`, which are the main package's
  files, so a separate package would have to replace them; D2 already put authentication in the main package.

## 11. Open questions for the owner

Q1, Q2, Q3, Q6, Q7, LDAP9B, R-P16-1 and R-P16-2 were decided on 2026-11-30 and are in the table "Owner decisions of 2026-11-30". Three questions remain, each with a
recommended default; the work proceeds with the default unless the owner says otherwise.

| Id | Question | Recommended default |
|---|---|---|
| Q4 | RPM name of the development package: `kingres-pg18-devel` (the RPM convention) or `kingres-dev` as named in D2 | `-devel` with `Provides: kingres-dev`; Debian `kingres-dev` |
| Q5 | The default of `jit` when the package is installed: PostgreSQL's `on`, or `off` until phase 17's measurements | `on` (installing the package is the explicit act; a server without it is unchanged) **only if the forced-JIT run of the extension suites (increment 5) passes on both majors**; otherwise `off` until phase 17 |
| Q8 | Are the transform modules (`hstore_plpython3u` and the others) in the first set of registry entries | Language entries first, transforms in a later step |

## 12. **[Needs verification]** items of this document, and how each is settled

| Item | Settled by |
|---|---|
| Names of the build and run-time packages on Ubuntu 24.04 and on each RPM target (1.2) | The builder and `dpkg-shlibdeps`/`rpm -qp --requires` of the first all-on build (increment 1) |
| Which files link which library (1.2) | `readelf -d` in the same build; a check in `build.sh` keeps it true |
| The extension names of the transform modules (1.2, 4.4) | `ls` of the staged tree |
| Perl modules that PL/Perl loads and the packages that carry them (1.2) | The PL/Perl test on a minimal image (7.3) |
| Which PAM modules work under the unit's hardening (1.2) | The PAM tests (7.3) |
| The exact option names of `pg_hba.conf` for each method on both majors (4.1) | The rule-rendering tests of increment 4 against both servers |
| `Makefile.global` content, builder paths (1.3) | Increment 7's package test |
| Bitcode reproducibility (7.2) | `check-reproducible.sh` over the `jit` package |
| That the console cannot create a superuser, and what `COPY ... PROGRAM` allows today (4.4) | A test on a role the console makes (increment 6) |
| Whether `include_if_exists` behaves as read on PostgreSQL 19 and how a quoted password is tokenised there (4.3) | The rule-rendering and password tests on both majors |
| Whether the credential store shared with phases 22 and 24 is built by this phase in increment 9b and has what they need (4.3 item 2) | The integration plan of releases 0.3 and 0.4 and the review of 9b |
| Whether apt resolves the `Breaks` by removing the old optional package before the main `preinst` (3.3) | The upgrade tests of increment 3, with `apt` and with `dpkg -i` in both orders |
| What libpq 18 and 19 do after a rejected GSS-encrypted attempt (4.1 item 3) | The `gss` type tests |
| Whether the export archive lists extensions (3.6) | `internal/importdb` reading, increment 6 |
| Whether `ca-certificates` must be a `Depends` (1.2) | The `ldaps` test on a minimal image |
| SELinux behaviour for the new network and file accesses (8) | `test-rpm-selinux.sh` extended |
| All sizes and dependency counts | Section 6 |
| The files and the default of `TLS_REQCERT` that the LDAP library reads, per platform (4.3a A.9, F8) | The `ldaps` tests of 7.3 on Debian and on each RPM target, with each source of the setting |
| Whether `auth_delay` is in the build (4.3a A.10, F13) | `ls` of the staged tree |
| The tuple check, the two-phase rotation and the store (4.3a) on PostgreSQL 19 | The named tests of 7.3 on both majors; `hba.c` and `auth.c` of 19 are read when the 9b code is written |
| That `pg_basebackup`, the standby creation and `pg_rewind` carry no file of the secret directory (4.3a A.1) | `TestStoreFilesAndKey` |

## 13. The early security review of 4.3: finding by finding

The review (0 critical, 3 high, 10 medium, 6 low) is of this document and of increment 4 as far as it was written. Every high and medium finding is resolved **in the design**; the code of 9b is not written. A second short review of this amendment comes before 9b starts.

| Id | Severity | Finding | Resolution | Where |
|---|---|---|---|---|
| F1 | high | Rotation renders the new password before the directory has it | Two-phase: stage (store only), the directory is changed, activate; the two-account route is the default; two slots, the active pointer, promotion by an authenticated step (second review N1) | 4.3 req. 5, A.1, A.2, A.3; test `TestRotationIsTwoPhase` |
| F2 | high | The tuple is checked at the leader only | The tuple is authenticated data of the sealed file and is checked by every server at render; mismatch renders `reject`; no call changes a tuple without a new password | A.2; tests `TestTupleIsCheckedOnEveryServer`, `TestNoCallChangesATupleWithoutAPassword` |
| F3 | high | The anchor store has no per-server key and seals only with a passphrase | A new store modelled on it: key path, mode, owner, exclusion from backups, standby copies and the system database; name and tuple in the associated data; lost-key behaviour; what the sealing protects | A.1; tests `TestSealedFileBindsNameGenerationAndTuple`, `TestStoreFilesAndKey` |
| F4 | medium | A missing, stale, wrong-tuple or unreadable secret could render an empty bind or fail the whole write | `reject` for that rule, never an empty password; `bindDn` and the reference together | A.2; tests `TestMissingStaleOrUnreadableSecretRendersReject`, `TestBindDnAndReferenceTogether` |
| F5 | medium | No delete; copies of the old password in `.tmp`, the quiesce copy and old generations | Delete with a tombstone, `O_EXCL` fsynced writes, cleanup of `.tmp`, a reminder alert that stays, which copies are rewritten | A.5; tests `TestDeleteLeavesATombstone`, `TestNoFileHoldsTheOldPassword` |
| F6 | medium | A filter without `$username` makes everybody one entry | Refused (at least one, at most eight) | A.6; `TestFilterNeedsUsername` |
| F7 | medium | Role names change the DN of a simple bind | Allow list for the names of **every** role an `ldap` rule can match, at the rule change and by a monitor alert for roles made or renamed later (second review N4) | A.6; `TestExternalRoleNames` |
| F8 | medium | The LDAP TLS check is incomplete and alert-only | Fail closed at render for **every** `ldap` rule and re-checked at the reconcile interval (second review N5); `LDAPCONF`, `LDAPRC`, `ldaprc` in the data directory included; library differences are [Needs verification] | A.9; `TestLdapTlsFailsClosedAtRender` |
| F9 | medium | The validators echo 30 characters of the value | Fixed texts, `anchor.Secret` type, `credRedactor` | A.8; `TestNoEchoOfASecret` |
| F10 | medium | No operations, permissions or audit fields for the new calls | Six operations (the confirmation of the directory change and the list added by the second review N7), `kingres_admin` only, audit fields without the value, metadata-only status, contract test | A.7; `TestAuditAndPermissionsOfTheSecretCalls` |
| F11 | medium | `includeRealm=false` without a realm | Refused | A.6; `TestGssRealmRule` |
| F12 | medium | Keytab leak and rekey are not described | Dedicated keytab, stronger file check, the consequences and the rekey step in the guide | A.10; `TestKeytabCheck` |
| F13 | medium | Brute force through the PostgreSQL port against the directory | Guide and console text, restrict the address, `auth_delay` [Needs verification] | A.10 |
| F14 | low | Section 8 item 1 says a failed rule falls through | Corrected: there is no fall-through after a failed method | A.6, section 8 item 1; `TestFailedLdapRuleRejects` |
| F15 | low | The reason for refusing `ldaps` with `startTls` is wrong | The reason is stated as "fails at login"; a test shows it | A.6; `TestLdapSchemeAndTlsPair` |
| F16 | low | `include_if_exists` as option (b) | One rendering function, so (b) stays possible | A.11 |
| F17 | low | The forwarding layer and the task input are not on the path of the body | Added; the secret is never in a task input | A.8; `TestSecretNeverInATaskRow` |
| F18 | low | Console and CLI handling of the password | Specified and tested | A.8; `TestConsoleAndCliHandlingOfThePassword` |
| F19 | low | IPv6 literals and `host:port` cannot be given in `servers` | Left as a stated usability limit (safe) | A.6 |

### The second review (N1 to N11)

The second review of this amendment found 1 high, 5 medium and 5 low findings in what the amendment added; 15 of F1 to F19 were resolved and 4 (F1, F7, F8, F10) partly, which the rows above now record. All are answered in the design:

| Id | Severity | Finding | Resolution | Where |
|---|---|---|---|---|
| N1 | high | One file per secret; "older than the staged one" brings the outage back; no active pointer | Two slots per secret, render from the active slot only, staleness against the active generation, promotion by an authenticated step, the active pointer is the server's own authenticated slot | A.1, A.2, A.3; `TestRotationIsTwoPhase`, `TestMissingStaleOrUnreadableSecretRendersReject` |
| N2 | medium | A tuple change on an existing reference while staged is undefined | Refused: a new reference name is required, with or without a password | A.2; `TestNoTupleChangeOnAReference` |
| N3 | medium | A server added, a leader change and concurrent calls between stage and activate | Both slots are fetched by a new server; the member list is fixed and re-read at activation; the stage state is re-derived from the servers; subject exclusion `ldap-secret:<id>` and a lock for the generation number | A.3; `TestRotationIsTwoPhase` |
| N4 | medium | The name check covers `externalAuth` roles only, only at request time | Every role an `ldap` rule can match; a monitor alert `ldapRoleNameUnsafe` for later roles | A.6; `TestExternalRoleNames` |
| N5 | medium | Fail-closed TLS only for stored-password rules and only at render | Every `ldap` rule, re-checked at the reconcile interval | A.9; `TestLdapTlsFailsClosedAtRender` |
| N6 | medium | Tests that do not catch their mutant or lack cases | Rows corrected: umask set before the write, a pre-created `0644` `.tmp`, one mutant per keytab check, the N1 to N5 cases, the console harness named | 7.3 |
| N7 | low | The confirmation operation, the list operation and the alert kind are missing | `confirmLdapBindPasswordChanged`, `listLdapBindSecrets`, the kinds `ldapBindPasswordChangeDue` and `ldapRoleNameUnsafe`, the audit actions, the acknowledgement field on the rule | A.5, A.7 |
| N8 | low | Contradictions left in 4.3 | Requirements 1, 2 and 4 corrected in place; a stale promoted server renders `reject` with a critical alert | 4.3, A.3 |
| N9 | low | The mechanics of the store | `O_EXCL` key creation and races, one lock for writes and temp cleanup, tombstones kept and recreation above them, the rollback caveat | A.1, A.5 |
| N10 | low | The tuple excludes filter, attribute, prefix and suffix | Kept (safe for the password); `bindDn` and `baseDn` are rendered from the sealed tuple; the DNS note | A.2 |
| N11 | low | "Idempotent by generation" is not exact | Rewritten as convergence on the highest generation with no rival of the same one; the test asserts that | A.3, A.8; `TestSecretNeverInATaskRow` |

### The third check (P1 to P7)

| Id | Severity | Finding | Resolution | Where |
|---|---|---|---|---|
| P1 | medium | Activation names no generation | The body carries `generation`, required; 409 when any server's staged generation differs | A.3, A.7; `TestActivationNamesAGeneration` |
| P2 | medium | A server that missed the promotion, order inside activation, a dead server | Catch-up promotion by the reconcile loop; the order promote, record, render; idempotent steps; `removeServer` first for a dead server | A.3 (e) to (g); `TestCatchUpPromotion`, `TestRotationResumes` |
| P3 | medium | The TLS re-check has no source, lock, hold, hysteresis or interval | Every 60 seconds; the turn to reject is a textual change that needs no database; same function and lock as WriteHBA; the hold respected; two consecutive read failures | A.9; `TestLdapTlsFailsClosedAtRender` |
| P4 | low | The record comparison needs the database; the slot kind is not authenticated | Render from the local slot, compare when the record is reachable; slot kind in the associated data; promotion is a re-seal | A.1, A.2; `TestSealedFileBindsNameKindAndTuple` |
| P5 | low | Reminder subject, confirmation after delete, the CLI | Subject `secret:<id>|server:<id>`; the route needs no existing secret; the CLI gets the six operations | A.5, A.7 |
| P6 | low | Role-name false positives and strength | LOGIN roles only; critical for a simple bind; the job runs every 60 seconds over the cluster's roles | A.6; `TestExternalRoleNames` |
| P7 | low | Test defects | The false claim corrected, the rotation test split, one mutant for each N3 behaviour, the NOLOGIN and P3 cases | 7.3 |

**New open items of this amendment.** (1) The workbench refuses statements that name `pg_hba_file_rules` and the server-file functions (decided 2026-12-01 by the coordinator under the owner's standing rule; built, A.11). (2) `auth_delay` in the build, and the TLS defaults and files per library: [Needs verification] in section 12. (3) 9b is larger than "M (L with the store)": it builds a new store, a rotation state machine, three more operations and the tests above; the size is **L** and the dates of 0.3.0 are affected only through this increment. (4) The contract of 9b adds the six operations of A.7 and the alert kinds `ldapBindPasswordChangeDue` and `ldapRoleNameUnsafe` (`ldapBindSecretStale` is already in the 0.40.0 placeholder). (5) The monitor check of N4 and the reconcile-interval TLS check of N5 are new periodic jobs of the leader and of each server; their interval is the reconcile loop of the store.
