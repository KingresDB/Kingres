<!-- SPDX-License-Identifier: AGPL-3.0-only -->
# ADR 0029: Third-party extensions come from a registry and are installed cluster-wide, in one transaction

- Status: Accepted
- Accepted: 2026-11-28 (the decisions of the owner of 2026-11-23 and 2026-11-25 are in the design, "Open questions")
- Date: 2026-11-23
- Source: [../design/extension-management-phase15.md](../design/extension-management-phase15.md); `contrib/kingres_shard/src/schema_ddl.c` (`T_CreateExtensionStmt`), `contrib/kingres_shard/README.md` ("Objects of extensions"), `kingres/control-plane/internal/instance/render.go` (`PreloadLibraries`)

## Context

`CREATE EXTENSION` runs on the node the user is connected to and nowhere else. The sharding extension refuses only the form with
`SCHEMA <distributed schema>`; `add_node` copies KingresDB's own extensions only; the preload list is a constant that `kingresd` manages;
pushdown ships objects of one compiled-in extension (`kingres_sketch`) and accepts every `IMMUTABLE` C function of a listed extension, which is safe only
because KingresDB wrote that extension. Users will want pgvector, PostGIS, pg_cron, pgaudit and others. Left as it is, an extension exists on one node,
a distributed table cannot be made on a new node, a library that is not preloaded is found at the first failure, and unreviewed C code runs inside every server.

## Decision

1. A **registry** (one reviewed file, `extensions.yaml`) is the allowlist. It is compiled into `kingres_shard` and embedded in `kingresd` by a generator, and the two are
   compared by a test and by `check_cluster`. An extension that is not in it is refused at `CREATE EXTENSION` with SQLSTATE class `KE` (`KE001` unlisted, `KE002` refused,
   `KE003` nodes disagree, `KE004` server prerequisite missing, `KE005` use refused). The escape hatch has two parts, both off by default: the key `extensions-allow-unlisted` of the configuration file of `kingresd` (file only, a restart changes it; it
   lets the request past the registry check of `kingresd`, is audited at every use and shown by a red console banner), and the setting `kingres_shard.allow_unlisted_extensions`
   of the extension (`PGC_SUSET`: only a superuser can set it, in SQL, on one node; `kingresd` and the configuration API never set it; the node makes the extension as `unmanaged`
   and warns). The extension keeps answering `KE001` until a superuser sets it. Neither part bypasses `KE002` (refused entries) or any lock (the ledger integrity locks
   included). An earlier text of this ADR and of the design said that the extension's setting is a postmaster setting that only a configuration file changes; the code is
   `SUSET` because every test and every use of the setting is a statement of a superuser, and a superuser can drop the event trigger of the registry anyway; the owner's
   conditions (off by default, audited, never a bypass of a refusal) hold.
2. A listed extension is created, updated and dropped on every node of its placement in **one two-phase transaction**, from SQL (the utility hook) and from the REST task (the
   same SQL function), after a probe has checked exact version, schema and library digest on every node. `add_node` installs the managed extensions on the new node before any
   table; a standby is checked for files and preload. Upgrade takes a coordinated restore point; removal is never cascaded.
3. **Preload is a cluster-wide ordered list**: the three KingresDB libraries first and fixed, then registry libraries by rank. A change is checked on every server (file, digest, and a scratch
   instance started with the new list) before any file is written, restarted standbys first when adding and primaries first when removing, and rolled back if a server does not start.
4. **Pushdown of a third-party extension uses a curated list of exact signatures per version**, not "every immutable function", with the fingerprint (version, schema, library digest, system-library
   versions) in the shipped-statement marker and the complete-scan equivalence proof (ADR 0022) before an object enters the list.
5. **Binaries are rebuilt against KingresDB's `pg_config`**; a PGDG or Pigsty binary is never loaded. The registry holds the digests of the project's builds, and an ABI guard in the build
   pins the layout of the structs that extensions use.
