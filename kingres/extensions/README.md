<!-- SPDX-License-Identifier: AGPL-3.0-only -->
# Extensions

The registry of the extensions that KingresDB lets an operator switch on (phase 15, [design](../docs/design/extension-management-phase15.md), [ADR 0029](../docs/adr/0029-third-party-extensions-come-from-a-registry-and-are-installed-cluster-wide.md)).

- `extensions.yaml` is the reviewed registry. `go generate ./internal/extregistry` in `kingres/control-plane` writes `internal/extregistry/registry_gen.go` (embedded in `kingresd`) and `ext_registry.h` (for `contrib/kingres_shard`, which does not include it yet). A test fails when either differs from the file.
- `<name>/recipe.yaml` is the build recipe of one supported entry: the pinned source, its SHA-256 and the build steps. Contrib extensions have a recipe with `source: contrib`. **No binary is kept in git.**
- Policy: the registry holds only entries that the project owner approved. Until the owner approves a list it has `plpgsql`, `pg_stat_statements` (the first release) and the refused entries. An extension that duplicates a function of KingresDB (sharding, time partitioning, ledger, columnar, sketches, failover) is never added: it is a refused entry with the class `refused` and a reason that names the component it overlaps (Citus, TimescaleDB, pg_partman, a second columnar engine, pglogical).
- Delivery: only tested versions ship, inside the KingresDB package and image, in the extensions directory of the installed layout. Nothing is downloaded. Before an extension is switched on, `kingresd` checks the files of a bundled entry that is not contrib against the digests of the registry.
