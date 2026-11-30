<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Releases: one KingresDB per PostgreSQL major

KingresDB is released for every supported PostgreSQL major at the same time, from one state of its own code. Whoever installs it chooses the major: the newest KingresDB on PostgreSQL 18, or the newest KingresDB on PostgreSQL 19. The decision behind this is [ADR 0023](../adr/0023-one-extension-source-for-several-majors.md); the mechanics of following upstream are in [upstream-sync.md](upstream-sync.md).

## Product branches

| Branch | PostgreSQL | What it is |
|---|---|---|
| `kingres-18` | 18 | Upstream tag `REL_18_x`, the core patches, and the KingresDB directories. Development happens here; it is the default branch |
| `kingres-19` | 19 | Upstream tag `REL_19_x`, the same core patches, and the same KingresDB directories |

The KingresDB directories are `contrib/kingres_*` and `kingres/`. They are byte for byte the same on both branches at every release: `git diff kingres-18 kingres-19 -- 'contrib/kingres_*' kingres` prints nothing. The core patches ([core-patches.md](core-patches.md)) are the same changes applied to each major's files.

## How a change reaches `kingres-19`

1. The change is made and committed on `kingres-18`. It may be committed only when the suites of every extension it touches pass on both majors ([testing.md](testing.md), "Running the suites on both PostgreSQL majors").
2. A sync commit on `kingres-19` takes the KingresDB directories from `kingres-18` as they are at a named commit: `git checkout <commit of kingres-18> -- 'contrib/kingres_*' kingres`, with the message `sync from kingres-18 at <short hash>`. Nothing is edited by hand on `kingres-19` inside those directories. A file that exists on `kingres-19` and no longer on `kingres-18` is removed in the same commit.
3. A core patch that changes is applied to `kingres-19` as its own commit, with the register entry updated on `kingres-18` first.

`kingres-19` is never rebased and never force-pushed by a sync. A new upstream minor release is taken as described in [upstream-sync.md](upstream-sync.md).

## What a release is

A release is one commit of `kingres-18` and the sync commit of `kingres-19` made from it, both tagged, with the artifacts built from each.

| Thing | PostgreSQL 18 | PostgreSQL 19 |
|---|---|---|
| Tag | `kingres-<version>-pg18` | `kingres-<version>-pg19` |
| Debian package | `kingres_<version>+pg18-<revision>_amd64.deb` | `kingres_<version>+pg19-<revision>_amd64.deb` |
| RPM, one per target (RHEL 9 and 10 families, Fedora 44 and 45; since 0.2.0) | `kingres-pg18-<version>-<revision>.el9.x86_64.rpm`, `.el10`, `.fc44`, `.fc45` | `kingres-pg19-<version>-<revision>.el9.x86_64.rpm`, `.el10`, `.fc44`, `.fc45` |
| Image tag | `kingres:<version>-pg18` | `kingres:<version>-pg19` |
| What the server reports | `18.x (KingresDB <version>)` | `19.x (KingresDB <version>)` |

`<version>` is `kingres_version` in the top-level `meson.build`, the same on both branches. `kingres:<version>` without a suffix is not published: the major is always chosen explicitly.

Before a release is tagged, on each branch:

- the whole tree builds without a compiler warning and the upstream regression suite passes;
- the suites of every KingresDB extension pass in tree;
- the integration suite of the control plane passes against instances of that major;
- the package tests pass (the Debian package, the RPM, the image, and the three-node compose cluster);
- the console's checks pass (they do not depend on the major, and are run once);
- the heading of the release in `kingres/CHANGELOG.md` carries its date, set by hand in the commit that is tagged (for example `## [0.1.0] - 2026-11-28` in place of `## [0.1.0] - not released`). The release script reads the changelog from the commit `--commit18` and never edits it, so a heading left as it is would be tagged as it stands. The heading must still start with `## [<version>]`, which is what the script matches, and the section must have no `### Pending` part.

A cluster runs one major: all its servers are installed from the same branch. Moving a cluster from one major to the next is a separate procedure that is not designed yet.

## The patch release 0.1.1 (2026-11-28)

0.1.1 is the first patch release. It was published on 2026-11-28 as `kingres-0.1.1-pg18` (commit `b70e7d0c90`) and `kingres-0.1.1-pg19` (commit `c796d5f43f`), and fixes one wrong answer of the pushdown of an outer join (the `[0.1.1]` section of [../../CHANGELOG.md](../../CHANGELOG.md)). How it was made, as a record for the next patch release:

