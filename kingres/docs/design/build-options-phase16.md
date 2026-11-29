<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Build options of the released packages: design of phase 16

Status: proposed for implementation, 2026-11-29. **Designed, not built.** Nothing in this document is shipped; the packages of the first release
are built as before.

The owner decided D1, D2 and D3 on 2026-11-29 ([ADR 0041](../adr/0041-the-released-packages-switch-on-gssapi-ldap-pam-pl-python-pl-perl-and-jit.md),
[ADR 0042](../adr/0042-authentication-in-the-main-package-languages-and-jit-as-optional-packages-and-kingres-dev-separate.md),
[ADR 0043](../adr/0043-the-authentication-libraries-become-hard-dependencies-after-their-size-and-dependencies-are-measured.md)). D4, D5 and D6
keep the recommendations of [architecture.md](../architecture.md), "Phase 16"; nothing in the code showed a reason to ask again (section 4.4).
What this design adds and that the owner has not decided is **Proposed**: [ADR 0044](../adr/0044-untrusted-languages-are-registry-entries-that-need-their-package-and-are-audited.md)
and [ADR 0045](../adr/0045-every-server-of-a-cluster-has-the-same-package-set-and-a-difference-is-an-alert.md), and the numbers in sections 6 and 9.

The three kinds of statement of architecture.md are kept apart: sourced facts cite a file, **[Recommendation]** items are proposals,
**[Needs verification]** items are figures or behaviours that nothing in the repository settles and that a build will measure (the plan is
section 6).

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
| D4 | Untrusted languages in a cluster managed from the console: allowed only when the package is installed, and shown in the audit | Recommendation kept; design in section 4.4 | ADR 0044 (Proposed) |
| D5 | SELinux, libcurl, libxslt: not in this phase | Recommendation kept | none |
| D6 | Ships after phase 15 | Recommendation kept (phase 15's registry is already merged) | none |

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
`-Dpltcl`, `-Dnls`, `-Dselinux`, `-Dlibcurl`, `-Dlibxslt`, `-Dbonjour`, `-Ddtrace` and `-Dbsd_auth` stay `disabled`.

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
anyway, so that a credential cache that appears on a server cannot change how nodes talk to each other. The service name of the principal stays the
upstream default `postgres` (`krb_srvnam`); changing it would break every driver that uses the default.

**LDAP.** The server gains `ldap`; `libpq` gains the LDAP lookup of the service file (`ldap://` in `pg_service.conf`), which nothing in KingresDB uses.
TLS to the directory (`ldaptls` or `ldaps`) uses the operating system's `ldap.conf` for the trust anchors, not the cluster's CA; this is stated in the
guide. `ca-certificates`, a `Recommends` of the Debian package today, becomes a `Depends` if the measurement shows that an `ldaps` test fails without it
**[Needs verification]**.

**PAM.** The server gains `pam`. With `NoNewPrivileges=yes`, an empty capability set and no `AF_NETLINK` in `RestrictAddressFamilies` (the unit,
verified), `pam_unix` against `/etc/shadow` cannot work for users other than the service user (the setuid helper `unix_chkpwd` cannot elevate), and
modules that need netlink fail. PAM is useful for modules that talk to a daemon or the network (SSSD, a RADIUS module, a one-time-password module)
**[Needs verification: which of them work under the hardening of the unit, measured with SSSD and a RADIUS stub]**. The guide says so, and the package
does not loosen the unit. The package ships `/etc/pam.d/kingres` as a conffile that denies everything (`auth required pam_deny.so`), because
`kingresd` runs as `kingres` with `ProtectSystem=strict` and cannot write `/etc/pam.d`; an administrator edits it as root on each server. The
service name in the rule is therefore fixed to `kingres` (the `pamservice` option is not offered).

**PL/Python.** One language, `plpython3u`, which is untrusted: only a superuser creates functions in it. The package also holds the transform modules
that the build makes for it (`hstore_plpython3u`, `jsonb_plpython3u`, `ltree_plpython3u`; the directories `contrib/hstore_plpython`,
`contrib/jsonb_plpython`, `contrib/ltree_plpython` exist in the tree; the extension names are **[Needs verification]**). The Python of the target is
used; its version differs between the targets, so the package test (section 7) runs on each. The server is not changed.

**PL/Perl.** `plperl` (trusted) and `plperlu` (untrusted), and the transforms (`bool_plperl`, `hstore_plperl`, `jsonb_plperl`, with `u` variants;
directories exist in the tree). `libperl` is found by `dpkg-shlibdeps` and by RPM, but PL/Perl also loads Perl **modules** at run time (`strict`,
`warnings`, `utf8`, and for the trusted language `Safe` and `Opcode`), which no shared-library dependency names. **[Recommendation]** the package
carries an explicit dependency on the Perl interpreter package (Debian `perl`, RPM `perl-interpreter` and the module packages the build finds missing),
and the package test creates a trusted and an untrusted function in a minimal image so that a missing module fails the test and not the customer.

**JIT.** The `llvmjit` provider and the bitcode of the server and of every extension that meson builds, in `lib/postgresql/bitcode/`. If `llvmjit.so`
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
spec header already reserves for extension packages (`kingres.spec`, HOOKS). **[Recommendation]** the RPM subpackages are made by the **same spec** as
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

### 3.3 Restart on upgrade, and one transaction

The main package restarts the service in its `postinst` (Debian) and `%post` (RPM, `try-restart`). With dpkg, all packages of one invocation are
unpacked before any is configured, so the restart sees new optional files. With rpm the `%post` of the main package runs before the optional packages
of the same transaction are installed, which would restart the server with new binaries and old modules for a short time. **[Recommendation]**
the restart moves to `%posttrans` in the spec (it runs once, after the whole transaction). This changes today's RPM behaviour in one detail (the
restart is last) and is covered by `test-rpm.sh`.

