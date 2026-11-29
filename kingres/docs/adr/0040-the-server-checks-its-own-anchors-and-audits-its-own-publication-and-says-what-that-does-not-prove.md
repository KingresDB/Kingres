<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0040: The server checks its own anchors and audits its own publication, and says what that does not prove

- Status: Proposed
- Date: 2026-11-29
- Source: [../architecture.md](../architecture.md) (phase 18, task 1), [../design/ledger-phase7.md](../design/ledger-phase7.md) (step 20, 4.7, 6.7, 7.1; the rule "the server must not be the judge of its own evidence", the table of what the design does not do)

## Context

Phase 7 built anchoring and a standalone verifier that checks anchors offline. Two things the design lists in step 20 were not built: the check `anchors` of `startLedgerVerification` (the server answered 422 `unsupported_operation`) and the job `ledger.publication.audit` (the design: every 24 hours and on request). The design also says that the server must not be the judge of its own evidence and that the independent check is the verifier, a second implementation written from the documents. Phase 18 task 1 asks for the server side anyway: an operator needs to see, from the console, whether the anchors still match the publication and whether the publication is still intact, without running a tool on another machine.

The standalone verifier is a separate module whose packages are `internal` and standard library only; the control plane cannot import them and must not copy them.

## Decision

1. **The server-side check reuses the control plane's own anchor library** (`internal/anchor` and its kinds), the code that decided "anchored" when the record was made, and adds nothing that parses evidence a second way. It is a second look by the same code at what was stored, against the stored checkpoint of the publication and, for WORM, against the object read back from the store with the target's credentials. It is not the independent check and it says so: every report carries `notProved`, and the first line of it is that the check runs on the server whose evidence it checks and that `kingres-verify anchors` with an auditor's own trust file is the independent one. The verifier is not changed.
2. **A result has three values and "incomplete" is never "ok".** An item is `failed` when evidence and publication differ (a changed object, a changed checkpoint, a token that does not verify, a digest that is not the digest of its note), `incomplete` when an input is missing (a store that cannot be reached or a deleted target, no CA bundle or a bad one, no Bitcoin header, an anchor that is not final, a checkpoint that was thinned, no target at all), and `ok` only when everything its kind can check was checked. OpenTimestamps is `ok` only when the evidence carries a block header that the library checked (merkle root, proof of work, time); the server never fetches Bitcoin data, and the report says the header is not shown to be on the best chain. A task of a verification fails only for a `failed` item; an `incomplete` check ends the task as done and the report, the detail of the task and the console say incomplete.
3. **The audit is a cycle of bounded passes with its state in the system database.** A cycle audits every log of a database once: stage A re-reads every tile and entry bundle against the root of the newest checkpoint, checks the stored note, its signature under the cluster's key set and up to 16 older stored checkpoints; stage B (chain logs) compares every block of the database from block 0 with the published leaf at its height, in chunks, with the position saved after each chunk. A pass spends at most a budget of leaves (default 200000) and a log that does not fit is left for the next pass, so one run never reads without bound. All state (settings, the cycle of each database, the progress and finding of each log, the reports) is in kingres_cp and every write is under the term of the leader, so a new leader continues the cycle, a deposed leader writes nothing, and an alert is derived from the stored findings and survives a restart.
4. **Alerts.** `ledgerPublicationAltered` (critical: a tile, a note, a signature, an older checkpoint or a block of the database is not what it must be, or the chain was rolled back or replaced), `ledgerPublicationBehind` (warning, the kind of contract 0.11.0 that no code raised: the head of the database has advanced and the newest checkpoint is older than five publication intervals, or a log has leaves and no checkpoint), `ledgerPublicationUnreadable` (warning; critical after three cycles in a row: the store, the key set or a shard group could not be read, so the audit cannot say). An unreadable store is never reported as altered. A log that is already stopped (`ledgerChainDiverged`) is audited for what it holds and is not compared with the database.
5. **Settings and control** are separate operations (`getLedgerPublicationAudit`, `updateLedgerPublicationAudit`, `runLedgerPublicationAudit`), default on every 24 hours, 5 minutes to 7 days; "audit now" works when the schedule is off. Changes are audited by their operation ids.

## Consequences

- The operator sees, with evidence, whether the anchors still match what is published and whether the publication is intact; the limitations that said "not built" can be removed for exactly this, and the statements about what the real authorities were not tested against stay (task 2).
- The check has a cost: one HEAD and one GET of the anchored object per WORM record per run, at most 200 records (the newest) per run; the audit reads the whole publication and the whole chain once per cycle, in passes, so a large ledger is audited over many passes and a cycle that never finishes is visible as a `running` state.
- The report can be wrong only in the way the server can be wrong: a superuser who controls the cluster, its key files and the system database can change the publication, the key set and the audit together. Anchors and mirrors are what tell; the report says so.
- New tables (migration 0070, a placeholder number), five operations (contract 0.37.0, a placeholder), two alert kinds, two audit actions, console and `kingres-cli` commands.

## Alternatives considered

| Alternative | Why not |
|---|---|
| Import the verifier's packages | They are `internal` to another module and standard library only on purpose; making them importable would couple the independent implementation to the server's, which is what the design avoids |
| Copy the verifier's logic into the control plane | Two copies drift; the control plane already has a tested library for each kind |
| Report `ok` for an OpenTimestamps claim that no header checked | A claim is not an anchor; the library itself keeps such a record in `claimed` |
| Let an `incomplete` check fail the task | A ledger with no anchor target, or a calendar that has not confirmed yet, is not a defect of the ledger; failing would train operators to ignore failures. The report and the console say incomplete in the same words as a failure is said |
| Audit the whole publication in one pass | Unbounded work on the leader; a leader change would restart it |
| Keep the audit state in memory | A new leader would restart the cycle and an alert would not survive a restart |