6. **The no-overlap rule.** No extension that duplicates a function of KingresDB is ever added to the registry: sharding and distribution (`kingres_shard`), time partitioning (`kingres_timepart`, so pg_partman is refused too), the ledger, columnar storage (Hydra, Citus columnar), sketches (hll, tdigest, topn, datasketches), failover and HA (pg_auto_failover, repmgr). The class is "refused (overlaps <component>)" (`KE002`). **Citus and TimescaleDB are refused** on this rule, with no later path. Two-way locks remain only for extensions that conflict without duplicating a function (a table rewriter or a DML trigger against a ledger table). Adding an overlapping extension needs a new ADR that supersedes this rule.
7. A per-database **feature set** (`kingres.feature_set`: sharding, moves, timepart, columnar, ledger, sketch, pushdown) is read by both sides. An extension that conflicts with features is admitted only in a database where they are not in use (`KE006`), and while it is on the features are locked out in SQL and in `kingresd` (`KE007`); it is switched off only when nothing depends on it, never with CASCADE (`KE008`). The console shows a catalogue of switches with a green, amber or red compatibility colour and the restart plan of a preload extension before it is switched on. Citus and TimescaleDB are refused outright (decision 6); the lock is for the extensions that conflict without duplicating a component.
8. **Extensions are bundled** (owner decision of 2026-11-23). Only tested versions of the curated extensions ship inside the KingresDB packages (deb and image), in one folder for extensions, and are switched on and off from the console. Each registry entry has `bundled`, the exact tested version and the SHA-256 of each file; `kingresd` checks the digests before it switches an extension on and refuses with `KE009` on a mismatch. Packaging the bundled set is the central increment.
9. **The user approves the list.** The registry holds only entries that the owner approved (the table "Candidates" of the design lists them), and nothing goes into a package before that. The owner approved on 2026-11-25: **pgvector, pg_cron and pgaudit first**; every other candidate only where it does not conflict with sharding or the ledger; **PostGIS as a separate package pinned to the exact KingresDB version**, all the others in the main package. On 2026-11-28 the owner listed the standard contrib set (pgcrypto, uuid-ossp, citext, hstore, pg_trgm, btree_gin, btree_gist, fuzzystrmatch, unaccent, intarray, ltree, cube, earthdistance, isn, seg, tablefunc, bloom, lo, tsm_system_rows, tsm_system_time, dict_int, and the tools amcheck, pgstattuple, pg_buffercache, pg_visibility, pg_prewarm) and refused postgres_fdw, dblink, pg_repack and pg_ivm like Citus and TimescaleDB. The curated extensions live in `kingres/extensions/` as a manifest, a pinned upstream source reference with its SHA-256, a build recipe for PostgreSQL 18 and 19 and a licence notice per extension; no binary and no upstream source is stored in git. The build installs them into an extensions directory of the installed layout.
   *Note of 2026-11-29 (the decision above is not changed):* pg_cron was built and packaged as part of this first list and was taken out of release 0.2.0 by the owner, because it cannot be switched on through the control plane yet; the registry lists it as `refused` for that release, and it is planned to return as a supported entry. pgvector and pgaudit are the bundled ones of 0.2.0.

10. **The files come from the project's operating-system packages and the image**; `kingresd` installs nothing and only verifies the files against the digests of the registry (owner decision of 2026-11-25). **The escape hatch stays as designed** (decision 1): off by default, audited, and it never bypasses a refusal or a lock.

## Consequences

- A user sees one answer for an extension on any node, and the console and `psql` give the same safety.
- Every new extension costs a recipe, a registry entry and a passing matrix on both majors: slower than "install what you like", by design.
- The registry has two generated copies; a drift is a test failure.
- An upgrade that turns out wrong has the restore point as the only way back for an extension without a downgrade script.
- Users who want Citus, TimescaleDB, pg_partman, a sketch extension or another columnar engine get a refusal that names the KingresDB component that does the same job.
- Nothing is downloaded at run time: the package grows with the bundled set, and a new extension or version is a new release. The escape hatch is the only way for an untested extension, and the files are the administrator's.

Depends on **[Needs verification]** items of the design: the hook chain order with other extensions, WAL behaviour of third-party access methods, machine-dependence of floating point in pgvector and GEOS.