### 3.4 Cluster rule: the same set on every server

The extensions that need a package are `everywhere` extensions (a function in a language must exist on every node of the placement, and on every
standby, which can be promoted). So **the set of optional packages must be the same on every server of a cluster** for PL/Python and PL/Perl; for
JIT a difference is harmless to results and is only reported (ADR 0045). Where it is enforced:

1. **At install:** the registry entry has the field `package` (section 4.4); `extension.package-check` (it exists) refuses before any SQL when a
   server of the placement lacks the package files (KE004, "the package of server S does not contain X") or has other digests (KE003).
2. **At `add_node` and at registering a standby:** the existing KE004 path (the commit `kingres_shard: README and test texts say KE004 for extension
   files missing on a new node or a standby`) refuses a new server that cannot create an extension the cluster has.
3. **While running:** `kingresd` reports the package set of every server (section 4.5) and raises the alert `packageSetDiffers`.
4. **In SQL:** `check_cluster()` is in `kingres_shard`, which is changed by one line of work at a time; this design adds **no SQL finding**.
   The kinds `extension_missing`, `extension_files_differ` and `extension_library_not_loaded` of phase 15 already cover a language that is created
   and whose library is missing.

### 3.5 The image

The image takes its libraries from `shlibs.depends` of the build (`Dockerfile`, runtime stage). With the split, **[Recommendation]** two tags per major:

| Tag | Content |
|---|---|
| `kingres:<v>-pg<M>` | The main package's files and its libraries. Authentication is in; no language, no JIT. This is the image of the first release plus the three authentication methods |
| `kingres:<v>-pg<M>-full` | The same plus the three optional packages' files and libraries (Python, Perl, LLVM). `kingres-dev` is not in it |

The rule "there is no tag without the major" is kept (the suffix follows the major). The `full` image is built `FROM` the plain image, so the common
layers are shared and the main package's files are the same bytes in both. D4 holds for images: the plain image has no untrusted language. The image
for building extensions that phase 15 mentions (`-build`) is that phase's decision; it needs `kingres-dev` and a compiler and is not added here.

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
   | `gss` | `includeRealm` (default true, as PostgreSQL's), `krbRealm`, `map` (a `pg_ident.conf` map name, as for `cert`) |
   | `ldap` | `scheme` (`ldap` or `ldaps`), `servers` (list), `port`, `startTls` (`ldaptls`), then **either** `prefix` and `suffix` (simple bind) **or** `baseDn`, `searchAttribute` or `searchFilter`, `bindDn`, `bindPassword` (write-only) |
   | `pam` | none (the service is `kingres`, section 1.2) |

2. **A rule may name a method only if every server of the cluster has it.** `kingresd` knows each server's build (`share/BUILD-OPTIONS`, section
   4.5). A request that uses a method that a server lacks is refused with a validation problem that names the server (a mixed cluster during a rolling
   upgrade of the packages). The per-server `applyStatus` that exists reports the rest. This is not optional: a `pg_hba.conf` with a method the
   server was built without stops the server from starting (section 1.2, GSSAPI).
