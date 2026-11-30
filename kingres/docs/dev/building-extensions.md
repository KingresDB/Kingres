<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Building extensions

How a third-party PostgreSQL extension gets into a KingresDB package, how it is rebuilt when a version changes, and what an operator does for an extension that KingresDB does not bundle.
The design is [extension-management-phase15.md](../design/extension-management-phase15.md) ("Packaging") and [ADR 0029](../adr/0029-third-party-extensions-come-from-a-registry-and-are-installed-cluster-wide.md).
The files are in [`kingres/extensions/`](../../extensions) (the registry and one folder per extension) and [`kingres/packaging/extensions/`](../../packaging/extensions) (the scripts).

There are two ways to run an extension, and only the first is supported:

1. **Bundled** (this document, parts 1 to 8). The project builds the extension from a pinned upstream release against KingresDB, ships the files in its own packages and images, and lists the extension in the registry with the SHA-256 of each file. The first list was **pgvector**, **pg_cron** and **pgaudit** (the owner's decision of 2026-11-25); **pg_cron was taken out of release 0.2.0** (2026-11-29: it cannot be switched on through the control plane yet), so **pgvector** and **pgaudit** are the bundled ones, pg_cron is a refused entry of this release in the registry, and its recipe is in the git history until the release that brings it back.
2. **By hand** (part 9), for an extension that is not bundled. It needs `kingres_shard.allow_unlisted_extensions` and is not supported.

## 1. The rules

- **No binary made by someone else is loaded.** A PGDG or distribution package of an extension is built against stock PostgreSQL, with other compile options and other library versions. The magic block that PostgreSQL checks at load does not cover the layout of structs, so such a binary would pass the check and could still be wrong. Every bundled extension is compiled against the `pg_config` of the KingresDB build it ships with.
- **Nothing is downloaded at run time**, by `kingresd` or by the server. The package carries the files. The only download is the one of the build, from the project's official release URL, with a pinned SHA-256.
- **A new extension, or a new version of one, is a new KingresDB release.** The registry lists the tested versions only.
- **Nothing is built before the owner has approved the entry.** `docs/design/extension-management-phase15.md` ("Candidates") says which rows are approved. Do not add a recipe for a row that is not.
- **No extension that duplicates a component of KingresDB** (sharding, time partitioning, the ledger, columnar storage, sketches, failover) is ever bundled. It is a refused entry of the registry.

## 2. What is in the repository

```
kingres/extensions/
  extensions.yaml            the registry: the entries, with the SHA-256 of each file of a bundled one
  <project>/                 one folder per bundled extension, named after the upstream project
    source.yaml              the pinned upstream release for each PostgreSQL major
    recipe.yaml              how it is built and what ships
    NOTICE                   the licence notice that travels with the binaries
kingres/packaging/extensions/
  build-extension.sh         builds one extension for one major and installs it into a staged tree
  build-all.sh               builds every recipe for one major and checks the result against the registry
  abi-digest.sh              the ABI guard: digests of the struct layouts of an installation, and the check against the pins
  abi/pg<major>-<profile>.abi   the pinned digests
  test/check-bundled.sh      checks an installed tree, a package or an image
kingres/control-plane/internal/extregistry/extbuild/
                             the helper program of the scripts: reads and checks the recipes, checks the archive, lists the files,
                             writes the SBOM, writes the files into the registry, computes the ABI digests (Go, tested)
```

No binary and no upstream source is stored in git.

### `source.yaml`

```yaml
name: pgvector
license: PostgreSQL                  # SPDX id; the build refuses an empty one and one that is not on the list of the main package
homepage: https://github.com/pgvector/pgvector
sources:                             # one entry per set of majors; pgaudit has one release line per major
  - majors: [18, 19]
    version: 0.8.7                   # the upstream release: exact, never "latest" or a branch
    controlVersion: 0.8.7            # default_version of its control file: what pg_extension shows, and what the registry lists
    url: https://github.com/pgvector/pgvector/archive/refs/tags/v0.8.7.tar.gz
    sha256: cac0b10c...              # of the archive
    commit: f37c13f6...              # the git commit that the archive was made from
    strip: 1                         # leading directories of the archive that are removed
    signature: "none: upstream publishes no signature for its releases; the SHA-256 and the commit are pinned"
```

The URL must be `https`, must have no query, must contain the version and must be on one of the hosts in `AllowedHosts` (`github.com`, `api.pgxn.org`, `ftp.postgresql.org`; a new host is a reviewed change of `extbuild/recipe.go`). The licences that the main package may carry are in `AllowedLicenses` (`PostgreSQL`, `MIT`, `BSD-2-Clause`, `BSD-3-Clause`, `ISC`, `Apache-2.0`, `Zlib`): a copyleft or a source-available licence is refused. PostGIS (GPL) is a separate package by decision of the owner and has its own recipe format later.
The two bundled today are both under the PostgreSQL License (checked in their `LICENSE` files: pgvector, pgaudit).

Neither publishes a signature for a release. The recipe says so (`signature: "none: ..."`); it cannot be left out. A project that signs its tags or archives gets `gpg: <fingerprint>` or `tag: <fingerprint>` and the build must then verify it (not needed yet).

### `recipe.yaml`

```yaml
name: pgvector
extension: vector                    # the name that pg_extension spells (the base name of the control file)
build: pgxs
makeVars:                            # passed to make on the command line
  OPTFLAGS: ""                       # pgvector defaults to -march=native, a binary that runs only on the CPU that built it
libraries: [vector]                  # the shared libraries that make install puts in the library directory
files:                               # the files of the extension directory that ship ("${VERSION}" and "${CONTROL_VERSION}" are replaced)
  - vector.control
  - "vector--${CONTROL_VERSION}.sql"
omit:                                # installed and not shipped, each with its reason
  - {pattern: "vector--*--*.sql", reason: "update scripts from earlier versions; ..."}
neededLibraries: [libc.so.6, libm.so.6]   # what the built library may depend on (DT_NEEDED)
licenseFiles: [LICENSE]              # files of the source tree that travel with the binaries
tests:
  installcheck: true                 # the regression tests of the extension run in the build
  preload: [pgaudit]                 # shared_preload_libraries of their temporary instance
  config: ["pgaudit.log = 'ddl'"]
matrix: ext-pgvector                 # the id of the test matrix of the registry entry
```

Every field is checked against a fixed format before it is used (`extbuild vars`): a value cannot carry a quote, a space where none is allowed, a path or a shell word. Every file that `make install` puts down must be named in `libraries`, `files` or `omit`; one that is in none of them fails the build, so a new upstream version cannot add a file to the package without a review.

### The registry entry

A bundled entry of `extensions.yaml` says `bundled: true`, the tested version of PostgreSQL 18 (`testedVersion`), the versions per major, and the files:

```yaml
    files:
      - {major: 18, path: "$extdir/pgvector/vector.so", sha256: "2624350c..."}
```

`$extdir` is `<prefix>/extensions`, the directory next to `bin` that `kingresd` reads on every server before it switches an extension on (`KE009` when a file is missing or another build). A test (`TestTheRegistryAgreesWithTheRecipes`) checks that the registry and the recipes say the same: the versions are those of the control files of the pinned sources, the files listed are exactly the files the recipe ships, and every bundled entry has a folder.
The text of the entry (`limits`, `placement`, `preload`, `workerSlots`) is the honest statement of what the extension does in a cluster; it is shown in the console. Write it from what the matrix of the extension showed, not from the documentation of the extension.

## 3. Building

```
kingres/packaging/extensions/build-extension.sh pgvector --major 18 --pg PREFIX [--stage PREFIX] [--work DIR] [--doc-out DIR] [--cache DIR]
```

`--pg` is an installation of KingresDB that has `bin/pg_config`, the headers and the PGXS files: the staged tree that `build/build.sh` has before it prunes the development files, or an installation made by `kingres/dev/build.sh`. It is never modified. The steps (the header of the script has the details):

1. read and check the recipe, run the ABI guard (part 4);
2. download the archive into a **new directory**, check its SHA-256, the commit that a git archive records in its header and every entry of it (no absolute name, no `..`, no device, no link that leaves the tree), and only then extract it;
3. build with PGXS (`LC_ALL=C TZ=UTC SOURCE_DATE_EPOCH`, `-ffile-prefix-map` so that no path of the work area is in a file), install into a DESTDIR, and sort every installed file as shipped, omitted or an error;
4. strip the libraries, check that each has `Pg_magic_func`, that its `DT_NEEDED` libraries are the ones the recipe allows and that its run-time search path is the library directory of the installation;
5. install into a private copy of the installation and run the regression tests of the extension there (`make installcheck` with a temporary instance, the preload and the settings of `tests`), so that the layout of the package is what is tested. The tests are not run by a root user (PostgreSQL refuses to start as root); the image build runs as root and relies on the digests instead (part 6);
6. install into the stage, write the licence files and the SBOM, and print the files with their SHA-256.

`build-all.sh --pg PREFIX --major N` runs every recipe of `kingres/extensions` and then checks the whole staged tree against the registry (`extbuild`'s companion in `gen -stage`): a file that is missing, another build, or staged and listed by no entry, fails.

### Where the files go

```
<prefix>/extensions/<project>/<file>                    the real files: library, control file, install and update scripts
<prefix>/lib/postgresql/<library>.so                    a link to the file above
<prefix>/share/postgresql/extension/<file>              a link to the file above
<prefix>/share/doc/... (the package: /usr/share/doc/kingres/extensions/<project>/{NOTICE,LICENSE,sbom.cdx.json,abi.txt})
```

PostgreSQL finds the control file, the scripts and the library where it always looks (through the links), and `kingresd` hashes the real file that those links point to, in the folder that the registry names. One copy of each file, one digest: the digest that is checked is the file that is loaded. The files are root-owned and read-only in the package.
A recipe that installs a file into the folder of another extension is refused by the same rule: every file below `extensions/` must be listed by the registry entry of its extension.

### What the package and the image carry

Each extension is part of the **main package** (`kingres_<version>+pg<major>-<revision>_amd64.deb`) and of the **image** (`kingres:<version>-pg<major>`); there is no separate package and no separate image, as the design says (the PostGIS package comes later, pinned to the exact KingresDB version). The package depends on nothing more: the libraries that an extension needs (libpq, for one that links it) are the ones of the product. The Debian `copyright` file carries a stanza for each extension. The SBOM of each is in `/usr/share/doc/kingres/extensions/<project>/sbom.cdx.json` (CycloneDX 1.5: the component with its pinned source, licence and digests, the files with their digests, the system libraries it depends on, the ABI digest and the compiler).

## 4. The ABI guard

`abi-digest.sh --check PREFIX` compiles a small probe against the headers of the installation, reads the layout of fifteen structs (`PlannerInfo`, `Query`, `Plan`, `EState`, `TupleTableSlot`, `RelationData`, `IndexAmRoutine` and eight more that planner and executor hooks read) from the debug information of the object, and digests it: one digest for each struct (the struct and what it embeds by value, so a failure names the struct), one for everything they reach through pointers, and a combined one. The result is compared with `kingres/packaging/extensions/abi/pg<major>-<profile>.abi`. The profile is `release` (assertions off, the product) or `assert` (assertions on, the developer builds, where some structs are larger).
A core patch of KingresDB that changes one of these layouts fails the guard, in the same change, and the pins are then changed in a reviewed commit. The combined digest is written into the SBOM of every extension.

`abi-digest.sh --pin PREFIX` writes the pin of the installation's major and profile. Pin the `release` profile from the release build (the image), never from a developer build.

## 5. Reproducibility

Two builds of the same recipe against the same installation with the same compiler give the same files, whatever the work directory (tested: another path of another length gives the same SHA-256 for both extensions on both majors (it was three while pg_cron was bundled)). The inputs that matter are the pinned archive, the headers and `pg_config` of the installation, the compiler and the linker. The release image is built in `ubuntu:24.04` pinned by digest, **with unpinned apt packages** (as the rest of the product): a new `gcc` or `binutils` of that release can change the bytes. A build then fails the check against the registry, which is the intended behaviour: nobody ships a file that is not the tested one. The remedy is to build again in the new environment, run the matrix again, and pin the new digests in a reviewed commit (part 7).

A deb that is built on the build host and an image that is built in the container must carry the same bytes, because one registry checks both. A release therefore needs the host and the container to have the same compiler; see the release notes of the extension packaging in the packaging README.
The compiler is pinned by a **dated snapshot of the Ubuntu archive** (`UBUNTU_SNAPSHOT` in `docker/Dockerfile`, `snapshot.ubuntu.com`) next to the base image digest, so the packages of the build stage are the same in every build of one recipe. A new snapshot is a reviewed change followed by new digests (part 7).

### One build for every package

The image build is **the** build of the extension files. The Debian package is made from those same files, not from a second build on the host (a second compiler patch level would give other bytes, and one registry checks both): build the image, take the files out of it (`extensions/extract-from-image.sh IMAGE DIR`) and give them to the package build (`build/build.sh --prebuilt-extensions DIR`, which stages them with their links through `extensions/stage-prebuilt.sh` and still checks the staged tree against the registry). `release.sh` does this when images are built: the image first (refused when it is labelled `org.kingres.extensions.unpinned` or marked), then `extract-from-image.sh`, then `build.sh --prebuilt-extensions`; without images the extensions are built on the build machine and must match the registry. The RPM keeps its own build (a hook comment in `release.sh`): it needs the el9 build of the extensions and an el9 digest set.

### One set of digests per platform

`files[].sha256` belongs to a **platform** and a **major**: one set per (platform, major). `platform` names the operating system release and the architecture that built the files (`ubuntu2404-amd64`, `el9`); a line without `platform` is the default platform, `ubuntu2404-amd64`, the one of the Debian package and the image. The files of one platform cannot be copied to another (the glibc of Ubuntu 24.04 is 2.39, the one of EL9 is 2.34), so a platform has its own build and its own digests, never "any of several" digests for one platform.

- **Which set a server checks.** The build writes the line `platform: <name>` into `share/BUILD-INFO` (`KINGRES_PLATFORM`, default `ubuntu2404-amd64`). `kingresd` reads that line from the installation of each server (no `/etc/os-release`) and checks the files against the set of that platform and the major of the server; a server whose BUILD-INFO says nothing is the default platform. The catalogue, the switch plan, the preload check and the package check all use it.
- **An empty set fails closed.** A bundled extension that ships files and has no set for the platform that a server runs is `missing` on that server (`KE004`): it cannot be switched on and it is never "not applicable". So the el9 set can stay empty until the RPM build adds it; an RPM install before that cannot switch the extensions on.
- **How the RPM build fills its set.** It builds the extensions in its own pinned EL9 builder with `KINGRES_PLATFORM=el9 build/build.sh` (the same `build-all.sh`; the check at the end compares with the registry's set of that platform), first with `KINGRES_EXT_ALLOW_UNPINNED=1` to read the digests, then `extbuild files -dir <stage>/extensions/<project> -name <project> -major N -platform el9 > d.yaml` and `extbuild registry -registry kingres/extensions/extensions.yaml -name <entry> -digests d18.yaml -digests d19.yaml`, which replaces only the sets that it is given and keeps the others; then `go generate ./internal/extregistry`, a second build without the variable, the matrix on that platform and a reviewed commit. `check-bundled.sh --tree` reads the platform from BUILD-INFO and checks that platform's lines. The ABI pins are per major and profile, not per platform; a platform whose headers lay out the structs otherwise needs its own pin files.
- **The RPM targets, as done.** `rpm/Dockerfile` builds as root with the user `kingres-ext` for the extension step, `KINGRES_PLATFORM=<target>` and `KINGRES_EXT_OFFLINE=1` (the Docker build cannot cut the network; the build says so). Per target and major: `KINGRES_EXT_ALLOW_UNPINNED=1 rpm/build-rpm.sh --target T --rev R --out DIR` (the discovery build; its package is marked and `make-rpm.sh` refuses to make one without the variable), then `extbuild files -dir <rpm contents>/opt/kingres/extensions/<project> -name <project> -major N -platform T` for each project and `extbuild registry`, `go generate ./internal/extregistry`, a reviewed commit, and a second build **without** the variable, which must say "the staged extensions are what the registry says". The package carries the files in `/opt/kingres/extensions/<project>/` with the links, and `/usr/share/doc/kingres/extensions/<project>/` (NOTICE, LICENSE, sbom.cdx.json, abi.txt); there are no packages of their own. `test-rpm.sh` runs `check-bundled.sh` inside the installed package, and `release.sh` refuses a target that has no set for both majors (`--rpm-without-extensions NAME` says it ships without them on purpose).
- **What pins the toolchain of an RPM target, and what does not.** The base image is pinned by digest (`rpm/targets.txt`), and so is the Go and Node.js toolchain; the dnf packages (gcc, binutils, glibc-devel, redhat-rpm-config and what they pull in) are **the updates of the day the builder layer was made**, not pinned: Alma and Fedora mirrors keep only the newest build of a package (Fedora removes the older ones from the updates repository, AlmaLinux keeps the current minor). Inside one builder (one Docker layer cache) the digests are stable: the discovery build and the second build of a target, and the builds of both majors of one day, gave the same files. A rebuilt builder on a later day can pull another gcc or binutils and then a library of an extension may get other bytes, so the second build fails the registry check ("the staged extensions are what the registry says" is missing) and the set must be pinned again. **The remedy** is a dated, immutable package source for the builder, as `docker/Dockerfile` has for Ubuntu (`UBUNTU_SNAPSHOT`): a mirror snapshot of the minor release of AlmaLinux (`vault.almalinux.org/<minor>` for el9 and el10 once the minor is no longer the current one, or a project mirror made with `reposync` on the day of the pin) and, for Fedora, a Koji or `reposync` snapshot of the `fedora` and `updates` repositories; or the exact NVRs of gcc, binutils and glibc-devel with `dnf install name-version-release`, which fails at once when the build no longer exists on the mirror. Neither is done yet; until it is, a release is built from the layer cache of the pinning builds or the sets are pinned again in the release commit.

### The build is not a place for the network, root or an unchecked file

After the archive is checked, the build runs as an unprivileged user (`KINGRES_EXT_BUILD_USER`, the user `kingres-ext` of the Dockerfile) and, where the kernel allows an unprivileged user namespace, without a network (`KINGRES_EXT_OFFLINE=1`; it says so when it cannot). The regression tests of each extension run in the same step, as that user (initdb refuses root). The helper programs are built before that step with the modules of the recipe (`go mod download` is the one fetch of the recipe, verified by `go.sum`); the extension step downloads only the archive. The archive is copied once to a private read-only file; that copy is hashed, checked and extracted, and every link in an archive is refused.

**What the commit check is.** The commit that a git archive records in its header is part of the hashed bytes, so it is not a second authentication: it is a cross-check made when the digest is pinned (the maintainer sees that the archive is the one of the tag). The authentication is the SHA-256 in `source.yaml`.

**Licence texts.** The copyright lines of the Debian `copyright` stanzas were compared with the `LICENSE` files of the two releases: pgvector (PostgreSQL Global Development Group 1996-2026, Regents of the University of California 1994) and pgaudit (the copyright is novated to the PostgreSQL Global Development Group). Compare them again when a version changes.

## 6. The check on a server

`kingresd` hashes `<prefix>/extensions/<project>/<file>` of every server before it switches an extension on (`KE009`), `check_cluster` repeats the check, and the preload check compares the library. `test/check-bundled.sh` does the same from the outside, for a tree, a package or an image:

```
kingres/packaging/extensions/test/check-bundled.sh --tree /opt/kingres [--registry FILE]
kingres/packaging/extensions/test/check-bundled.sh --image kingres:0.2.0-pg18
kingres/packaging/extensions/test/check-bundled.sh --deb kingres_0.2.0+pg18-1_amd64.deb
```

It compares the SHA-256 of every listed file with the registry for the major of the tree, checks the links, the licence files and the SBOM, and starts a throw-away server with the library preloaded to create each extension and use it (a vector query with an index, an audit line).

The digest of an entry is the digest of the file that is **loaded**: for a library, the file in the library directory, and for the control file and the scripts, the file in the share directory (the links of part 3), and the digest of the verified copy in `extensions/`. The two must be equal and equal to the registry's; a hand-copied library or a link that points elsewhere is a mismatch, and the preload check needs both digests to be right (not either).

**Required settings.** An entry can require settings (`settings:` in the registry: `value`, `notValue` or `atMost`, with the reason). `kingresd` reads them on every server where the library is loaded and refuses to switch the extension on while one is wrong (the blocker `requirementMissing`, `KE004`): `pgaudit.log` not `none` for pgaudit (the entry of pg_cron had `cron.use_background_workers = on` and `cron.max_running_jobs` at most 4; those settings are hidden parameters that the configuration API refuses, which is why pg_cron was taken out of 0.2.0). A setting of a library exists only after the library is loaded, so the order is: add the library on the Preload page and restart, set the setting, switch the extension on.

**What the check does not see.** The digests are read when the extension is switched on, when a task checks the packages and when `check_cluster` runs; between two checks a file can be swapped by anyone who can write to the installation (root): there is a window, and the files are root-owned and read-only so that only root can. When the verified copy and the loaded file differ, the digest that `kingresd` reports is `<copy digest>!=<loaded digest>`, which is never the registry's, so a wrong copy under a right loaded file is a mismatch too and both digests are visible. `pgaudit.log` is read as pgaudit reads it (a list, case-insensitive: `none` empties it, `-x` takes a class out, so `all, -misc, ...` that resolves to nothing counts as none); a setting made for a role or a database (`ALTER ROLE ... SET pgaudit.log`) is not seen, and the settings are checked when the extension is switched on only, not afterwards.

**Network in the image build.** The extension step cannot be a `RUN --network=none` of its own: `build.sh` is one step that also runs `npm ci` and `go mod download`, so the archives are fetched in the same step. Where the kernel allows an unprivileged user namespace the extension build is cut off from the network (`KINGRES_EXT_OFFLINE`); in the Docker build it does not, and the build says so. The installation of `ca-certificates` in the builder comes from the archive of the day (the snapshot needs it to be reached over https); it carries trust roots and does not change the bytes of the extensions, and the first real builds reproduced the digests that the registry pins.

## 7. Pinning the digests, and changing a version

Pin from the release build, in the release environment:

1. Build with the digests not yet pinned: `docker build --build-arg KINGRES_EXT_ALLOW_UNPINNED=1 ...` (or `KINGRES_EXT_ALLOW_UNPINNED=1 build/build.sh`). The build does not fail on a digest that differs; it writes `info/ext-digests-<project>-pg<major>.yaml`. **Such a build is marked**: BUILD-INFO says `UNPINNED extensions`, the SBOM of each extension has the property `kingres:unpinned`, the image has the label `org.kingres.extensions.unpinned`; `check-bundled.sh` fails on the marker, `extract-from-image.sh` refuses it, and `release.sh` fails when the variable is set and when a build is marked. The variable does not skip the ABI guard: a new ABI profile is pinned with `abi-digest.sh --pin` on an installation of that profile.
2. Write them into the registry and regenerate:
   `extbuild registry -registry kingres/extensions/extensions.yaml -name vector -digests ext-digests-pgvector-pg18.yaml -digests ext-digests-pgvector-pg19.yaml`, then `go generate ./internal/extregistry` in `kingres/control-plane`.
3. Pin the ABI digests of the release profile (`abi-digest.sh --pin`) when they are new.
4. Build again **without** the variable: it must pass. That second build is the proof that the build is reproducible and that the registry is what the package carries.
5. Run the matrix (part 8) on both majors.

To change a version: change `source.yaml` (version, controlVersion, url, sha256 and commit together), the `versions` and `testedVersion` of the entry, and the `omit`/`files` patterns if the upstream release added a file; build; pin; run the matrix. A version that cannot be installed fresh (upstream ships no install script for it) can still be listed if a package upgrade makes it reachable; `ALTER EXTENSION ... UPDATE` goes along the scripts that ship.

To add an extension: the owner approves the row; add the folder (`source.yaml`, `recipe.yaml`, `NOTICE`); build it on both majors; write the entry from what the matrix shows (placement, preload and rank, worker slots, limits, locks); pin; run the matrix; list it in the operator guide.

## 8. The matrix

`contrib/kingres_shard/t/350_bundled_extensions.pl` runs the matrix of the design on the two bundled extensions (it skips itself when the files are not installed in the installation that runs it):

```
KINGRES_PG=<installation with the five extensions and the bundled ones> kingres/dev/ext.sh kingres_shard sync tap     # PROVE_TESTS=t/350_bundled_extensions.pl
```

It covers: the registry rows, the refusals of the server while a library is not preloaded, the restarts, install, the version rules (`KE001`), drop with its dependents (`KE008`), `add_node` with and without the files of the extension (`KE003`), a distributed table with a vector column, HNSW and IVFFlat indexes on the leaves, the answer of the complete scan against a local twin, a bucket move, a reference table, the audit lines of pgaudit on every node and a setting that is one node's own, and the promoted standby of the map group primary. What `kingresd` does with the registry (the package check with the digests, the preload change with its restart order, the tasks) is tested in `internal/ops` with fixtures, and `internal/extregistry` tests that the entries of these extensions are what those checks need (every file below its project folder, a changed or missing file found, a preload library with its `<library>.so`). The cluster tests of `kingresd` with the real files are described below.

**The cluster tests with the real files.** `internal/clustertest` has `TestBundledExtensionsWithTheRealFiles` and, with the real library `pgaudit`, `TestPreloadChangeOrderAndRollbackOnACluster`. They need an installation that holds the extension files of a **release build** (the tree of an image, put in with `extensions/stage-prebuilt.sh`; the files of a developer build do not have the digests of the registry) and the variable `KINGRES_TEST_REAL_EXTENSIONS=1` (`run-integration.ps1 -Install <that installation> -TestEnv KINGRES_TEST_REAL_EXTENSIONS=1`). Without it they skip, and the skip is on the allow-list of `scripts/wsl-allowed-skips.txt` with its reason. Every run prints either `REAL-EXTENSION TESTS RUN: ...` or `REAL-EXTENSION TESTS SKIPPED: ...`: **the record of the release gate must show the RUN line** (for both majors); a gate whose record has the SKIPPED line has not run these tests.

## 9. An extension that is not bundled

KingresDB does not support it and does not test it. The administrator

1. builds the extension against **the same build of KingresDB that runs the servers**: the `pg_config`, the headers and the PGXS files of that build. The packages carry no development files yet (`build/build.sh` prunes them; a `kingres-dev` package is a later step), so today this means building KingresDB from the source tree of the release with the release recipe and keeping the tree before the pruning, or using an installation of the same commit made by `kingres/dev/build.sh` for tests only;
2. runs `make PG_CONFIG=<prefix>/bin/pg_config && make install` and puts the files on **every server by hand**, including every standby, with the same version;
3. adds the library to the preload list if it needs one (the preload allowlist takes registry libraries only, so an unlisted library is set in the configuration files by hand, and `check_cluster` cannot compare it);
4. sets `kingres_shard.allow_unlisted_extensions = on` in the configuration file of every server (`kingres-unsupported.conf`, a restart is needed). Every use is audited and the console shows the red banner. The setting never lets a refused extension (`KE002`) or a lock through.

The overlay file that an earlier draft of the design had (a file that adds `supported` entries) is **not built**: the design dropped it. A supported entry is a bundled and tested one, and only a release adds it.
