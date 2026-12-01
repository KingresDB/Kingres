<!-- SPDX-License-Identifier: AGPL-3.0-only -->
# Extensions

The registry of the extensions that KingresDB lets an operator switch on (phase 15, [design](../docs/design/extension-management-phase15.md), [ADR 0029](../docs/adr/0029-third-party-extensions-come-from-a-registry-and-are-installed-cluster-wide.md)).

- `extensions.yaml` is the reviewed registry. `go generate ./internal/extregistry` in `kingres/control-plane` writes `internal/extregistry/registry_gen.go` (embedded in `kingresd`) and `ext_registry.h` (compiled into `contrib/kingres_shard`). A test fails when either differs from the file.
- `<name>/recipe.yaml` is the build recipe of one supported entry: the pinned source, its SHA-256 and the build steps. Contrib extensions have a recipe with `source: contrib`. **No binary is kept in git.**
- Policy: the registry holds only entries that the project owner approved. Until the owner approves a list it has `plpgsql`, `pg_stat_statements` (the first release) and the refused entries. An extension that duplicates a function of KingresDB (sharding, time partitioning, ledger, columnar, sketches, failover) is never added: it is a refused entry with the class `refused` and a reason that names the component it overlaps (Citus, TimescaleDB, pg_partman, a second columnar engine, pglogical).
- Delivery: only tested versions ship, inside the KingresDB package and image, in the extensions directory of the installed layout. Nothing is downloaded. Before an extension is switched on, `kingresd` checks the files of a bundled entry that is not contrib against the digests of the registry.

## Layout of the extensions folder (packaging)

An approved extension ships **bundled** in the main package and in the image; nothing is downloaded. The pieces:

- **Source side** (this folder, in git): `extensions.yaml`, `<name>/recipe.yaml` (the pinned source, its SHA-256, the build steps). Nothing built is kept in git.
- **Staging** (a build directory of the package build, never in git): the files that a recipe produces, in the tree of the installed product: `lib/<name>.so` (`pkglibdir`), `share/extension/<name>.control` and
  `share/extension/<name>--<version>.sql` (PostgreSQL has to find these where it looks for every extension), and `extensions/<name>/...`: the files that the registry lists with a digest (`files:` of the entry, paths
  `$extdir/<name>/<file>`; `$extdir` is `<prefix>/extensions`, next to `bin`, the path that `kingresd` reads on every server).
- **Check before the package is made.** `go run ./internal/extregistry/gen -in ../extensions/extensions.yaml -stage <staging dir> -major <N>` (in `kingres/control-plane`) fails when a bundled entry that is not contrib
  has a file that is missing or another build than the registry's digest, and when a file below `extensions/` is staged that no entry lists. Contrib extensions (`contrib: true`) ship with the server package and have no list of files.
- **Check on the server.** `kingresd` compares the files of every server with the registry before an extension is switched on (`getExtensionPackages`, the task step "Check the packages"), and the sharding extension
  asks every node whether the version is available before it changes any node (`KE003`).

The copy of the staged tree into `build-deb.sh` and the `Dockerfile`, the recipes of real extensions and their digests wait for the list that the owner approves.

## Tests with fixtures

The sharding extension is tested with pure SQL fixtures (`contrib/kingres_shard/t/fixtures`, `kingres_fx_*`), made part of the registry of a test node by the developer setting
`kingres_shard.fixture_extensions`. They are in no file of this folder, in no recipe and in no package.