3. **Types.** `gss` and `ldap` need `hostssl`: the user's secret (an LDAP password is sent to the server in clear and from there to the directory) must
   not cross the network unprotected. `ldap` with `ldaps` or `startTls` is **required**; plain `ldap` is refused. `pam` follows the same rule as `ldap`
   (the password reaches the PAM stack in clear). `tlsRequired` already refuses `host` and `hostnossl`.
4. **The fixed rules are not affected.** The rules of the service role, `local ... peer map=kingres_proxy` and the node certificate rules come first
   and match first, so replication, node-to-node traffic and `kingresd`'s own connections never reach a new method.
5. **`wouldLockOut`** (`ops/network.go`) judges only whether the first matching rule rejects. It must learn that a first match with `gss` does not
   admit the password login the console uses, and a first match with `ldap` or `pam` admits it only if the account is in the directory. **[Recommendation]**
   a first match with `gss` counts as lock-out for the administrator's own password login; with `ldap` or `pam` it counts as not locked out only if the
   administrator's role is listed as `externalAuth` (below). The existing treatment of `cert` is a similar approximation and is not changed here.
6. **The console's own sign-in** opens a connection with the password (`auth/postgres.go`), over the local DSN. `gss` cannot be used for the console
   (no SPNEGO in the HTTP layer), and `ldap`/`pam` work for it only if a rule for the loopback address and the role says so. **[Recommendation]** the
   console sign-in of external-authentication roles is **not** part of this phase: it stays password-based with the SCRAM verifier, and a role with
   external authentication uses SQL clients only. This is a stated limit, and an open question (Q6) for the owner.
7. **Roles.** `RoleCreateRequest` requires a password when `canLogin` is true, and `password_encryption` is managed because verifiers are copied
   between servers. A role that is authenticated outside needs a `LOGIN` role **without** a verifier. **[Recommendation]** a new field
   `externalAuth: true` on the request and on the role view: no password is accepted or stored, the console shows "authenticated by an external
   method", and the method used is the rule that matches. A role with `externalAuth` cannot be used to sign in to the console (item 6).

### 4.2 Kerberos keytab

`krb_server_keyfile` is refused today ("it names a key file; set it on the server", `policy.go`, reason `ReasonNamesFile`), and the unit
(`ProtectSystem=strict`, `ReadWritePaths=/var/lib/kingres`) lets `kingresd` write only under `/var/lib/kingres`. A keytab holds the long-term key of the
service principal `postgres/<fqdn>@REALM`: it is per server (the host name differs) and it is a secret.

**[Recommendation]** `kingresd` is **not** a courier for keytabs. The administrator places the file on each server as root:
`/etc/kingres/krb5.keytab`, owner `root`, group `kingres`, mode `0640`. `kingresd` then:

- sets `krb_server_keyfile` to that path (the parameter moves from the refused list to the managed list of `instance/managed.go`; the path is fixed,
  so an operator cannot point the server at another file), and always sets it explicitly, because the compiled default of `krb_server_keyfile` depends
  on the build's `sysconfdir` (a test asserts that the instance's value is the managed one);
- checks the file on every server (exists, owner, mode not wider than `0640`, readable by `kingres`, not empty) and shows the result per server on
  the Servers page; it never reads the keys, never returns the file, and never stores it;
- raises the alert `kerberosKeytabMissing` when a `gss` rule exists and a server has no usable keytab.

The alternative, an upload through the console, would put the key into the REST API, the task engine and the system database; it is rejected in
section 10.

### 4.3 LDAP secrets and the PAM service file

- **Simple bind** (`prefix`, `suffix`) stores no secret and is the default offered by the console.
- **Search and bind** needs `ldapbindpasswd`, which PostgreSQL reads **from `pg_hba.conf` only**. The password therefore sits in clear in the generated
  file on every server (mode `0600` in the data directory; also readable by a superuser through `pg_hba_file_rules`). The REST field is write-only; the
  rule view returns `bindPasswordSet: true` and never the value; the audit record and the task input never contain it. Where `kingresd` keeps it
  between changes is a design point to settle in increment 4 **[Needs verification]**: the existing precedent is the credentials file of the ledger
  anchors (`internal/ledgeranchor/creds.go`: a file with mode `0600`, optionally sealed by a passphrase file). **[Recommendation]** use the same
  mechanism, with the same limits, and say in the guide that a bind account for this purpose should have read access to the user entries only.