- **A maintenance branch per minor line.** A patch release of a minor line is made on a maintenance branch of that line, so that the new work of the product branches stays out of it: `kingres-18-0.1` and `kingres-19-0.1` for the line 0.1.
- **The tags were made by hand** on the two maintenance commits (`kingres-0.1.1-pg18`, `kingres-0.1.1-pg19`). The release script was not used for the tags.
- **The sums were signed with tools built from `kingres-18`.** The `release.sh` in the tag predates the signing of the product checksums, so `kingres-SHA256SUMS` and `kingres-SHA256SUMS.note` were made with the script and the verifier of `kingres-18`, and signed with the release key. A verifier of 0.1.0 cannot check them (it refuses a `+` in a name and files over 256 MiB).
- **A date mistake.** The heading of the `[0.1.1]` section in the CHANGELOG of the tags says 2026-11-29; the release was published on 2026-11-28. The tag is not moved. The CHANGELOG of `kingres-18` has 2026-11-28.
- **The release pages of 0.1.0** were edited to say "Superseded by 0.1.1". The verifier was not released again; its files stay on the page of `kingres-0.1.0-pg18`.

## The release 0.2.0 (2026-11-30)

0.2.0 is the second release, made for both majors by the release script from the commits of `kingres-18` and `kingres-19` (the tags `kingres-0.2.0-pg18` and `kingres-0.2.0-pg19`). It carries the section `## [0.2.0] - 2026-11-30` of [../../CHANGELOG.md](../../CHANGELOG.md): the management of third-party extensions with pgvector and pgaudit bundled (pg_cron was planned and was taken out on 2026-11-29: it cannot be switched on through the control plane yet), `kingres_shard` 0.10, `kingres_timepart` 0.4, `kingres-cli`, the RPM packages, Go 1.27.4 and REST contract 0.35.0. The date of the heading was set by hand in the commit that is tagged, as the rule above says.

- **The product checksums are signed.** The release page of each tag carries `kingres-SHA256SUMS` (the plain names of the files of both majors) and the signed note `kingres-SHA256SUMS.note`, made by `release.sh` with the release key; 0.1.1 had them made by hand, 0.1.0 had no signed sums.
- **The RPM packages are part of the release.** One file per target (`el9`, `el10`, `fc44`, `fc45`) and major, built from the same commit as the Debian package and listed in the signed sums; the required checks `package-rpm-<target>` and `package-rpm-selinux-<target>` are in the record of the final checks of the release.
- **The images are on Docker Hub.** After the release pages exist, the images are pushed as `kingres/kingres:0.2.0-pg18` and `kingres/kingres:0.2.0-pg19`, and `latest-pg18` and `latest-pg19` are moved to them (the steps are under "Push the images to Docker Hub" below).
- The verifier was not released again; its files stay on the page of `kingres-0.1.0-pg18`.

## State on 2026-11-22

- Upstream tagged `REL_19_0` (PostgreSQL 19.0) on 2026-11-16, 47 commits after `REL_19_RC2`. `kingres-19` merged it on 2026-11-22. The only file that both upstream and the core patches change is `meson.build` (upstream the version line, KP-0001 the KingresDB version), and the merge had no conflict. Outside `contrib/kingres_*` and `kingres/`, `kingres-19` now differs from `REL_19_0` only by the core patches (`LICENSE`, `README.md`, `contrib/meson.build`, `meson.build`).
- Checked on `kingres-19` after the merge: the tree builds with assertions enabled and without a compiler warning, the core regression suite passes, and the in-tree suites of the extensions pass (319 passed, 0 failed, 2 skipped: the test that needs an installation of the other major, and the columnar upgrade test that needs an older installation). The integration suite of the control plane runs against 19.0 installations from then on.
- `kingres-19` is no longer a pre-release branch. The first release, 0.1.0, was tagged from the two branches on 2026-11-28 (`kingres-0.1.0-pg18`, `kingres-0.1.0-pg19`).

## State on 2026-11-15 (history)

