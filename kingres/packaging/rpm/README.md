<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# KingresDB RPM packages (RHEL 9 family)

The RPM of KingresDB for AlmaLinux 9 and Rocky Linux 9 (amd64), one per PostgreSQL major. It is the Debian
package ([../deb](../deb)) in RPM form: the same staged tree of `build/build.sh`, the same layout under
`/opt/kingres`, the same unit, settings, users and behaviour. The packaging README ([../README.md](../README.md))
describes the product's packaging as a whole; this file is about what is specific to the RPM.

| File | What it is |
|---|---|
| `kingres.spec` | The spec. One file for both majors; the major and the versions come in as macros |
| `make-rpm.sh` | Assembles the package root from the staged tree and runs `rpmbuild` (twin of `deb/build-deb.sh`); runs on the RHEL 9 family |
| `Dockerfile`, `Dockerfile.dockerignore` | The builder: `build.sh` and `make-rpm.sh` on AlmaLinux 9, pinned by digest, then an `out` stage that holds only the result |
| `build-rpm.sh` | The entry point on the build machine: snapshot of a commit, then the Docker build (twin of `docker/build-image.sh`) |
| `README.rpm` | The administrator's notes the package installs as `/usr/share/doc/kingres/README.rpm` (twin of `README.Debian`) |
| `rpmlintrc` | The rpmlint messages that are accepted, each with its reason |

## Names

| | PostgreSQL 18 | PostgreSQL 19 |
|---|---|---|
| Package | `kingres-pg18` | `kingres-pg19` |
| File | `kingres-pg18-<version>-<revision>.el9.x86_64.rpm` | `kingres-pg19-<version>-<revision>.el9.x86_64.rpm` |
| Provides | `kingres`, `kingres-pg-major = 18` | `kingres`, `kingres-pg-major = 19` |
| Conflicts with | `kingres-pg19` | `kingres-pg18` |

`<version>` is `kingres_version` of `meson.build` (`0.1.0`; a `-` in it becomes `~`, so `0.2.0-rc1` is
`0.2.0~rc1` and sorts before `0.2.0`); `<revision>` is the RPM release number (1 for the first build of a
version, `--revision N`), followed by the dist tag `.el9`.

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

## Built on, tested on

The base is `almalinux:9` pinned by digest, `sha256:02df05719ef287ebd0df0a1eedb9172a00bd70703aed7b25660e426b8e0d6047`
(the AlmaLinux 9 image of 2026-11-16), in `Dockerfile` (builder) and `test/Dockerfile.systemd-rpm` (test host).
AlmaLinux 9 is binary compatible with Rocky Linux 9 and RHEL 9; only AlmaLinux 9 was built and tested. The
dnf packages are not pinned: they are that release's updates. A binary built on Ubuntu 24.04 (glibc 2.39)
does not run here (glibc 2.34), which is why the RPM is built in this builder and not repackaged from the
Debian build. Build packages come from the distribution only: BaseOS, AppStream and CRB (the developer
repository of the same distribution, for `meson`, `ninja-build` and `liburing-devel`); no EPEL. The pinned Go
and Node.js of the recipe are downloaded and checked by SHA-256 as for the other artifacts.

## Building

```
kingres/packaging/rpm/build-rpm.sh --rev kingres-18 --out ~/out18       # kingres-pg18-0.1.0-1.el9.x86_64.rpm
kingres/packaging/rpm/build-rpm.sh --rev kingres-19 --out ~/out19 --revision 2
```

The build needs Docker with BuildKit and network access to the distribution's repositories, the Go and Node
download sites, the npm registry and the Go module proxy (as the image build). The only input is the
snapshot of the commit (`git archive`), so uncommitted work is never built; `--context DIR` takes a snapshot
you made. The output directory gets the package, `dependencies.txt` (the requires, provides and conflicts that
rpm computed), `rpmlint.txt`, `BUILD-INFO` and `SHA256SUMS`. The build stops when `rpmlint` reports an
error. `release/release.sh` calls it for both majors and copies only the package into the release.