- **PAM:** the file `/etc/pam.d/kingres` is the package's conffile (section 1.2). The console shows "PAM service file: present, default (denies all)"
  or "modified" per server and cannot change it.

### 4.4 Languages in the extension registry, and D4

`extensions.yaml` has the field set of phase 15 (extension-management-phase15.md, "Allowlist and registry"). **[Recommendation]** one new field,
`package`, the name of the optional package that carries the entry's files (absent means the main package), and these entries replace the refusal of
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
Each of these entries lists the SHA-256 of its files, produced by the build like any bundled entry; the files are those of the optional package, so
`extension.package-check` compares what the package installed.

**What D4 means in the code** (ADR 0044, Proposed):

1. **Only when the package is installed.** The entry's state in the console is `needs package <name>` on a server without it (a new state next to
   today's catalogue states), the switch is disabled, and a request through REST or SQL fails at the package check with KE004 (the code exists).
   No setting, escape hatch or role can make an untrusted language appear without its package files; the escape hatch
   (`kingres_shard.allow_unlisted_extensions`) still never overrides a refused entry.
2. **Who may switch it on.** **[Recommendation]** `kingres_admin` only (phase 15's rule for every entry that is not `trustedOk`), with a
   confirmation that names the risk in the console's own words ("functions in this language run with the operating-system rights of the database
   user"), and the reason typed in a field that goes into the audit record.
3. **The audit.** The audit action enum is closed. New actions (additive): `extension.install` already exists and is kept; **[Recommendation]**
   `language.untrusted.enable` and `language.untrusted.disable` are written **in addition**, so that the audit page can filter on them, with the
   language, the database, the role, the reason and the list of servers. A change of the package set seen by `kingresd` (a package that appears or
   disappears on a server) is an audit event of the system actor, `package.set.changed`, with the server and the names (section 4.5). The Security
   view of the console lists, per database, every untrusted language that is installed, so that the question "where can code run as the database user"
   has one answer.
4. **Why the recommendation stands.** What an untrusted language lets a superuser do, a superuser can already do in stock PostgreSQL with `COPY ... TO
   PROGRAM` and the file functions, so PL/Python adds a larger surface (an interpreter and its libraries in the backend, an unrestricted network
   client) and not a new privilege. Nothing in `kingresd` or the unit blocks `COPY ... PROGRAM` today (**[Needs verification]** by a test on a
   superuser role that the console can create; `grep` of the guides found no rule against it). The ledger is the thing to check: a superuser's
   function could read the key files of `kingresd` under `/var/lib/kingres`; that is the same exposure as `COPY ... FROM PROGRAM`. If the test finds
   that the console can create a superuser at all, the threat model in the security review (section 8) says so and the owner is asked again; that is
   the one condition under which D4 is reopened.

### 4.5 Package state, the alert, `jit`

- **State.** `kingresd` reports, per server, the installed optional packages with their versions and file digests (from
  `share/packages/<name>.json`) and the build options (`share/BUILD-OPTIONS`) in the server record (`internal/serverinfo` and the internal API),
  and the Servers page shows them. No new SQL.
- **Alert `packageSetDiffers`** (additive alert kind, the style of `extensionDiffers`): a warning when two servers of a cluster have different
  optional packages or versions; **critical** when an installed extension needs a package that a server lacks (what a promoted standby without
  `plpython` would do). A difference in `jit` alone is `info`. The alert and the audit event `package.set.changed` come from the same comparison.
- **`jit` settings in the configuration policy.** Verified: only `jit_provider` is refused (it loads code); `jit`, `jit_above_cost`,
  `jit_inline_above_cost`, `jit_optimize_above_cost`, `jit_expressions`, `jit_tuple_deforming` and `jit_debugging_support`/`jit_dump_bitcode` are
  not listed in `policy.go`, so they can be set at every level and are not cluster-only. Needed: (a) the Configuration page says, next to those
  parameters, "JIT is not installed on server X" when the package state says so (the value is accepted and has no effect, which is the PostgreSQL
  behaviour); (b) `jit_debugging_support` and `jit_dump_bitcode` are developer settings that write files or register code with a debugger; they join
  the developer-option refusals; (c) the default stays PostgreSQL's (`jit = on`) unless the owner decides otherwise (Q5). The restart note is
  unaffected: the settings reload without a restart.

## 5. Part B of the phase: what phase 15 leaves open

The design of those two items is short because the mechanism is in the sections above.

1. **Extension packages for the RPM targets.** The hook is in `make-rpm.sh` ("HOOK: extension packages and their digest sets, per platform"). An
   extension is built in the container of each target, with `with_llvm=no`, against the staged tree of that target's build, and gets its own digest
   set under the platform key (`el9 el10 fc44 fc45`, and `deb`); the package is `kingres-pg<M>-<name>` with the dist tag and
   `Requires: kingres-pg<M> = <v>-<rev><dist>`. A target without a digest set builds no extension package and says so, and `release.sh` refuses a
   release that lacks one for a target that has a list (increment 8). Verified by the install test of each target with the extension created in a
   database. The recipes and the registry entries belong to the extension-packaging line of phase 15; this phase adds only the RPM side and the
   exact-version dependency.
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

**[Recommendation]**, to be confirmed by the owner with the measurement (the numbers are a starting point; there are no figures in the repository to base
better ones on). The measurement is **unusual**, and the question goes back to the owner **before** the dependency is made hard, when any of these is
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
- **The extension digest sets.** Do the options change the ABI of an extension? The facts: (a) `ENABLE_GSS` changes `libpq-be.h`, but upstream keeps
  `Port` the same size "to keep struct offsets the same (for extension ABI compatibility)"; (b) `USE_LLVM` guards only the JIT headers, which no
  extension includes; (c) the language and the authentication options change no other header-visible struct (**[Needs verification]** by the ABI guard).
  So the ABI of a compiled extension does not change, and a binary built without these options would load. The digests still need care: the
  `pg_config.h` macros differ, so an extension that includes `libpq-be.h` can produce other bytes. **[Recommendation]** (1) the digest set of an
  extension is keyed by platform **and** by the option set, identified by the hash of `BUILD-OPTIONS` (all six on is the one set that is ever
  released, so in practice the key does not grow); (2) the ABI guard of phase 15 (`kingres/dev/abi-digest.sh`, increment 7 of that phase) adds the
  struct `Port` to its list and is run against the **all-on** headers, so that a core change or a build option that moves a field fails there;
  (3) bundled extensions are built with `with_llvm=no` (section 1.3) so that no bitcode exists for them and their digests do not depend on the JIT
  package.

### 7.3 Tests

One package test per option, in the scripts that already test packages, on every platform (deb, el9, el10, fc44, fc45) and both majors, in the
containers and the throw-away servers of `kingres/packaging/test/`. Each fails on the packages of the first release (it must not pass vacuously).

| Option | The test that the feature works |
|---|---|
| GSSAPI | A throw-away KDC and a keytab for the instance's principal in a container (MIT `krb5-kdc`); a rule `hostssl ... gss` written by the control plane; `kingres-psql` with a ticket logs in as the mapped role; a wrong realm, an expired ticket and a missing keytab are refused; the instance still starts with the rule when the keytab is wrong (it must not fail to start) |
| LDAP | A throw-away OpenLDAP (`slapd`) in a container with TLS; the simple-bind rule and the search-and-bind rule log in a user, refuse a wrong password and an unknown user; the bind password does not appear in the task, the audit record, the REST answer or the log |
| PAM | A stack in `/etc/pam.d/kingres` with `pam_exec` or a test module that accepts one known password; login works, a wrong password is refused, the default file denies; one test says what `pam_unix` does under the unit's hardening, so the limit of section 1.2 is a measured statement |
| PL/Python | `CREATE EXTENSION plpython3u` as a superuser, a function that uses the standard library and SPI, a call through a distributed table's trigger path; the extension's transforms; refusal by a non-superuser; the package's removal leaves the server up; the main package alone has no interpreter dependency |
| PL/Perl | The same for `plperl` and `plperlu`, on an image with only the packages' dependencies (the Perl module dependency of section 1.2 is the thing under test) |
| JIT | `jit_above_cost = 0` and a query whose `EXPLAIN` shows `JIT: Functions`; the same server without the `jit` package runs the same query and shows no JIT and no error; a server with `llvmjit.so` and without `libLLVM` is made on purpose to show the error is the one that the package dependency prevents |
| `kingres-dev` | A small extension is built with `make PG_CONFIG=... with_llvm=no` and `make install` in a container that has only a compiler and the package, then created and used |
| Package set | A cluster of three servers where one lacks `plpython`: the install is refused with KE004 before any SQL, `add_node` of a server without it is refused, `packageSetDiffers` is raised and clears when the package is installed |
| Control plane | Unit tests of the rule rendering and validation (every option, injection characters, the method absent on a server, TLS rules), the contract tests, the lock-out cases, the role without a verifier; a cluster test that a rule with each method reaches every server |

The KDC and LDAP containers are test infrastructure and are never part of a package. They run in Docker and wait for the release gate (section 9).

### 7.4 What does not change

Distributed tables, the ledger, the complete scan (ADR 0022), the contract of the existing rules and every extension's SQL. The product built with the
options off is not a supported configuration after this phase; a developer who wants it passes the options to `build.sh` by hand.

## 8. Security review points

These are the points the review of the implementation (an independent reader, as the project requires for security-relevant work) must cover:

1. **New authentication code paths in the server** (`gss`, `ldap`, `pam`): they are upstream code; the new things are the rules `kingresd` writes
   (injection into `pg_hba.conf` through a name, a base DN, a filter, a realm: every value is validated and quoted, with tests for the characters
   that `hbaName` already refuses and for the LDAP filter and DN syntax), the lock-out logic, and what a failed method does (a rule that does not
   match falls through to the next rule, so an `ldap` rule with a wrong filter must not fall through to a weaker method: the console shows the
   order).
2. **Secrets:** the keytab (never read, stored or returned by `kingresd`), the LDAP bind password (in the generated file by PostgreSQL's design; where
   `kingresd` keeps it; the audit and the task inputs), the PAM stack (root-owned). No secret in logs: `log_statement` and the parameter logging are
   already forced off by the managed list.
3. **Cleartext password methods:** `ldap` and `pam` receive the password in clear; the types and TLS requirements of section 4.1, and a test that no
   rule with them can be written for `host` or `hostnossl`.
4. **The privilege of the service user:** PAM and Kerberos run as `kingres`; `NoNewPrivileges` stays; the keytab group read is the only widening
   (a keytab group-readable by `kingres` is readable by anything running as `kingres`, including an untrusted-language function; this is a stated
   consequence of D4 and of the keytab placement).
5. **Untrusted languages (D4):** the interpreter runs inside the backend with the database user's rights; who may create functions (superuser), who may
   enable the extension (`kingres_admin`), what is audited (4.4), what `COPY ... PROGRAM` already allows, and the check that the console cannot create
   a superuser.
6. **JIT:** LLVM compiles code at run time; the provider is a separate module, `jit_provider` stays refused, `jit_dump_bitcode` and
   `jit_debugging_support` are refused as developer settings, and JIT-compiled code is the same trust level as the server.
7. **The packages:** the optional packages' maintainer scripts do nothing that needs root beyond placing files; their files are root-owned;
   digests are in the registry; `kingres-dev` carries `Makefile.global` with build paths and nothing secret (checked by grep for the build user and
   host in the package).
8. **Supply chain:** the system libraries come from the distribution (security updates by the distribution, which is the reason to link them
   dynamically); a new dependency from a repository outside the distribution is a condition of section 6.2.
9. **SELinux on the RPM targets:** the existing tests (`test-rpm-selinux.sh`, policy analysis) are extended with the network and file accesses of
   Kerberos, LDAP and PAM from the service's domain. **[Needs verification]** whether the process is confined at all, which `rpm/README.md`
   ("SELinux") settles for the package as it is.

## 9. Increments

Sizes are relative, as in phase 15: S a few days of one writer, M about a week, L about two weeks or more with a review round. "Docker" marks an
increment that needs a Docker build or test run and therefore **waits until the 0.2.0 release gate is over**. The others can be written and unit
tested before.

| # | Increment | Size | Depends on | Docker |
|---|---|---|---|---|
| 1 | **The measurement.** `measure-options.sh`, the builder packages for the six options in `builder-packages.sh` and the Debian build stage, the build with all options on in each container, M1 to M7, the record, the verdict on section 6.2 (the owner is asked if "unusual") | M | none | yes |
| 2 | **The recipe and the split.** The options in `build.sh`, `packages.manifest`, per-package dependency lists, the checks of 1.1, `BUILD-OPTIONS`, `share/packages/*.json`, `kingres-dev` staged instead of deleted | M | 1 (the verdict) | yes |
| 3 | **Packages.** `build-deb.sh` for five packages, `kingres.spec` subpackages and `%posttrans` restart, `make-rpm.sh`, lintian and rpmlint filters, the exact-version dependencies, the explicit Perl dependency, the PAM conffile, `test-deb.sh` and `test-rpm.sh` extended, the package-set test | L | 2 | yes |
| 4 | **Control plane: authentication.** The methods and options in rules, the contract, validation and the per-server capability check, `externalAuth` roles, the keytab check and the managed `krb_server_keyfile`, LDAP secrets, `wouldLockOut`, the alerts, the console forms, `kingres-cli`, unit and contract tests | L | none (design only); its cluster tests need 3 | partly (the cluster tests with KDC and LDAP) |
| 5 | **Feature tests per option.** KDC, OpenLDAP and PAM test infrastructure, the six tests of section 7.3, on all platforms and both majors | M | 3 and 4 | yes |
| 6 | **Registry, languages and package state.** The `package` field, the entries of 4.4, the generator, the package state in the server record, `packageSetDiffers`, the audit actions, the console, KE004 paths, tests | M | 2; phase 15's registry (merged) | no (unit) and a cluster test |
| 7 | **`kingres-dev` and the ABI guard.** The package, its test, `Port` in the ABI digest, `with_llvm=no` in the extension recipes, `building-extensions.md` | M | 3 | yes |
| 8 | **Extension packages for the RPM targets** (part B.1): the hook of `make-rpm.sh`, per-platform digest sets, the install test per target | M | 3 and the extension packaging line of phase 15 | yes |
| 9 | **The images.** `Dockerfile` for the two tags per major, `build-image.sh`, `test-image.sh`, `release.sh` and `test-release.sh` for the new files and gates, the release notes template, the Docker Hub steps | M | 3 | yes |
| 10 | **JIT in the console and the config policy** (`jit_*` notes, developer-option refusals) | S | 6 | no |
| 11 | **Documentation and the review.** The operator guide chapters (authentication, languages, JIT, package sets), `guide/limitations.md`, `packaging/README.md` ("What is not included"), the wiki, the independent security review of section 8 and its fixes | M | all | no |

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
- **A separate `kingres-auth` package** for the three authentication options: they change `postgres` and `libpq`, which are the main package's
  files, so a separate package would have to replace them; D2 already put authentication in the main package.

## 11. Open questions for the owner

Each has a recommended default; the work proceeds with the default unless the owner says otherwise.

| Id | Question | Recommended default |
|---|---|---|
| Q1 | The numbers of the "unusual" rule (section 6.2) | As written there; they are a starting point to be judged against the measured figures |
| Q2 | May `kingres_admin` switch on an untrusted language from the console, or is it a step done in SQL by a superuser only? | `kingres_admin`, with the confirmation text and the reason in the audit (4.4) |
| Q3 | The image tags: `-full` as the second image, or the plain tag with everything | Two tags (3.5), so that the plain image has no untrusted language and no interpreter |
| Q4 | RPM name of the development package: `kingres-pg18-devel` (the RPM convention) or `kingres-dev` as named in D2 | `-devel` with `Provides: kingres-dev`; Debian `kingres-dev` |
| Q5 | The default of `jit` when the package is installed: PostgreSQL's `on`, or `off` until phase 17's measurements | `on` (installing the package is the explicit act; a server without it is unchanged); revisited after phase 17 |
| Q6 | Console sign-in for roles authenticated by LDAP, PAM or Kerberos | Not in this phase; SQL clients only (4.1, items 6 and 7) |
| Q7 | Does the keytab stay a file the administrator places (4.2), or does the owner want an upload | The file placed by the administrator |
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
| Where `kingresd` keeps the LDAP bind password (4.3) | Increment 4; the default is the anchor-credentials mechanism |
| Whether `ca-certificates` must be a `Depends` (1.2) | The `ldaps` test on a minimal image |
| SELinux behaviour for the new network and file accesses (8) | `test-rpm-selinux.sh` extended |
| All sizes and dependency counts | Section 6 |