- `kingres-18` was on `REL_18_7` and is the default branch.
- `kingres-19` existed since 2026-11-15 on `REL_19_RC2` (a pre-release then; it moved to `REL_19_0` on 2026-11-22, see above, and is on `REL_19_0` now). It consisted of the upstream tag, one commit with the core patches that existed then, KP-0001 to KP-0003 (they applied without a change to their content), one commit for KP-0004 (the `LICENSE` file), and sync commits. The register has four entries.
- Checked on `kingres-19` at the sync from `d504f44464`, on the tree exactly as committed: the whole tree builds with assertions enabled and without a compiler warning; the core regression suite passes (243 tests); the suites of the four extensions pass in tree (73 suites, and the test that needs an installation of the other major skips). Out of tree, every extension passes on 18.7 and on 19rc2 with `-Werror`; `kingres_shard` runs 47 TAP files with 5847 subtests on each.
- Checked on 19 later (the work log of 2026-11-16 and the following days has the runs, and [../../packaging/README.md](../../packaging/README.md) has the numbers): the integration suite of the control plane passes against PostgreSQL 19 instances, and the package, image and compose tests give the same numbers on both majors; the packaging builds one major at a time and names its artifacts with the major (`+pg18`, `+pg19`). When this section was first written (2026-11-15) neither had been checked on 19.
- That was the state before the first release; 0.1.0 was tagged on 2026-11-28.

## History rewritten on 2026-11-16

The history of both product branches was rewritten once, on 2026-11-16, by decision of the project owner, to remove a path of a developer's machine that two scripts carried as a default value in eleven early commits. Every commit of `kingres-18` after `f78f85220f` has a new id since then, and so has every sync commit of `kingres-19`; the trees of the tips did not change. A commit id of either branch that was noted before that date (in an issue, a message or a clone) does not exist in the published history any more; the ids cited in the documents and commit messages of the repository were replaced by the new ones. A clone made before that date must be made again or reset to the published branches.

This is not a precedent: the branches are not rewritten or force-pushed in ordinary work, and nothing is rewritten after the first release is tagged.

## Where the checks run

GitHub Actions is switched off for the repository, by decision of the project owner: no check of this project runs on GitHub, and no workflow of the project is published. The tree of PostgreSQL 19 contains upstream's own workflow file (`.github/workflows/pg-ci.yml`); it stays in the tree unchanged, as every upstream file does, and does not run. Every check named in this document is run on a developer's machine with the scripts in `kingres/dev`, `kingres/control-plane/scripts`, `kingres/web` and `kingres/packaging/test`, and its result is recorded in the work log.

**The extension tests of the integration gate.** The integration suite has two tests that need the real files of the bundled extensions (`TestBundledExtensionsWithTheRealFiles` and the preload test with pgaudit). The gate runs them with an installation that holds the files of a release build and `KINGRES_TEST_REAL_EXTENSIONS=1` (see [building-extensions.md](building-extensions.md), part 8), on both majors. Each run prints `REAL-EXTENSION TESTS RUN` or `REAL-EXTENSION TESTS SKIPPED`; the record of the `integration` check must show the RUN line for each major, because without the variable the tests skip (they are on the allow-list) and the run still passes.

Pushing `kingres-19` needs credentials that may write workflow files whenever that upstream file changes, which happens when the branch moves to a new upstream tag.

## The release script

[`kingres/packaging/release/release.sh`](../../packaging/release/release.sh) makes a release from the two product branches. The header of the script is its full reference; this is what it does and does not do.

```
kingres/packaging/release/release.sh --version <version> --commit18 <sha> --commit19 <sha> \
    --checks-file <record> --key-file <release key> --out <dir> [--date YYYY-MM-DD] [--work <dir>] [--revision N] [--skip-images] [--skip-rpm] [--sign-tags] [--dry-run]
```

