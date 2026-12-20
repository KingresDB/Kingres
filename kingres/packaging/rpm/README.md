<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# KingresDB RPM packages (RHEL 9 and 10 families, Fedora)

The RPM of KingresDB for the RHEL family (AlmaLinux, Rocky Linux, RHEL: 9 and 10) and for Fedora (amd64), one per PostgreSQL
major and per target. It is the Debian package ([../deb](../deb)) in RPM form: the same staged tree of `build/build.sh`, the same
layout under `/opt/kingres`, the same unit, settings, users and behaviour. The packaging README ([../README.md](../README.md))
describes the product's packaging as a whole; this file is about what is specific to the RPM.

| File | What it is |
|---|---|
| `targets.txt` | The targets: name, dist tag, the base image pinned by digest, family. Read by the build, the tests and `release.sh` |
| `kingres.spec` | The spec. One file for both majors and all targets; the major and the versions come in as macros, the few differences between targets are `%if` blocks |
| `make-rpm.sh` | Assembles the package root from the staged tree and runs `rpmbuild` (twin of `deb/build-deb.sh`); runs in the container of the target |
| `Dockerfile`, `Dockerfile.dockerignore` | The builder: `build.sh` and `make-rpm.sh` in a container of the target, then an `out` stage that holds only the result |
| `builder-packages.sh` | The build tools of each target, from the distribution's repositories (and the one exception, rpmlint on el10), and the compiler settings of the target |
| `build-rpm.sh` | The entry point on the build machine: snapshot of a commit, then the Docker build for `--target` (twin of `docker/build-image.sh`) |
| `README.rpm` | The administrator's notes the package installs as `/usr/share/doc/kingres/README.rpm` (twin of `README.Debian`) |
| `rpmlintrc` | The rpmlint messages that are accepted, each with its reason |
| `check-reproducible.sh` | Builds one commit twice without the Docker cache for `--target` and compares the packages |

## Targets

A package is built **in a container of the system it is for**, so that the programs link against that system's glibc and
libraries and the dependencies rpm computes name that system's packages. There is no package that is "for all": the glibc of
Fedora 45 (2.44) is newer than the one of AlmaLinux 9 (2.34), and a binary links against the glibc it was built with.

| Target | Dist tag | For | Built and tested on | Base image (`targets.txt`) | Image date |
|---|---|---|---|---|---|
| `el9` | `.el9` | RHEL 9, AlmaLinux 9, Rocky Linux 9 | AlmaLinux 9 | `almalinux:9@sha256:02df05719ef287ebd0df0a1eedb9172a00bd70703aed7b25660e426b8e0d6047` | 2026-11-16 |
| `el10` | `.el10` | RHEL 10, AlmaLinux 10, Rocky Linux 10 | AlmaLinux 10.3 | `almalinux:10@sha256:ccf217024b3d5e268cc208d1edb384a1edee6359370cf6ea1ecbc42254e57375` | 2026-11-16 |
| `fc44` | `.fc44` | Fedora 44 (released 2026-04-28, end of life 2027-06-02) | Fedora 44 | `fedora:44@sha256:15da97ed9aa94dd3d92c3925eb89520f6c80e07ea7ee24cba848d1f8b6912b3e` | 2026-11-02 |
| `fc45` | `.fc45` | Fedora 45 (released 2026-11-03, end of life 2027-12-08) | Fedora 45 | `fedora:45@sha256:a7d72ba2745b100a3351087472e5ee7b2450af7cf331e7673007e3817612839c` | 2026-11-02 |

These were read on 2026-11-28, when Fedora 45 was the current release and Fedora 44 the previous one. Fedora 43 (released
2025-10-28, end of life about 2026-12-09, the sources disagree by a few days) was supported on that day but is not built: it has
days left. Rocky Linux 10.3 (`rockylinux/rockylinux:10`, 2026-11-13) was pulled but no package was
built or run on it: the RHEL family targets are tested on AlmaLinux only, as the el9 target always was. Fedora's end-of-life dates
are the project's published schedule as found on the day, not something the package enforces.

To add a release, add a line to `targets.txt` (pull the tag, read the digest, record the date) and run `test/test-rpm.sh` and
`test/test-rpm-selinux.sh` on it; to drop one, remove its line. `release.sh` builds every line, so the line is the decision.

**Where the targets differ.** One spec, one builder, one test. The differences are in four places and nowhere else:

| Difference | Where | What |
|---|---|---|
| Build packages | `builder-packages.sh` | The same names on all targets (`gcc`, `meson`, `ninja-build`, `liburing-devel`, `numactl-devel`, ...). On the RHEL family they come from BaseOS, AppStream and CRB (the developer repository of the same distribution; `meson`, `ninja-build`, `liburing-devel` are in CRB); on Fedora from the `fedora` repository. `dnf` is dnf 4 on el9 and el10 and dnf5 on Fedora; the script uses only what both do |
| rpmlint | `builder-packages.sh`, `make-rpm.sh`, `rpmlintrc` | rpmlint 1.11 (el9: `-f`), rpmlint 2.8 (el10, fc44) and 2.9 (fc45): `-r` and `--ignore-unused-rpmlintrc`; the filters of `rpmlintrc` are one list |
| Login shell of the service user | `kingres.spec` | `/sbin/nologin` on el9 (kept, so that the el9 package is the one it was before the other targets), `/usr/sbin/nologin` on the others, where `/sbin` is a link to `/usr/sbin` by design |
| Compiler standard | none | every target uses the default of its compiler, see "The C standard" |

Library package names, the systemd macros and SELinux do not differ: rpm finds the run-time dependencies itself from the programs
(`libicu`, `openssl-libs`, `lz4-libs`, ... of the target's own repositories; `dependencies.txt` of each build lists what it computed),
`systemd-rpm-macros` is the same on all targets, and the SELinux result is the same (see "SELinux").

**From the distribution only.** Nothing comes from EPEL, COPR or a third party on any target, with **one exception that could not be
avoided**: AlmaLinux 10 (and so RHEL 10) has no `rpmlint` in BaseOS, AppStream or CRB (`dnf repoquery rpmlint` finds it only in EPEL 10,
version 2.8.0). On el10 only, `epel-release` (from the AlmaLinux `extras` repository) is installed after the build tools, EPEL is used
for `rpmlint` alone and is disabled again. `rpmlint` checks the finished package; no EPEL package is a build or a run-time dependency
of the product (`dependencies.txt` shows it: only the target's own libraries). The build log lists everything that was installed.
The EPEL step is checked and logged: the list of installed packages is taken before and after it, the step fails if a package that was
there (every build tool is) is replaced or removed, and the packages it added are printed in the build log. `rpmlint` checks a **copy** of the
package, and `make-rpm.sh` compares the SHA-256 of the package before and after the lint and fails if it changed (the sum is in
`rpmlint.txt`), so a tool from a repository that is not the distribution's cannot alter what is delivered.

**User and group on Fedora.** The package makes the user and the group `kingres` in `%pre` (`groupadd`, `useradd`) on every target, Fedora
included, **on purpose** and not with a `sysusers.d` file as the Fedora guidelines prefer: the Debian package and the RPM of the other
targets do the same, one behaviour is tested on all of them, and the `%pre` must also refuse (before anything is unpacked) a data directory of the
other major, so it runs anyway. The consequence is the one Fedora's rpm has for such a package: it requires `user(kingres)` and `group(kingres)`
because the package owns files as that user, and the package therefore provides them (spec, Fedora only).

**Release minimum.** `targets-minimum.txt` is the list of targets a release must carry. `release.sh` refuses a release whose `targets.txt`
lacks one of them, unless `--drop-rpm-target NAME` says the drop is meant (a loud warning is printed and the notes name it), and it requires, per
target, the checks `package-rpm-<target>` (`test-rpm.sh`) and `package-rpm-selinux-<target>` (`test-rpm-selinux.sh`), so the record shows that both ran.

**The C standard.** GCC 15 and later (Fedora 43 and later; Fedora 44 has GCC 16) default to C23, and every target is built with the default of its compiler (no `-std`
flag). Until commit `150fb4cf2d` the Fedora builder compiled with `-std=gnu17`, because on PostgreSQL 19 `pg_noreturn` is the attribute `[[noreturn]]`, which must come first in
a declaration, and five declarations of `kingres_columnar` and `kingres_shard` wrote `extern pg_noreturn void` and `static pg_noreturn void`; the source now says `pg_noreturn extern void`,
and fc45 with PostgreSQL 19 (the strict case) and the others listed in the tests record built without the flag and passed. The one place that still names a standard is the ABI probe of the
extensions (`-std=gnu17` in `extbuild/abi.go`: the debug information names `bool` differently under C23, so the digests of the layouts would depend on the default of the compiler).

## Names

| | PostgreSQL 18 | PostgreSQL 19 |
|---|---|---|
| Package | `kingres-pg18` | `kingres-pg19` |
| File | `kingres-pg18-<version>-<revision><dist>.x86_64.rpm` | `kingres-pg19-<version>-<revision><dist>.x86_64.rpm` |
| Provides | `kingres`, `kingres-pg-major = 18` | `kingres`, `kingres-pg-major = 19` |
| Conflicts with | `kingres-pg19` | `kingres-pg18` |

`<version>` is `kingres_version` of `meson.build` (`0.5.5`; a `-` in it becomes `~`, so `0.5.5-rc1` is
`0.5.5~rc1` and sorts before `0.5.5`); `<revision>` is the RPM release number (1 for the first build of a
version, `--revision N`), followed by the dist tag of the target (`.el9`, `.el10`, `.fc44`, `.fc45`). The package of one target is
not an upgrade of another target's package for `dnf` by design: `kingres-pg18-0.5.5-1.el9` and `kingres-pg18-0.5.5-1.fc45` are
the same version of the same name, and a machine takes the file made for its own system.

**Why the major is in the name and not in the version.** The Debian package is one name with `+pg18` or
`+pg19` in the version, and refuses by a script to replace one by the other. In RPM a version that carries the
major would make `kingres-pg19` an *upgrade* of `kingres-pg18` for `dnf`, and the refusal would come only
from a scriptlet while dnf is already running a transaction. The usual RPM way to keep two builds of one
product apart is a name per build (the PostgreSQL project's own RPMs are `postgresql18-server`,
`postgresql19-server`), and `Conflicts:` is a statement the package manager understands before it does
anything: `dnf install ./kingres-pg19-....rpm` on a system with `kingres-pg18` stops at the dependency
check with "conflicts with kingres-pg18", and nothing is changed. The two names also say in every listing which
major is installed, and a third-party extension package can say `Requires: kingres-pg-major = 18`. What a
conflict cannot see is a data directory that stays after a removal, so the pre-install scriptlet keeps the
check of the Debian `preinst` (a data directory of the other major refuses the package, whatever the state of
the packages).

## Building

```
kingres/packaging/rpm/build-rpm.sh --rev kingres-18 --out ~/out18                      # el9: kingres-pg18-0.5.5-1.el9.x86_64.rpm
kingres/packaging/rpm/build-rpm.sh --rev kingres-18 --target el10 --out ~/out18-el10   # ...-1.el10.x86_64.rpm
kingres/packaging/rpm/build-rpm.sh --rev kingres-19 --target fc45 --out ~/out19-fc45 --revision 2
kingres/packaging/rpm/build-rpm.sh --rev kingres-18 --list-targets                     # el9 el10 fc44 fc45
```

The build needs Docker with BuildKit and network access to the distribution's repositories, the Go and Node.js
download sites, the npm registry and the Go module proxy (as the image build). The only input is the
snapshot of the commit (`git archive`), so uncommitted work is never built; the targets are the lines of
`targets.txt` **of that commit**. `--context DIR` takes a snapshot you made. The output directory gets the package,
`dependencies.txt` (the requires, provides and conflicts that rpm computed), `rpmlint.txt`, `BUILD-INFO` and `SHA256SUMS`. The build stops when `rpmlint` reports an
error. `release/release.sh` calls it for both majors and every target and copies only the package into the release.

**Reproducible, for one state of the builder.** The time of every file and of the build is the commit time (`SOURCE_DATE_EPOCH`
is passed into the build, `source_date_epoch_from_changelog` is 0 so the date of the spec changelog does not replace it, and
`test-rpm.sh` checks that the installed package's `BUILDTIME` is the `SOURCE_DATE_EPOCH` of its `BUILD-INFO`), the build host is a fixed
name, owners are root, the payload compression is fixed and the paths of the build are fixed (`/src`, `/work`). Two builds of the
same commit on the same target, with the same builder image and the same dnf packages (gcc, glibc-devel, binutils, rpm-build, xz) give the same package:
`check-reproducible.sh --target T` builds twice without the Docker cache and compares the files with `cmp`.
Results, 2026-11-28, PostgreSQL 18, commit `edafc69585` of the branch `rpm-more` (before the README of the targets was added; nothing that makes the programs changed since): **el10** identical, SHA-256
`efa924d25ba5c2d74eb6f347d5f1dfbd1e87cb004df901df7c11ca44aed73cb0`; **fc45** identical, SHA-256
`96f6351abba2cb615f667f286415588c42804dab6f72ea56fbe56631ef0133aa`; in both runs the build time in the package was the commit time. fc44 and, on
the new targets, PostgreSQL 19 were not checked twice. el9, before the other targets were added (PG18, commit `34ef8d574e` of branch `rpm`: identical, SHA-256
`4015c517550ce76e6d92b1e55a0df10a57777a1e6e74183d71fcbb972563f672`; PG19, the `kingres-19` tree with that packaging: identical, SHA-256 `89c2b40acdf453db90f9ccd3c705d07cda82cedcd816e8c53cc98139fef15aa2`);
it was not checked twice again.
The dnf packages are the updates of the target at the time of the build and are **not pinned** (an exact-version
list would stop working when the mirrors drop those versions), so the same commit built a month later may give a different `postgres`
or a different package; the proof is for one state of the builder, not for all time.

## What the package does

Layout, service, settings, users and directories are those of the Debian package ([../README.md](../README.md),
"Installed layout") with these differences, which RPM makes necessary or conventional:

| | Debian package | RPM |
|---|---|---|
| Dependencies | `dpkg-shlibdeps` list, `adduser`, `init-system-helpers`, `tzdata` | rpm's own list from the programs (libraries of the target's own repositories: `libicu`, `openssl-libs`, `lz4-libs`, `libzstd`, `readline`, `zlib`, `libxml2`, `libuuid`, `liburing`, `numactl-libs`, `systemd-libs`), `tzdata`, `systemd`, `shadow-utils` for the user. The private `libpq` of `/opt/kingres/lib` is neither provided nor required |
| Settings files | conffiles | `%config(noreplace)`: your changes survive an upgrade; a changed default is written as `*.rpmnew` |
| `/var/lib/kingres` | made by `postinst`, not shipped | owned by the package (`%dir`, 0750 `kingres:kingres`) so that rpm gives it the owner and the SELinux label; its contents are not |
| Service user | `adduser --system`, shell `/usr/sbin/nologin`, next free system id | `useradd -r`, shell `/sbin/nologin` (el9) or `/usr/sbin/nologin`, home `/var/lib/kingres`, next free system id (no fixed uid or gid, as in the deb; `README.rpm` says to `chown` data copied to another host) |
| Documents | `/usr/share/doc/kingres/` | the same directory (`README.rpm` in place of `README.Debian`); the licence files are marked as licence files |
| Remove | stops the service; **settings stay** | stops the service; data, user and group stay; a settings file you changed stays as `.rpmsave`, one you did not change goes with the package |
| Purge | `apt purge` deletes data, settings, user | **RPM has no purge.** The commands in `README.rpm` ("Removing everything") do it |

Scriptlets (equivalents of the maintainer scripts):

| Scriptlet | What it does |
|---|---|
| `%pre` (of `preinst`) | Refuses, before anything is unpacked, when `/var/lib/kingres/instances/*/pgdata/PG_VERSION` is of another major (the same message as the Debian package, naming `kingres-pg<N>` as the way to stay on that major). Then makes the group and the user `kingres` if they are missing |
| `%post` (of `postinst`) | First installation: enables and starts `kingres.service`, prints where the setup token is. Upgrade: reloads systemd and **try-restarts** the service: a running service is restarted (new server programs must not run under an old postmaster), which restarts the database; a service that was stopped on purpose stays stopped (the Debian `postinst` does the same) |
| `%preun` (of `prerm`) | On erase (not on upgrade): stops and disables the service (`ExecStop` shuts the database down) |
| `%postun` (of `postrm`) | Reloads systemd. Deletes nothing |

No scriptlet and no program of the package needs the network at install time; `test-rpm.sh` installs from a
local cache with the network cut and checks the service comes up.

The unit is the Debian one except for the `Documentation=` line (`make-rpm.sh` takes it from `deb/` and checks that
nothing else differs, and that `LimitCORE=0` is there). The man pages come from the same generator
(`build/man-pages.sh`).

## SELinux

What is needed, from the policy of each target, read with `sesearch`, `seinfo` and `matchpathcon` by `test/test-rpm-selinux.sh` (not by
running a system in enforcing mode):

| Target | Policy and tools read | Result (both majors) |
|---|---|---|
| el9 | `selinux-policy-targeted` 38.1.86-1.el9, `setools-console` 4.4.4 | 27 checks passed, 0 failed |
| el10 | `selinux-policy-targeted` 42.1.27-2.el10_3.2, `setools-console` 4.7.1 | 27 passed, 0 failed |
| fc44 | `selinux-policy-targeted` 44.12-1.fc44, `setools-console` 4.6.0 | 27 passed, 0 failed |
| fc45 | `selinux-policy-targeted` 45.27-1.fc45, `setools-console` 4.7.1 | 27 passed, 0 failed |

The same rules, the same labels and the same result on all four (run on 2026-11-28 on the packages of both majors of each target); there is
no target-specific file context, port rule or module.

- **File contexts.** The policy labels `/opt/(.*/)?bin(/.*)?` `bin_t`, `/opt/(.*/)?lib(/.*)?` and `/opt/.*\.so` `lib_t`,
  and `/var/lib(/.*)?` `var_lib_t`. rpm sets the labels when it installs the files (and the data directory, which the
  package owns). No `semanage fcontext` is needed. The script checks the label of every file of the package (476 files for PostgreSQL 18, 484 for 19:
  `usr_t`, `lib_t`, `bin_t`, `man_t`, `etc_t`, `var_lib_t`, `systemd_unit_file_t`; none of another service's domain).
- **Domain.** `systemd` (`init_t`) running a `bin_t` file has the rule `type_transition init_t bin_t:process
  unconfined_service_t`. So `kingresd`, and the `pg_ctl` and `postgres` it starts (also `bin_t`, no transition),
  run in `unconfined_service_t`, which is in the attributes `unconfined_domain_type` and `corenet_unconfined_type` (allowed to bind and
  connect on every port). The unit has `NoNewPrivileges=yes`, so `init_t` also needs `process2 { nnp_transition nosuid_transition }`
  on `unconfined_service_t` (`allow init_t unconfined_service_t:process2 { nnp_transition nosuid_transition }`), and `bin_t` is an entrypoint
  of that domain. The script also checks that the domain may execute `bin_t`, map `lib_t` and read, write, create and unlink `var_lib_t`.
  **No port rule (`semanage port`) and no policy module are needed**, and none is shipped.
- **The WAL root (phase 20, T-W9).** `/var/lib/kingres/wal` is a mount point of a file system of the administrator, so its label is that of the root of that file
  system: `var_lib_t` when it is on a file system whose root the policy labels so, `unlabeled_t`, `default_t` or `file_t` otherwise. The script checks that
  `unconfined_service_t` may `setattr`, `add_name`, `remove_name` and `write` a `dir` and `create`, `write` and `unlink` a `file` of each of the four types,
  so the write probe of the check of the root and the WAL of the instances need no relabelling and no policy module. The package does not label the root
  (`restorecon` is never called). Not run on a system with SELinux enforcing: if the probe is denied there, the check says `selinux_context`.
- **Ports.** 8091 (panel and REST API), 8092 (server-to-server API), 5432 (database), or what `kingresd.json`
  and `kingresd.env` say, are open for this domain. The firewall is separate: `README.rpm` shows the `firewall-cmd`
  lines; the package opens nothing.

**Not verified by running.** The kernel of the machine the tests ran on (WSL2) has no SELinux, so the service was never
started with SELinux enforcing on any target, and the labels above were not read from an installed system. `test-rpm.sh` says
"NOT RUN  SELinux enforcing checks" on each target. If an installation reports an AVC denial of `kingresd` or `postgres`, that is a
defect of this analysis: report it with `ausearch -m avc`. A confined policy of its own (`kingresd_t`, `postgresql_exec_t`-style) is
future work.

## rpmlint

`rpmlint` runs in the build (1.11 on el9, 2.8 on el10 and Fedora 44, 2.9 on Fedora 45; `-f` or `-r` with `rpmlintrc`); its output is in `rpmlint.txt` next to the package. The filtered
messages and why:

| Message | Why it is accepted |
|---|---|
| `dir-or-file-in-opt` (error) | The product is one self-contained tree under `/opt/kingres`, next to the distribution's PostgreSQL (the lintian override of the Debian package) |
| `binary-or-shlib-defines-rpath` (error), `postin-without-ldconfig`, `postun-without-ldconfig` (errors) | The programs and modules find the private `libpq` through their RUNPATH `/opt/kingres/lib`, so it never shadows the distribution's `libpq`; the directory is not on the ldconfig path on purpose |
| `statically-linked-binary` (error) | `kingresd`, `kingres-watchdog`, `kingres-verify` and `kingres-upgrade-helper` are static Go programs on purpose |
| `shared-lib-without-dependency-information` (error), `library-not-linked-against-libc` (warning) | PostgreSQL loadable modules are not linked against libc; the server that loads them provides it (rpmlint 1.11) |
| `non-readable /etc/kingres/kingresd.env` (error) | The file may hold secrets: root only, 0600 |
| `non-standard-dir-perm /var/lib/kingres` (error) | The directory holds the setup token, the CA key and the databases: 0750 |
| `invalid-license` (warning) | rpmlint 1.11 knows only the old license names; the tag is the SPDX expression `AGPL-3.0-only AND PostgreSQL` |
| `invalid-url` (warning, rpmlint 1.11) | rpmlint 1.11 opens the URL tag, so the result depends on the network of the build machine (a timeout was seen once); the URL is the repository of the project |
| `spelling-error ... timepart`, `crypto-policy-non-compliance-openssl` (warnings) | `kingres_timepart` is an extension name; PostgreSQL's own `ssl_ciphers` setting is the administrator's |
| `shared-library-not-executable` (error, rpmlint 2) | Libraries are 0644 as in the Debian package; the loader does not need the bit, and the mode is the same on every target |
| `position-independent-executable-suggested` (warning, rpmlint 2) | The programs are built as the project's recipe builds them, with the same flags on every target and in the Debian package |
| `non-standard-uid`, `non-standard-gid` (warnings, rpmlint 2) | The user and group `kingres` get the next free system id (no fixed id, as in the Debian package) |
| `spelling-error ... distribution's` (error on Fedora) | The possessive in the description; the text is the same on every target |

With the filters rpmlint reports 0 errors and 0 warnings on every target (the per-target result is in the tests record below). `rpmbuild` itself prints "absolute symlink" notes for the links into
`/opt/kingres/bin`; they are meant (the targets are in the same package).

## Tests

`test/test-rpm.sh --rpm FILE --other-rpm FILE [--upgrade-rpm FILE]` mirrors `test/test-deb.sh` in a clean container of the package's
target with systemd as PID 1 (the target is the dist tag of the file name; the base image is the pinned one of `targets.txt`;
`test/Dockerfile.systemd-rpm`, image `kingres-rpm-test:systemd-<target>`): install (the dependencies are downloaded from the target's repositories, the
network is cut, then the package installs from the cache), users, owners and modes, the unit, the API, a cluster
through the API with a sharded table and a ledger, restarts (manager only, `kill -9`, `systemctl restart`, stop and start), an upgrade to the next
release that keeps data and a changed settings file, the other major refused by `dnf` and by `rpm -i`, removal, reinstall, "removing everything", and
the data directory of the other major as a leftover. `test/test-rpm-selinux.sh --rpm FILE` is the policy analysis above. `test/test-modules.sh --rpm FILE` checks that
`pg_stat_statements` and `plpgsql` are in a package. `test/test-release.sh` covers the RPM part of the release script with
stand-ins.

**What was run (2026-11-28, Docker in WSL2, the base images of `targets.txt`).** Each package of the table was built from a clean snapshot
of the commit named in its `BUILD-INFO` (`source commit`; the el9 and el10 packages come from earlier commits of the branch than the Fedora ones, and the files that make an el9 or el10 package did not change in between: what the later commits changed for Fedora only, the user and group provides and the C standard, is not in them), and tested with the other major's package as `--other-rpm` and a second
release (`--revision 2`, built the same way) as `--upgrade-rpm`:

| Target | `test-rpm.sh` PostgreSQL 18 | `test-rpm.sh` PostgreSQL 19 | `test-rpm-selinux.sh` 18 / 19 | `rpmlint` 18 / 19 |
|---|---|---|---|---|
| el9 (AlmaLinux 9) | 375 passed, 0 failed | 375 passed, 0 failed | 27/0, 27/0 | 0 errors / 0 errors |
| el10 (AlmaLinux 10.3) | 375 passed, 0 failed | 375 passed, 0 failed | 27/0, 27/0 | 0 errors, 0 warnings / the same |
| fc44 (Fedora 44) | 375 passed, 0 failed | 375 passed, 0 failed | 27/0, 27/0 | 0 errors, 0 warnings / the same |
| fc45 (Fedora 45) | 375 passed, 0 failed | 375 passed, 0 failed | 27/0, 27/0 | 0 errors, 0 warnings / the same |

(The package of PostgreSQL 18 has 476 files, that of 19 has 484.) After that run `README.rpm` was made to name the target (the el9 file is copied unchanged); the el10, fc44 and fc45 packages were rebuilt from the final commit of the branch and `test-rpm.sh`, which now also checks the README, was run again on PostgreSQL 18 of each: 377 passed, 0 failed (the README of all eight packages was read back from the package: title, dist tag and policy line name the right target, and the el9 one is byte-identical to the source file); the other results above are those of the packages before that change, which differ from the final ones in `README.rpm` only. The one check that is **not run** on any target is "SELinux enforcing"
(the kernel has none). The el9 package was built and tested as before the other targets were added, with the same checks; its content
was compared with the package that the old packaging makes from the same tree: the 476 files, the scriptlets, the requires and the
changelog are identical, only `kingresd`, `kingres-watchdog` (the commit is stamped into them) and `BUILD-INFO` differ, because the commit differs.


### The bundled extensions in the RPMs

pgvector 0.8.7, pg_cron 1.6.8 and pgaudit (18.1 for PostgreSQL 18, 19.0 for 19) are in every RPM of the four targets, as in the Debian package and the image. How the sets were made
(2026-11-29, per target and major): a discovery build in the target's pinned builder (`KINGRES_PLATFORM=<target> KINGRES_EXT_ALLOW_UNPINNED=1 build-rpm.sh`, the extensions built and
tested as the unprivileged user `kingres-ext`), the digests of the files read from that package with `extbuild files -platform <target>` and written with `extbuild registry`, the
Go and C registry files regenerated, and a second build **without** the variable, which passed the registry check ("the staged extensions are what the registry says") on all
eight (target, major) pairs. The packages carry the files below `/opt/kingres/extensions/<project>/` with the links, and the notice, licence text, SBOM and ABI digests under
`/usr/share/doc/kingres/extensions/<project>/`; rpmlint reports 0 errors (el9: 0 warnings; the identical `abi.txt` of the three is filtered on rpmlint 2).

| Target | PG18 `test-rpm.sh` | PG19 `test-rpm.sh` | the extension checks inside it |
|---|---|---|---|
| el9 | 418 passed, 0 failed, 5 known | 418 passed, 0 failed, 5 known | `check-bundled.sh` 64 passed, 0 failed (files, digests of the platform, links, documents, a server that preloads and uses the three), BUILD-INFO platform, rpm ownership, root-owned files, `rpm -V`, kingresd's `/extensions/packages` and catalogue (match for the three), `vector` installed through the API, a distributed vector table with an HNSW query |
| el10 | 415 passed, 0 failed, 5 known | 415 passed, 0 failed, 5 known | the same |
| fc44 | 415 passed, 0 failed, 5 known | 415 passed, 0 failed, 5 known | the same |
| fc45 | 415 passed, 0 failed, 5 known | 418 passed, 0 failed, 5 known | the same |

**The preload change.** `test-rpm.sh` requires that the preload change of pgaudit and pg_cron through the API (`PUT /cluster/preload` with a restart) ends `done`, that the server preloads both libraries, that the plan of pgaudit no longer says the library is not preloaded, and that the task that puts the list back ends `done`. The results of `test-rpm.sh` for every target and major are in the record of the final checks of release 0.2.0 (`docs/dev/releases.md`); the runs recorded above are those of earlier trees. The libraries themselves load: `check-bundled.sh` starts a server of the installed package with pgaudit and pg_cron preloaded and uses them.

**Are the digests reproducible?** Within one builder, yes: the discovery build and the pinned build of every target and major gave the same files (the registry check passed), and the
two majors of one day agree. `check-reproducible.sh` (two builds without the Docker cache) on el9: PostgreSQL 18, commit `15415dcdfb`: the two packages are IDENTICAL (SHA-256 `5e8c4b834c5e33cb06b9a2aa8d50596e06f793c9bca1f6114acf3a6c95919414`), which includes the three extensions, so the digests held across two cold builds of one day. What is **not** pinned: the dnf packages of the builder
(gcc, binutils, glibc-devel, ...), which are the updates of the day the builder layer was made; a rebuilt builder on another day can give other bytes for a library, and
the second build then fails the registry check and the set has to be pinned again. The remedy (a dated mirror snapshot of the repositories, or exact NVRs for the compiler
packages) is described in `docs/dev/building-extensions.md` and is not done.

**Fedora.** The ABI guard probes the struct layouts with the compiler of the builder; the probe is now compiled with `-std=gnu17` (GCC 16's C23 default named `bool` differently in the debug
information and gave other digests for the same layouts than the pins made on Ubuntu). The pins (`extensions/abi/pg<major>-release.abi`) are the same for all targets.

(Which tree each number is from: el9 on both majors and fc45 on PostgreSQL 19 were built and tested again on the tree of `kingres-18` 5bd808d7ff (version 0.2.0, Go 1.27.4); their extension files had the same
digests as before, so the sets of el10 and fc44 were carried over, and their tests (and fc45 PostgreSQL 18) are those of the tree before that merge. 415 and 418 differ by the three checks that the new tree's
`test-rpm.sh` has more.)
## Other packages of the product

The spec and `make-rpm.sh` take in two further parts of the product.

- **`kingres-cli`** (a program that is not tied to a major). `build.sh` stages it at `/opt/kingres/bin/kingres-cli` and
  `build/man-pages.sh` writes its manual page `kingres-cli(1)`; `make-rpm.sh` links the binary into `/usr/bin` and lists the binary
  and the page ("HOOK: kingres-cli" in `make-rpm.sh`), as the Debian package does. If the project prefers a package of its own,
  the same place says how to take it out.
- **The upgrade helper** (phase 19, `kingres-upgrade-helper`). `build.sh` builds it for `rpm` (it sees `KINGRES_SKIP_SHLIBDEPS`) at
  `/opt/kingres/bin/kingres-upgrade-helper`; `make-rpm.sh` refuses a staged tree whose helper is not the `rpm` build, installs the units
  `kingres-upgrade.socket` and `kingres-upgrade@.service` (the files of `packaging/deb`, with `README.rpm` named in `Documentation=`) and
  the spec lists them. `%post` writes down the shipped keys (`keys record-shipped`), enables the socket on a first installation and on an
  upgrade from a version that had none, and starts it; it never restarts it (the helper can be the process that runs the upgrade). The socket
  is `root:kingres` 0660; `/var/lib/kingres-upgrade` is made by the unit and kept by an erase.
- **Third-party extensions** (pgvector, pg_cron, pgaudit) are part of this package, not packages of their own (ADR 0029; the Debian
  package and the image carry them the same way). `build.sh` builds them against the staged `pg_config` of the target, in the builder
  of that target, as the unprivileged user `kingres-ext`; the files are in `/opt/kingres/extensions/<project>/` with links in
  `/opt/kingres/lib/postgresql` and `/opt/kingres/share/postgresql/extension`, and `/usr/share/doc/kingres/extensions/<project>/` has
  the licence notice and text, the SBOM and the ABI digests. The preload list is written by `kingresd` (the extension registry), not by a
  package scriptlet. The licence tag of the package is unchanged: the three are under the PostgreSQL License.
  **Per-platform digests.** An extension compiled in the container of a target is a different binary from the one of the Debian package
  and from every other target's (another compiler, another glibc), so the registry (`kingres/extensions/extensions.yaml`) has **one digest
  set per platform and major**, keyed by the target name of `targets.txt` (`el9`, `el10`, `fc44`, `fc45`; `KINGRES_PLATFORM` in the builder).
  A target whose set is missing builds no extension, the package says so in `BUILD-INFO`, and `kingresd` refuses to switch the
  extensions on there (an empty set fails closed). To give a target its set, run the discovery build and pin the digests
  (`docs/dev/building-extensions.md`, "Pinning the digests"; for an RPM target the discovery build is
  `KINGRES_EXT_ALLOW_UNPINNED=1 build-rpm.sh --target T`, which writes `ext-digests-<project>-pg<major>.yaml` next to the package),
  then build again without the variable: the second build must pass the registry check. A package of a discovery build is marked and
  `make-rpm.sh` refuses to make one without `KINGRES_EXT_ALLOW_UNPINNED=1`. `release.sh` refuses a target whose set is missing (see
  `docs/dev/releases.md`).

## What is not included

Rocky Linux and RHEL themselves were not built or run (AlmaLinux and Fedora containers only); Fedora 43 and earlier, RHEL 8, CentOS Stream,
openSUSE, arm64 and a source RPM are not made; no repository (`dnf` repo metadata), no package signature (the checksums of the release
are signed, see [../README.md](../README.md), "Checking the files of a release"), no SELinux policy module, no firewalld service file.

## The optional packages (phase 16, release 0.5.0)

One spec makes five RPMs from one build: `kingres-pg<N>`, `kingres-pg<N>-plpython`, `-plperl`, `-jit` and `-devel` (which also provides `kingres-dev`). Each of the four requires `kingres-pg<N> = <version>-<release>` exactly, so the set is installed and upgraded together (`dnf install ./*.rpm` or `dnf upgrade ./*.rpm`); an optional package alone, or the main package alone while an optional one is installed, is refused by `dnf` and `rpm`. `-plperl` also requires `perl-interpreter`; `-devel` recommends `gcc` and `make`. The file lists are made by `make-rpm.sh` from `build/packages.manifest` through the staged trees `stage-plpython`, `stage-plperl`, `stage-jit` and `stage-dev` of `build.sh`; the main package `%exclude`s every one of them.

The main package starts or restarts the service once, in `%posttrans`, from a marker that `%pre` writes to `/run/kingres-rpm-state` (`install`: first install, start; `active`: the service ran, restart once so that the new binaries and all optional packages are taken up together; `stopped`: leave it stopped). An optional package never touches the service, so a transaction that installs only `-jit` restarts nothing. The test is `test/test-optional-packages.sh --kind rpm`.
