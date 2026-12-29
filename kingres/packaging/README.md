<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# KingresDB packaging

"One package: install it and the node has everything"
([architecture](../docs/architecture.md), section "One package, and a panel on
every node"). This directory builds the product from the repository and turns
it into a container image, a three-node development cluster and a Debian
package, and tests each of them.

| Artifact | Where | What it is |
|---|---|---|
| Release build recipe | `build/` | One script (`build.sh`) from a clean source snapshot to a staged installation tree under `/opt/kingres`; builds either PostgreSQL major, which it reads from the source it is given |
| Container image | `docker/Dockerfile`, `docker/build-image.sh` | `kingres:<version>-pg18` or `kingres:<version>-pg19`: minimal Ubuntu 24.04, non-root, `kingresd` as the entry point, health check, starts uninitialized |
| Development cluster | `docker/compose.yaml`, `docker/tokens.sh` | Three nodes of one image (one major), one network, fixed names, published panel ports, volumes |
| Debian package | `deb/` | `kingres_<version>+pg18-<revision>_amd64.deb` or `kingres_<version>+pg19-<revision>_amd64.deb` with the `kingres.service` unit |
| Debian 12 and 13 packages (0.4.0) | `deb/targets.txt`, `deb/Dockerfile`, `deb/build-deb-target.sh` | `kingres_<version>+pg18-<revision>+deb12_amd64.deb` and `...+deb13_amd64.deb` (and `pg19`), each built in a container of that release; see [Debian 12 and 13 packages](#debian-12-and-13-packages) |
| RPM package | `rpm/` | `kingres-pg18-<version>-<revision><dist>.x86_64.rpm` or `kingres-pg19-...` per target: `.el9`, `.el10` (AlmaLinux, Rocky, RHEL), `.fc44`, `.fc45` (Fedora), each built in Docker in a container of that target; see [rpm/README.md](rpm/README.md) and [The RPM package](#the-rpm-package) |
| Artifact tests | `test/` | Image, compose and package tests (the package tests run systemd in a container); each is run once per major |
| Where the checks run | developer machines | Every check of this directory runs on a developer's machine (see [Tests of the artifacts](#tests-of-the-artifacts)); no CI workflow of this project exists, runs or is published on GitHub, by decision of the project owner |
| Release script | `release/release.sh` | Checks the two product branches, requires the record of the final checks, builds the Debian package, the Debian 12 and 13 packages, the RPM and the image per major, writes the checksums in signed parts (`kingres-SHA256SUMS-<part>` with a note each, signed by the release key, `--key-file`) and the release notes and prepares (never pushes) the two tags; see [../docs/dev/releases.md](../docs/dev/releases.md), "The release script" |

## One release per PostgreSQL major

KingresDB is released for PostgreSQL 18 and for PostgreSQL 19
([../docs/dev/releases.md](../docs/dev/releases.md)); the product branches are
`kingres-18` (PostgreSQL 18.7) and `kingres-19` (PostgreSQL 19.0, released 2026-11-16; the branch was on 19rc2 before),
with the same KingresDB directories. The packaging builds
either from **the source it is given**; the major is never typed a second time:

- `build/source-info.sh SRC` reads `kingres_version` and the version of the
  `project()` call of `SRC/meson.build` (`18.7`, `19.0`), derives the major (the
  leading integer, which must be 18 or 19) and the names below. `build.sh`,
  `docker/build-image.sh` and the tests all use it, and `build.sh` checks the
  result against the server it built (`PG_MAJORVERSION`, `postgres --version`).
- The Dockerfile refuses to build when the build arguments it is given
  (`VERSION`, `PG_VERSION`, `PG_MAJOR`, which `build-image.sh` takes from the same
  tree) differ from what the recipe found.

| Thing | PostgreSQL 18 | PostgreSQL 19 |
|---|---|---|
| Debian package | `kingres_0.1.0+pg18-<revision>_amd64.deb` | `kingres_0.1.0+pg19-<revision>_amd64.deb` |
| RPM (one per target: `.el9`, `.el10`, `.fc44`, `.fc45`) | `kingres-pg18-0.1.0-<revision><dist>.x86_64.rpm` | `kingres-pg19-0.1.0-<revision><dist>.x86_64.rpm` |
| Image | `kingres:0.1.0-pg18` | `kingres:0.1.0-pg19` |
| `share/BUILD-INFO` | `PostgreSQL: 18.7 (major 18)` | `PostgreSQL: 19.0 (major 19)` |
| Image labels | `org.kingres.postgresql.major=18`, `.version=18.7`, `org.opencontainers.image.version=0.1.0-pg18` | the same with 19 and `19.0` |

`kingres:<version>` without a suffix is not produced.

`<version>` is `kingres_version` in the top-level `meson.build`, set in the commit that is tagged (0.6.1 was set on the maintenance branches `kingres-18-0.6` and `kingres-19-0.6`; 0.6.0, 0.5.6, 0.5.5, 0.5.4, 0.5.3, 0.5.2, 0.5.1 and 0.5.0 were set on the main branches `kingres-18` and `kingres-19`; 0.4.1 was set on the maintenance branches `kingres-18-0.4` and `kingres-19-0.4`; 0.4.0 was set on the main branches `kingres-18` and `kingres-19`, and the maintenance branches `kingres-18-0.4` and `kingres-19-0.4` are at its tag commits; 0.3.1 was set on the maintenance branches `kingres-18-0.3` and `kingres-19-0.3`, which are the source of the 0.3 patch releases; 0.3.0 was set on the main branches `kingres-18` and `kingres-19`, and the maintenance branches were made at its tag commits; 0.2.3 was set on the 0.2 maintenance branches; 0.1.0 was the first release). If it changes, every file name, tag, label and command below that names `0.1.0` stands for the new value; the numbers of the runs further down are the versions that were built then.

### Checking the files of a release

Since 0.1.1 (made with the tools of `kingres-18`), `release/release.sh` signs the checksums of the packages and
images with the release key of the verifier (`kingres/verifier`), in the same signed note format.
A signed note holds at most 32 lines of text (a limit of the format that is not raised, so that the verifiers already published check every release),
so **from 0.5.0 the checksums are several files**, each a self-contained sums file with its own signed note, split by major and by kind;
up to 0.4.1 there was one `kingres-SHA256SUMS` with its `.note`. A release page of a tag holds these files, next to the packages and images of its major
(both majors' parts are on both pages):

| File | What it is |
|---|---|
| `kingres-SHA256SUMS-pg18-deb`, `-pg18-rpm`, `-pg18-image` and the same three for `pg19` | one line per file of that major and that kind, by the plain name of the file (`kingres_0.6.0+pg18-1_amd64.deb`, `kingres-pg18-0.6.0-1.el9.x86_64.rpm`, `kingres-0.6.0-pg18-image.tar.gz`), so that `sha256sum -c --ignore-missing kingres-SHA256SUMS-pg18-deb` works in the folder that holds the downloaded files you have; a part with no files (a release without images) is not made |
| `kingres-SHA256SUMS-manifest` | one line: the upgrade manifest `kingres-upgrade-<version>.json` |
| `<each of them>.note` | the signed note over exactly that text, signed with the release key |

Every file of the release is in exactly one part. The verifier's own files are on the same page under other names (`kingres-verify-SHA256SUMS`,
`kingres-verify-SHA256SUMS.note`, see its README), so no name is used twice. Check a file you
downloaded with a verifier you already trust and the release key you got from the documentation, not
from the download, against the part that lists it:

```
kingres-verify release verify --sums kingres-SHA256SUMS-pg18-deb --note kingres-SHA256SUMS-pg18-deb.note \
    --key <release key> --binary kingres_0.6.1+pg18-1_amd64.deb
```

The loop that checks every part with every file you have is in [../verifier/README.md](../verifier/README.md) ("The files of the product use the same key and the same command").
`--binary` takes any file by its name (the line of the sums with that name is used; `--name` names
a renamed file), so it checks a package or an image the same way it checks a verifier binary.
Only the checksums are signed: the packages and images are not, and the product's sums have no
`RELEASE` file. 0.1.0 itself was published with an unsigned `SHA256SUMS` whose lines carry the
directory (`pg18/...`); it cannot be checked with `release verify`.

Target: Ubuntu 24.04, amd64. Everything below was run on Windows 11 with WSL2
(Ubuntu 24.04, Docker Engine installed inside the distribution); see
[What was run](#what-was-run).

## What the package contains

- The PostgreSQL based server of the major that was built (18.7 or 19.0: `postgres`,
  `initdb`, `pg_ctl`, ...), its client programs, the contrib modules whose build options are on (not `sepgsql`, which needs `-Dselinux`; `xml2` is built without libxslt, so its XSLT function is compiled out), and the five
  KingresDB extensions: `kingres_columnar`, `kingres_ledger`, `kingres_shard`,
  `kingres_sketch` and `kingres_timepart` (`share/BUILD-INFO` lists them and
  their versions; the build stops when an extension of the source tree is not
  in the staged tree, or when a `--x.y.sql` or `--x--y.sql` script of it is
  missing from the staged tree or from the `DATA` list of its Makefile). This
  release carries `kingres_shard` 0.15, `kingres_ledger` 0.3, `kingres_sketch`
  1.0, `kingres_timepart` 0.6 and `kingres_columnar` 0.2, with every install
  and update script of each (an instance made by an earlier package updates
  with `ALTER EXTENSION ... UPDATE`: tested from `kingres_shard` 0.6 and 0.7,
  `kingres_ledger` 0.1, `kingres_timepart` 0.1 and `kingres_columnar` 0.1).
  `kingres_columnar` needs `shared_preload_libraries = 'kingres_columnar'` to
  write (it registers a WAL resource manager). **What the product preloads
  is described in
  [The preload of `kingres_columnar`](#the-preload-of-kingres_columnar).** In
  short: since phase 12 `kingresd` preloads `kingres_shard,kingres_ledger,kingres_columnar,pg_stat_statements,kingres_ldap_password`
  (`instance.PreloadLibraries`; an instance made by an earlier package gets the new list when
  `kingresd` starts and the instance is restarted); without the preload `CREATE EXTENSION` works,
  a columnar table can be read, and creating one, a write, and the conversion of a
  partition to columnar storage by `kingres_timepart` are refused with a message
  that names `shared_preload_libraries`. `kingres_shard` and `kingres_ledger`
  are preloaded too; `kingres_sketch` and `kingres_timepart` need no preload.
- Two modules of PostgreSQL that the product relies on, `pg_stat_statements` and
  `plpgsql`, are part of the contrib modules that are built and of the server and are shipped
  for both majors without any extra step: `build.sh` builds with meson, which builds
  every contrib module whose build option is on and PL/pgSQL (`-Dselinux=disabled` leaves out `sepgsql` and `-Dlibxslt=disabled` the XSLT function of `xml2`; read from `contrib/sepgsql/meson.build` and `contrib/xml2/xslt_proc.c`, not from a package listing), and the
  deb and the image take the whole staged tree. `build.sh` also **stops** when the
  control file, an install script or the library (`pg_stat_statements.so`,
  `plpgsql.so`) of either is missing from the staged tree. `test/lib.sh`
  (`check_postgres_modules`, run by `check_extension_files` for the package, the image
  and the compose test) checks the same files in the installed tree, and
  `test/test-modules.sh --deb FILE | --tree DIR` checks a package file or a tree
  without docker (it reads file lists only). The library of `pg_stat_statements` is
  preloaded by every instance (see the preload above); every database that `kingresd`
  makes carries the extension; `flow_check_extensions` checks the preload, that the
  view answers in `postgres`, and a plpgsql function.
- `kingresd`: one static Go binary with the web panel embedded, and
  `kingres-watchdog`, the lease watchdog next to it, and `kingres-backup`, the archive and restore
  helper of backup and restore (phase 22), in the same directory (`/opt/kingres/bin`).
- `kingres-upgrade-helper` (phase 19): the root-owned helper that installs a signed set of packages for the console upgrade. Built by `kingres/verifier/scripts/build-helper.sh` (the reproducible flags of the verifier; `-X main.packageManager=dpkg` for the Debian package, `rpm` for the RPM, chosen by `build.sh` from `KINGRES_SKIP_SHLIBDEPS`), shipped with `kingres-upgrade.socket` and `kingres-upgrade@.service` (`packaging/deb/`, the RPM takes the same files). The image does not carry it (`KINGRES_NO_UPGRADE_HELPER=1` in the Dockerfile).
- `kingres-verify`: the standalone ledger verifier, when `kingres/verifier/go.mod`
  exists in the source tree (the build has a marked hook and skips it
  otherwise). It is a copy for convenience: `README.Debian` and the manual page say that an
  auditor must not rely on a verifier that came from the cluster it checks, and name
  `kingres-verify release verify` and the release key as the way to check a verifier (see
  `kingres/verifier/README.md`, "Releases, and how a third party gets the verifier").
- The systemd unit `kingres.service` and default configuration (package only). The unit sets
  `LimitCORE=0`: `kingresd` can hold the ledger signing key in memory, and a core file would
  write it to disk. `build-deb.sh` refuses a unit without that line, and the tests check it.
- The bundled third-party extensions **pgvector** (the extension `vector`), **pg_cron** and **pgaudit**, in the same package, in the RPMs of all four targets (el9, el10, fc44, fc45: [rpm/README.md](rpm/README.md), "The bundled extensions in the RPMs") and in the image: see
  [Bundled third-party extensions](#bundled-third-party-extensions).

Not included: see [What is not included](#what-is-not-included).

## Bundled third-party extensions

Phase 15 ([design](../docs/design/extension-management-phase15.md), [ADR 0029](../docs/adr/0029-third-party-extensions-come-from-a-registry-and-are-installed-cluster-wide.md)):
the extensions that the registry lists as `bundled` ship **inside the main package (the Debian package and each RPM) and the image**, and `kingresd` only checks their files against the SHA-256 of the registry
before it switches one on (`KE009`). There is **no separate package and no separate image** for them, and no overlay file (the design dropped it); PostGIS, when it comes, is a
second package that is pinned to the exact KingresDB version. The first list, approved by the owner on 2026-11-25, is **pgvector 0.8.7**, **pg_cron 1.6.8** and **pgaudit**
(18.1 for PostgreSQL 18, 19.0 for PostgreSQL 19); all three are under the PostgreSQL License. How they are built, how a version changes and what the registry says is in
[../docs/dev/building-extensions.md](../docs/dev/building-extensions.md); the scripts are in `extensions/`.

| What | Where in the package and the image |
|---|---|
| the library, the control file, the install and update scripts | `/opt/kingres/extensions/<project>/<file>` (`<project>` is `pgvector`, `pg_cron`, `pgaudit`): the one copy, root-owned, read-only. This is the folder whose files `kingresd` hashes (`$extdir` of the registry) |
| where PostgreSQL finds them | links `lib/postgresql/<library>.so` and `share/postgresql/extension/<file>` to the files above |
| licence notice, licence text, SBOM (CycloneDX 1.5), ABI digests | `/usr/share/doc/kingres/extensions/<project>/{NOTICE,LICENSE,sbom.cdx.json,abi.txt}`; the Debian `copyright` file has a stanza for each extension |
| what `BUILD-INFO` says | the line `bundled third-party extensions: pg_cron 1.6.8 (PostgreSQL), pgaudit 18.1 (PostgreSQL), pgvector 0.8.7 (PostgreSQL)` |

- **The build** (`build/build.sh`, step "bundled third-party extensions") calls `extensions/build-all.sh` after it has staged the server and **before** it prunes the headers and the PGXS kit
  (which the build of an extension needs), builds each recipe of `kingres/extensions/<project>/` from its pinned upstream release against the staged `pg_config` (the ABI of KingresDB, not of
  stock PostgreSQL; an ABI guard pins the struct layouts), and then checks the staged tree against the registry: a file with another digest, a missing file and a file that no entry lists each
  fail the build. Network access is needed once per archive, to the official release URL; `KINGRES_EXT_CACHE=DIR` keeps the archives (each is checked again against its pinned SHA-256).
- **Reproducibility, the compiler and one build.** The files do not depend on the work directory (tested: three work directories of different length, same SHA-256), only on the pinned source, the headers
  of the build and the compiler and linker. The builder stage of the image takes its packages from a **dated snapshot** of the Ubuntu archive (`UBUNTU_SNAPSHOT`), next to the base image digest; moving the date is a
  reviewed change followed by new digests. The image build is **the** build of the extension files, and the Debian package is made from the same files (`extensions/extract-from-image.sh`, then
  `build/build.sh --prebuilt-extensions DIR`, which stages them and still checks them against the registry), so the package and the image carry the same bytes. The registry keeps its digests per platform
  (`ubuntu2404-amd64` by default; an RPM adds `el9`; a server checks the set of the platform line of its BUILD-INFO, and an empty set fails closed).
- **Who builds, and tests.** In the image build the extension step runs as the unprivileged user `kingres-ext` (not root), without a network where the kernel allows a user namespace, and the regression tests of
  each extension run in that step as that user. `KINGRES_EXT_ALLOW_UNPINNED` (the only way to build when the digests differ) is marked in BUILD-INFO, in the SBOM and in the image label, and refused by `check-bundled.sh` and `release.sh`.
- **Check of an artifact**: `extensions/test/check-bundled.sh --tree DIR | --deb FILE | --image IMAGE` compares every listed file with the registry, checks the links, the documents and the SBOMs, and
  (tree and image) starts a throw-away server with the libraries preloaded and uses the three extensions (an HNSW index scan, a pg_cron job, an audit line).
- **Runs.** Under [What was run](#what-was-run): the build of the three extensions on both majors, the image checks and the matrix.

## Build

### Requirements

An unprivileged Linux user (Ubuntu 24.04), the packages of
`kingres/dev/setup-ubuntu.sh` plus `libsystemd-dev libxml2-dev liburing-dev
libnuma-dev uuid-dev dpkg-dev file`, and the pinned Go and Node.js of
`build/versions.env`:

```
build/toolchain.sh ~/toolchain          # downloads, verifies the SHA-256, unpacks
export PATH=~/toolchain/go/bin:~/toolchain/node/bin:$PATH
```

The recipe refuses other Go/Node versions (override: `KINGRES_ALLOW_TOOL_MISMATCH=1`,
and the result is then not "the" release). On WSL put the Linux tools first on
`PATH`: the recipe stops if `go` resolves to a Windows program under `/mnt`.

### The recipe

```
build/build.sh [--rev REV] [--overlay PATH]... [--work DIR] [--prefix /opt/kingres]
```

`REV` is a commit or a product branch: `--rev kingres-18` builds PostgreSQL 18.7
with KingresDB, `--rev kingres-19` builds PostgreSQL 19.0 with KingresDB. The
recipe is the same; the major is the one of the tree (`build/source-info.sh`).
Always build from a branch or commit, never from a working tree that holds
unfinished work.

1. `snapshot.sh` exports `REV` (default `HEAD`) with `git archive`, so uncommitted
   work is never built. `--overlay PATH` copies files from the working tree over
   the snapshot (used to test packaging files that are not committed yet; the build
   info then says `+overlay`). `--src DIR` builds an existing clean tree instead
   (the Dockerfile does).
2. **Server**: `meson setup` as a release build, `ninja`, `meson install` with
   `DESTDIR` into `WORK/stage`, stripped.
3. **Panel**: `npm ci`, `npm run build` (type-check and vite), copied into
   `kingres/control-plane/internal/webui/dist`, the directory `kingresd` embeds.
4. **Go**: `kingresd` and `kingres-watchdog` with `CGO_ENABLED=0 go build -trimpath
   -buildvcs=false -buildmode=pie -ldflags "-s -w -X main.version=<version> -X main.commit=<commit>"`,
   `GOTOOLCHAIN=local` (no toolchain downloads) and `-mod=readonly` (the locked
   `go.sum` must be complete). `kingres-verify` is built by
   `kingres/verifier/scripts/build-one.sh`, the one script that holds the reproducible flags of
   the verifier (no PIE, no build id), so the installed copy is the same bytes as the
   `kingres-verify-linux-amd64` file of a release of the same version made with the same Go
   release; `share/BUILD-INFO` records its SHA-256.
5. Checks that the tree says the same as the server it built (major and
   version), and that every `contrib/kingres_*` extension (control file, install
   script for its default version, and the library when the control file names
   a module) is in the staged tree. It copies the text of the AGPL and the two
   dependency lists to `WORK/info/doc`, from which the package and the image
   take their documentation.
6. Computes the run-time package dependencies with `dpkg-shlibdeps`
   (`WORK/info/shlibs.depends`; the image and the package both use it), checks
   the staged tree (programs, no assertions, full RELRO and `BIND_NOW`, static
   `kingresd`), writes `share/BUILD-INFO` (the KingresDB version, the PostgreSQL
   version and major, the extensions, the commit, versions of Go, Node, npm,
   meson, ninja, gcc and glibc, all meson options), the files `version`,
   `pg-version`, `pg-major` and `extensions` of `WORK/info`, and the `SHA256SUMS`
   of every staged file.

The version is read from `kingres_version` in `meson.build` and embedded in
`kingresd` and `kingres-verify`; the staged tree and the package carry it.
The development files (headers, the PGXS kit, `libpq.so`, the static `libpgcommon` and `libpgport`) are the package `kingres-dev` (RPM: `kingres-pg<N>-devel`) from release 0.5.0; `libpq.a`, `libecpg` and `ecpg` are not in any package.

**Meson options and why** (the full list with reasons is in the header of
`build/build.sh`):

| Option | Why |
|---|---|
| `--buildtype release`, `-Dcassert=false` | optimized (-O3), assertions off; developer scripts keep `debugoptimized` + `cassert=true` and are untouched |
| `-Dtap_tests=disabled`, `-Ddocs=disabled` | tests and documentation are not part of the product |
| `-Dicu`, `-Dssl=openssl`, `-Dlz4`, `-Dzstd`, `-Dreadline`, `-Dzlib` `=enabled` | the features an installed server needs: ICU collations, TLS, compression, psql line editing |
| `-Dsystemd=enabled` | `sd_notify` support (the option exists) |
| `-Dlibxml`, `-Duuid=e2fs`, `-Dliburing`, `-Dlibnuma` | SQL/XML, `uuid-ossp` from libuuid, `io_uring` I/O method, NUMA views |
| `-Dsystem_tzdata=/usr/share/zoneinfo` | time zone rules come from the OS `tzdata` package (package depends on it) |
| `-Dgssapi`, `-Dldap`, `-Dpam` `=enabled` | authentication by Kerberos, LDAP and PAM from release 0.3.0 (owner decision of 2026-12-03); run-time dependencies on `libgssapi-krb5`, `libldap`, `libpam` (found by `dpkg-shlibdeps` and `rpm`); `share/BUILD-OPTIONS` says so and `build.sh` checks that `bin/postgres` links the three libraries |
| `-Dselinux`, `-Dlibcurl`, `-Dlibxslt`, `-Dnls`, `-Dpltcl` `=disabled` | not in the product: each adds a run-time dependency and attack surface not needed yet (`-Dllvm`, `-Dplperl` and `-Dplpython` are on from 0.5.0, in their own packages) |
| `--libdir lib` | libraries in `<prefix>/lib`, the same in every container |
| `-Dc_link_args=['-Wl,-z,relro,-z,now']` | full RELRO and immediate binding |
| rpath (default on) | binaries find `libpq` in `/opt/kingres/lib` without `ld.so` configuration |

Reproducibility: pinned toolchain checksums, `npm ci`, locked Go modules,
`-trimpath`, `SOURCE_DATE_EPOCH` = commit time, fixed archive options. Two builds
of the same commit in the same work directory gave bit-identical packages
(same SHA-256). Build paths do appear in a few server binaries, so a different
`--work` path gives a different `postgres`; the image build always uses `/src`
and `/work`. Network access is needed for `npm ci` and `go mod download` only.

## Container image

The images of the releases are public on Docker Hub as `kingres/kingres:<version>-pg18` and `kingres/kingres:<version>-pg19` (and `latest-pg18`, `latest-pg19`, which follow the newest release; there is no tag without the major): `docker pull kingres/kingres:0.1.1-pg18`. Each is the image of the release archive; its label `org.opencontainers.image.revision` is the commit of the tag. The install guide ([../docs/guide/install.md](../docs/guide/install.md), "From a container image") has the details. Use 0.1.1: 0.1.0 has a known wrong answer of the pushdown of some outer joins.

```
# one image per major, from a product branch (a clean snapshot is made):
kingres/packaging/docker/build-image.sh --rev kingres-18     # kingres:0.1.0-pg18
kingres/packaging/docker/build-image.sh --rev kingres-19     # kingres:0.1.0-pg19
docker run -d --name kingres --stop-timeout 120 \
  -p 127.0.0.1:8091:8091 -p 127.0.0.1:5432:5432 \
  -v kingres-data:/var/lib/kingres kingres:0.1.0-pg18
docker exec kingres cat /var/lib/kingres/setup-token      # the one-time token
```

On Windows, Git Bash rewrites the path argument of `docker exec` into a Windows path (`cat: 'C:/Users/.../Git/var/lib/kingres/setup-token': No such file or directory`):
use `MSYS_NO_PATHCONV=1 docker exec kingres cat /var/lib/kingres/setup-token` or `//var/lib/kingres/setup-token`.
PowerShell and CMD need no change, but there `docker run` goes on one line (or uses a backtick, not a backslash, at
the end of a line) and `docker load -i <file>.tar.gz` reads the archive without `gunzip`. The install guide
([../docs/guide/install.md](../docs/guide/install.md), "On Windows") has the full example.

`build-image.sh [--context DIR | --rev REV] [--tag TAG]` reads the version, the
PostgreSQL version and the major from the context and passes them to the
Dockerfile, which compares them with what the recipe found (a plain `docker
build` without them fails with a message). Use a volume with one major only: a
data directory of one major does not start under the other.

**A cluster needs `KINGRES_INTERNAL_LISTEN` on every container.** The image leaves the internal server-to-server API off (a one-node install does not need it). When you write your own Compose file, Kubernetes manifest or `docker run` for several servers, set `KINGRES_INTERNAL_LISTEN=0.0.0.0:8092` (the REST port plus one) on **every** server, the first one too, and make the port reachable between the containers (it need not be published to the host). Without it a join stops at the step "Ask the cluster to add this server", and before 0.3.1 with only `connect: connection refused` (`the existing server could not be reached: peerclient: the server cannot be reached: <host>:8092 dial tcp <ip>:8092: connect: connection refused`). From 0.3.1 the request is refused before a task starts with `nothing listens on <host>:8092: the internal API of that server is off or on another port; set internal-listen (environment KINGRES_INTERNAL_LISTEN, ...) on every server and restart it`, a timeout is told as a firewall or address problem, and `kingresd` logs a warning when a join or an add is asked for on a server whose internal API is off. See the troubleshooting entry in [../docs/guide/quickstart.md](../docs/guide/quickstart.md).

The image build compiles with every CPU of the machine. On a machine that is shared,
`KINGRES_IMAGE_JOBS=8 kingres/packaging/docker/build-image.sh --rev kingres-18` holds it to 8 jobs (the build
argument `JOBS` of `docker/Dockerfile`, the same as `KINGRES_RPM_JOBS` for `rpm/build-rpm.sh`). The value reaches the
compile of PostgreSQL and KingresDB and the build of the bundled extensions (pgvector, pg_cron, pgaudit: `build.sh --jobs`
gives it to `extensions/build-all.sh --jobs`, which gives it to every `build-extension.sh`); a plain `docker build`
without it uses every CPU, as before.

- Labels: `org.opencontainers.image.version` (`0.1.0-pg18`),
  `org.opencontainers.image.licenses` (`AGPL-3.0-only AND PostgreSQL`),
  `org.opencontainers.image.revision`, `org.kingres.version`,
  `org.kingres.postgresql.version` (`18.7`, `19.0`) and
  `org.kingres.postgresql.major` (`18`, `19`). The image carries the licence
  documents in `/usr/share/doc/kingres/` (`copyright`, `AGPL-3.0.txt`, the two
  dependency lists), the same as the package.
- Multi-stage. The build stage (Ubuntu 24.04, pinned by digest, plus the pinned
  Go and Node) runs `build.sh`. The final stage installs only the run-time
  packages that `dpkg-shlibdeps` found (plus `tzdata`, `tini`, `ca-certificates`),
  creates the user `kingres` (uid/gid 10001) and copies the staged tree.
- Entry point: `tini`, then `kingres-entrypoint`, which starts `kingresd` and
  plays the role of a service manager (see below). No secret is baked in: the
  token is created at first start in the volume and only its location is logged.
- Settings are environment variables (the image has no config file):
  `KINGRES_LISTEN=0.0.0.0:8091`, `KINGRES_ALLOW_REMOTE_SETUP=true` (a published
  port reaches `kingresd` from the Docker bridge, not from loopback; the setup
  token is still required), `KINGRES_PG_LISTEN=0.0.0.0`, `KINGRES_PG_PORT=5432`,
  `KINGRES_DATA_DIR=/var/lib/kingres`, `KINGRES_PG_BIN_DIR=/opt/kingres/bin`,
  `KINGRES_LOG_FORMAT=json`. Publish the ports to `127.0.0.1` unless you mean
  otherwise. `pg_hba.conf` is managed by `kingresd` and by default accepts no
  network login at all: add rules in the panel's network access page before
  other containers can connect (the test shows the refusal).
- **Volume layout** (`/var/lib/kingres`, one volume): `node-state.json`,
  `setup-token`, `audit.jsonl`, `pki/` (cluster CA and certificates, private),
  `service-credentials`, `instances/1/pgdata` (the database; its log is
  `pgdata/log/`), `run/1` (the Unix socket). Everything the node is lives there.
- **First run**: the container is an uninitialized node. Open `http://127.0.0.1:8091/`,
  enter the token, choose "create cluster". `kingresd` creates the instance, the
  administrator role and the system database and starts the instance; the
  container stays healthy. Log in with `docker exec -e PGPASSWORD=... kingres
  psql -h 127.0.0.1 -U <admin> postgres`.
- **Stop and restart**: `kingresd` starts the instance as an independent
  process and leaves it running when it exits, and a container has no service
  manager. So the entry point forwards `SIGTERM` to `kingresd`, then runs
  `kingresd -stop-instances` (fast shutdown of PostgreSQL), then exits with
  `kingresd`'s status. Give `docker stop` time: `--stop-timeout 120` (compose:
  `stop_grace_period: 120s`). `docker stop`, `docker start`, `docker restart` and
  a new container on the same volume bring the same database back without crash
  recovery (tested). `docker kill` or a host crash is a crash like any other:
  PostgreSQL recovers from its WAL at the next start.
- **A stop cut short by the lease fence.** An orderly stop asks every instance
  for its fast shutdown at once and tells the lease watchdog of each primary to
  stand down, so the stop does not depend on the lease. If a stop is not orderly
  (the container is killed after the stop timeout, `kingresd` hung or was killed,
  the node lost its network for longer than the lease), the watchdog stops the
  primary with an immediate shutdown when its lease has run out. The logs then
  show `received immediate shutdown request` in the PostgreSQL log and
  `kingres-watchdog: the lease has run out, stopping the instance` on the
  standard error of the watchdog (the container log, or the journal of the
  service). This is safe: no acknowledged commit is lost, and the next start
  costs one crash recovery from the WAL (`database system was not properly shut
  down; automatic recovery in progress`). A primary whose group has a ready
  standby then waits for its lease before it serves.
- Health check: `GET /api/v1/readyz` (HTTP 200; an uninitialized node is ready).
- Runs with `--read-only --tmpfs /tmp --cap-drop ALL --security-opt
  no-new-privileges` (the tests do). Sockets are in the volume, never in `/tmp`.
- A bind-mounted data directory must belong to uid 10001. A named volume is
  initialized with the right owner.
- **No WAL root in the image (phase 20).** The WAL of every instance stays in its data directory: the image sets `KINGRES_PACKAGING=image`, `kingresd` answers the
  check of a WAL directory with `container` before it opens anything, and neither the setup nor the move of the WAL accepts a directory there. A volume for
  `/var/lib/kingres/wal` is not offered; the data volume is the one place of the files of an instance. A later release may add it with the container
  orchestrator (phase 21).
- `server-host` (the id of the server in the catalog) defaults to the container's
  host name, which is random unless you pass `--hostname` (compose does).
- The base image is pinned by digest (`ubuntu:24.04@sha256:2198e4c6...`, the
  24.04 image of 2026-11-10) so that a rebuild starts from the same layers; apt
  packages are not pinned, they are that release's security updates. To move
  the base, change the digest in a reviewed commit.

## Development cluster

```
cd kingres/packaging/docker
./build-image.sh --rev kingres-19                  # kingres:0.1.0-pg19
export KINGRES_IMAGE=kingres:0.1.0-pg19            # required: the image of one major
docker compose up -d
./tokens.sh                 # setup token and panel URL of each node
docker compose stop         # shuts the databases down cleanly (120 s grace)
docker compose down --volumes
```

The compose file takes the image from `KINGRES_IMAGE` and has no default: all
three nodes (all servers of a cluster) run one major, so it is chosen on
purpose. It does not build; `build-image.sh` does.

Three nodes `kingres-1..3` (host names and container names), network
`kingres-net`, volumes `kingres-N-data`, panels on `127.0.0.1:8091/8092/8093`
and databases on `127.0.0.1:5432/5433/5434` (`KINGRES_PANEL_PORT_N`,
`KINGRES_PG_PORT_N`, `KINGRES_PANEL_BIND`, `KINGRES_IMAGE`).

### Making the three nodes one cluster

Every node starts uninitialized with its own setup token. What joining needs is
set in `compose.yaml` (see [../control-plane/README.md](../control-plane/README.md),
"Running several servers"):

| Setting | Value here | Why |
|---|---|---|
| `KINGRES_INTERNAL_LISTEN` | `0.0.0.0:8092` | the mutual-TLS port of the server-to-server API, **the port above the REST port** (`KINGRES_LISTEN` is `0.0.0.0:8091`): a server is known to the others by its REST address and the internal API is looked up at the next port. Not published to the host; the nodes reach it over `kingres-net`. (The file said `8191` before the join test; `kingresd` expects the port above the REST port and warns otherwise.) |
| `KINGRES_PEER_ADDRESS_REFRESH` | `5s` | the other servers are admitted by name, certificate and address; a container without a fixed address can come back with another one after a failover, and this setting makes every server look the names up again and rewrite its access rules (a certificate of the cluster is still required). Without it, give each container a fixed address |
| `KINGRES_SERVER_HOST` | `kingres-N` | the server id: its certificate names it, the other nodes and the sharding extension connect to it. It is the container host name and resolves on the network |
| `KINGRES_PG_LISTEN` | `0.0.0.0` (image default) | the other nodes' instances connect to the database port |
| `KINGRES_ALLOW_REMOTE_SETUP` | `true` (image default) | the setup calls reach the panel port through the published port |
| `KINGRES_PACKAGING` | `image` (image default) | how this server is installed; read by nothing until phase 19 adds its field (K21-C8) |
| volume `kingres-N-data` | `/var/lib/kingres` | key, certificates, instance; a node keeps its membership across `docker compose restart` and `stop`/`start` |

There are two ways to make a node a member (both are in `test/test-compose.sh`):

1. **The cluster adds the node** (`addServer`). On kingres-1, signed in as
   `kingres_ops` or better, with the setup token of the new node and the
   SHA-256 fingerprint of the new node's self-signed internal certificate in
   `X-Kingres-Pin-Sha256` (it is in the log line "internal API bootstrap
   certificate" and is the SHA-256 of `/var/lib/kingres/pki/bootstrap.crt`):
   ```
   POST http://127.0.0.1:8091/api/v1/servers
   {"address":"kingres-2:8091","setupToken":"<token of kingres-2>"}
   ```
   The answer is the task `server.add` (`GET /tasks/{id}`).
2. **The node joins** (`joinCluster`). On the new node, with its own setup
   token, the address of any member, the administrator of the cluster and the
   fingerprint of the member's cluster certificate (`pki/server.crt` of
   kingres-1) pinned:
   ```
   POST http://127.0.0.1:8093/api/v1/setup/join-cluster
   {"existingNodeAddress":"kingres-1:8091","admin":{"username":"...","password":"..."},
    "dataPaths":{"dataDirectory":"/var/lib/kingres"},"memoryQuota":{"totalMegabytes":1024}}
   ```
   Progress is `setupTask` of `GET /setup/state` on the new node. A wrong pin
   leaves the node uninitialized with `setupTask.state = failed` and the same
   setup token.

A session is held in the memory of the server that issued it: a bearer token
of one node is not used on another, sign in on each node (same administrator).
DDL of a sharded database (`create table`) runs on kingres-1, the map group
primary; the table is distributed through the API (any node), and rows can be
written and read on any node. The test writes one row per `INSERT`; a multi-row
`INSERT`, `INSERT ... SELECT` and `COPY ... FROM` that span shard groups are routed
by the row router of `kingres_shard` (see its README, "Bulk writes through the row
router").

## Debian package

```
build/build.sh --rev kingres-18 --work ~/w18         # or kingres-19, and any work area
deb/build-deb.sh --work ~/w18 --lint                 # ~/w18/deb/kingres_0.1.0+pg18-1_amd64.deb
sudo apt install ./kingres_0.1.0+pg18-1_amd64.deb
```

### One package name, the major in the version

Both majors are the package `kingres`; the version carries the major:
`0.1.0+pg18-1` and `0.1.0+pg19-1` (`<version>+pg<major>-<revision>`; the
changelog entry and the control file say it too, and the description names the
PostgreSQL version). **Only one of them can be installed on a system**, because
dpkg allows one package of a name, and all servers of a cluster run one major.
That is the rule; what keeps the package manager to it is the following.

`+pg19` sorts after `+pg18`, so `apt install ./kingres_0.1.0+pg19-1_amd64.deb` (or
any repository that offers both) would treat the one as an upgrade of the other.
That would replace the programs under the data directory of a cluster of the
other major, which cannot run it, and moving a cluster between majors is not
designed ([releases.md](../docs/dev/releases.md)). The **`preinst` script of the
package refuses it, before anything is unpacked**: it knows its own major (put in
by `build-deb.sh`) and exits with an error and this message when either

1. the installed, or removed-but-not-purged, version has another major (a version
   without `+pgNN`, from before the major was in the name, counts as 18), or
2. a data directory `/var/lib/kingres/instances/*/pgdata` has a `PG_VERSION` of
   another major, whatever the state of the package (the data stays after
   `apt remove`).

```
kingres: refusing to install KingresDB for PostgreSQL 19.
Version 0.1.0+pg18-1 (PostgreSQL 18) is installed, or was removed without purge.

KingresDB cannot be moved between PostgreSQL majors by the package manager: ...
```

Nothing has been changed when it refuses: the old package, its service and its data
keep working (tested: same version, same programs, same postmaster process, data
readable). The way to the other major is a purge of the old package (which deletes
the node's data: take a logical backup first) or another machine. `apt upgrade` on a
system with a repository that offers both would report the refusal for each upgrade,
so offer one major per package source. The test does the downgrade with
`--allow-downgrades`, because without it apt stops a 19 to 18 downgrade itself
before the package is looked at.

### Installed layout

| Path | Content |
|---|---|
| `/opt/kingres/{bin,lib,share}` | the product (server, clients, `kingresd`, `kingres-verify`, `kingres-upgrade-helper`, extensions, `share/BUILD-INFO`) |
| `/usr/bin/kingres-psql`, `kingres-pg_dump`, `kingres-pg_dumpall`, `kingres-pg_restore`, `kingres-pg_basebackup`, `kingres-pg_isready`, `kingres-pg_config`, `kingresd`, `kingres-verify` | symbolic links into `/opt/kingres/bin` |
| `/usr/lib/systemd/system/kingres.service` | the one service of the node |
| `/opt/kingres/bin/kingres-upgrade-helper` (root 0755, no link in `/usr/bin`), `/usr/lib/systemd/system/kingres-upgrade.socket` and `kingres-upgrade@.service` (root 0644) | the root-owned helper of the console upgrade (phase 19) and its units: the socket `/run/kingres-upgrade/helper.sock` is `root:kingres` 0660, enabled and started by the package; one helper process per connection; its state is `/var/lib/kingres-upgrade` (root 0755; `apt purge` removes it). Not in the container image. |
| `/etc/kingres/kingresd.json` | settings (conffile, 0644): listen address, data directory, `pg-bin-dir`, `socket-dir`, `pg-port`, `pg-listen`, log settings |
| `/etc/kingres/kingresd.env` | environment and secrets such as `KINGRES_METRICS_TOKEN`, TLS file names (conffile, 0600 root) |
| `/var/lib/kingres/secrets` | the sealed store of the secrets that `kingresd` hands to a server process (the bind password of an LDAP rule, phase 16): mode 0700, owner `kingres`, made empty by the package, outside every instance directory so that no base backup or standby copy carries it; a backup of the data directory by hand must leave it out or protect it as the access files (the key `store.key` and the sealed files stay together or not at all) |
| `/var/lib/kingres` | the node's state (0750 `kingres:kingres`, created by `postinst`, not shipped): `node-state.json`, `setup-token` (0600, only while uninitialized), `audit.jsonl`, `pki/` (cluster CA `ca.key` 0600 and certificates, 0700), `service-credentials` (0600), `instances/1/pgdata` (the database, 0700) |
| `/var/lib/kingres/instances/1/pgdata/log/` | PostgreSQL server log (weekday-rotated `postgresql-Mon.log`...); the manager's log is in the journal: `journalctl -u kingres` |
| `/run/kingres/1` | the instance's Unix socket (`/run/kingres` is created by the unit, 0750; the directory of each instance by `kingresd`, 0700) |
| `/usr/share/doc/kingres/` | `copyright` (machine-readable), `AGPL-3.0.txt` (the full licence text), changelog, `README.Debian`, dependency lists |

**Command names.** The clients are linked as `kingres-<name>`, not `psql` and
friends: `/usr/bin/psql`, `pg_dump` and the others belong to the distribution's
`postgresql-client-*` packages (and to any other PostgreSQL on the machine). A
prefix cannot collide with them, needs no `update-alternatives`, and makes it
clear which server a tool talks to. The server programs (`postgres`, `initdb`,
`pg_ctl`) are not on the `PATH` at all; `kingresd` uses `pg-bin-dir`
(`/opt/kingres/bin`). The libraries stay in `/opt/kingres/lib` and are found
through RUNPATH, so they never shadow the distribution's `libpq`.

### Service and the two restart modes

`kingres.service` is `Type=notify` (`kingresd` sends `READY=1` once its API
listens, so `apt install` and `systemctl start` return only when the node
answers), runs as `kingres:kingres` (never root), with `KillMode=process`,
`Restart=always`, `TimeoutStopSec=120`, and
`ExecStop=kingresd -config ... -stop-instances`. Because the database is an
independent process, there are two ways to restart:

| What | Command | Effect |
|---|---|---|
| Restart only the manager | `systemctl kill --kill-whom=main --signal=SIGTERM kingres` | `kingresd` exits cleanly, `Restart=always` starts it, it adopts the running instance. The postmaster keeps its PID, connections stay open. `ExecStop` does not run (the unit is not stopped) |
| Restart everything | `systemctl restart kingres` | `ExecStop` shuts the database down (fast shutdown), then everything starts again |
| Stop everything | `systemctl stop kingres` | database shut down, no `postmaster.pid` left |
| After a reboot / `start` | `systemctl start kingres` | `kingresd` starts the instance; the node is a cluster, no wizard |

This was chosen over a second unit because it is the simplest correct arrangement:
one unit, one `systemctl stop` that really stops the database, and a documented
signal for the rare manager-only restart. A crash of `kingresd` (`kill -9`)
behaves like the manager-only restart: the database keeps running. Both are
tested (postmaster PID unchanged, queries answered while the manager is down).
A package upgrade restarts everything (new server binaries must not run under
old processes).

Sandboxing, re-checked against a `kingresd` that runs `initdb`, `pg_ctl` and
`postgres` and writes data, sockets and logs: `NoNewPrivileges`, empty capability
set (no capability in the manager or in the postmaster, checked), `ProtectSystem=strict`
with `ReadWritePaths=/var/lib/kingres` (the runtime directory is writable through
`RuntimeDirectory=kingres`, kept across restarts with
`RuntimeDirectoryPreserve=restart`), `ProtectHome`, `PrivateTmp` (safe because
sockets are never in `/tmp`), `PrivateDevices` (`/dev/shm` still works: a parallel
query that uses dynamic shared memory is tested), kernel, clock, hostname and
cgroup protection, `RestrictAddressFamilies` (unix, inet, inet6),
`RestrictNamespaces`, `RestrictRealtime`, `RestrictSUIDSGID`, `LockPersonality`,
`SystemCallFilter=@system-service` (no denied call was seen), `UMask=0027`.
`LimitNOFILE=65536`, `TasksMax=16384`, `OOMScoreAdjust=-100` (the database is
preferred over unrelated services, but not exempt; backends inherit it). Shared
memory: PostgreSQL's main segment is an anonymous mapping, so no
`kernel.shmmax` tuning is needed; huge pages are `try` (used when the host has
them, no capability needed). Left out on purpose so that PostgreSQL keeps
working: `MemoryDenyWriteExecute`, `PrivateNetwork`, `PrivateIPC`, `ProtectProc`.
`systemd-analyze security` rates the unit 1.7 ("OK").

### First run from the package

The service starts at the end of the installation; the node is uninitialized and
the panel listens on `127.0.0.1:8091` only. The installer prints where the token is:

```
sudo cat /var/lib/kingres/setup-token
```

Open `http://127.0.0.1:8091/` on the server (from elsewhere:
`ssh -L 8091:127.0.0.1:8091 server`), enter the token, choose "create cluster",
give the cluster name and the administrator account. `kingresd` creates the
instance under `/var/lib/kingres/instances/1`, the administrator role, the cluster
certificate authority (`/var/lib/kingres/pki`) and the system database, and starts
the instance; the token file is removed. The same through the API (what the
tests do): `POST /api/v1/setup/init-cluster` with the header `X-Setup-Token`, then
poll `GET /api/v1/setup/state`.

To let the panel listen on another address set `KINGRES_LISTEN` in
`/etc/kingres/kingresd.env` (or `listen` in `kingresd.json`) and use TLS
(`KINGRES_TLS_CERT_FILE`, `KINGRES_TLS_KEY_FILE`); other machines may complete
the setup only with `KINGRES_ALLOW_REMOTE_SETUP=true`. The database port is
5432 (`pg-port`); change it in `kingresd.json` before the setup if a PostgreSQL
of the distribution already uses it.

### The WAL root

The WAL of the instances of a server can live on a device of its own (phase 20, [ADR 0051](../docs/adr/0051-the-wal-of-a-server-lives-below-one-fixed-root-and-the-service-gets-no-new-access.md)).
What an administrator does is only this: mount the device at `/var/lib/kingres/wal` (a line in `/etc/fstab`). What the package does:

- ships **one fixed rule**, `/usr/lib/tmpfiles.d/kingres-wal.conf`, the single line `d /var/lib/kingres/wal 0700 kingres kingres -`. The root directory of a new
  file system belongs to root, so the rule puts the owner and the mode right. systemd applies it at boot, after the local file systems are mounted, and
  the unit applies it again at **every start** of the service by `ExecStartPre=+/usr/bin/systemd-tmpfiles --create /usr/lib/tmpfiles.d/kingres-wal.conf`
  (the `+` runs this one constant command with privilege), which covers a device mounted after the boot and before the next start;
- names the root in the unit by `RequiresMountsFor=/var/lib/kingres /var/lib/kingres/wal`, so that a device that is configured and not mounted keeps the
  service from starting; with no device configured the directive adds only the mounts of the parents.

**`kingresd` gets nothing new.** The unit keeps `ProtectSystem=strict`, its `ReadWritePaths` are not widened (the root is below the data path, which the
service may already write), its capability sets stay empty and there is no helper. `kingresd` checks the root (a mount point on another device than the data,
a file system of the allowlist, owner and mode, only its own markers, the size, a write probe) before it uses it, and refuses any other path. An `umount` of
the device on the host while the service runs can succeed outside the mount namespace of the service while the instances still write to it, so the device is
unmounted only with the service stopped. An instance that has its WAL below the root is not started when the directory is not recognised (a device that is
not mounted), and the alert `walDirectoryUnrecognised` says so. A file-level backup made by the administrator must include the WAL root; `pg_basebackup`
follows `pg_wal` as PostgreSQL does. `test/test-wal-root.sh` checks the inputs of the packages (the rule, the unit lines, that the sandbox is not widened,
that no capability or setuid helper exists, that both builds and the spec file carry the rule) without a build and without Docker. The run of the real unit
under systemd (W-M1: the service does not start with a device that is not mounted, and the rule puts the ownership right after a mount) belongs to
`test-deb.sh` and `test-rpm.sh` and needs Docker; it was **not run** for this change. In a container (the image) there is no WAL root in this release: the
check answers `container`, and the image offers no volume for it.

### Connecting to the database

```
kingres-psql -h 127.0.0.1 -p 5432 -U <administrator> postgres
```

Use TCP. The Unix socket is `/run/kingres/1/.s.PGSQL.5432` (in a directory only
the service user can enter), but `kingres-psql` looks in `/tmp` by default (a compile-time default
of PostgreSQL), so it does not find it without `-h /run/kingres/1`, and "local"
connections use peer authentication that `kingresd` maps to its own OS user only
(the tests confirm that a socket login of the administrator is refused). Network
logins other than from 127.0.0.1 need access rules (panel: network access).
Backup pointers: `kingres-pg_dump -h 127.0.0.1 -U <admin> -Fc shop > shop.dump`
for logical backups; `kingres-pg_basebackup -h 127.0.0.1 -U <role with the
REPLICATION attribute> -D DIR -X stream` for a physical copy (needs a
replication rule in the network access page); the whole state of the node is
`/var/lib/kingres` (stop the service for a cold copy; it includes the CA key and
the service credentials, so treat the copy as a secret). Ledger digests can be
checked offline with `kingres-verify`.

### Upgrade, removal, purge

- **Upgrade**: `apt install ./kingres_<new>.deb`. Configuration changes you made
  are kept (conffiles); `postinst` restarts the service if it was running when the upgrade began (the `preinst` notes it; a service that was stopped on purpose stays stopped), which restarts the
  database (data in `/var/lib/kingres` is untouched; tested with data present).
  An upgrade from one PostgreSQL major to the other (`+pg18` to `+pg19` or back) is
  **refused** by the package, as above: the procedure to move a cluster does not
  exist yet.
- **Remove** (`apt remove kingres`): the service and the database are stopped
  (cleanly), the program files go; **data, settings and the `kingres` user stay**.
  Installing again brings the same cluster back (tested).
- **Purge** (`apt purge kingres`): additionally deletes `/var/lib/kingres` (every
  database of this node, the certificates, the audit log), `/etc/kingres`, the
  unit's enablement state, the user and the group. This is the standard meaning of
  purge: a deliberate request to discard everything. Take a backup first.

### Lintian

`lintian --fail-on error` passes with no errors and no warnings on both packages;
information level tags remain (see the result in `WORK/deb/lintian.txt`). The
licence change (a machine-readable `copyright` with several licences, the AGPL
text in the documentation directory, the `preinst`) produced **no new tag**: the
copyright stanzas, their licence names and the references pass lintian's
`debian/copyright` checks. The tags that changed are only these: the warning
`shared-library-lacks-prerequisites` for `kingres-watchdog` (now overridden), and
the counts of the information tags (the package has more files per major):
`binary-has-unneeded-section` (`.comment` of gcc), `hardening-no-fortify-functions`
(8 files),
`package-contains-documentation-outside-usr-share-doc`
(PostgreSQL's time zone set files), `spelling-error-in-binary` (a false positive in
`postgres`).

Overridden, with the reason in `deb/lintian-overrides`: `dir-or-file-in-opt`
(the product is a self-contained `/opt` tree by design),
`custom-library-search-path` (RUNPATH to the private `libpq`),
`library-not-linked-against-libc` and `shared-library-lacks-prerequisites`
(PostgreSQL modules; static-PIE Go programs, now also `kingres-watchdog`, which
had been added to the package without the override and so produced one warning
before this change), `non-standard-file-perm` (the
0600 environment file), `initial-upload-closes-no-bugs` (not a Debian upload).

## Debian 12 and 13 packages

From 0.4.0 the Debian package is also built for **Debian 12 (bookworm, target `deb12`)** and **Debian 13 (trixie, target `deb13`)**, for both majors ([ADR 0076](../docs/adr/0076-the-debian-package-is-also-built-for-debian-12-and-13-each-in-a-container-of-its-release.md)). The Ubuntu 24.04 package of the section above is unchanged; the Debian ones are separate files, because a package built on Ubuntu 24.04 depends on `libicu74` and glibc 2.39 and does not install on Debian (the report that led to this: `Depends: libicu74 (>= 74.1-1~) but it is not installable`; Debian 12 has `libicu72`, Debian 13 `libicu76`).

| | Debian 12 | Debian 13 |
|---|---|---|
| Target (the platform key of the extension digest sets) | `deb12` | `deb13` |
| File | `kingres_<version>+pg<N>-<revision>+deb12_amd64.deb` | `kingres_<version>+pg<N>-<revision>+deb13_amd64.deb` |
| Build container | `debian:12`, pinned by digest | `debian:13`, pinned by digest |
| Install | `sudo apt install ./kingres_<version>+pg18-<revision>+deb12_amd64.deb` | the same with `+deb13` |

How it is made, and what is the same:

- **One list of targets: `deb/targets.txt`** (target, version suffix, release name, base image by digest, snapshot date), read by `deb/build-deb.sh --target`, `deb/build-deb-target.sh`, `test/test-deb.sh`, `test/test-deb-targets.sh` and `release/release.sh`. Adding Debian 14 is a line and a test run; the Ubuntu package is not a line of it.
- **One recipe.** `deb/build-deb-target.sh` (the twin of `rpm/build-rpm.sh`) makes the clean snapshot of a commit, fetches and checks the extension sources, and runs `deb/Dockerfile` in a container of the target: the Debian packages of a dated snapshot (`snapshot.debian.org`, the date is in `targets.txt`), the pinned Go and Node.js with their SHA-256 checked (`build/toolchain.sh`), then `build/build.sh` with `KINGRES_PLATFORM=<target>` and `build-deb.sh --target <target>`. `dpkg-shlibdeps` runs on the target, so the dependency list names the libraries of that release (`libicu72`, `libldap-2.5-0` on Debian 12; `libicu76`, `libldap2` on Debian 13). The output directory has the package, `dependencies.txt`, `BUILD-INFO` and `SHA256SUMS` (and `lintian.txt` with `KINGRES_DEB_LINT=1`).
- **Same layout and behaviour.** The files `deb/kingres.service`, the maintainer scripts, the conffiles, the units of the upgrade helper, the manual pages and `README.Debian` are the ones of the Ubuntu package; only the dependency list, the distribution name in the changelog (`bookworm`, `trixie`) and the version suffix differ.
- **Version and file name.** The version is `<version>+pg<major>-<revision>+deb12`. dpkg orders it `1 < 1+deb12 < 1+deb13 < 2`, so within one release the revision decides, a Debian 12 system that is upgraded to Debian 13 gets the `+deb13` file of the same revision as an upgrade, and `+pg18` still sorts before `+pg19` (the `preinst` of the package reads the major from `+pgNN` and is not touched by the suffix). `~deb12`, the usual rebuild marker, was not used: the signed checksum list (`kingres-verify release verify`) does not allow `~` in a file name and GitHub rewrites it in the name of a release asset.
- **Bundled extensions** (pgvector, pg_cron, pgaudit) are built for each target with its own digest set (`platform: "deb12"` and `"deb13"` in `extensions/extensions.yaml`, [docs/dev/building-extensions.md](../docs/dev/building-extensions.md), "One set of digests per platform"). A target whose set is not in the registry yet builds without them (`extensions/skip-platform.sh`), `kingresd` refuses to switch them on there, and `release.sh` refuses the target unless `--deb-without-extensions <target>` says it ships without them on purpose. **PostGIS** stays a separate pinned package, as before; there is no Debian PostGIS.
- **Console upgrade: supported from 0.4.0 to later releases.** The upgrade helper, the platform detection (`deb12-amd64`, `deb13-amd64` from `/etc/os-release`; `deb-amd64` stays for Ubuntu) and the manifest rules of 0.4.0 know the `+deb12` / `+deb13` names and versions and the two platforms. The Debian files are listed in `kingres-SHA256SUMS` and on the release page, but **not** in the manifest of 0.4.0 (`kingres-upgrade-0.4.0.json`): a 0.3.x node refuses a manifest with a platform key it does not know, and no earlier Debian release exists to upgrade from. The next release lists them (remove the filter in `release/release.sh`). Until then a Debian node is upgraded with `apt install ./<new file>`. `deb/targets-minimum.txt` lists the targets a release must carry (`release.sh --drop-deb-target NAME` for a deliberate drop).

Build and test one target (Docker is needed; this is the heavy part, run it on its own):

```
deb/build-deb-target.sh --target deb12 --rev kingres-18 --out ~/deb12-18       # kingres_<version>+pg18-1+deb12_amd64.deb
test/test-deb.sh --deb ~/deb12-18/kingres_<version>+pg18-1+deb12_amd64.deb --other-deb ~/deb12-19/kingres_<version>+pg19-1+deb12_amd64.deb
test/test-deb-targets.sh                                                        # targets.txt and the wiring, no Docker
```

`test-deb.sh` reads the target from the suffix of the version, starts a clean `debian:12` or `debian:13` with systemd as PID 1 (`test/Dockerfile.systemd` with the image of the target), and runs the same life cycle as for Ubuntu: the install with apt, the service and the answer of the node, the extensions of the package, restart, remove, reinstall and purge, and the refusal of the other major; it also checks the release (`/etc/os-release`), the platform in `BUILD-INFO`, the changelog and the dpkg order above. The revision-2 upgrade tests need a work area of a host build (`--work`) and are not run for these targets. The release records one check `package-deb-<target>` per major and target.

## The RPM package

```
rpm/build-rpm.sh --rev kingres-18 --out ~/out18                     # kingres-pg18-0.1.0-1.el9.x86_64.rpm (the default target)
rpm/build-rpm.sh --rev kingres-18 --target fc45 --out ~/out18-fc45  # kingres-pg18-0.1.0-1.fc45.x86_64.rpm
sudo dnf install ./kingres-pg18-0.1.0-1.el9.x86_64.rpm
```

For the RHEL 9 and 10 families (AlmaLinux, Rocky Linux, RHEL) and for Fedora 44 and 45 (amd64): one file per system, the target. It is built in a container of the target (the bases are in `rpm/targets.txt`, `almalinux:9`, `almalinux:10`, `fedora:44` and `fedora:45`,
each pinned by digest) from a clean snapshot of a commit, because a binary built on Ubuntu 24.04 does not run on glibc 2.34 (el9), and each target links against its own glibc;
`build.sh` is the same recipe (`KINGRES_SKIP_SHLIBDEPS=1`: rpm finds the dependencies itself) and `rpm/make-rpm.sh` repackages
the staged tree with `rpm/kingres.spec`. The layout, the service, the settings, the user and the directories are those of the
Debian package; what differs (the major is in the **name**, `kingres-pg18` and `kingres-pg19`, which conflict; `%config(noreplace)`
settings; the data directory is owned by the package; **RPM has no purge**, so the removal of everything is a documented set of
commands) and the SELinux and firewall notes are in [rpm/README.md](rpm/README.md). Check a downloaded RPM like any other file
of a release (see [Checking the files of a release](#checking-the-files-of-a-release)):

```
kingres-verify release verify --sums kingres-SHA256SUMS-pg18-rpm --note kingres-SHA256SUMS-pg18-rpm.note \
    --key <release key> --binary kingres-pg18-0.6.1-1.el9.x86_64.rpm
```

`rpmlint` runs in the build and reports no error on any target; the accepted messages are filtered in `rpm/rpmlintrc` with their reasons (the
same decisions as the lintian overrides). Run on 2026-11-28 on the four targets of `rpm/targets.txt` (AlmaLinux 9 and 10.3, Fedora 44 and 45, the pinned
images named there), for both majors of each: `test/test-rpm.sh` 375 passed, 0 failed on each of the eight packages (377 on the final PostgreSQL 18 packages of el10, fc44 and fc45, after two README checks were added) (the other major's package of the
same target as `--other-rpm`, a second release as `--upgrade-rpm`), `test/test-rpm-selinux.sh` 27 passed, 0 failed on each of them, and
`check-reproducible.sh` identical twice on el10 and fc45 (PostgreSQL 18). One check is not run on any target, SELinux enforcing (the kernel has none).
The per-target record is in [rpm/README.md](rpm/README.md), "Tests".

## Licences

[ADR 0024](../docs/adr/0024-agpl-for-kingresdb-code.md) and [COPYRIGHT](../COPYRIGHT):
KingresDB's own code is **AGPL-3.0-only**, PostgreSQL's code stays under the
**PostgreSQL License**. What the artifacts say:

| Where | What |
|---|---|
| `deb/copyright` (installed as `/usr/share/doc/kingres/copyright`) | Machine-readable (DEP-5). `Files: *` is PostgreSQL's (PostgreSQL License). The AGPL-3.0-only stanzas are `kingresd`, `kingres-verify`, `kingres-watchdog` (the first two also carry the third-party Go modules and npm packages compiled into them, under Expat and BSD-3-Clause, with the lists in `DEPENDENCIES.*.md`), the extension libraries and `share/postgresql/extension/kingres_*`, the settings files, the unit, `README.Debian`, the man pages, `BUILD-INFO`. `kingres_shard.so` is `AGPL-3.0-only and PostgreSQL` (one file, `src/shippable.c`, is adapted from PostgreSQL and carries both). The text of the AGPL is not in the file, it is referred to |
| `/usr/share/doc/kingres/AGPL-3.0.txt` | The full text of the GNU Affero General Public License, version 3 (taken from `LICENSE` of the source tree, which the build checks). Debian and Ubuntu have **no** AGPL file in `/usr/share/common-licenses` (checked on the `ubuntu:24.04` image used for the tests: it has Apache-2.0, Artistic, BSD, CC0-1.0, GFDL*, GPL*, LGPL*, MPL-1.1 and MPL-2.0 only), so the package carries it |
| Image label `org.opencontainers.image.licenses` | `AGPL-3.0-only AND PostgreSQL`; the image has the same three documents in `/usr/share/doc/kingres/` |
| `README.Debian`, `man` pages | the same statement in prose; the man pages and the changelog name the PostgreSQL major |

Third-party licences of the compiled-in Go modules and npm packages are not
shipped as full texts, only as lists (as before); Expat and BSD-3-Clause are quoted
once in the copyright file.

## Tests of the artifacts

```
test/test-image.sh   --rev kingres-19 [--port 58790]       # build the image, run it, full cluster flow
test/test-compose.sh --rev kingres-19 [--port-base 58700]  # three nodes joined into one cluster
test/test-deb.sh --deb FILE --other-deb FILE --work WORK   # install ... purge under systemd
test/test-deb.sh --deb FILE+deb12.deb --other-deb FILE+deb12.deb   # the same on debian:12 or debian:13, from the suffix of the package (no --work: no upgrade test)
test/test-deb-targets.sh                                   # deb/targets.txt and what names it, no Docker
test/test-rpm.sh --rpm FILE --other-rpm FILE --upgrade-rpm FILE   # the same for the RPM, in a container of its target
test/test-rpm-selinux.sh --rpm FILE                        # the SELinux policy of the target, read with sesearch (no kernel with SELinux needed)
test/test-verifier-package.sh [--work DIR]                 # the verifier in the package, no Docker
test/test-modes.sh [--rev REV]                              # the scripts are committed (and archived) as executable, no Docker
test/test-release.sh [--work DIR]                          # the release script, no Docker, no build
test/test-modules.sh --deb FILE.deb | --tree DIR             # pg_stat_statements and plpgsql are in the package, no Docker
test/test-wal-root.sh                                       # the inputs of the packages for the WAL root (rule, unit lines, sandbox), no Docker, no build
```

Each test is run once per major, on the source of that major. The image and
compose tests build from a clean snapshot of `--rev` (default `HEAD`, a product
branch for a release) plus the working-tree `kingres/packaging`, so that packaging
changes that are not committed yet are tested (`--context DIR` overrides; the
build info then says `+overlay`); the PostgreSQL major they expect is the one
of that tree, and the package test takes it from the version of the package it is
given (`0.1.0+pg18-1`) and checks that the server, `BUILD-INFO` and the labels
agree. `test-deb.sh` also takes the package of the **other** major
(`--other-deb`) for the refusal tests below (`--without-other-major` skips them
and says so). The tests need no network port except the one given, chosen from the
range that is free on the machine (`--port` of the image test, `--port-base` of the
compose test, which uses `N+1..3` and `N+11..13`). `test/flow.sh` is the shared
"real thing": it creates a cluster through the REST API with the setup token
(`POST /setup/init-cluster`, polling `/setup/state`), signs in, creates a role and
a database with sharding and the ledger, creates two tables with `psql`,
distributes one and enables the ledger on the other through the API, inserts and
reads rows, and generates a ledger digest; `flow_check_*` repeat the reads
after every restart. `flow_check_extensions` (package and image tests) then works in
scratch databases as the service role: every extension is created, the extension
updates, `create_distributed_table` of a table with rows, and the conversion of a
partition to columnar and back plus a B-tree index on a columnar table (or, when the
instance does not preload `kingres_columnar`, their refusals; it reads the list from
the instance).

- **`test-deb.sh`** starts a clean `ubuntu:24.04` with systemd as PID 1
  (`--privileged`, host cgroup namespace; `policy-rc.d` removed) and checks:
  installation and dependencies; the version carries the major and the server,
  `BUILD-INFO` and `kingres-psql` agree with it; the five extensions are
  installed (control file, install script, library) and `BUILD-INFO` lists
  them; the licence files (the full AGPL text, a machine-readable `copyright`
  that puts KingresDB's code under the AGPL and PostgreSQL's under the
  PostgreSQL License, the dependency lists); owners and modes; `Type=notify` (the API answers
  the moment `apt` returns); the throw-away server with both extensions; the
  cluster flow; the sandbox (no capabilities in manager and postmaster,
  `NoNewPrivs`, no write outside the allowed directories, parallel query with
  dynamic shared memory, no denied system call); **manager-only restart** (the
  postmaster PID is unchanged and the database answers meanwhile); `kill -9` of
  the manager; `systemctl restart` (the postmaster is new, data stay);
  `systemctl stop` then `start` (cluster back, no wizard, no setup token, no
  crash recovery in the instance log); an upgrade to revision 2 with data
  (database restarted, data and local configuration kept); remove (service and
  database stopped, data kept); reinstall (cluster comes back); purge
  (everything gone, no process left). In the throw-away server (`pg-smoke.sh`) and
  in the running node every extension is created in a database
  (`kingres_columnar` without the preload: `CREATE EXTENSION` works, creating a columnar
  table and a write are refused; with the preload, as an experiment and not the
  default, a write works, a B-tree index of a columnar table is built and used, and
  `kingres_timepart` converts a partition to columnar and back with its rows kept,
  while without the preload that conversion is refused and the partition is
  untouched). The versions: `BUILD-INFO` lists every extension with its version, the
  catalog has the default version of each control file, the install and update scripts
  of this release are in the tree, and `ALTER EXTENSION ... UPDATE` takes a database
  from the versions of the earlier packages (`kingres_shard` 0.6, then, in a database of its own, 0.7 to 0.8, `kingres_ledger` 0.1,
  `kingres_timepart` 0.1, `kingres_columnar` 0.1) to the current ones (shard 0.9, timepart 0.3); on the node,
  `kingres.create_distributed_table` of a table that holds 1000 rows keeps them all. **The other major** (needs
  `--other-deb`): with the cluster running and data present, the package of the
  other major is refused by `apt-get install` and by `dpkg -i` with the message of
  the `preinst`, and nothing changed (version, programs, service, postmaster PID,
  data); after `apt remove` (data kept) it is refused again; with no package and
  a leftover data directory of this major it is refused; and after a purge it
  installs and starts (and the package of the first major is refused in turn).
- **`test-rpm.sh`** starts a clean container of the package's target (the dist tag of the file name; `almalinux:9`, `almalinux:10`, `fedora:44` or `fedora:45`, pinned by digest in `rpm/targets.txt`) with systemd as PID 1 (`Dockerfile.systemd-rpm`, image
  `kingres-rpm-test:systemd-<target>`) and does what `test-deb.sh` does with the RPM's own commands: the dependencies are downloaded,
  **the network is cut** and the RPM is installed from the cache (the install and the first start need no network); the
  package provides `kingres` and the major, conflicts with the other major's package, and neither provides nor requires the
  private libpq; owners, modes, `%config(noreplace)` flags, the user (uid below 1000, `/sbin/nologin` on el9 and `/usr/sbin/nologin` on the other targets), `Type=notify`,
  `LimitCORE=0`; the extension files, the licence files (marked as licence files), the throw-away server (`pg-smoke.sh`); the
  cluster flow and the extension checks of `flow.sh`; the sandbox; manager-only restart, `kill -9`, `systemctl restart`,
  stop and start with no crash recovery; an upgrade to the next release (`--upgrade-rpm`, built with `--revision 2`) that keeps
  data, restarts the database, keeps a changed settings file and makes no `.rpmnew`; the other major's package refused by `dnf`
  and by `rpm -i` (two packages conflict) with the old package, its service, postmaster and data untouched; remove (a changed
  settings file stays as `.rpmsave`, an unchanged one goes, data, user and group stay); the other major refused after a
  removal because of the data left behind, and after the data was removed by the documented commands it installs, starts, and
  the first major is refused in turn; reinstall brings the cluster back. SELinux is not run: the kernel of this machine has none
  (the test says so).
- **`test-verifier-package.sh`** needs no Docker and builds no PostgreSQL (run it in WSL with
  `go` on the `PATH`): it builds `kingres-verify` with `kingres/verifier/scripts/build-one.sh`,
  stages it in a small tree whose other programs are empty stand-ins, runs the real
  `deb/build-deb.sh` and looks into the package. It checks that the binary is in
  `/opt/kingres/bin` and linked from `/usr/bin`, that its manual page and `README.Debian` say an
  auditor must not rely on the copy, that the unit has `LimitCORE=0` once in `[Service]`, that a
  unit without the line or with another value is not built into a package, that the binary runs
  and has `release verify`, and, with a release and a key made in the test (never a real key), that
  the packaged binary is byte for byte the release file of the same version and that
  `release verify` of the packaged copy accepts that release and answers 1 for a changed binary
  and for another key. The checks that need a running node (`systemctl show -p LimitCORE` is 0,
  the manager's `/proc/PID/limits` shows a zero core limit, `BUILD-INFO` carries the SHA-256 of
  the installed binary) are in `test-deb.sh`, which needs Docker and a full build and was not run for
  this step.
- **`test-image.sh`**: the image builds under the name of its major; its labels
  (major, PostgreSQL version, KingresDB version, `AGPL-3.0-only AND PostgreSQL`)
  and `postgres --version` agree with the source tree; the five extensions are
  installed and created in a throw-away server and in the running node; the
  licence files are in the image; a container becomes healthy and is
  uninitialized; panel and favicon; non-root, read-only root file system, no
  capabilities; setup token handling; the cluster flow over the published port
  (a non-loopback caller, so `KINGRES_ALLOW_REMOTE_SETUP` is exercised); `docker
  stop` within the grace period with exit code 0 and "database system is shut
  down" in the instance log; `docker start`, `docker restart`, and a new container
  on the same volume, each with the same data and no crash recovery; no secrets
  in the image.
- **`test-compose.sh`**: the image of the major (labels checked); three nodes
  healthy and uninitialized on their ports, each running that PostgreSQL and
  holding the five extensions;
  three different tokens; the fingerprint in the log is the SHA-256 of
  `pki/bootstrap.crt`. Then one cluster of three servers, through the REST API
  only: kingres-1 is initialized (the full flow of `flow.sh`, with a role, a
  sharded database with the ledger and rows); kingres-2 is added by
  `addServer` on kingres-1 and kingres-3 joins by `joinCluster`, both with the
  certificate fingerprint pinned (a join with a wrong pin is refused first and
  leaves the node uninitialized with the same setup token). Checks: `listServers`
  on every node shows three healthy servers (`live` or `pendingRebalance`), one
  manager leader, the pin recorded; the administrator signs in on every node (a
  session is per server: the token of kingres-1 is only reported on the others);
  the role, the database and the distributed table of kingres-1 exist on the new
  servers; a sharded database `mesh` created through kingres-2 is ready on all
  three; a table created on kingres-1, distributed through kingres-3, written
  row by row on kingres-3, counted on all three; `docker compose restart` of
  kingres-2 (a follower) and, separately, a stop with rows written on kingres-3
  meanwhile (a row whose bucket is on the stopped server is refused, the others
  must be there after the start); stop and start of all nodes (exit code 0, data
  back, no crash recovery: when an instance does come back through crash
  recovery the test prints the node and what its instance, kingresd and the
  watchdog logged); ports bound to loopback; tear down. No check is a known
  failure any more: the servers exchange heartbeats, so a stopped follower is
  no longer listed as healthy. `--keep` leaves the nodes running for a look.

## Facts about `kingresd` the packaging depends on

Verified by the tests against the commit built:

1. Settings in `kingresd.json` use only existing keys (`listen`, `data-dir`,
   `pg-bin-dir`, `socket-dir`, `pg-port`, `pg-listen`, `log-format`, `log-level`);
   an unknown key stops the server. The environment overrides the file.
2. `kingresd` sends `READY=1`/`STOPPING=1`, leaves the instance running when it
   exits, adopts it at start, and `-stop-instances` stops it (fast shutdown).
3. `socket-dir` is `/run/kingres`; the instance's socket is `<socket-dir>/1/`.
4. `kingresd` creates `<socket-dir>/<id>` before every start of an instance,
   so the cluster comes back after a reboot, when `/run` is empty (the package
   test stops and starts the service, which removes the runtime directory). An
   earlier build did not, and the unit then created `/run/kingres/1` itself.
5. `kingres-psql` and the other prefixed programs do not find the instance's
   socket by default (PostgreSQL's compiled-in default is `/tmp`, and the socket is
   in `/run/kingres/1`); administrators connect over TCP (see above). Local socket
   logins are peer-authenticated for `kingresd`'s OS user only.
6. A cluster of the three compose nodes forms through `addServer` and `joinCluster` with
   pinned fingerprints (see "Development cluster"); the internal API must be on the port
   above the REST port.
7. `systemctl restart` restarts the database too (by design of `ExecStop`); the
   manager-only restart is a signal.
8. `kingresd` accepts the programs of PostgreSQL 18 and of PostgreSQL 19 and of no other
   major (`VerifyBinaries`); the package, the image and the compose nodes of either major
   become ready.

## The preload of `kingres_columnar`

**What the product does.** `kingresd` writes
`shared_preload_libraries = 'kingres_shard,kingres_ledger,kingres_columnar,pg_stat_statements,kingres_ldap_password'` for every instance
(`instance.PreloadLibraries`; `EnsureConfig` brings an older `kingres-managed.conf` up to date at the start of
`kingresd` and reloads a running instance, and the list takes effect at a restart). An optional library (`kingres_columnar`, `pg_stat_statements`, `kingres_ldap_password`) is left out when
the installation has no file for it. The parameter is managed: the settings API refuses a change of it
(`config_parameter_managed`). **Until an instance has been restarted with the new list** (an instance made by an
earlier package, or any instance of a cluster that was not restarted):

- `CREATE EXTENSION kingres_columnar` works, and a columnar table that already exists is
  read;
- `CREATE TABLE ... USING columnar`, an insert, `COPY`, and so every conversion of
  `kingres_timepart` (`convert_partition`, `convert_old_partitions`, the policy's
  `columnar_after`) are refused with `kingres_columnar must be listed in
  shared_preload_libraries to write columnar tables`; the partition stays a heap table with
  all its rows. The control plane refuses a conversion with `extension_missing` until every instance of every
  server has loaded the library, and says which one to restart (standbys of a group before its primary).

**Recommendation: preload it (the design's choice,
[analytics-phase12-storage.md](../docs/design/analytics-phase12-storage.md), question 6 and
section 4: "the package default lists all three").** The library registers a WAL resource
manager, which PostgreSQL accepts only while `shared_preload_libraries` is processed, so the
product cannot offer "columnar storage" or the conversion of old partitions (the point of
`kingres_timepart` since 0.2) without it, and `kingres_columnar` 0.2 (indexes, a parallel scan) is
dead weight in the package without it. What it costs every backend, from reading
`_PG_init` and the hooks in `contrib/kingres_columnar/src` (not measured):

- **No shared memory, no background worker, no `shmem_request_hook`**: nothing is added to
  the size of the shared segment, to `max_worker_processes` or to the start time beyond
  loading one library. The postmaster loads it once; backends inherit it.
- **One resource manager id (255, `KingresColumnar`)**, registered at start. The id is
  registered on the PostgreSQL wiki list of custom resource managers
  (<https://wiki.postgresql.org/wiki/CustomWALResourceManagers>) and is part of the
  WAL format; it never changes.
- **Hooks in every backend**: `object_access_hook` (every drop of a relation costs one
  `pg_class` syscache lookup and a test of its access method); `ProcessUtility_hook` (looks
  at `CREATE INDEX` and `REINDEX` only, to refuse the concurrent forms on a columnar table);
  `set_rel_pathlist_hook` (once per base relation planned: a syscache lookup of the access
  method, and a return when it is not columnar); `ExecutorStart_hook` (a test of
  `IsParallelWorker()`); transaction and subtransaction callbacks (at each commit and abort
  they flush the buffers of columnar writes the transaction made, an empty list otherwise).
  All of them chain to the hook that was installed before; the order in the preload list
  matters only for modules that replace a hook instead of chaining.
- About 20 `kingres_columnar.*` settings (most of them test knobs, not in the sample
  configuration), reserved under the prefix `kingres_columnar`.
- **A new obligation, not a per-backend cost**: once an instance has written columnar WAL,
  the library must be preloaded on it for as long as that WAL exists (crash recovery, archive
  recovery, base backups, `pg_rewind`) and on **every standby** of it, or the server may fail
  to start or to replay. So the preload is a property of the whole cluster, and it must
  never be taken away from an instance that holds columnar data.

**Preload behaviour.** `kingresd` writes `shared_preload_libraries` as `kingres_shard`, `kingres_ledger`,
`kingres_columnar`, `pg_stat_statements` and `kingres_ldap_password` (the library of the stored LDAP bind password, release 0.3.1; in this order; `kingres_shard` stays first) for every instance it makes.
The last two are left out when the installation has no library file for them. `kingres_columnar` is kept in the list
of an instance that has had it, even when the file is missing, because the instance may hold columnar WAL that it can
replay only with the library. `EnsureConfig` re-renders `kingres-managed.conf` at the start of `kingresd` when its list
differs from the one rendered now, so an instance made by an earlier package gets the new list at its next restart.

**Upgrade of an existing cluster.** The new list takes effect at the restart that a package or image upgrade does
anyway. On a rolling upgrade of a cluster with standbys, upgrade the standbys first: a primary that has begun to write
columnar WAL under the new list would otherwise be ahead of a standby that cannot replay it. The working path (preload
on, conversion both ways, indexed columnar table) is tested in the throw-away server of `pg-smoke.sh`, on both majors,
with the files of the package, and the flow test of this directory expects the new list.

## What is not included

- **No Patroni, no etcd, no metrics store** (decided: `kingresd` does the failover itself
  ([ADR 0021](../docs/adr/0021-failover-in-kingresd.md)) and exposes Prometheus-format metrics itself).
- `kingres-cli` is in the package and the image, but the compose test does not run it; removing or leaving servers, standbys and rebalancing in the compose test
  (the test does not exercise them, nor failover or switchover, which `kingresd` has; the cluster tests of the control plane cover those).
- RPM for other distributions than the RHEL 9 and 10 families and Fedora 44 and 45 (see rpm/README.md), arm64, Windows; package signing and an apt or dnf repository; image signing and
  publishing; SBOM; debug symbols package (`-dbgsym`); man pages beyond one-page stubs; the licences of every compiled-in Go and npm
  dependency as full texts (only the dependency lists are shipped); NLS and PL/Tcl (GSSAPI, LDAP and PAM are built in from release 0.3.0; PL/Python, PL/Perl, JIT and `kingres-dev` are optional packages from release 0.5.0).
- Package upgrades are tested for a revision bump, and the extensions of a database made by
  an earlier package are updated with `ALTER EXTENSION ... UPDATE` (from `kingres_shard` 0.6 and from 0.7,
  `kingres_ledger` 0.1, `kingres_timepart` 0.1 and `kingres_columnar` 0.1); there is no
  major-version path and no rollback; the instance is restarted on upgrade, and nothing here updates the extensions
  of existing databases for the administrator (the test does it by hand).
- No automated backup, no PITR archive configuration (pointers above only).

## What was run

This section is the record of the runs, in the wording of their time, with the
extension versions and counts of those days. The current state is described above and in the
[guide](../docs/guide/README.md).

### The run of 2026-11-28 (bundled third-party extensions)

pgvector 0.8.7, pg_cron 1.6.8, pgaudit 18.1 (PostgreSQL 18.7) and 19.0 (PostgreSQL 19.0), from the pinned archives:

- Build on a developer installation of both majors: the regression tests of each extension pass (pgvector 14 of 14, pg_cron 1 of 1, pgaudit 1 of 1; the TAP tests of pgvector and pgaudit are not run: the installation has no TAP kit); rebuilt in other work directories, the files have the same SHA-256.
- Release build (`docker build` of `docker/Dockerfile`, both majors, `ubuntu:24.04` pinned by digest): a first build with `KINGRES_EXT_ALLOW_UNPINNED=1` read the digests, a second without it passed the check against the registry; the ABI digests of the release profile are pinned and equal those of the assertion profile.
- `extensions/test/check-bundled.sh --image` on both images: 63 checks, 0 failed (digests, links, documents, a server with the three libraries preloaded, an HNSW index scan, a pg_cron job, an audit line). It found that `pg_cron.so` did not find `libpq.so.5` in the image (fixed: a run path in the recipe).
- `t/350_bundled_extensions.pl`: 116 tests on each major, passing (and `t/300` to `t/315` of the same suite on both majors). One test is a TODO: `check_cluster` reports a `mapGroup` extension as missing on the other nodes.
- Not run: the Debian package of the extensions (`build-deb.sh` and `test-deb.sh` were not run with them), the compose test, and any cluster test of `kingresd` with the real files.

### The run of 2026-11-28, second part (review fixes of the extension packaging)

- Image builds of both majors from the dated Ubuntu snapshot, the extension step run as the unprivileged user `kingres-ext` with the regression tests in it (the sandbox of the build does not allow a network namespace: the warning appears, the network is not cut off there); the files pass the check against the registry without `KINGRES_EXT_ALLOW_UNPINNED`. Found and fixed on the way: the run path of every library was `/work/stage/opt/kingres/lib` (lintian `custom-library-search-path`), now `/opt/kingres/lib`; the tests of the build did not find libpq of the private copy when the prefix is not installed.
- `check-bundled.sh --image` on both images: 64 checks, 0 failed. The Debian packages were made from the `/work` tree of the image build (the same bytes), lintian reports no error, `check-bundled.sh --deb` 53 checks, 0 failed, and `test-deb.sh` (install, cluster, restarts, upgrade, other major, remove, reinstall, purge) passes with 343 checks on each major. `test-release.sh` 70 checks, 0 failed (with the new refusal of KINGRES_EXT_ALLOW_UNPINNED). `stage-prebuilt.sh` staged the files of the image into a copy of the package tree: the same extension tree, and a file that was changed is refused.
- `t/300` and `t/350` (122 tests) pass on both majors, with the role tests of pg_cron.
- Not run: the compose test, a cluster test of `kingresd` with the real files, an RPM.
### The run of 2026-11-19 (kingres_shard 0.7, kingres_timepart 0.2, kingres_columnar 0.2)

Same machine, one major at a time, one docker build at a time. PostgreSQL 18 from
`kingres-18` at `824a695995` plus the working-tree `kingres/packaging`; PostgreSQL 19
from a scratch tree made as the sync does it (`kingres-19` at `91fcbffef0`, whose KingresDB
directories are older than those of `kingres-18`, with `contrib/kingres_*` and `kingres/`
replaced by those of `kingres-18` at `824a695995`, and the same packaging overlay), because
the branch `kingres-19` had not been synced yet (it carried `kingres_shard` 0.6 and
`kingres_columnar` 0.1). The same extension source built and passed on both majors.

| Check | PostgreSQL 18 | PostgreSQL 19 |
|---|---|---|
| `test/test-deb.sh` (the package of the other major as `--other-deb`) | 284 passed, 0 failed | 284 passed, 0 failed |
| `test/test-image.sh` | 177 passed, 0 failed | 177 passed, 0 failed |
| `test/test-compose.sh` | 178 passed, 0 failed | 178 passed, 0 failed |
| `lintian --fail-on error` | 0 errors, 0 warnings, 146 information tags | 0 errors, 0 warnings, 148 information tags |
| `shellcheck -x -P SCRIPTDIR` on `build/*.sh`, `deb/build-deb.sh`, `docker/*.sh`, `test/*.sh` | clean | clean |

The packages are 15,354,504 bytes (18) and 15,579,080 bytes (19). New in the numbers
(47 more checks in the package test and image test, 16 in the compose test): the versions
of the five extensions and their scripts, the updates from the earlier versions, the
conversion of a partition to columnar and back, a B-tree index on a columnar table, and
`create_distributed_table` of a table with rows (on one server in the package and image
tests, on three joined servers in the compose test).

### The run of 2026-11-16

The release builds and all tests below were run on 2026-11-16 on a 24-core WSL2
machine (Windows 11, Ubuntu 24.04, Docker Engine in the distribution), each major
from **a committed revision** with the working-tree `kingres/packaging` as an
overlay (`+overlay` in `BUILD-INFO`); a working tree with unfinished work was
never built:

| Major | Revision built | PostgreSQL | Artifacts |
|---|---|---|---|
| 18 | `kingres-18` at `2ccb0c3add` | 18.7 | `kingres_0.1.0+pg18-1_amd64.deb` (12,707,712 bytes), image `kingres:0.1.0-pg18` |
| 19 | `kingres-19` at `396d26e897` (the sync from `35913a2901`) | 19rc2 | `kingres_0.1.0+pg19-1_amd64.deb` (12,910,784 bytes), image `kingres:0.1.0-pg19` |

The image build took 112 s (18) and 91 s (19) with warm caches.

| Check | PostgreSQL 18 | PostgreSQL 19 |
|---|---|---|
| `test/test-deb.sh` (clean ubuntu:24.04, systemd; the package of the other major as `--other-deb`) | 237 passed, 0 failed | 237 passed, 0 failed |
| `test/test-image.sh` | 130 passed, 0 failed | 130 passed, 0 failed |
| `test/test-compose.sh` (three nodes joined into one cluster) | 162 passed, 0 failed | 162 passed, 0 failed |
| `lintian --fail-on error` (2.117) | 0 errors, 0 warnings, 143 information tags | 0 errors, 0 warnings, 145 information tags |
| `shellcheck -x -P SCRIPTDIR` (0.9.0) on every script (`build/*.sh`, `deb/build-deb.sh`, the maintainer scripts `preinst` `postinst` `prerm` `postrm`, `docker/*.sh`, `test/*.sh`) | clean | clean (the same scripts) |

Both majors now give the same numbers: this is the first run in which the tests
of PostgreSQL 19 that need a running node ran at all, and no check is marked as a
known failure any more. In these runs the check that `kingres_shard` can be
created after `kingres_columnar` still carried its marker and passed; the marker
was then removed and the image test of PostgreSQL 19 was run again on the same
revision (130 passed, 0 failed).

| Package test, the refusal of the other major | PostgreSQL 18 | PostgreSQL 19 |
|---|---|---|
| refused with data present (`apt-get install --allow-downgrades`, `dpkg -i`): same version, programs, postmaster PID, data | passed | passed |
| refused after `apt remove`; refused over a leftover data directory; installs after a purge (and its service becomes ready) | passed | passed |

Earlier runs, for the record. On 2026-11-15 (`kingres-18` at `1a7a04f3c2`,
`kingres-19` at `19f94d5279`) the tests of 18 gave 234 passed, 2 failed, 1 known
(package), 129 passed, 1 known (image) and 162 passed (compose); on 19 nothing
that needs a running node ran (102, 44 and 19 checks passed), because `kingresd`
refused the programs of PostgreSQL 19 (defect 1 below). Before that, the
integrator repeated the package test on commit `0e35d07ff5` (156 checks, 0
failed), and the first runs of the author gave 150 (package), 79 (image) and 140
(compose, commit `d546dcc06d`), before the tests were extended for two majors,
the five extensions and the licences.

## Defects of the product found by these tests

All four are fixed; they stay listed because the tests above are what found
them, and each has a check that fails if it comes back.

1. **`kingresd` refused PostgreSQL 19** (fixed in commit `5196e3da5a`;
   `kingresd` passes its own integration suite on 19 since `2aba6ea01e`).
   `VerifyBinaries` in `kingres/control-plane/internal/cluster/binaries.go`
   accepted only programs that print `(PostgreSQL) 18` in `--version`, so on 19
   the package, the image and the compose nodes installed and built but their
   service never became ready. It accepts both majors now.
2. **`kingres_shard` could not be created after `kingres_columnar` or
   `kingres_timepart` in one database** (fixed). Its install script ran
   `CREATE SCHEMA kingres;` and the control files of the other two say
   `schema = kingres`, which makes `CREATE EXTENSION` create the schema first.
   The tests create `kingres_shard` first, as the product does, and check the
   other order as well.
3. **`kingres_columnar` without the preload was stricter than its README said**
   (fixed in the README of the extension): `CREATE TABLE ... USING columnar` is
   refused without the preload, not only a write; a table made with the preload
   is read without it. The tests check both.
4. **Licence headers** (fixed in commit `5555b252a0`): 48 files of
   `kingres/control-plane`, `kingres/web` and `kingres/docs` carried the
   identifier of the PostgreSQL License in their header, against ADR 0024 and
   the `copyright` file of the package.

---

Copyright (c) 2026, RooyeKhat Media Co. Released under the GNU Affero General Public License, version 3 (AGPL-3.0-only); PostgreSQL's own files stay under the PostgreSQL License.