1. **Gates** (all are checked, every failure is listed, nothing is built if one fails): a clean working tree; `kingres-18` and `kingres-19` at the commits you name; `kingres_version` of `meson.build` equal to `--version` on both; PostgreSQL major 18 and 19 and both final releases (a pre-release such as `19rc2` is refused); `contrib/kingres_*` and `kingres` identical on both commits; neither tag exists; `kingres/CHANGELOG.md` has a section `## [<version>]` without a `### Pending` part; the release-notes template exists; unless `--skip-rpm`, the targets are read from `packaging/rpm/targets.txt` of `kingres-18` (each line needs a dist tag and a base image pinned by a sha256 digest, no name twice) and both commits carry the RPM packaging (`packaging/rpm` with `builder-packages.sh` and `targets.txt`, `build/man-pages.sh` and the `KINGRES_SKIP_SHLIBDEPS` change of `build.sh`, and every target line of `kingres-18`, the same dist tag and image, so the sync of `kingres-19` must be made after they were added); the record of the final checks says every required check passed on the right commit; a git committer identity is set (user.name and user.email, or GIT_COMMITTER_NAME and GIT_COMMITTER_EMAIL; the tags are the last step and would fail after the builds without one); a release key file is given (not for a dry run); the output directory is empty; Docker is available unless `--skip-images` is given.
2. **The tool and the key**, before the first build: `kingres-release-tool` and `kingres-verify` are built with go from `kingres/verifier` of the commit of `kingres-18`, and the key is read once, so that a key that cannot be used is found now (go must be on the PATH of the machine that makes the release).
3. **Source archives and builds.** First the pinned source archives of the bundled extensions are fetched and checked into a local cache (see "Fill the source cache" below), so that no build depends on a download at the moment it runs; then the **builds**, per major, from the commit of the branch: `build/build.sh`, `deb/build-deb.sh` and, unless skipped, `rpm/build-rpm.sh --target T` once for every target of `targets.txt` (el9, el10, fc44, fc45: the RPM, built in a container of that target in Docker from the same commit, one work directory per major and target; only the package is copied into the release, the builder's other files stay in the work area; each file is at most 1 GiB, the limit of `release verify`) and `docker/build-image.sh` with `docker save`. Artifacts go to `<dir>/pg18` and `<dir>/pg19`.
4. **Checksums, signed**: `<dir>/kingres-SHA256SUMS`, one line per package and image of both majors by the plain name of the file, checked with `sha256sum -c` (in a folder that holds the files by those names) and signed with the release key into `<dir>/kingres-SHA256SUMS.note`, a signed note of the same format as the verifier's; the script then checks the note and every file with `kingres-verify release verify` and the public key of the key file. The names differ on purpose from the verifier's sums (`kingres-verify-SHA256SUMS` and its `.note`, made by `kingres/verifier/scripts/release.sh`), because the release page of a tag holds both. The packages and images themselves are not signed.
5. **Release notes**: `<dir>/RELEASE-NOTES.md`, dated by `--date` or, by default, the local date of the machine (not UTC; the date is printed at the start and with the plan), made from [`kingres/docs/release-notes-template.md`](../release-notes-template.md) with the changelog section, the artifacts and the recorded checks.
6. **Tags**: `kingres-<version>-pg18` and `kingres-<version>-pg19` are created **locally** as annotated tags (signed with `--sign-tags`) on the two commits, as the very last step.
7. It prints the manual steps and stops: pushing the branches and the tags, and creating the GitHub release of each tag with its files. **The script never pushes and never contacts GitHub.** No GitHub Actions are used.

`--dry-run` runs every gate and prints the plan and the manual steps; it builds nothing, signs nothing, writes nothing and creates no tag, and exits non-zero when a gate fails. A real run without `--key-file` is refused before anything is built; a dry run without one says that it skipped the key. (The verifier's own script marks a dry run by recording the commit as `unknown` in its signed `RELEASE` file; the product has nothing signed in a dry run, so there is nothing to mark.)

**Checking a file of a release.** `kingres-verify release verify --sums kingres-SHA256SUMS --note kingres-SHA256SUMS.note --key <release key> --binary <file>` checks a package or an image the same way as a verifier binary (the line is found by the name of the file; `--name` names a renamed one), with the key from the documentation ([../../verifier/README.md](../../verifier/README.md), "The release key"), not from the download. The packaging README ([../../packaging/README.md](../../packaging/README.md), "Checking the files of a release") has the details. 0.1.0 was published before this: its `SHA256SUMS` is not signed and its lines carry the directory (`pg18/...`).

**The record of the final checks** is a text file that whoever ran the checks keeps, one line per run: `<commit> <major> <check> <pass|fail> [text]`, where `<major>` is `18`, `19` or `all`. The required checks are the list under "What a release is" above: for each major `tree-build` (builds without a warning), `core-regress` (the upstream suite), `extension-suites` (every KingresDB extension in tree), `integration` (the control plane's suite), `package-deb`, `package-rpm-<target>` and `package-rpm-selinux-<target>` for every target of the RPM (`el9`, `el10`, `fc44`, `fc45`: `test-rpm.sh` and `test-rpm-selinux.sh` on that target; not required with `--skip-rpm`). Every target also needs a digest set of the bundled extensions in the registry for both majors (`files[].platform`), or `--rpm-without-extensions NAME` (a loud warning, the notes name it). The targets a release must carry are listed in `packaging/rpm/targets-minimum.txt`: a release whose `targets.txt` lacks one is refused unless `--drop-rpm-target NAME` says so (it warns and the notes name the drop), `package-image` and `package-compose` (the last two are not required with `--skip-images`), and for `all` the `console` checks. A later line replaces an earlier one, and a check recorded on another commit does not count. The script does not run these multi-hour suites; it refuses to release without them.

**Without Docker.** A build machine without Docker can build the Debian packages; use `--skip-images --skip-rpm` (the RPM is built in a container). The script then says so, the notes say the images and the RPMs were not built, and their checks are not required. Build and test the images on a machine with Docker before a release that is meant to carry them.

**The RPM extension digests and the builder packages (read this before the release build).** The RPMs carry pgvector and pgaudit, built in the pinned builder of each target (`packaging/rpm/targets.txt`), and the registry has the SHA-256 of every file for each target and major. The base image of a builder is pinned by digest and **so are its dnf packages**: `packaging/rpm/pins/<target>.txt` lists the exact version of every package (gcc, binutils, glibc-devel and the rest), `builder-packages.sh` installs those and checks that the installed set equals the list, and `build-rpm.sh` refuses a target that has no pin file in the commit. So a builder layer rebuilt on another day is the same builder, and the extension bytes are the ones of the registry; the details and the table of what AlmaLinux and Fedora offer are in [building-extensions.md](building-extensions.md), "Pinning the builder packages".

- **How it can still fail.** A pinned package is gone from the mirrors: the build of that target stops in `builder-packages.sh`, before any compile, with "a pinned package is no longer on the Fedora mirrors" (fc44, fc45) or "on neither the mirrors nor the vault" (el9, el10; the AlmaLinux vault of the recorded minor release is tried first). Or the pins and the base image disagree ("the installed packages are not the pinned set", with the difference). Or, after the pins were renewed, the extension bytes changed: the build then stops after the compile with `build-all.sh: error: the staged extensions are not what the registry says` (or the `build.sh` / `stage-prebuilt.sh` forms of it; the digests that were built are listed above the line). Every case fails closed: no package, no sums, no tag.
- **Before the release (a day or more ahead, not on the release day).** For each target build once with the commit to release (`build-rpm.sh --target T --rev kingres-18 --out DIR`). That finds a pin that disappeared from the mirrors, which on Fedora happens within weeks, while there is time to renew it. The Docker build cache is no longer what keeps the release reproducible, but a cached builder layer makes the check cheap: a step `RUN ... builder-packages.sh` that is `CACHED` was not rebuilt. A change of `builder-packages.sh`, of `rpm/Dockerfile` before that step, of the pin file of the target (and only that target's), of `targets.txt` (a new base image) or of the Go version in `build/versions.env` rebuilds the layers after it.
- **Fill the source cache.** `release.sh` fetches the pinned source archives of the extensions first ([building-extensions.md](building-extensions.md), "Fetching the sources before the build") and stops, before any build, when the network is down and one is missing. To release without a network at that moment, run `packaging/extensions/fetch-sources.sh` earlier on a machine that has one and copy the cache directory over (`KINGRES_EXT_CACHE`, default `~/.cache/kingres/ext-sources`).
- **Renewing the pins.** The release manager runs `packaging/rpm/pin-builder.sh --target T` (see building-extensions.md for who and when), reads the extension digests of the new builder, and if they differ re-pins the sets of that target in a new commit on `kingres-18` (and syncs `kingres-19`): `KINGRES_EXT_ALLOW_UNPINNED=1 build-rpm.sh --target T --rev ... --out DIR` for both majors (the discovery build writes `ext-digests-<project>-pg<major>.yaml` next to the package), `extbuild files -dir <the extensions of the package> -name <project> -major N -platform T` for each project, `extbuild registry -registry kingres/extensions/extensions.yaml -name <entry> -digests ...`, then `go generate ./internal/extregistry` in `kingres/control-plane`. The files that change are `kingres/packaging/rpm/pins/T.txt`, and when the digests moved `kingres/extensions/extensions.yaml`, `kingres/control-plane/internal/extregistry/registry_gen.go` and `contrib/kingres_shard/src/ext_registry.h` (the revision in both generated files must agree; `go test ./internal/extregistry/...` and the regress test `ext_registry` check it). Build again without the variable: it must pass. Then every `package-rpm-<T>` and `package-rpm-selinux-<T>` check of that target is rerun on the new commit. A re-pin of the digests is not data only: `ext_registry.h` is compiled into `kingres_shard` and `registry_gen.go` into `kingresd`, so on the new commit the tree is built again (`tree-build`), the regress test `ext_registry` and `t/300_extension_registry.pl` are run on both majors, `go test ./internal/extregistry/...` is run, and the packages and images of every kind are built from the new commit (the release script builds them from the commit it is given). Whether the remaining suites are carried over from the commit before is a decision of whoever makes the release, written into the record with its reason; without that decision they are run again. A new commit also moves the commit that the release names. A renewal of a pin file that leaves every digest as it was changes no generated file: the RPM package checks of that target are rerun, the rest is carried over with that reason in the record.
- **Not set in the environment of a release.** `release.sh` refuses `KINGRES_RPM_UNPINNED_BUILDER` (a builder with the packages of the day, for a discovery build of a target that has no pin file) and `KINGRES_EXT_FETCH=0` (the Docker build downloads the extension sources itself), as it refuses `KINGRES_EXT_ALLOW_UNPINNED`.

**Test.** `kingres/packaging/test/test-release.sh` runs the real script against a small test repository with stand-ins for the four build scripts and for docker, and checks every gate, the dry run, the checksums, the notes, the tags and that nothing is pushed.

After the script: push, then publish. Signing the packages and images themselves and publishing them in an apt or dnf repository are the project owner decisions and are not part of the script. The images are pushed to Docker Hub by hand after the release (below). What the script changes for the next release compared with 0.1.0 (where the tags, the date of the notes and the names of the sums were made or fixed by hand): it refuses at the start when no git identity is set (0.1.0: the tag step failed after the builds in a clone without one, and the tags were made by hand with the script's message), it writes the local date or `--date` (0.1.0 said 2026-11-27 for a release made on 2026-11-28 by the local clock), and the sums are signed and named so that they do not meet the verifier's on the release page (0.1.0: the verifier's sums were renamed by hand to `kingres-verify-SHA256SUMS` and `kingres-verify-SHA256SUMS.note`, and the product's `SHA256SUMS` was not signed).


**Push the images to Docker Hub (a step after the script, by hand).** The release images are public on Docker Hub as `kingres/kingres:<version>-pg18` and `kingres/kingres:<version>-pg19`, and `latest-pg18` and `latest-pg19` point to the newest release. Every release pushes its images there too, after the release pages exist. The image pushed is the published one:

1. Load each published archive (`docker load -i kingres-<version>-pgNN-image.tar.gz`) after checking its SHA-256 against the signed `kingres-SHA256SUMS`.
2. Tag it `kingres/kingres:<version>-pgNN` (the loaded image is `kingres:<version>-pgNN`) and push it.
3. Move `latest-pg18` and `latest-pg19` to the new release (tag and push). There is no tag without the major.
4. Check the label: `docker inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' kingres/kingres:<version>-pgNN` must be the commit of the tag.
5. Log in only with `docker login --username <user> --password-stdin` (the token from a file or a prompt, never on a command line, never written into a repository file or a log) and `docker logout` right after the pushes.

The archive stays on the release page: it is what the checksums and the signed note cover. `release.sh` prints these steps and never logs in or pushes. The images of 0.1.0 and 0.1.1 were pushed this way on 2026-11-28 (`0.1.0-pg18`, `0.1.0-pg19`, `0.1.1-pg18`, `0.1.1-pg19`, `latest-pg18`, `latest-pg19`; both `latest` tags are 0.1.1).
**The tag of the verifier.** A KingresDB release makes only the product tags `kingres-<version>-pg18` and `kingres-<version>-pg19`; no separate `v<version>` tag is made. The signed release of the verifier (`kingres/verifier`, see its README) is therefore cut with `--tag kingres-<version>-pg18`.
