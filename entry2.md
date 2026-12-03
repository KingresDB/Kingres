---
## 2026-12-03 (branch p23-impl): the cluster tests of phase 23, written and not run

Not landed. These tests were **never run**: they compile (`go vet`, `GOOS=linux` and `GOOS=windows`) and nothing more. The first heavy run will find wrong guesses; expect to edit the constants, the paths named below and some expectations.

### What was done

Six files in `internal/clustertest` (`//go:build linux`, the cluster of the failover tests: three servers, a standby for each group, the sharded database `fo`, the three parts of the phase turned on, a distributed table `acc` with 200 accounts of 100 each):

- `clonesnap_helpers_linux_test.go`: the cluster and table set-up, a transfer load (two updates in one transaction, so the total of the accounts never changes), the invariant check, snapshot and clone helpers, a list of private databases, a count of closure records. `KINGRES_CS_ROUNDS` sets how many clones or snapshots a cut test takes (default 5; the design says a hundred).
- `clonesnap_cut_linux_test.go`: T5 and T9 (`TestCloneAtomicCutUnderLoad`, `TestSnapshotAtomicCutUnderLoad`; the second also clones from each snapshot).
- `clonesnap_goback_linux_test.go`: T12, T30, T32 (`TestGoBackBySwap`, `...ByCopy`, `...ByCopyOpen`, and copyOpen under load): the rows are those of the snapshot, a `beforeGoBack` snapshot with no expiry exists, swap consumes the snapshot and the others keep it, going back to the kept state brings the lost row back, no orphan.
- `clonesnap_fault_linux_test.go`: T6, T7, T27, T28, T29 (`TestCloneWithAServerKilledAtEachSecond` at 0, 2, 5, 10 and 20 seconds, `TestCloneWithAFailoverDuringTheCopy`, `TestClosureRecordDeletedByHandIsFoundByItsStamp`): at the end the source is open and whole, no closure record and no private database stay after a failure.
- `clonesnap_table_linux_test.go`: T16, T17, T22, T18 (the cut of a distributed table under load, going back of a table, `table_has_snapshots` and a rebalance, `DROP TABLE`, and the refusal of a partitioned distributed table until T18 decides).
- `clonesnap_parts_linux_test.go`: T19, T11, T15, T25 (parts off; hidden snapshot and a role it holds; ledger database refused; expiry given only by an administrator).

### Guesses the first run must settle

The name of the snapshot relation read in `TestDistributedTableSnapshotCutAndGoBack` (`kingres_snapshot.t<id>`), the fields `methods` of the plan and `cut`, the status of `DELETE .../distribution` beside a snapshot, `/databases/{db}/rebalance` as the path of the rebalance, whether the closure record can be deleted while the task holds it, and the role used for the transfers (the service role). T24 (space on ext4 and XFS), T26 (upgrade from 0.2.x), T1, T2, T3, T4, T8, T10, T13, T14, T20, T21, T23 have no cluster test here: T10, T20, T21 and T23 are Go or console tests that exist; T1, T2, T24 need loop file systems and T26 an older release, T3, T4, T8, T13 and T14 need a closure-step hook that does not exist yet.

### Verification

`go vet` of `internal/clustertest` for linux and windows, `gofmt`. Nothing was run.

### Landing note

The ADR placeholder 0054 is taken on the main branch (0060 is the newest): the ADR of this phase takes the next free number (0061) at landing, with the other renumberings (contract 0.43.0, `kingres_shard` 0.11, migration 0095, exclusion codes). Listed in the integration plan.

### Core patches

None.

