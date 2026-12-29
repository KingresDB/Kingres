<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0087: A migration assessment reads the per-table report for a set of proposed keys and the planned statements, and changes nothing

- Status: Accepted (owner decision of 2026-12-28)
- Date: 2026-12-22
- Source: [../design/migration-assessment-issue115.md](../design/migration-assessment-issue115.md), issue 115, the per-table preview `previewTableChange` (contract 0.14.0, design `shard-phase9.md`).

## Context

An application team that wants to distribute a whole schema calls the per-table preview for each table and assembles the answer itself. It cannot see in one place which constraints block which tables, which fixes would weaken a guarantee (uniqueness, access control, referential integrity), or which later migration statements a distributed table refuses. Issue 115 asks for one read-only report with a stable JSON form for CI, and as a follow-up a static check of planned DDL statements.

## Decision

1. One new read-only REST operation `assessDistribution` that takes a set of proposed distribution keys (and optionally planned statements) for one database and answers one report. It changes nothing, starts no task and runs no statement.
2. The blockers are the lines of `kingres.table_change_report` of the extension, per table, unchanged: the assessment cannot disagree with the real operation. No change of `kingres_shard`. The control plane groups them by table and object, explains them (`nextStep`), judges foreign keys between proposed tables as a set, and lists alternatives, each marked with what it weakens (`uniqueness`, `accessControl`, `referentialIntegrity`) and whether it preserves the guarantees. A weakening alternative is never listed before a preserving one and always asks for a manual review.
3. Planned statements are classified by a static tokenizer against the rules documented in the README of `kingres_shard` ("DDL on distributed and reference tables"), against the planned state of the tables. A form the rules cannot decide is `unknown` (needs a rehearsal), never `supported`. A statement is judged against the state after the migration, so a key from a table that is not in the request to a table that will be distributed is refused, and a text default, a partition, a schema or a name that is ambiguous between two schemas is `unknown` unless the rule is certain. The statements are judged one by one against the planned state of the tables; an index that an earlier statement creates is known to the later ones, a column that an earlier statement adds is not (the later statement is judged by the rules, not by the new column).
4. The overall verdict is `ready`, `needsReview` or `needsChanges`. The assessment never says `ready` where it does not know: an `unknown` statement, or a finding the check could not decide (a colocation it could not read), gives `needsReview`; a blocker, a missing table or a refused statement gives `needsChanges`. The reference table is offered as a way that keeps every guarantee only when the size of the table is known.
5. The report is versioned (`reportVersion` 1), ordered and free of timestamps, so a pipeline can compare it. `kingres-cli distribution assess` exits with status 7 (the conflict status, as `database adopt-check`; 3 means cannot connect) unless the verdict is `ready`.
6. The operation is in the audit action list (`assessDistribution`, like `previewTableChange`), is a POST (a server that is not the leader forwards it) and is in the safe set of the MCP policy.

## Consequences

- A migration can be assessed before any data moves, on the server that will do the migration, with the same rules as the operation.
- The static statement check duplicates, in Go, a list that the extension enforces in C. The two can drift; the list in the README and `utility.c` stay the source, the classifier has a case for each rule of the list (the table of cases in `assess_test.go` and `assess_review_test.go`), the first build was compared by hand with a real `distribute` on one server (recorded in the notes of the release), and an `unknown` answer is the safe side. There is no automatic comparison with the README text. The authority is always the extension: a statement the assessment calls `supported` can still be refused (for a reason that depends on data or on the session); the guide says so.
- One `table_change_report` call per proposed table, one request bounded to 50 tables, 500 statements, 64 KiB per statement, 512 KiB of SQL in all and 5000 names in the statements; a request over a limit is refused with 422 and is never cut. The tokenizer is linear in the size of the text and the operation stops when the request is cancelled.
- The assessment is not an authorisation: it reads under the service role and needs `kingres_admin`, like the preview.

## Alternatives considered

- **A SQL function in `kingres_shard` that assesses a schema**: would put the grouping and the statement rules in the extension (C or PL/pgSQL) and need a new extension version for a reporting feature; the control plane already owns the previews. Rejected.
- **Calling the preview once per table from the client (CLI loop)**: no set judgement of foreign keys, no alternatives, no statements, N round trips. Rejected.
- **Running the statements in a rolled-back transaction on a clone** (a rehearsal): the issue asks for a static check that leaves the database unchanged; a rehearsal is a separate, heavier feature. The `unknown` verdict marks what needs one.
- **A full SQL parser in the control plane**: a large dependency for a check that must stay conservative; the tokenizer plus `unknown` is enough.
