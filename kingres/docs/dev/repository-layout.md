<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Repository layout

KingresDB uses one repository (accepted decision #2 in the architecture document's "Open decisions"; see [ADR 0003](../adr/0003-single-repository-layout.md)). The repository root is the PostgreSQL source tree. KingresDB's own code is added next to it and never mixed into upstream directories except through registered core patches.

The architecture document's "Proposed repository layout" sketch shows a `postgres/` subdirectory. The accepted decision is different: the fork is the repository root, with the extensions under `contrib/` and everything else under `kingres/`. This document is the current layout; the sketch is superseded.

## Directory tree

Everything in the tree exists; `kingres-cli` is `control-plane/cmd/kingres-cli` (the code is in `control-plane/internal/cli`).

```
<repository root>/                 Upstream PostgreSQL tree (branch kingres-18, base REL_18_7)
  contrib/
    kingres_shard/                Sharding extension, C
    kingres_ledger/               Ledger extension, C
    kingres_columnar/             Columnar table access method, C
    kingres_sketch/               Approximate aggregates, C
    kingres_timepart/             Time partitioning and retention, SQL and PL/pgSQL
    kingres_ldap_password/        The stored LDAP bind password (search and bind), C
    ...                            Upstream contrib modules, untouched
  src/, doc/, config/, ...         Upstream PostgreSQL, changed only by registered core patches
  kingres/
    README.md                      Project entry point
    api/                           OpenAPI contract (openapi.yaml); the REST API is defined here first
    control-plane/                 Go module: kingresd, kingres-watchdog, kingres-cli, kingres-backup, kingres-bench and kingres-ots-run
      cmd/                           One subdirectory per executable (main packages only)
        kingres-bench/                   Phase 17: benchmark and chaos harness tool (not packaged)
      internal/                      All other Go packages (agent, manager, router, task engine, REST handlers)
        bench/                          Phase 17: workload definitions, run descriptor, statistics, safety limits, run plan and report (no run needed; produces no figure by itself)
        chaos/                          Phase 17: fault catalogue, schedule generator, live budget class, scheduler, history and checker of the chaos harness (injects nothing itself)
    bench/                         Phase 17 and 20: measurement scripts, workload runners, campaigns and the documentation of the harness (harness.md)
    web/                           Vue 3 and TypeScript panel
    verifier/                      Standalone ledger verifier (does not trust the database) and kingres-upgrade-helper
    witness/                       kingres-witness, a witness of the multi-node ledger (own Go module)
    notary/                        kingres-notary, a validator of the checkpoint notary (own Go module)
    operator/                      kingres-operator, the Kubernetes operator (own Go module)
    deploy/                        The Helm charts (kingres-cluster, kingres-operator), build-charts.sh and the chart tests
    extensions/                    The registry of the third-party extensions and their build recipes
    cdc/                           The runner of change data capture (phase 25)
    brand/                         Logo files
    research/                      Spikes and models of phase 8
    packaging/                     deb, rpm, Docker images, systemd unit, release script for the kingres package
    dev/                           Developer scripts (build.sh, ext.sh, ext-majors.sh, setup-ubuntu.sh)
    docs/
      architecture.md              Design and decisions (source of truth)
      research/                    Research notes behind the architecture document
      adr/                         Architecture decision records, one decision each
      dev/                         How to work on the project
        getting-started.md           Development machine setup and build
        coding-standards.md          Standards per language
        repository-layout.md         This file
        core-patches.md              Register of changes to upstream files
        upstream-sync.md             Branching and rebase policy
        testing.md                   Test strategy and definition of done
        documentation.md             Documentation rules
        releases.md                  Product branches and how a release is made
      worklog.md                   Dated record of work done
```

Notes:

- The architecture document's sketch also lists `deploy/` (Docker, Helm, Patroni templates) and `ci/`. `kingres/deploy/` exists now and holds the Helm charts; there are no Patroni templates (no Patroni, by design) and no `kingres/ci/` directory. A directory that is needed goes under `kingres/` so that the top level of the repository stays upstream's.
- The sketch's `control-plane/agent`, `manager`, `api` and `cli` are roles, not separate directories: the architecture document says `kingres-agent` and `kingres-manager` are roles inside the single `kingresd` binary. They are Go packages under `kingres/control-plane/internal/`.
- The sketch's `patches/` directory is replaced by the register in [core-patches.md](core-patches.md).

## Where new code goes

Decide in this order. Stop at the first rule that fits.

1. **Can it be an extension?** Anything that runs inside a PostgreSQL backend or background worker and can be done with the hooks, CustomScan, xact callbacks, background workers, custom WAL resource managers (if loaded through `shared_preload_libraries`) or SQL that upstream already provides goes in `contrib/kingres_shard/` (anything about sharding, buckets, routing, distributed transactions, rebalance primitives) or `contrib/kingres_ledger/` (anything about ledger tables, blocks, digests, proofs). A function that belongs to neither needs a discussion and, if it is truly shared, an ADR before a third extension or a shared library is created.
2. **Is it a process outside PostgreSQL?** Instance lifecycle, the client router, cluster management, the task engine, REST API, CLI, metrics integration go in `kingres/control-plane/` (Go). The agent must not be a background worker inside postgres: it has to be able to start and restart postgres (architecture document, "Proposed architecture").
3. **Is it user interface?** It goes in `kingres/web/` and talks only to the REST API defined in `kingres/api/openapi.yaml`. A panel feature needs the API change first.
4. **Is it verification that must not trust the server?** It goes in `kingres/verifier/` and must not import the control-plane module or the PostgreSQL server code.
5. **Is it packaging, service files or images?** `kingres/packaging/`.
6. **Only if none of the above can work: a core patch.** See the next section.

### Core patch rule

Core patches are changes to files that exist upstream, outside `contrib/kingres_*`. They are the most expensive code in the project, because each one must be carried through every rebase (architecture document, "The pattern of existing forks"). Therefore:

- A core patch is allowed only when an extension cannot do the job. The reason must be written in the register entry, in the column "why it cannot be an extension".
- Each core patch is one small commit (or a short, ordered series) that changes only what the purpose requires, with a commit message that states the purpose and the register ID. It is not mixed with any other change.
- Each core patch gets an ID (`KP-0001`, `KP-0002`, ...) and a row in [core-patches.md](core-patches.md) in the same commit or pull request.
- Prefer a patch that adds a hook, a callback or an extension point and is small enough to propose upstream, over a patch that embeds KingresDB logic in the core. Upstream status is tracked in the register.
- The rebrand edits listed in the architecture document's "Rebrand checklist" are also upstream-file changes and are registered the same way.
- Additions to `src/tools/pgindent/typedefs.list` for KingresDB types are the only upstream-file changes that do not need their own ID (see [coding-standards.md](coding-standards.md)); keep them in a separate commit.

### Other placement rules

- Documentation goes where [documentation.md](documentation.md) says.
- Test code lives next to the code it tests (see [testing.md](testing.md)): `sql/`, `expected/` and `t/` in each extension; `*_test.go` beside Go code; `*.test.ts` beside Vue components.
- Do not create new top-level directories in the repository root. If something does not fit under `kingres/`, discuss it first: the root belongs to upstream and every new entry there is a potential merge conflict.
- Do not edit upstream documentation under `doc/` to describe KingresDB features. KingresDB documentation lives in `kingres/docs/`. Documentation changes caused by a core patch (for example a changed message) are part of that patch.
