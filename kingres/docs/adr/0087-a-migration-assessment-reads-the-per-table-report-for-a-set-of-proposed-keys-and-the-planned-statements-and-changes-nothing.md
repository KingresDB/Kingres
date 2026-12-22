<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0087: A migration assessment reads the per-table report for a set of proposed keys and the planned statements, and changes nothing

- Status: Proposed
- Date: 2026-12-22
- Source: [../design/migration-assessment-issue115.md](../design/migration-assessment-issue115.md), issue 115, the per-table preview `previewTableChange` (contract 0.14.0, design `shard-phase9.md`).

## Context

An application team that wants to distribute a whole schema calls the per-table preview for each table and assembles the answer itself. It cannot see in one place which constraints block which tables, which fixes would weaken a guarantee (uniqueness, access control, referential integrity), or which later migration statements a distributed table refuses. Issue 115 asks for one read-only report with a stable JSON form for CI, and as a follow-up a static check of planned DDL statements.

## Decision

1. One new read-only REST operation `assessDistribution` that takes a set of proposed distribution keys (and optionally planned statements) for one database and answers one report. It changes nothing, starts no task and runs no statement.
2. The blockers are the lines of `kingres.table_change_report` of the extension, per table, unchanged: the assessment cannot disagree with the real operation. No change of `kingres_shard`. The control plane groups them by table and object, explains them (`nextStep`), judges foreign keys between proposed tables as a set, and lists alternatives, each marked with what it weakens (`uniqueness`, `accessControl`, `referentialIntegrity`) and whether it preserves the guarantees. A weakening alternative is never listed before a preserving one and always asks for a manual review.
3. Planned statements are classified by a static tokenizer against the rules documented in the README of `kingres_shard` ("DDL on distributed and reference tables"), against the planned state of the tables. A form the rules cannot decide is `unknown` (needs a rehearsal), never `supported`.
4. The report is versioned (`reportVersion` 1), ordered and free of timestamps, so a pipeline can compare it; `kingres-cli distribution assess --fail-on blockers` exits 3 when the verdict is `needsChanges`.

## Consequences

- A migration can be assessed before any data moves, on the server that will do the migration, with the same rules as the operation.
- The static statement check duplicates, in Go, a list that the extension enforces in C. The two can drift; the list in the README stays the single source, a test of this repository compares the classifier with the README list for the forms it names, and an `unknown` answer is the safe side. The authority is always the extension: a statement the assessment calls `supported` can still be refused (for a reason that depends on data or on the session); the guide says so.
- One `table_change_report` call per proposed table, one request bounded to 200 tables and 500 statements.
- The assessment is not an authorisation: it reads under the service role and needs `kingres_admin`, like the preview.

## Alternatives considered

- **A SQL function in `kingres_shard` that assesses a schema**: would put the grouping and the statement rules in the extension (C or PL/pgSQL) and need a new extension version for a reporting feature; the control plane already owns the previews. Rejected.
- **Calling the preview once per table from the client (CLI loop)**: no set judgement of foreign keys, no alternatives, no statements, N round trips. Rejected.
- **Running the statements in a rolled-back transaction on a clone** (a rehearsal): the issue asks for a static check that leaves the database unchanged; a rehearsal is a separate, heavier feature. The `unknown` verdict marks what needs one.
- **A full SQL parser in the control plane**: a large dependency for a check that must stay conservative; the tokenizer plus `unknown` is enough.