**Reproducible, for one state of the builder.** The time of every file and of the build is the commit time (`SOURCE_DATE_EPOCH`
is passed into the build, `source_date_epoch_from_changelog` is 0 so the date of the spec changelog does not replace it, and
`test-rpm.sh` checks that the installed package's `BUILDTIME` is the `SOURCE_DATE_EPOCH` of its `BUILD-INFO`), the build host is a fixed
name, owners are root, the payload compression is fixed and the paths of the build are fixed (`/src`, `/work`). Two builds of the
same commit with the same builder image and the same dnf packages (gcc, glibc-devel, binutils, rpm-build, xz) gave the same package:
`check-reproducible.sh` builds twice without the Docker cache and compares the files with `cmp` (PG18, 2026-11-28, commit `34ef8d574e` of branch `rpm`: identical, SHA-256
`4015c517550ce76e6d92b1e55a0df10a57777a1e6e74183d71fcbb972563f672`; PG19, 2026-11-28, the `kingres-19` tree with this packaging: identical, SHA-256 `89c2b40acdf453db90f9ccd3c705d07cda82cedcd816e8c53cc98139fef15aa2`). In both runs the build time in the package was the commit time. The dnf packages are the updates of AlmaLinux 9 at the time of the build and are **not pinned** (an exact-version
list would stop working when the mirrors drop those versions), so the same commit built a month later may give a different `postgres`
or a different package; the proof is for one state of the builder, not for all time.

## What the package does

Layout, service, settings, users and directories are those of the Debian package ([../README.md](../README.md),
"Installed layout") with these differences, which RPM makes necessary or conventional:

| | Debian package | RPM |
|---|---|---|
| Dependencies | `dpkg-shlibdeps` list, `adduser`, `init-system-helpers`, `tzdata` | rpm's own list from the programs (libraries of BaseOS and AppStream: `libicu`, `openssl-libs`, `lz4-libs`, `libzstd`, `readline`, `zlib`, `libxml2`, `libuuid`, `liburing`, `numactl-libs`, `systemd-libs`), `tzdata`, `systemd`, `shadow-utils` for the user. The private `libpq` of `/opt/kingres/lib` is neither provided nor required |
| Settings files | conffiles | `%config(noreplace)`: your changes survive an upgrade; a changed default is written as `*.rpmnew` |
| `/var/lib/kingres` | made by `postinst`, not shipped | owned by the package (`%dir`, 0750 `kingres:kingres`) so that rpm gives it the owner and the SELinux label; its contents are not |
| Service user | `adduser --system`, shell `/usr/sbin/nologin`, next free system id | `useradd -r`, shell `/sbin/nologin`, home `/var/lib/kingres`, next free system id (no fixed uid or gid, as in the deb; `README.rpm` says to `chown` data copied to another host) |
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

What is needed, from the policy of the distribution (`selinux-policy-targeted` 38.1.86 of AlmaLinux 9, read with
`sesearch` and `file_contexts`, not by running a system in enforcing mode):

- **File contexts.** The policy labels `/opt/(.*/)?bin(/.*)?` `bin_t`, `/opt/(.*/)?lib(/.*)?` and `/opt/.*\.so` `lib_t`,
  and `/var/lib(/.*)?` `var_lib_t`. rpm sets the labels when it installs the files (and the data directory, which the
  package owns). No `semanage fcontext` is needed.
- **Domain.** `systemd` (`init_t`) running a `bin_t` file has the rule `type_transition init_t bin_t:process
  unconfined_service_t`. So `kingresd`, and the `pg_ctl` and `postgres` it starts (also `bin_t`, no transition),
  run in `unconfined_service_t`, which is allowed to bind and connect on every port (`corenet_unconfined_type`).
  The unit has `NoNewPrivileges=yes`, so `init_t` also needs `process2 { nnp_transition nosuid_transition }` on `unconfined_service_t`:
  `sesearch -A -s init_t -t unconfined_service_t -c process2` on that policy prints `allow init_t unconfined_service_t:process2 { nnp_transition nosuid_transition }`,
  and `allow unconfined_service_t bin_t:file entrypoint` is there. **No port rule (`semanage port`) and no policy module are needed**, and none is shipped.
- **Ports.** 8091 (panel and REST API), 8092 (server-to-server API), 5432 (database), or what `kingresd.json`
  and `kingresd.env` say, are open for this domain. The firewall is separate: `README.rpm` shows the `firewall-cmd`
  lines; the package opens nothing.

**Not verified by running.** The kernel of the machine the tests ran on (WSL2) has no SELinux, so the service was never
started with SELinux enforcing, and the labels above were not read from an installed system. If an installation
reports an AVC denial of `kingresd` or `postgres`, that is a defect of this analysis: report it with
`ausearch -m avc`. A confined policy of its own (`kingresd_t`, `postgresql_exec_t`-style) is future work.

## rpmlint

`rpmlint` (1.11, `-f rpmlintrc`) runs in the build; its output is in `rpmlint.txt` next to the package. The filtered
messages and why:

| Message | Why it is accepted |
|---|---|
| `dir-or-file-in-opt` (error) | The product is one self-contained tree under `/opt/kingres`, next to the distribution's PostgreSQL (the lintian override of the Debian package) |
| `binary-or-shlib-defines-rpath` (error), `postin-without-ldconfig`, `postun-without-ldconfig` (errors) | The programs and modules find the private `libpq` through their RUNPATH `/opt/kingres/lib`, so it never shadows the distribution's `libpq`; the directory is not on the ldconfig path on purpose |
| `statically-linked-binary` (error) | `kingresd`, `kingres-watchdog` and `kingres-verify` are static Go programs on purpose |
| `shared-lib-without-dependency-information` (error), `library-not-linked-against-libc` (warning) | PostgreSQL loadable modules are not linked against libc; the server that loads them provides it |
| `non-readable /etc/kingres/kingresd.env` (error) | The file may hold secrets: root only, 0600 |
| `non-standard-dir-perm /var/lib/kingres` (error) | The directory holds the setup token, the CA key and the databases: 0750 |
| `invalid-license` (warning) | rpmlint 1.11 knows only the old license names; the tag is the SPDX expression `AGPL-3.0-only AND PostgreSQL` |
| `spelling-error ... timepart`, `crypto-policy-non-compliance-openssl` (warnings) | `kingres_timepart` is an extension name; PostgreSQL's own `ssl_ciphers` setting is the administrator's |

With the filters rpmlint reports 0 errors and 0 warnings. `rpmbuild` itself prints "absolute symlink" notes for the links into
`/opt/kingres/bin`; they are meant (the targets are in the same package).

## Tests

`test/test-rpm.sh --rpm FILE --other-rpm FILE [--upgrade-rpm FILE]` mirrors `test/test-deb.sh` in a clean AlmaLinux 9
container with systemd as PID 1 (`test/Dockerfile.systemd-rpm`, image `kingres-rpm-test:systemd`); see the header of the
script and [../README.md](../README.md), "Tests of the artifacts". `test/test-modules.sh --rpm FILE` checks that
`pg_stat_statements` and `plpgsql` are in a package. `test/test-release.sh` covers the RPM part of the release script with
stand-ins.

## Other packages of the product

The spec and `make-rpm.sh` leave two places for work that others are doing.

- **`kingres-cli`** (a program that is not tied to a major). When `build.sh` stages `bin/kingres-cli`, `make-rpm.sh` links it into
  `/usr/bin` and lists it ("HOOK: kingres-cli" in `make-rpm.sh`), and lists its manual page when `build/man-pages.sh` wrote one
  (the `man_page kingres-cli 1 ...` call of the CLI branch belongs in `write_man_pages` there, not in `deb/build-deb.sh`, which no longer has the page code). So the CLI
  needs, from its owner: the staged binary at `/opt/kingres/bin/kingres-cli` (a line next to the `kingresd` build in `build.sh`),
  and its manual page. If the project prefers a package of its own, the same two places say how to take it out.
- **Third-party extensions** (pgvector, pg_cron, pgaudit, ...) are separate packages of a major, `kingres-pg<major>-<name>`
  (`kingres-pg18-pgvector`), with `Requires: kingres-pg-major = <major>` and files only under `/opt/kingres/lib/postgresql` and
  `/opt/kingres/share/postgresql/extension`, never a file of this package. They are built against the same
  builder (AlmaLinux 9, the staged `pg_config`) so that the ABI matches; the builder image of `Dockerfile` is the place to take the
  build tools from. The preload list is written by `kingresd` (the extension registry), not by a package scriptlet.

## What is not included

Rocky Linux 9 and RHEL 9 were not built or run (AlmaLinux 9 only); RHEL 8, RHEL 10, arm64 and a source RPM are not made; no
repository (`dnf` repo metadata), no package signature (the checksums of the release are signed, see
[../README.md](../README.md), "Checking the files of a release"), no SELinux policy module, no firewalld service file.
