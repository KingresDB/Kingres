---
## 2026-12-03 (branch p23-impl): merge of kingres-18, the memory-store tests of the exclusion rules, and the heavy tests still owed

Not landed. Placeholders kept: REST contract **0.43.0**, `kingres_shard` **0.11**, migration **0095**, ADR 0054, exclusion codes KX017 to KX019 (see the landing note at the end of the integration plan).

### What was done

- **Merge of `kingres-18`** (61 commits: 0.2.2, the extension descriptions at contract 0.38.0, the KS001 fix, the writer lock). Conflicts, all by meaning: `CHANGELOG.md` (both kept), `api/README.md` (the changelog of 0.43.0 stays above 0.38.0 and the first line names 0.43.0), `api/openapi.yaml` (version 0.43.0; the fields of 0.38.0 merged cleanly), `api/scripts/check-contract.mjs` (both rule blocks and both `MUST_MENTION` lines kept, the version check is 0.43.0), `control-plane/README.md` and `internal/ops/dbexport_build.go` (`ContractRevision` 0.43.0), `web/tests/contract-0-4.test.ts` (0.38.0 added to the accepted versions and the operation counts: 199; 0.43.0: 221), and this worklog (both sets of entries kept). `operations_gen.go` and the generated console API files were checked and are unchanged by the merge. No new task kind came from `kingres-18`, so the exclusion rules and the task-kind tables need no change.
- **CHANGELOG**: the sixteen entries of phase 23 are the one entry that step 15 prescribed.
- **Tests that need no PostgreSQL**: the scenarios of the exclusion rules run on the memory store alone, the snapshot delete against its users in both orders, the closing class of a table snapshot, a server that is down, and a paused closing task with and without its closure row (`internal/task/exclusion_p23_mem_test.go`; the coverage of `snapshotPair`, `Closing` and `excludedP23Locked` was 0, 40 and 52 percent without a database); `Load` and `Save` of the settings document on a fake store (`internal/clonesnap/settings_store_test.go`).

### How it was verified

Windows host: `go build`, `go vet` (also `GOOS=linux`), `gofmt`, `check-contract.mjs`, `npm run api:check`, `vue-tsc`, the Vitest files `contract-0-4`, `snapshots-0-43` and `table-snapshots-0-43` (40 tests), and the Go tests of `clonesnap`, `cli`, `contract`, `httpapi`, `cmd/kingresd`, `ops` and `task` (the PostgreSQL-backed ones skip on the host). No PostgreSQL, cluster or Docker run in this part.

### Still open: the heavy tests (to run when the coordinator allows)

Single node, PostgreSQL 18 and 19 (`run-integration.ps1`, about 12 minutes a major): the `*_pg_test.go` files of `internal/ops` for the phase (`clonesnap_closure`, `clone`, `clone_snapshot`, `empty`, `goback`, `overdeadline`, `plan`, `private`, `settings`, `snapshot`, `tablelayout`, `tablerevert`, `tablesnap`, `tablesnap2`) and `internal/task` `TestP23ExclusionTriggerMatchesTheMemoryStore`, `TestP23ResumeOfAPausedClosingTaskIsCheckedAgain`, `TestP23TaskDatabasesAgreeWithTheDatabaseFunction`, because the merge changed `pgtest` (the clash test and the instance start) under them.

Extension, PostgreSQL 18 and 19, `kingres_shard` TAP and regress (about 25 minutes a major): `t/370_lock_table_everywhere.pl`, `t/371_copy_table_cut.pl`, `table_lock`, `security` and `upgrade` regress, and `t/250_install_script_current.pl` (the install script of 0.11 against 0.10 plus the update). The merge brought `node_admin.c` and `node_conn.c` of `kingres-18` into the build: one `EXT_WERROR=1` compile of both majors is owed before the TAP run.

Cluster tests (a three-node cluster with standbys, each about 10 to 40 minutes a major; the file `internal/clustertest/clonesnap_*_linux_test.go` does not exist yet and is written by the coordinator's run): T5 and T9 (clone and clone from a snapshot under a multi-node write load with an invariant total; `TestCloneAtomicCutUnderLoad`), T3/T4/T6/T7/T27/T28/T29 (closure ladder, prepared transactions, a fault at every step, a failover at each second; the fault matrix is the longest, about 90 minutes), T11/T25 (hidden snapshot, expiry job), T12/T13/T30/T32 (the three methods of going back, a kill at every step), T14, T15, T16/T17/T31 (the cut, the statements of the reload and the lock on every node with a killed session), T18 (user-partitioned and columnar distributed tables; decides `clusterUnverified()`), T22 (table snapshots with a bucket move, a split, a rebalance and a user's `DROP TABLE`), T19, T24 (space, ENOSPC; on ext4 and on XFS with reflink in loop files), T26 (upgrade from 0.2.x with a snapshot present, mixed versions). Step 16 is the whole of this list on both majors, with the parts on and off, and the upgrade test.

### Core patches

None.

