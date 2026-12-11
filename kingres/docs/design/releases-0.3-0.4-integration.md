<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Integration plan of releases 0.2.1, 0.3.0 and 0.4.0

Status: design of the work that joins the phase designs, written 2026-11-30 after each phase design was corrected on its own side. It decides no product behaviour that an owner decision or a phase design already decides; it holds the things that belong to no single phase: the allocation of numbers and codes, the one exclusion matrix, the list of what each design relies on from another, the shared mechanisms and who builds them first, and the build order. Nothing in it is built.

Sources: the designs [build-options-phase16.md](build-options-phase16.md), [benchmark-chaos-phase17.md](benchmark-chaos-phase17.md), [memory-warmup-phase20.md](memory-warmup-phase20.md), [kubernetes-phase21.md](kubernetes-phase21.md), [backup-restore-phase22.md](backup-restore-phase22.md), [clone-snapshot-phase23.md](clone-snapshot-phase23.md), [live-transfer-phase24.md](live-transfer-phase24.md) as corrected on 2026-11-30; the designs of phase 19 (branch `p19-upgrade`, `cluster-upgrade-phase19.md`), of phase 18 task 1 (branch `p18-anchors`) and of phase 8 ([phase8-atomic-visibility.md](phase8-atomic-visibility.md), [phase8-multinode-ledger.md](phase8-multinode-ledger.md), branches `p8-*` and `p8l-*`), read and not changed; [ADR 0057](../adr/0057-the-release-plan-after-0-2-0.md) and [ADR 0058](../adr/0058-release-0-4-0-carries-phases-22-23-24-and-17.md); the code of `internal/task/task.go`, `internal/sysdb/migrations` and `contrib/kingres_shard/src/ha.c` where a statement below cites it.

## 1. Scope

- **Release 0.2.1** carries phase 18 task 1 only (ADR 0057 decision 1).
- **Release 0.3.0** carries phases 16, 19, 20 and 21 (ADR 0057 decision 2); released 2026-12-05. **Release 0.3.1** (2026-12-07) is the patch release of the 0.3 line, made from the maintenance branches (issues 54 to 56, 60, 62 to 65 and the stored LDAP bind password; REST contract 0.42.0).
- **Release 0.4.0** carries phases 22, then 23 and 24, then 17 last (ADR 0058); phase 8 came in after phase 23 (ADR 0074); released 2026-12-12.
- **Phase 8** ships in 0.4.0, after phase 23 (owner, 2026-12-06, ADR 0074, which changes ADR 0058 point 6): its extension part P8-1 to P8-3 builds on phase 23's `kingres_shard` and takes the next extension version at its merge (R-INT-1); its migration, contract and ADR numbers are taken at its merge, in merge order. Order of 0.4.0: 22, 23, 8, with 24 as ADR 0058 sets it, and 17 last.
- Phases 19, 18 task 1 and 8 are built by another line of work. This plan reads their branches and never changes them; where a mismatch needs a change there, it is listed in section 5 with the design that must make it, and the integrator asks that line of work.
- Every statement of the form "taken at the merge" in a phase design means: taken from the tables of section 2 when the phase merges, and the tables are edited in the same commit.

What is not in this plan: the content of any phase (its own design), the owner's decisions (the answers files and the ADRs), and the dates.

## 2. The allocation rule and the table

### 2.1 The rule

1. A number, code, version or name that more than one phase may take is **allocated here**. A design uses a placeholder (`NNNN_p<phase>_<name>`, `0.x.0`, `KX-P<phase>-<letter>`, `<next>`) until its merge.
2. At the merge of a phase, in the same commit, the phase takes the **next free entry of its release block** below, replaces its placeholders in code, SQL, contract, console, CLI and documents, and marks the entry **taken** (with the commit) in this file. If the merge order differs from the expected order, the later merger takes the next free entry and edits the table; an entry is never renumbered after it is taken, and a number that was taken and then dropped stays marked "unused".
3. Numbers taken on `kingres-18` and numbers that other branches hold as placeholders are listed in 2.2 and are **never reused** by a phase that merges later; a branch that holds a number that is taken renames its file at its own merge.
4. A phase adds to a shared function, enum, list or table, and never replaces the text of one that another phase also edits (the rule that phases 20, 22 and 23 already follow: a function and a trigger of their own, like migrations 0041 and 0045).
5. A phase that cannot merge in the order of its release does not take another phase's entry; it takes the next free one.

### 2.2 What is already taken (the tree at `bb050811aa` and the other branches)

| Thing | Taken on `kingres-18` | Held as a placeholder on another branch | Consequence |
|---|---|---|---|
| Migration of the system database | `0001` to `0018`, `0030` to `0036`, `0040` to `0046` (`0046_preload_task_exclusion.sql` is the last) | `p18-anchors`: `0070_ledger_checks.sql`; `p8-cp`: `0060_atomic_visibility.sql`; `p8-ledger-int` (the merged ledger line): `0980_p8_ledger_witness.sql` and `0981_p8_ledger_notary.sql`; `p8-cp-int` (atomic visibility): `0982_p8_atomic_visibility.sql`, so the two phase 8 lines no longer share a number (the older branches `p8-ledger`, `p8-notary` and `p8l-*` still hold `0046_ledger_witness.sql`) | `0046` is taken, so the phase 8 file must be renamed before its merge. `0070` and `0060` are placeholders and are renamed at merge (phase 18 task 1 takes `0047`) |
| Contract revision (`openapi.yaml` `info.version`) | 0.35.0 | `p18-anchors`: 0.37.0 (placeholder); `p19-upgrade`: 0.39.0 (taken at its landing: 0.38.0 went to `ext-descriptions`); `p8-cp`: 0.36.0; `p8-ledger`: 0.35.0; `p8-ledger-int` (the merged ledger line): 0.80.0 (a placeholder no other branch holds); `p8-cp-int` (atomic visibility) and `p8-int` (both phase 8 lines merged): 0.81.0 (placeholders) | 0.35.0 is taken; phase 18 task 1 takes 0.36.0; no other branch keeps its number |
| Exclusion codes (SQLSTATE) | `KX001` to `KX009` | the `p19-upgrade` design names `KX010` and `KX011` | The placeholders `KX-P<phase>-<letter>` of phases 20, 22, 23, 24 are not valid SQLSTATEs (five characters); the real codes are in 2.3 |
| `kingres_shard` version | 0.10 (`kingres_shard.control`) | phase 8 designs name **0.11** (gate "every node reports 0.11") | the owner decided (R-INT-1, 2026-11-30) that phase 8 **gives the numbers up**: versions are taken in merge order, phase 23 takes 0.11, phase 8 takes the next at its own merge (section 2.3); until then `p8-cp-int` holds the placeholder **0.90** (`kingres_shard--0.10--0.90.sql`, `kingres_shard--0.90.sql`), renamed at the landing |
| `kingres_ledger` version | 0.3 | phase 8 designs name **0.4** (multi-node ledger) | no new version in 0.4.0 (phase 23's ledger function is not built there, R-P23-2); phase 8 takes the next free at its own merge |
| ADR numbers | `0001` to `0037`, `0041` to `0060` (`0059` phase 18 task 1, `0060` the failover of a vanished server) | `p19-upgrade`: `0038`, `0039`; `p18-anchors`: `0040` | `0038` to `0040` are kept for those branches; the next free for the others is `0061` |
| Task kinds, alert kinds, audit actions | the closed enums of `openapi.yaml` 0.35.0 | the branches add their own | each phase appends its own at the end of each enum (3.3 to 3.6) |

### 2.3 The table, by release

**Contract revision.** One revision for each merge; every phase adds only its own paths, schemas and enum members, appended at the end; the generated `schema.d.ts` is regenerated after each rebase and never merged by hand.

| Release | Expected order | Revision | Phase |
|---|---|---|---|
| 0.2.1 | 1 | 0.36.0 | 18 task 1 |
| 0.2.1 | 2 | 0.37.0 | `preload-standby`: the instances of the preload list (`PreloadInstanceState`) and `resumeTask` (taken at the landing of that branch; the numbers of 0.3.0 and 0.4.0 below are one higher than before) |
| 0.3.0 | 1 | 0.39.0 | 19 (its 20 operations; the fields `awaitingServer`, `packaging`, `driver`, `approvedBy` that phase 21 asks for belong to the container variant G0, which is not built in 0.3.0) |
| 0.3.0 | 2 | none (as built: phase 21 changes no contract; 0.39.0 went to phase 19) | 21 (planned, not built: additive fields: `memory.limitBytes`, `memory.source`, `cpu.limitCores`, `orchestrator`) |
| 0.3.0 | 3 | 0.40.0 (renumbered on 2026-12-03: phase 16 lands before phase 20) | 16 |
| 0.3.0 | 4 | 0.41.0 (renumbered on 2026-12-03, was 0.40.0) | 20 |
| 0.3.0 | 5 | 0.38.0 (taken by landing first; p19 renumbers its own) | `ext-descriptions`: the fields `description` and `extensionConflicts` of the extension catalogue (additive, no operation; taken on 2026-12-02 as the next free number, because 0.42.0 to 0.44.0 are held for release 0.4.0; the numbers are taken in merge order, so at the merge it takes the next free entry of the block and the table is edited, rule 2.1.2) |
| 0.4.0 | 1 | 0.42.0 | 22 |
| 0.4.0 | 2 | 0.43.0 | 23 |
| 0.4.0 | 3 | 0.44.0 | 24 |
| 0.4.0 | next free | `0.x.0` (taken at merge, in merge order with the credential store's) | issue 57, trusted table owners ([trusted-table-owners-issue57.md](trusted-table-owners-issue57.md)): fields of `ClusterSettings.analytics` and of the policy and the storage preview; no operation |
| 0.4.0 | next free | `0.x.0` | issue 58, empty default partition ([empty-default-partition-issue58.md](empty-default-partition-issue58.md)): fields of the policy, its health and the plan; no operation |
| 0.4.0 | next free | `0.x.0` | issue 59, adopt a database ([adopt-database-issue59.md](adopt-database-issue59.md)): three operations (`listUnmanagedDatabases`, `getDatabaseAdoption`, `adoptDatabase`), `Database.managed` and `Database.adoption` |
| 0.4.0 | next free | `0.x.0` | issue 61, serve the OpenAPI document ([serve-openapi-issue61.md](serve-openapi-issue61.md)): two operations (`getOpenApiYaml`, `getOpenApiJson`), the tag `Reference`. Its regeneration also writes the embedded copy, so it is merged **after** any revision that is already taken on the branch and regenerated at its merge |
| 0.4.0 | | none | 17 (it changes no contract) |

**Landing order of 0.3.0 (decided 2026-12-03):** phase 19, `ext-descriptions`, phase 16, phase 21, phase 20; so phase 16 is contract 0.40.0 and phase 20 is 0.41.0.

**Migrations of the system database.** Each phase adds the files named; its exclusion rules are a function and a trigger of their own.

| Release | Number | File (placeholder) | Phase |
|---|---|---|---|
| 0.2.1 | 0047 | `0070_ledger_checks.sql` renamed | 18 task 1 |
| 0.3.0 | 0048 (and the next if it needs two) | its state record, runs, keys, `cluster_upgrade_state` and its trigger | 19 |
| 0.3.0 | 0049 | `0049_warmup.sql` (warm tables, runs, policy, `task_exclusion_warmup` and its trigger) | 20 |
| 0.3.0 | none | phase 16 (the package state and the alerts are computed; the secrets are sealed files, not rows), phase 21 (no migration) | 16, 21 |
| 0.4.0 | **0053** (taken 2026-12-07; 0050 to 0052 went to the credential store, issue 59 and the image run) | `0053_p22_backup` (was `0090_p22_backup`) | 22 |
| 0.4.0 | **0054** (taken 2026-12-07) | `0054_p22_backup_exclusion` (was `0091_p22_backup_exclusion`) | 22 |
| 0.4.0 | **0055** (taken 2026-12-07, after phase 22) | `0055_p23_clone_snapshot` (was `0095_p23_clone_snapshot`; five tables, `task_databases`, its function and trigger) | 23 |
| 0.4.0 | **0056**, **0057**, **0058** (taken 2026-12-08 by phase 8, which merges after phase 23 and before phase 24) | `0056_p8_ledger_witness` (was `0980_p8_ledger_witness`), `0057_p8_ledger_notary` (was `0981`) and `0058_p8_atomic_visibility` (was `0982`) | 8 |
| 0.4.0 | **0059** (taken 2026-12-08 by phase 24, which merges after phase 8) | `0059_p24_live_transfer` (was `0053_p24_live_transfer`) | 24 |
| 0.4.0 | next free | `NNNN_i59_adopt` (one table, `database_adoption`, its exclusion function and trigger; no change of an existing table) | issue 59 |

**Exclusion codes.** A code is `KX` and three digits. The class rule of 3.2 makes `task.IsExclusionCode` accept every such code, once.

| Release | Code | Placeholder | Meaning |
|---|---|---|---|
| 0.3.0 | `KX010`, `KX011` | the two codes named in the phase 19 design | phase 19: the refusal by the state `mixed`, and the refusal of the run's own kinds |
| 0.3.0 | `KX012` | `KX-P20-A` | phase 20: `wal.move` against the instance operations of its server, and the pair of `wal.move`, `memory.apply` and `warmup.install` with `cluster.upgrade` |
| 0.4.0 | `KX013` to `KX016` | `KX-P22-A` to `KX-P22-D` | phase 22: A backup tasks refused; B operations refused by a restore; C a restore refused by others; D a failover refused by a restore |
| 0.4.0 | `KX017` to `KX019` | `KX-P23-A` to `KX-P23-C` | phase 23: A a closure against the layout set, B the layout set against a closure, C the same database |
| 0.4.0 | `KX020`, `KX021` | `KX-P24-A`, `KX-P24-B` | phase 24: A an active outgoing transfer against layout and server operations, B a transfer record against operations on the same database |
| 0.4.0 | `KX022`, `KX023` (first free after phase 24, in merge order with phase 25) | `KX-I59-A`, `KX-I59-B` | issue 59: A adoption against the other tasks of the same database, both ways; B adoption refused while a failover, a server change, a restore, a rebalance or an upgrade is unfinished (one way; **a failover is never refused for an adoption**) |
| spare | `KX022` to `KX029` less the two codes of issue 59 above and the codes of phase 25 | | the next merges |

**Extension versions.**

| Extension | In the tree | Release | Change | Version |
|---|---|---|---|---|
| `kingres_shard` | 0.10 | 0.3.0 | phase 20 regenerates `ext_registry.h` and adds no SQL object | none |
| `kingres_shard` | 0.10 | 0.4.0 | phase 22 only if its trial T19 needs a setting for the scratch restore; then phase 23 adds `kingres.lock_table_everywhere` | in merge order: phase 22 (if it changes it) takes 0.11 and phase 23 the next; with no change by phase 22, phase 23 takes **0.11** (R-INT-1). **Taken 2026-12-07 in `040-int-next`: phase 22 changed nothing, phase 23 took 0.11**; phase 8 takes 0.12 or the next free at its merge |
| `kingres_ledger` | 0.3 | 0.4.0 | none: phase 23's `kingres.ledger_renew_chain` ships with the release that calls it (R-P23-2) | **no new version** (confirmed at the merge of phase 23: the control file stays 0.3) |
| both | | later | phase 8 | **the next free at its own merge**, after the others (R-INT-1); it gates its mode on its own objects (a capability check), not on a version number: a requirement on that line of work, ledger item 18 |
| `kingres_shard` | 0.11 | 0.4.0 | phase 8 (atomic visibility of distributed transactions): the tables, the eight functions and the settings, in `kingres_shard--0.11--0.12.sql` | **0.12** (taken 2026-12-08, after phase 23's 0.11; phase 24 takes none: the chain is `0.10 -> 0.11 -> 0.12`) |
| `kingres_timepart` | 0.4 | 0.4.0 (**decided by the owner on 2026-12-06**, Q58-2) | issue 58: the default partition gate and the checks, with the leftovers of issue 55 (`timepart_check`, the SQL gap guard); SQL only, one script on both majors; no other phase changes this extension | `0.<next>` (expected **0.5**), taken at merge |

The update script of a new version names its two ends (`kingres_shard--0.10--0.11.sql`), and the full install script carries the whole. The order of work on one extension is **one line at a time**: 20 (header), then 22 if it changes the extension, then 23, then 8. Phase 8 has given up its claim on 0.11 and 0.4 (R-INT-1): it renames its scripts to the next free version when it merges.

**ADR numbers.** `0068` to `0071` are taken by the four designs of issues 57, 58, 59 and 61 (written 2026-12-06; `0064` to `0066` stay reserved for the other session, `0067` is the credential store). The next free from `0061`, in merge order (`0059` and `0060` are taken); `0038` and `0039` are held for phase 19 (phase 18 took `0059` instead of `0040`, which stays unused).

**Task kinds and subjects** (appended to `TaskKind`; the subject decides "one unfinished task per subject", which counts a paused task).

| Phase | Kinds | Subjects |
|---|---|---|
| 18 task 1 | the kinds and the job `ledger.publication.audit` of its branch | its branch |
| 19 | `cluster.upgrade`, `upgrade.fetch`, the job `upgrade.check` | `cluster/upgrade` |
| 20 | `memory.run`, `memory.apply`, `wal.move`, `warmup.install`, `warmup.detached` | `warmup/run`, `walmove/<serverId>` |
| 22 | `backup.enable`, `backup.disable`, `backup.run`, `backup.restorepoint`, `backup.expire`, `backup.verify`, `backup.restore.table`, `.database`, `.instance`, `.cluster`, `.cleanup`, `backup.repository.probe`, `.credentials`, `backup.catalog.rebuild`, `backup.archive.abandon` | `cluster/backup`, `cluster/backup-restorepoint`, `cluster/backup-enable`, `cluster/backup-restore`, `cluster/backup-restore-cleanup`, `cluster/backup-catalog`, `repository/<id>`, `repository-probe/<id>`, `repository-credentials/<id>`, `backup/<id>`, `backup-archive/<group id>` |
| 23 | `database.clone`, `database.reopen`, `database.snapshot.create`, `.delete`, `.revert`, `table.snapshot.create`, `.delete`, `.revert` | `database/<name>`, `table/<db>/<schema>.<table>` |
| 24 | `transfer.preflight`, `transfer.in.prepare`, `.postcopy`, `.cutover`, `.finish`, `transfer.out.prepare`, `.cutover`, `.finish`, `transfer.abandon`, `transfer.failoverslots.apply` | `transfer/<database>`, `cluster/failover-slots` |
| 16, 21, 17 | none | none |
| issue 59 | `database.adopt` | `database/<name>` |

**Alert kinds** (appended to `AlertKind`; no name is shared).

| Phase | Kinds |
|---|---|
| 16 | `packageSetDiffers`, `authMethodUnavailable`, `kerberosKeytabMissing`, `ldapBindSecretStale`, `ldapTlsUnverified` |
| 19 | `upgradeAvailable`, `upgradeStopped`, `releaseKeyPending`, `upgradeHelperMissing`, `clusterMixed` (and the existing `versionMismatch`) |
| 20 | `warmTableBelowTarget`, `warmBudgetExceeded`, `warmupFailing`, `walMoveIncomplete`, `walDirectoryUnrecognised` |
| 22 | `backupRepositoryUnreachable`, `backupCredentialsMissing`, `backupFailed`, `backupOverdue`, `noVerifiedBackup`, `backupVerificationFailed`, `restorePointFailing`, `repositoryFull`, `repositoryOnDataDisk`, `keySheetUnchecked`, `backupRestartPending`, `archiveBehind`, `archiveBehindCritical`, `archiveFailing`, `archiveStuck`, `archiveAbandoned`, `archiveWalDiskLow`, `summarizerBehind`, `summarizerBehindCritical`, `summarizerOnStandby`, `summarizerStopped`, `restoreRunning`, `restoreNeedsAttention` |
| 23 | `databaseClosedStale`, `cloneOverDeadline`, `snapshotSpaceHigh`, `snapshotExpiring`, `snapshotKeptStateOld`, `snapshotIncomplete` |
| 24 | `liveTransferBehind`, `liveTransferSlotBehind`, `liveTransferBroken`, `liveTransferStructureChanged`, `liveTransferWaiting`, `liveTransferCleanupLeft`, `liveTransferConnectionHint`, `foreignSlotRetainsWal`, `clusterSlotMissing`, `slotHeadroomLow` |
| 18 task 1 | two kinds on its branch |
| issue 57 | `trustedOwnerMissing` |

A full WAL device raises `diskSpaceLow` (purpose `wal`, phase 20), `archiveWalDiskLow` (22) and, through a slot, `liveTransferSlotBehind` (24). They are three views of one cause; the console of phase 20 shows the first as the parent and the other two as detail (no change of the kinds).

**Settings.** Keys of `kingres_cp.cluster_setting` and the settings of `kingresd`.

| Phase | Where | Names |
|---|---|---|
| 19 | its settings operations | `checkEnabled`, `checkInterval`, `fetchEnabled` (document of its own) |
| 20 | `cluster_setting` key `warmup` (one document: `keeper.*`, `limits.*`, `budget.*`, `profiles`, `autoPrewarm`, `walMove.*`, `alerts.*`, `manual`, `advice`) | no key outside the document, except `rebalance.maxStandbyLagBytes` which exists |
| 21 | `kingresd` settings | `peer-address-refresh`, `orchestrator`, `setup-token-file` |
| 22 | `cluster_setting` | `backup.enabled`, `backup.paused`, `backup.settings` (the document: `archive.*`, `backup.*`, `restore.*`, `restorePoints.*`, `verification.*`, `repository.*`, `alerts.*`, `summaries.*`, `probe.*`), `backup.engine`, **`restoreEpoch`**, `barrier.capSecondsPerMinute` (default 15, R-INT-3) |
| 23 | `cluster_setting` | `cloneSnapshot` (the document: `clone.*`, `databaseSnapshots.*`, `tableSnapshots.*`) |
| 24 | its settings document | `liveTransfer.*` (the existing `dataTransfer.*` of phase 14 is unchanged) |
| 16 | none | none |
| issue 57 | `cluster_setting` | `analytics.trustedOwners` (a list of role names; the existing `analytics.allowNonSuperuserOwners` stays, deprecated) |
| issue 58 | settings of the extension, not of the control plane | `kingres_timepart.default_scan_max_mb` (default 0) |

The only key written by more than one phase is none; `restoreEpoch` is written by phase 22 and read by phase 24.

**Other shared files** (each phase adds, none edits another's lines): `internal/internalapi/internalapi.go` and `internal-api.md` (a block of calls at the end; the internal protocol version stays 1 unless phase 19's rule on a bump applies), `internal/ops/fanout.go` (`ApplyLocal`), `internal/ops/ext_preload.go` (`ActiveFor`, `preloadHazardKinds`), the list `giveWayKinds` of phase 20, the router and the navigation of `kingres/web`, `ServerDetailPage.vue` (a card component each), the registry of `internal/cli` commands (a file each, one line in the registry), `kingres/packaging` (3.7), the work log and the wiki.

### 2.4 Numbers taken in the 0.4.0 integration branch

The numbers below were taken in merge order when the reviewed 0.4.0 branches were merged into the integration branch, above those of release 0.3.1 (contract 0.42.0, ADRs 0062, 0064, 0065, 0072, 0073, no migration). They replace the placeholders of the branches and of the tables above; a branch that is merged later takes the next free number after the last row here.

| Branch | Contract revision | Migration | Exclusion codes | Other numbers |
|---|---|---|---|---|
| `040-credstore` | 0.45.0 (placeholder) -> **0.43.0** (+5 operations, 262) | `0097_credstore` (placeholder) -> **0050_credstore** | none | ADR 0067 kept; `internalapi` calls `/secrets/*` |
| `040-i57-trusted-owners` | 0.45.0 (placeholder) -> **0.44.0** (fields only, 262 operations) | none | none | ADR 0068 kept |
| `040-i58-timepart-default` | 0.46.0 (placeholder) -> **0.45.0** (fields only, 262 operations) | none | none | `kingres_timepart` 0.5 (the placeholder 0.5 is the final number; 0.4 is released); ADR 0069 kept |
| `040-i59-adopt-db` | 0.91.0 (placeholder) -> **0.46.0** (+3 operations, 265 operations, 213 paths) | `0990_i59_adopt` -> **0051_i59_adopt** | `KX022` (KX-I59-A), `KX023` (KX-I59-B): kept; they are the first free after the codes that the plan holds for phases 22 to 24 (KX013 to KX021), so they do not collide with the unmerged branches; the highest code used on the tree is KX011 | task kind `database.adopt`; ADR 0070 kept; internal call `/database/inspect` |
| `040-i61-openapi` | 0.61.0 (placeholder) -> **0.47.0** (+2 operations, 267 operations, 215 paths) | none | none | ADR 0071 kept; `internal/apidoc/openapi.yaml.gz` regenerated by `go generate` |
| `031-k8s-upgrade` | 0.91.0 (placeholder) -> **0.48.0** (no operation added: 267 operations, 215 paths; the task kind `cluster.upgrade.image` is the 63rd) | `0990_cluster_upgrade_image_run` -> **0052_cluster_upgrade_image_run** (replaces the functions of 0048 and 0049; 0050 and 0051 do not touch them) | none new (KX011 and KX012 extended) | ADR `NNNN` -> **0075**; no branch held 0075 |
| `p22-impl` (phase 22, backup and restore) | 0.42.0 (placeholder, in this branch) -> **0.49.0** (+41 operations: 308 operations, 246 paths; 15 task kinds, 18 alert kinds, 23 audit actions, 21 problem codes) | `0090_p22_backup` -> **0053_p22_backup**, `0091_p22_backup_exclusion` -> **0054_p22_backup_exclusion** (a function and a trigger of their own; they replace no function of an earlier migration) | `KX013` to `KX016` kept (the plan's own codes for phase 22) | no extension change (`kingres_shard` stays 0.10, so phase 23 takes 0.11, R-INT-1); no ADR taken (ADR 0052 kept); the backup rules also name the task kind `cluster.upgrade.image` of 0.48.0 (a backup is refused beside an image run, and a restore of a cluster is refused while one is unfinished; the exit by restore stays with the package run until the owner says otherwise) |
| `p23-impl` (phase 23, clone and snapshot) | 0.43.0 (placeholder, in this branch) -> **0.50.0** (+22 operations: 330 operations, 261 paths; 8 task kinds, 6 alert kinds) | `0095_p23_clone_snapshot` -> **0055_p23_clone_snapshot** (a function and a trigger of their own) | `KX017` to `KX019` kept (the plan's own codes for phase 23) | `kingres_shard` **0.11** (R-INT-1: phase 22 changed no extension, so phase 23 takes 0.11; `kingres_shard--0.10--0.11.sql` and `--0.11.sql` unchanged); `kingres_ledger` no new version (R-P23-2); no ADR taken; the layout set of the closure rules also names `cluster.upgrade.image` (0.48.0) and the kinds that act in a database also name `database.adopt` (0.46.0) |
| `p8-ext` (phase 8, multi-node ledger and atomic visibility; merged on `040-p8merge`) | 0.80.0 and 0.81.0 (placeholders of the ledger line and of atomic visibility, one revision here) -> **0.51.0** (+16 operations: 346 operations, 272 paths; 1 task kind, 15 alert kinds, 11 audit actions, 11 problem codes) | `0980_p8_ledger_witness`, `0981_p8_ledger_notary`, `0982_p8_atomic_visibility` -> **0056_p8_ledger_witness**, **0057_p8_ledger_notary**, **0058_p8_atomic_visibility** | `KS023` to `KS025` of `kingres_shard` kept: nothing else took them (the last one of the other branches is `KS022`); `kingres_shard` 0.90 -> **0.12** (the update script `0.10--0.90` became `0.11--0.12`, a 0.11 node updates by it; `0.10 -> 0.11 -> 0.12` is the chain); `default_version` of `upgrade-manifest.in.json` 0.12; no new ADR (the ADR numbers of phase 8 are the ones of its designs: 0033 and the ones before 0062); the chapter of the operator guide is 20 (was 18); the test files `t/370` and `t/371` of phase 23 and `t/370_av_interface.pl` to `t/380_av_subxact.pl` of phase 8 share the numbers 370 and 371 with different names (kept, the names are unique) |
| `p24-impl` (phase 24, live transfer, the outgoing push; merged on `040-p24merge`) | 0.49.0 (placeholder, in this branch) -> **0.52.0** (+12 operations: 358 operations, 280 paths; 6 task kinds, 15 alert kinds, 3 audit events, 9 problem codes) | `0053_p24_live_transfer` -> **0059_p24_live_transfer** | `KX020`, `KX021` kept (free: phase 22 holds KX013 to KX016, phase 23 KX017 to KX019, issue 59 KX022 and KX023) | the term of the live transfers in the WAL allowance is added by `ops.WalAllowanceBytes` beside `ops.SumWalAllowances` (it needs the instances of the server) |

## 3. Shared mechanisms and who builds them first

### 3.1 Summary

| Mechanism | First builder | Release | Users | Rule |
|---|---|---|---|---|
| `task.IsExclusionCode` as a class rule | the integrator, one small commit | 0.3.0, first | every phase with a code | accepts `KX` and three digits, so no later phase touches it; a code that is not in the class is an HTTP 500 in a failover resume (`internal/failover/restore.go`, `resumeExclusion`) |
| Cgroup-aware memory (`serverinfo.Resources`, change K21-C2) | phase 21 | 0.3.0 | phase 20's calculator, phase 22's scratch placement, phase 21's quota | merged before step 3 of phase 20 |
| Shared credential store (sealed file per secret, generation, per-server key, sync by the leader) | **phase 16, in increment 9b** (the owner accepted the stored LDAP bind password in 0.3.0, R-P16-1); phase 22 and phase 24 use it | 0.3.0 | 16 (bind password), 22 (repository keys), 24 (connection secrets and the push login), the existing anchor credentials stay on their own code | whoever builds it builds it for all three, with the secret kinds of the others added by them |
| `kingres_cp.task_databases(task)` and the private-name registration (`importdb.IsPrivate` with four prefixes, `adoptCopy`, the rename and roll-forward, the withdraw rounds) | phase 23, step 4 | 0.4.0, after phase 22's first merge | 23, 24 (prefix `kingres_transfer_`), 22 (rebased onto it when it merges; phase 22's first steps keep the import path as it is) | the four prefixes are `kingres_import_`, `kingres_clone_`, `kingres_snap_`, `kingres_transfer_`; every task of 22, 23 and 24 that acts in a database carries `database` in its input |
| Restore epoch (`restoreEpoch` in `cluster_setting`, written to the journal at step 1 and into the restored system database at step 11) | phase 22 | 0.4.0 | phase 24's keeper (refuses to resume when the progress row's epoch differs) | written by every cluster and instance restore; read at plan time |
| WAL allowance (`walAllowanceBytes(instance)`, one term per feature) | phase 20's size formula (the input exists, value 0 in 0.3.0) | 0.3.0 | phase 22 fills it with `archive.walAllowanceSegments` per instance, phase 24 with `liveTransfer.maxRetainedWalBytes` per active slot | each of them refuses to switch itself on when its term does not fit the WAL device of a server that has a WAL root |
| Barrier gate (3.3) | phase 22 | 0.4.0 | 22, 23, 24; phase 19's restore point once a release after 0.3.0 takes it | the extension's barrier is not exclusive; the gate is, and it also holds the **total cap per minute** (`barrier.capSecondsPerMinute`, default 15, adjustable, R-INT-3) |
| Packaging order (3.7) | phase 19's helper first | 0.3.0 | 16, 20, 21, then 22's helper in 0.4.0 | no package with an optional package ships before the helper takes a set (ADR 0046) |
| Exclusion matrix (4) | each phase adds its rows in a function of its own | both | every test iterates the matrix | no phase replaces `task_exclusion` or `task_exclusion_preload` |
| `giveWayKinds` exhaustive test | phase 20 | 0.3.0 | every phase that adds a kind | a kind is in the list or in "known not to matter", with a reason, in the commit that adds it |
| `kingres/bench/` and its scripts | phase 20 (step 14, its measurements) | 0.3.0 | phase 17 extends it | `docs/dev/repository-layout.md` is edited by the first |

### 3.2 The exclusion-code class rule

`IsExclusionCode` is a closed switch of `KX001` to `KX009` (`internal/task/task.go:170-176`) and is what turns a trigger refusal into a 409 (`failover/restore.go:205-210`, `task.go:182`). The first merge of 0.3.0 that adds a code changes it to accept `KX` followed by three digits and adds a test that every code of 2.3 is accepted. No other phase edits it.

### 3.3 The barrier gate

Four callers raise the cluster-wide commit barrier of `kingres.create_restore_point` (phase 19's restore point, phase 22's points before and after every backup run and its optional schedule, phase 23's cut of a distributed table snapshot, phase 24's cutover). `kingres.internal_restore_barrier('on')` does not wait for or refuse an existing barrier: it increments the generation and takes the ownership (`contrib/kingres_shard/src/ha.c:906-916`), and the earlier owner's lowering then finds another generation (`held` false). Two callers at once therefore invalidate the first, which `create_restore_point` detects ("the barrier was up the whole time") and retries. Decisions:

- Every caller takes one advisory lock of the system database, `kingres_cp.lock_barrier` (a session lock of the task's step, taken with a bounded wait of `restorePoints.barrierBudgetSeconds`), around the call. A caller that does not get it waits, pauses its task without holding anything, and tries again at the next pass. This is built by phase 22 (step 10) and used by 23 and 24 when they merge; phase 19's step 3 is the only caller in 0.3.0 and needs nothing (a retry inside `create_restore_point`).
- A caller uses a cut or a point only if `held` was true on every group when it lowered the barrier; otherwise it drops it and retries (at most three times; then its own failure code). Phase 23's wrapper already does.
- The stall of distributed commits of one caller is bounded by that caller's budget (phase 22: `barrierBudgetSeconds`, 10 s by default; phase 24: `barrierWaitSeconds`, 60 s). **The sum over callers is bounded by the gate** (R-INT-3): it records the time each caller held the barrier and refuses a new hold (the caller waits and tries again) when the total over the last minute would pass `barrier.capSecondsPerMinute` (phase 22, section 7 of its settings; default 15 seconds per minute, adjustable by `kingres_admin`, in effect at once). The cluster test with two callers at once (`TestTwoBarrierCallers` of phase 22, the one in test T16 of phase 23) runs on both majors.

### 3.4 Memory

Phase 21's change K21-C2 makes `serverinfo.Resources` report the smaller of `MemTotal` and the cgroup limit; `localsettings.physicalMemoryMB` calls only that function (phase 20 states this). Phase 20's calculator, the ceiling of ADR 0049, the advice and the host report use only it. Phase 22's choice of the server for a scratch restore reads the same function's free memory and refuses a scratch that does not fit under the calculator's "left" figure; the memory of `kingresd` (phase 24's spool included) is inside the reserve. Before K21-C2 merges, phase 21's chart and operator send the conservative quota only and the guide says profiles are not for pods.

### 3.5 The WAL device

Phase 20 owns the size formula of the WAL root; the formula takes the allowance of other features. Phase 22 adds `archive.walAllowanceSegments` (default 64 segments) for each instance of the server and refuses `backup.enable` and the configuration push (409 `wal_device_too_small`) when the allowance does not fit; on a server whose WAL is on the shared device it requires a choice at switch-on (an automatic exit percentage, or a typed acknowledgement). Phase 24 adds `liveTransfer.maxRetainedWalBytes` for each active slot of an instance and refuses to start a transfer that does not fit. Phase 21 offers no WAL volume in the first version, so a pod has no WAL root and the allowance is moot there.

### 3.6 The credential store

Increment 9b of phase 16 ships in 0.3.0 (the owner accepted the stored bind password and its exposure, R-P16-1), so **phase 16 builds the store in 0.3.0, for all three phases**; phase 22 (step 4) and phase 24 (step 2) add their secret kinds and use it. The fallbacks of those two designs (phase 22 building the store, phase 24 extracting the code of `ledgeranchor/creds.go`) are not taken; they stay in their texts only for the case that 9b is moved by a later decision.

### 3.7 Packaging order

1. **Phase 19's helper** (exists on its branch; takes a set, ADR 0046).
2. **Phase 16's builds** (scope of 0.3.0 decided on 2026-12-03: the minimal one): GSSAPI, LDAP and PAM on in the main build of every package and image (one package, no split, so it no longer waits for the helper of phase 19 to take a set), the new runtime dependencies and the tests of them. The split into five packages, `kingres-dev`, PL/Python, PL/Perl, JIT, the RPM extension packages and the G1 measurement move to a later release. Increments 4, 6, 9b and 10 (code and unit tests) do not wait.
3. **Phase 20's unit lines** (`ExecStartPre=+` of `systemd-tmpfiles`, `RequiresMountsFor=/var/lib/kingres/wal`, `/usr/lib/tmpfiles.d/kingres-wal.conf`, the root script for huge pages) go into phase 16's main package; they are on every server of 0.3.0 and give the service no new access.
4. **Phase 21's images and charts** (`Dockerfile`, `release.sh`, `build-charts.sh`) after phase 16's two image tags exist (`image.variant`), because the chart selects `plain` or `full`.
5. **Phase 22's helper `kingres-backup`** (0.4.0) is a file of the main package and of both images; it changes no line of the unit.
6. The first upgrade to 0.3.0 from 0.2.x is by hand (the helper of 0.3.0 cannot install itself), and the unit lines restart the service's instances; the release notes say so.

## 4. The one exclusion matrix

### 4.1 How to read it

A row says: a task of the kind in the first column is **refused** while a task of the kind in the second column is in one of the states in the third. Each row is implemented in the function and trigger of the phase named last, under `kingres_cp.lock_operations()`, on the insert of a task that becomes active. "Both ways" means the same pair is a row in the other direction with the same code. A **paused** task counts only where the row says so. The existing rows (`KX001` to `KX009`, migrations 0009 to 0046) are unchanged and are not repeated except where a new row uses their code.

Families: **F** = `server.failover`, `replication.restorePreferredPrimaries`. **SO** = `server.add`, `server.remove`, `server.leave`. **LAY** = `rebalance`, `bucket.split`, `schema.move`, `schema.distribute`, `schema.undistribute`, `table.distribute`, `table.undistribute`, `table.alter`, `table.partition`, `database.import`. **CFG** = `config.restart`, `config.apply`, `preload.update`, `preload.check`. **INST** = `instance.stop`, `instance.restart`, `instance.start`. **BK** = `backup.enable`, `.disable`, `.run`, `.restorepoint`, `.expire`, `.verify`. **RT** = `backup.restore.table`, `backup.restore.database`. **RC** = `backup.restore.cluster`, `backup.restore.instance`. **CLS** = `database.clone`, `database.snapshot.create`, `.revert`, `database.reopen`, `table.snapshot.create`, `table.snapshot.revert`.

### 4.2 The rows

| # | Refused task | While this is | States | Code | Direction | Why | Phase |
|---|---|---|---|---|---|---|---|
| 1 | `wal.move` | F of a group that has an instance on the move's server | pending, running | `KX004` | | as `instance.stop` today | 20 |
| 2 | F of such a group | `wal.move` of that server | pending, running (a paused move refuses none) | `KX005` | | narrowed to the groups of the server: a move lasts minutes and the failover of a dead server must not wait | 20 |
| 3 | INST of an instance on the move's server; `server.remove`, `server.leave` of that server | `wal.move` of that server | pending, running | `KX012` | both ways | the instance is stopped and its WAL copied | 20 |
| 4 | `wal.move`; `rebalance`, `bucket.split`, `schema.move` | each other | pending, running | `KX001`, `KX002` | both ways | a cut-over to a stopped instance holds table locks | 20 |
| 5 | `wal.move`, `memory.apply`; the preload tasks | each other | pending, running | `KX008`, `KX009` | both ways | both stop instances or write the local settings of every instance | 20 |
| 6 | `wal.move`, `memory.apply` (stage), `warmup.install` | `cluster.upgrade` | pending, running, **paused** | `KX012` | both ways for `wal.move` | a mixed cluster runs two versions; a move or a staged change would be taken by the wrong binaries | 20 |
| 7 | every kind that is not allowed in the state `mixed` (the allow-list of phase 19: failover, restore of preferred primaries, `server.remove` and `server.leave` of a server not at the target, `server.add` of a server at the target, read-only ledger tasks, `config.apply` without a restart, the run's own kinds) | the state `mixed` of `cluster_upgrade_state`, whether the run is running, paused, failed or cancelled | the state | `KX010`, `KX011` | | the state, not the task, guards the cluster | 19 |
| 8 | BK and RT | F, SO, CFG, `rebalance`, `bucket.split`, `schema.move`, `wal.move`, `cluster.upgrade` and the state `mixed`, RC | pending, running, paused | `KX013` | one way (a backup never refuses these) | backup gives way | 22 |
| 9 | RC and `backup.restore.cleanup` | any other task of phase 22 except `backup.archive.abandon`, and every kind of row 8's second column **except `cluster.upgrade`** (conflict 1, resolved) | pending, running, paused | `KX015` | one way | a restore is alone | 22 |
| 10 | SO, CFG, `rebalance`, `bucket.split`, `schema.move`, `wal.move` | a **cluster** restore, or an **instance** restore of the **same group**; for `wal.move` also a pending or running `backup.run`, `backup.verify`, `backup.restore.table`, `backup.restore.database` (conflict 2, resolved) | pending, running, paused (backup kinds: pending, running) | `KX014` | | the cluster is fenced; a move stops the instance that a backup reads | 22 |
| 11 | F | a **cluster** restore (every group) or an **instance** restore of the group concerned only | pending, running | `KX016` | | a failover over a restore is what the journal prevents; a failover of another group is never refused by an instance restore | 22 |
| 12 | CLS (a table snapshot of a distributed or reference table included) | a task of the layout and instance set `S`: LAY, SO, `cluster.upgrade`, `wal.move`, `backup.run`, `backup.restore.cluster`, `backup.restore.instance` and the scratch restore of a verification; **SO of a server that is down is not in `S`**, and a **paused** closure task refuses `S` only while its closure row exists (conflict 4, resolved); `wal.move` stays cluster-wide in both directions (conflict 3, resolved: a database is on every group) | pending, running, paused (as said) | `KX017` | both ways (`KX018`) | a closure or a clone while primaries restart or an instance stops loses its sessions | 23 |
| 13 | CLS, and a task of `D(db)` | another task of `D(db)` for the same database: every `database.*`, every `table.*` of the database, `extension.*`, `partition.maintain`, the ledger tasks, `backup.restore.table`, `backup.restore.database`, every `transfer.*` | pending, running, paused | `KX019` | both ways | the closure ends sessions of the database | 23 |
| 14 | `database.snapshot.delete`, `table.snapshot.delete` | a revert, or a clone from that snapshot | pending, running, paused | `KX019` | both ways | the snapshot is in use | 23 |
| 15 | LAY, SO (of a live server), `updateServer` with `shouldHaveShards` false, drain, `leaveCluster` | an **active outgoing transfer record** of a database the operation touches (states `waiting_target`, `streaming`, `cutover`, `paused` with slots; a dead server is skipped) | the record | `KX020` | one way; override `endTransfers` | a move changes the group a bucket's changes come from | 24 |
| 16 | `database.drop`, `database.update`, CLS, `backup.restore.database`, `backup.restore.table` into D | a **transfer record** (in or out) of database D that is not terminal | the record | `KX021` | one way | the closure and the loads end sessions of D | 24 |
| 16a | RC (`backup.restore.cluster`, `backup.restore.instance`) | a **transfer record** (in or out, any database) that is not terminal, unless the request carries `endTransfers: true` | the record | `KX021` | one way | the restore replaces the data under the progress row (conflict 5, resolved) | 24 |
| 16b | `transfer.in.cutover`, `.finish`, `transfer.out.cutover`, `.finish`, `transfer.abandon` | the state `mixed` (phase 19's allow-list) | the state | `KX010`/`KX011` | one way | the transfer keeper goes on and waits (conflict 8, stated by phase 24; the allowance of `transfer.abandon` is asked of phase 19) | 19, 24 |
| 17 | F | any task of 23 or 24 | | none | | a failover is never refused for a clone, a snapshot, a transfer, a backup, a verification or a restore point | 22, 23, 24 |
| 18 | `backup.archive.abandon` | nothing | | none | | the emergency exit works in a failover and a restore | 22 |
| 19 | `database.adopt` of a database, and every task of `D(db)` of the same database | each other | pending, running, paused | `KX022` (`KX-I59-A`) | both ways | adoption installs an extension and writes the registry row that those tasks read | issue 59 |
| 20 | `database.adopt` | F, SO, `rebalance`, `cluster.upgrade` and the state `mixed`, `wal.move` of a server that holds the database, `backup.restore.cluster`, `backup.restore.instance` | pending, running, paused | `KX023` (`KX-I59-B`) | one way; adoption gives way | a failover is **never refused** for an adoption and `database.adopt` is not in the set `databaseOps`; the set of servers and primaries must not change under its steps | issue 59 |

Where a design's text names a refusal that this table does not hold, the table wins and the design is corrected (section 5).

### 4.3 Checks

**Nothing holds up a failover, except two rows the owner accepted.** The rows that refuse a failover are row 2 (`wal.move`, the groups of its server, minutes, M10 and the narrowing) and row 11 (a restore, one group or the cluster, decided by the owner in B-n and the journal design). Every other row either never names F as the refused kind (rows 8, 15, 16, 17) or names it as the task that refuses others (rows 1 and 10). Indirect hold-ups were looked for in three shapes: a failover task whose subject is shared (`server/<id>` is used by no phase of this plan: `wal.move` uses `walmove/<serverId>`, phase 24's failover-slot task `cluster/failover-slots`, phase 22 `cluster/backup-*`); a task that a failover needs next (`server.remove` of the dead server: rows 3, 10, 12, 15 name it, see conflicts 3 and 4); and a lock (the system-database advisory lock `lock_operations()` is taken by every trigger and held for one insert; `lock_barrier` is taken by steps that no failover waits for, 3.3). A planned switchover and a failover wait for a standby to replay a copy (up to `clone.maxStandbyReplaySeconds`, 60 by default): a property of PostgreSQL that the owner accepted with C-a, not a row.

**Pairs that contradict**: the table has no pair in which A refuses B while B's own design says it runs alongside A, except the conflicts below, each of which the fix names.

### 4.4 Conflicts found, and what is left

Status after the corrections of the designs on 2026-11-30: **resolved** means the design named has been changed and says the same as the other side; **open** names who must act. Eight were found: seven are resolved in phases 20, 22, 23 and 24; one needs a verification test and one needs phase 19's line of work (the allowance for two kinds in its stop state, which conflicts 1 and 8 share).

1. **A cluster restore is refused by `cluster.upgrade` that it is meant to answer.** Row 9 as phase 22 words it ("the kinds of the first row") contains `cluster.upgrade`, and a paused run counts as unfinished, while phase 22 sections 6.3 and 24 say `backup.restore.cluster` is allowed in the stop state of a failed upgrade, with a typed confirmation naming the upgrade. Fix: phase 22 removes `cluster.upgrade` from row 9's list and states that the restore ends the upgrade; phase 19 allows this one kind in the state `mixed` and in the stop state (section 5, items 2).
2. **`wal.move` is not refused by a running backup or restore.** Phase 20 relies on phase 22 refusing `wal.move` while a backup or a restore runs; phase 22's list of refused operations (row 10) does not contain `wal.move`, and row 8 refuses a backup only for a `wal.move` that is already there. A move that starts during a backup stops the backup's instance. Fix: phase 22 adds `wal.move` to row 10 and a row "`wal.move` refused while BK, RT or RC is running" in its own function.
3. **A paused clone holds `wal.move`.** Row 12 puts `wal.move` in the set `S` cluster-wide, so a clone, a snapshot or a revert that is running or paused refuses a `wal.move` anywhere and the reverse; phase 20 expects only the clones of a database whose group primary is under a move. The paused state may last as long as a person leaves it. Fix: phase 23 narrows `wal.move` in `S` to the servers whose instances hold the database (a move of an unrelated server is not refused), and phase 20 adds the row to its table.
4. **A paused clone or revert holds `server.remove` and `server.leave` of a dead server.** Row 12 also puts SO in `S`, and a paused closure task counts. The step that follows a failover (remove the dead server), phase 19's allowance of that removal in `mixed`, phase 24's skip of dead servers and phase 21's scale-down all assume it is not held. Fix: phase 23 does not apply row 12 to `server.remove` or `server.leave` of a server that is down (as row 15 does), and a paused closure task refuses SO only while the database is closed.
5. **A restore (cluster, instance) against a live transfer has no row on either side.** Phase 22 states a test that a cluster restore under an active incoming transfer is refused (with `endTransfers` the transfer is `broken` afterwards) and phase 24 says the restore is refused; row 16 names only `backup.restore.database` and `backup.restore.table`, and the restore epoch is the backstop that makes the case safe, not the refusal. Fix: phase 24 adds RC to row 16 (it reads its own record), phase 22 states the `endTransfers` path in its restore request.
6. **Two kinds of test iterate the matrix with opposite expectations.** Phase 22's `TestBackupGivesWay` asserts that for each kind named "the other direction is not refused"; row 12 refuses `backup.run` while a clone and a clone while `backup.run`, both ways. Fix: phase 22's test asserts "not refused" only for the kinds of row 8's column and for F, and takes the other rows from the matrix as they are.
7. **The managed settings of an instance have several writers and only some pairs are excluded.** `transfer.failoverslots.apply` (writes `primary_conninfo`, `hot_standby_feedback`, `sync_replication_slots` into the managed settings of standbys and `synchronized_standby_slots` on primaries), `memory.apply`, `backup.enable` (the managed block), `wal.move`, `config.apply` and `standby.reconcile` all rewrite the managed file of an instance. Rows 3 to 5 and 8 exclude some; the failover-slot task is deliberately in no exclusion (it must not hold a failover) and none of the other tasks refuses it. Each task writes typed fields under the instance's lifecycle lock, which is what keeps two writers from interleaving, but this plan did not verify that the lock covers the whole read-modify-write. **[Needs verification]** by a test that runs `transfer.failoverslots.apply` beside `memory.apply` and `backup.enable` on one instance (phase 24 step 4 and phase 22 step 6).
8. **A transfer cannot finish while the cluster is `mixed`.** Row 7's allow-list refuses the tasks `transfer.in.cutover`, `transfer.in.finish`, `transfer.out.cutover`, `transfer.out.finish` while the upgrade is in the stop state, which may last days; phase 24 says only that "an incoming one only waits". Fix: phase 24 states it (a sentence, and the console says why), and phase 19's allow-list names nothing of it.

**Status of the eight conflicts**

| # | Status | Where it is resolved, or what is open |
|---|---|---|
| 1 | **Resolved** in phase 22; **open** in phase 19 | phase 22 6.3 (the list of `KX-P22-C` excepts `cluster.upgrade`; the restore ends the upgrade). Phase 19 must allow `backup.restore.cluster` in `mixed` and in its stop state (ledger item 2) |
| 2 | **Resolved** | phase 22 6.3 (`wal.move` in `KX-P22-B`, both directions; matrix table) and phase 20, the paragraph "The kinds of release 0.4.0" |
| 3 | **Resolved**, differently from the first proposal | phase 23 5.4 keeps `wal.move` in `S` cluster-wide (a database is on every group, so a narrowing by server would be false) and limits the paused case; phase 20 states the row |
| 4 | **Resolved** | phase 23 5.4: `server.remove` and `server.leave` of a server that is down are in no row; a paused task refuses `S` only while its closure row exists |
| 5 | **Resolved** | phase 24, the matrix rows (`backup.restore.cluster` and `.instance` against a non-terminal transfer record, `transfer_active`, `endTransfers`); phase 22 6.3, the paragraph "Live transfer (phase 24)" |
| 6 | **Resolved** | phase 22, the test column of R7: the "other direction is not refused" assertion is limited to the first row's kinds; other rows are taken from the matrix |
| 7 | **Open, as a verification** | phase 22 step 6 (the writers test) and phase 24 (the row of `transfer.failoverslots.apply`) name the test; nothing is excluded until it fails |
| 8 | **Resolved** in phase 24; **open** in phase 19 | phase 24 states the refusal, the console text and asks phase 19 to allow `transfer.abandon` in the state `mixed` (ledger item 3 extends to this) |

## 5. The "relies on" ledger

Every sentence in which a design says it relies on another phase, paired with what the other design says. **Match** means the other side says the matching thing; a **mismatch** names the design that must change. Items 1 to 3 need the other line of work (phase 19).

| # | Sentence (design) | The other side | Status | Smallest fix, and who |
|---|---|---|---|---|
| 1 | Phase 21 (15.1, A1 to A4, K-q): phase 19 must offer an image variant of the run (`Await image`, `awaitingServer` as a guard, `driver: operator`, `approvedBy`, the manifest fetched and verified, the digest approved by the person), reversing Q5 and P3, and record a dated note | `p19-upgrade` design still says "a cluster with a server that runs from the container image is not upgraded from the console" (section 4, P3, Q5); no `awaitingServer`, `driver` or image step in its steps, contract or increments | **Mismatch** | Phase 19 adds the image variant as an increment, changes Q5 and P3 for the three conditions, and writes the dated note. Phase 19's line of work. This is the critical path of 0.3.0 (section 6) |
| 2 | Phase 22 (6.3, 24): relies on phase 19 saying that "backup and restore points" in its allow-list means the restore point of its own step 3 only, and that `backup.restore.cluster` is the one task allowed in the stop state | the allow-list of phase 19 names "backup and restore points, a restore of a server from its backup" and nothing about a managed restore | **Mismatch** | Phase 19 rewrites that sentence: the allow-list holds the step's restore point; `backup.restore.cluster` is allowed in the stop state with the typed confirmation. Phase 19's line of work |
| 3 | Phase 24 (15): asks phase 19 to name an active transfer in its preflight as a warning; relies on it only for the order (the leader last) | phase 19 names no transfer; order match | Order **match**, warning **mismatch** | Phase 19 adds a preflight warning (not a refusal). Phase 19's line of work; not needed for safety |
| 4 | Phase 20 (6): adds `cluster.upgrade` to `giveWayKinds` and refuses `wal.move`, `memory.apply`, `warmup.install` while it is unfinished, paused included, and refuses it while `wal.move` runs ("phase 19's preflight may refuse it too") | phase 19's preflight P5 says "no unfinished task that the exclusion refuses" and its allow-list refuses everything else | **Match**, with one gap | Phase 19 maps the refusal of `cluster.upgrade` by row 3 or 6 to a preflight message. Phase 19's line of work |
| 5 | Phase 20 (13): relies on phase 21's K21-C2 and on it being merged before step 3 of phase 20 | phase 21 (12, 17, 23): states the same prerequisite and that phase 20 states what it assumes of the page cache and `/dev/shm` | **Match** | none |
| 6 | Phase 21 (12): relies on phase 20 using one function and showing "not available in a container" for the WAL setup and move | phase 20 (console, WAL directory) shows it | **Match** | none |
| 7 | Phase 20 (5): relies on phase 22 refusing `backup.run`, `backup.restore.cluster`, `backup.restore.instance` while `wal.move` runs **and being refused by it** | phase 22 refuses a backup for a `wal.move` that is there (row 8) but has no row refusing `wal.move` for a running backup or restore | **Mismatch** | Phase 22 adds the rows of conflict 2 |
| 8 | Phase 20 (5): relies on phase 23 refusing `database.clone`, `database.snapshot.*`, `database.revert` on a database whose group has a primary under a move | phase 23 refuses them while any `wal.move` exists (row 12) and refuses `wal.move` for a paused clone; phase 20's table has no row for it | **Mismatch** (wider than expected) | Phase 23 narrows (conflict 3); phase 20 adds the row for `wal.move` against CLS |
| 9 | Phase 20 (5): relies on phase 24 needing no exclusion with `wal.move` and counting slots in the WAL allowance | phase 24 (15, R8) says exactly this | **Match** | Phase 24 confirms in its test list that starting a transfer is refused when the allowance does not fit |
| 10 | Phase 20 (17): relies on phases 22 and 24 to bound their own allowance term and to refuse switching on when it does not fit | phase 22 (9.x): `archive.walAllowanceSegments`, `wal_device_too_small`, the choice at switch-on; phase 24 (R8): `maxRetainedWalBytes` counted | Phase 22 **match**; phase 24 **partial** (the refusal at the start of a transfer is not stated) | Phase 24 adds the refusal sentence |
| 11 | Phase 20 (13): relies on phase 22 placing a scratch restore only on a server whose "left" memory holds it, and counts `kingresd`'s spool (phase 24) in the reserve | phase 22 (15.3): picks the server by free disk, load and **available memory, cgroup-aware**, with the same function as phase 20 | **Match** | none |
| 12 | Phase 22 (9.1): relies on phase 20's size formula taking the allowance input and showing it | phase 20 (17): `walAllowanceBytes(instance)`, zero in 0.3.0 | **Match** | none |
| 13 | Phase 22 (13.3): relies on phase 24's keeper refusing to resume when the epoch in a progress row differs from `restoreEpoch` | phase 24 (R9, section 6 column `restore_epoch`, section 15): compares the epoch and the slot at every resume and pass | **Match** | none |
| 14 | Phase 24 (15): relies on phase 22 raising the epoch in its steps and refusing or marking `broken` a transfer before it replaces anything | phase 22 states the test and the epoch; the refusal has no row (conflict 5) | **Partial** | Phase 22 and 24 add the row (conflict 5) |
| 15 | Phase 23 (5.4): relies on phases 22 and 24 naming the same field `database` in the input of `backup.restore.*` and `transfer.*` | phase 24 says it (every task carries `database`); phase 22 says nothing about the input field | **Mismatch** (phase 22) | Phase 22 states that every task of the database restores carries `database` in its input |
| 16 | Phase 23 (24): relies on phase 20's keeper giving way to a closure ("it reads `db_closure` and stops probing a closed database") | phase 20 gives way by `giveWayKinds` and does not read `db_closure`; phase 23's kinds are not in the list | **Mismatch** | Phase 23 adds its kinds to `giveWayKinds` (the exhaustive test requires it) and removes the sentence about `db_closure`; phase 20 adds the sentence "a closed database is skipped by the filter on `datallowconn` and by the give-way of the closing task" |
| 17 | Phase 23 (23.1): relies on phase 21's chart offering a claim allowance for clone and snapshot headroom | phase 21 (12) lists the scratch restore, the spool and the WAL volume as not sized, and says "the later phase states how much it needs"; it does not name clone and snapshot | **Mismatch** | Phase 21 adds clone and snapshot headroom to that row and a chart value |
| 18 | Phase 23 (7.4, C-n): relies on phase 8 gating its mode on the presence of its own objects, not on a version number | the phase 8 designs gate on "every node reports `kingres_shard` 0.11" and fix 0.11 and 0.4 | **Mismatch** | Phase 8's line of work changes the gate to a capability check and its scripts to the next free versions at its merge; the owner decided it gives the numbers up (R-INT-1, 2.3). **Control plane done on `p8-cp-int`:** the mode is gated on the objects (eight functions and four tables, checked on the primary of every group, `internal/atomicvis/capability.go`, seams document 1.1), the settings hash has no version, the refusal is `av_objects_missing`; the extension side is not built |
| 19 | Phase 24 (11, 14): relies on phase 21 for the network facts (no reachable instance port, addresses that change, the setting `orchestrator`) and refuses a transfer under `orchestrator: kubernetes` | phase 21 (10, 12): states the same table of facts and the setting | **Match** | none |
| 20 | Phase 21 (header of 12): relies on each of 22, 23, 24 having a section "In a container" that says the same from its side | phase 22 24a, phase 23 23.1, phase 24 (section 11 "In a container") exist | **Match**; one gap | Phase 22 24a says the image carries `kingres-backup` and the PostgreSQL tools but its packaging step 20 names only Debian and RPM: phase 22 adds the image to step 20 |
| 21 | Phase 24 (15, T-h): the operator of phase 21 "sees the 409 and reports it, and does not pass `endTransfers`" | phase 21 (16.6) has no sentence about refusals of other phases | **Mismatch** | Phase 21 adds one sentence: the operator never passes `endTransfers`, reports any 409 of an exclusion and holds its action |
| 22 | Phase 16 (3.5): relies on phase 21 adding `image.variant` and the operator's update never changing it | phase 21 (7, values) has `image.variant` (`plain`, `full`) and the update keeps it | **Match** | none |
| 23 | Phase 16 (ADR 0046): relies on phase 19's helper taking a set | the branch design and the helper take a set | **Match** | none |
| 24 | Phase 16 (4.3), phase 22 (8.5), phase 24 (4, 5): the credential store is built by phase 16 if 9b ships in 0.3.0, else by phase 22 | each says the same; phase 24 has a fallback that extracts the anchor code | **Match**; 9b ships in 0.3.0 (R-P16-1), so phase 16 builds the store | The fallbacks of phases 22 and 24 are not taken |
| 25 | Phase 17 (9): relies on phase 20 creating `kingres/bench/` first | phase 20 (step 14) creates it | **Match** | none |
| 26 | Phase 20 and phase 22: each adds its kinds to `giveWayKinds` and `ActiveFor`, `preloadHazardKinds` | phase 24 (15, last row) puts every `transfer.*` in "known not to matter"; phase 23 (see item 16) does not state either | **Partial** | Phase 23 states its list |
| 27 | Phase 22 (24): relies on the backup being refused while the state `mixed` stands and on phase 20's WAL root checks being the ones it re-applies (13.6) | phase 19 branch names no backup kind; phase 20 checks exist | Backup refusal: row 8 holds it on phase 22's side (**match** in effect); 13.6 **match** | none |
| 28 | Issue 59 (11): relies on phases 22 (restore of a database and a table), 23 (clone, snapshot, revert) and 24 (transfer) refusing a database that has no row of `database_setting` with a sentence that points to adoption | none of the three says what it answers for a database without a row (each reads the row) | **Open** | one sentence and one test in each design; not needed for safety (the row is read in each, so the operation fails), needed for the message |
| 29 | Issue 59 (6): relies on the ledger rounds and checks picking up a database through its registry row and the extension alone | `ledgerround` and the publication state are made on the first round (to be verified, test V59-3) | **Needs verification** | the test |
| 30 | Issues 57, 58, 59, 61 and the credential store (ADR 0067): none of the four designs stores a credential or a secret; adoption uses the service connections of the leader and the internal API, the endpoint of issue 61 and the setting of issue 57 hold none. They therefore use none of [credential-store-040.md](credential-store-040.md) | the store design names its users (phases 16, 22, 24) and not these | **Match** | none |

**Status of the ledger after the corrections** (items that were a match are not repeated)

| Item | Status | Where, or why open |
|---|---|---|
| 1 | **Open: phase 19's line of work** | the branch design still refuses a container cluster; if it cannot accept in time the operator ships without upgrades (R-P21-4) |
| 2 | **Open: phase 19's line of work** | the wording of its allow-list; phase 22 states what it relies on (6.3) |
| 3 | **Open: phase 19's line of work** | a preflight warning for an active transfer, and the allowance of `transfer.abandon` in `mixed`; neither is needed for safety |
| 4 | **Open: phase 19's line of work** | the preflight message for a refusal by phase 20's rows |
| 7 | **Resolved** | phase 22 6.3 (the rows for `wal.move`) |
| 8 | **Resolved** | phase 23 5.4 and phase 20 (the paragraph "The kinds of release 0.4.0"): `wal.move` against a clone, both ways, cluster-wide |
| 10 | **Resolved** | phase 24 R8 already states the allowance, the refusal at the start and the code `wal_device_too_small` (checked, no change) |
| 14 | **Resolved** | phase 24 (the matrix row) and phase 22 6.3 (the paragraph "Live transfer") |
| 15 | **Resolved** | phase 22 6.3 (the paragraph "The input of the tasks of this phase") |
| 16 | **Resolved** | phase 23 section 24, relation to phase 20 (every kind added to `giveWayKinds`; no `db_closure` read); phase 20, the paragraph "The kinds of release 0.4.0" |
| 17 | **Resolved** | phase 21 section 12, the row "Volumes it writes" now names clone and snapshot |
| 18 | **Open: phase 8's line of work (the control plane is done on `p8-cp-int`; the extension side is not built)** | its gate on a version number, and the claim on 0.11 and 0.4 is given up (R-INT-1) |
| 20 | **Resolved** | phase 22 build step 20 now names the images and the PostgreSQL tools |
| 21 | **Resolved** | phase 21 section 16.6, the paragraph "Refusals of other features" |
| 26 | **Resolved** | phase 23 section 24 states its list |
| 24 | Match; the fallback of phase 24 step 2 stays a fallback and is dropped once phase 22 is in the tree | no change |

## 6. Build order

Notation: **G** is a gate (a trial or a decision that can change a design), **W** a wait of one phase for another, **CP** the critical path.

### 6.1 Release 0.2.1

1. Rebase `p18-anchors` onto `kingres-18`; take migration 0047 (rename `0070_ledger_checks.sql`), contract 0.36.0 and ADR 0040; mark them taken in 2.3. Gate: the tests the rebase touches and the cluster test of the audit and the checks, on both majors.
2. The release steps of `docs/dev/releases.md` for 0.2.1; the changelog and the documents correct the sentence that says the server's own check of the anchors is missing, and keep saying it is not the independent check.
3. After the tag: edit 2.2 (migration 0047, contract 0.36.0 taken). Phase 19, 20, 21, 16 designs then drop the stale numbers in their own next commit.

### 6.2 Release 0.3.0

The four phases run in parallel; the points where one waits are marked.

0. **Before any code (the integrator, one session).** The class rule of 3.2; the tables of section 2 in force; the contract and migration of each phase are taken at merge from them. **G0:** phase 19's line of work accepts the container requirements (section 5, item 1) and answers whether `backup`/restore wording of item 2 is acceptable. **If phase 19 has not accepted them in time for 0.3.0, the operator of phase 21 ships without upgrades and 0.3.0 is not held** (the owner's decision R-P21-4; phase 21 15.3): formation, scale and the staged changes that need no run work, the operator says plainly that it does not upgrade a cluster, and the manual procedure of its guide is the one path. R-INT-2: the console upgrade of phase 19 ships in 0.3.0 with the backup **confirmed by the administrator** in its start request (the product cannot check it until phase 22 in 0.4.0).
1. **Gating trials, all in parallel at the start.**
   - Phase 16 increment 1: the measurement (M1 to M7) and the verdict on "unusual" (6.2 of its design); no other increment of 16 that builds a package starts before it. **G1.**
   - Phase 19: the measurement of the pause of writes and of the stall of the neighbour group (its sections 10 and 11), and the helper container tests on Ubuntu 24.04 (Debian 12 and 13 are not targets of the Debian package, revised 2026-12-05) and `el9`, `el10`, `fc44`, `fc45` on both majors; the helper exists. **G2.**
   - Phase 20: W-M1 (the WAL root writable inside the unit's mount namespace under `ProtectSystem=strict`, mounted before and after the start of the service, on Debian and RPM), T-W9 (SELinux rules read), T-P3, T-P4, T-P7 (warm-up facts), and for M25 the trial T-A7; the measurements E1 to E11 come after the keeper (step 14 of its design). **G3.**
   - Phase 21: spikes S1, S2, S5, S8 and test T8 on kind with hand-written manifests (its step 2). **G4.**
2. **Small changes that everyone needs, first.** Phase 21's C1 (setup commands in `kingres-cli`, and `coverage.go`'s reason) before any phase adds commands; **K21-C2** (`serverinfo.Resources` with the cgroup) and C5 and C8; the contract revisions 0.38.0 (`ext-descriptions`) and 0.39.0 (phase 19). **W:** phase 20's step 3 (calculator) waits for K21-C2.
3. **Phase 19 control plane** (increments after the 0.2.0 merges): the state and its trigger (`KX010`, `KX011`), the run's task, the image variant (items 1 to 3 of section 5), the console page. **CP** (see below).
4. **Phase 16** increments 2 (recipe and split), 4 (authentication in the rules), 6 (registry, languages, package state), 10 (JIT notes) in parallel; **W:** increment 3 (packages) and 5, 7, 8, 9 wait for G1 and for phase 19's helper taking a set (it does on its branch; the integration is the proof). Increment 9b (the stored LDAP password and the **shared credential store**) is in 0.3.0 (R-P16-1) and starts after increment 4; its three design points are confirmed by the security review before merge; the store is for phases 22 and 24 as well, so its format and its secret kinds are reviewed with their needs in view.
5. **Phase 20** steps 1 to 12 and 14 to 15 as its own order (the contract, the system database and its own trigger `KX012`, memory, registry, host report, `warmup/local`, policies, `memory.run`, the keeper, advice, automatic prewarm, console, measurements, documents); step 13 (the WAL root at setup and join, the `tmpfiles.d` rule and the two unit lines) **W:** after G3 and after phase 16's packages exist for the lines to be put in them; step 16 (`wal.move`) last (M8). A failing fault test of `wal.move` holds 0.3.0 (M10).
6. **Phase 21** steps 3 to 12, 14, 15 in parallel with 3 to 5: C3 (peer refresh), the operator's first part, the chart, publication machinery, the operator's second part, scale. Chart images **W:** wait for phase 16's two image tags. **Step 13 (update)** and test T7 **W:** wait for phase 19's image variant on its branch.
7. **Packaging order of 3.7** is the order of merge of the packaging changes. The first upgrade to 0.3.0 is by hand.
8. **Release gate of 0.3.0:** the exhaustive test of `giveWayKinds`; one cluster test with `cluster.upgrade` while `wal.move`, a warm-up pass and `config.restart` are pending (rows 3, 6, 7); the packaging tests of the unit lines; an upgrade from 0.2.x by hand; test T7 of phase 21 on both majors; the matrix tests of phases 19 and 20 (section 4).

**Critical path of 0.3.0:** phase 19's control-plane increments (3) and the helper taking a set, because phase 16's packages (increment 3) wait for the set and the console upgrade is the release's centre; the container variant (G0) is **not** on the path any more: if it is late, the operator ships without upgrades (R-P21-4) and only phase 21's step 13 and test T7 move to the next release. Next on the path: phase 16 increment 9b (the store, with its review), then phase 20's step 16 (a failing fault test of `wal.move` still holds the release, M10).

**If a gate fails.** G0 fails: the operator ships without upgrades and 0.3.0 is not held (R-P21-4, decided); phase 21's chart and operator formation, scale and staged changes are unchanged, and the upgrade of a container cluster is the manual procedure until phase 19 builds the variant. G1 shows a package to be "unusual": the owner is asked (phase 16 6.2). G2: the pause of writes is not what the design assumes: the design of phase 19 changes before the run is built, and the console says what is measured. G3 (W-M1) fails: phase 20 asks the owner again about the WAL (ADR 0051 is a decision that no new access is added; an alternative would be a new privilege and needs the owner). G4: phase 21's K3 or R1 changes. The review of increment 9b finds a design point unsafe: the stored bind password is held back and only the other LDAP forms ship (the owner accepted the exposure, R-P16-1, not an unsafe store).

### 6.3 Release 0.4.0

1. **Documents first** (no code): the tables of section 2 in force; rows 8 to 18 of the matrix and the fixes of conflicts 1 to 8 are written into the designs of phases 22, 23 and 24 (and the two fixes of phase 21 and phase 20 from section 5).
2. **Gating trials, in parallel at the start.**
   - Phase 22 step 1: the read of the 19 variant of the incremental backup tools (P13), T3 (archive across a failover with `always`), T4, T14, T15, T21 (NFS), **T23 on three machines** (the setup given an existing authority; if it fails the design does not narrow B-b on its own). **G5.**
   - Phase 23 step 2: spikes T1 (probe and file systems), T3 (the closure ladder), T12 (two renames in one transaction), T16 (the barrier cut), T17 (statements). **G6.**
   - Phase 24 step 0: V1, V2, V3, **V4** (`SET ROLE` through the router), V6, V7, V8, V9, V10, V12, V13, V14 and **S1** (the throughput of the applier). **G7.**
   - Phase 17 step 3: the trial of the 4 GiB budget on WSL2. **G8.**
3. **Phase 22**, as its own order: contract and migrations (`KX013` to `KX016`), the helper and the credential store (if phase 16 did not build it), repositories, `backup.enable` and the managed block, the archive and its monitor, `backup.run` full and incremental, **`backup.restorepoint` with the barrier gate (3.3) and `TestTwoBarrierCallers`**, retention, the scratch restore, restore of a table and database, of an instance, of a cluster (with `restoreEpoch`), the ledger flow, the empty-cluster destination, console, CLI, packaging (the helper, and the image), measurements. Its WAL allowance and its size check **W:** need phase 20's formula in the tree (0.3.0).
4. **The shared refactor (phase 23 step 4)**, after phase 22's steps for the restore of a table and a database exist: `task_databases`, the four prefixes, `adoptCopy`, the rename and roll-forward. **W:** phase 23's closure and clone, and phase 24's step 2 (the registration), wait for it; phase 22's import path is rebased onto it.
5. **Phase 23** steps 3 to 16 (the exclusion function `KX017` to `KX019`, the closure engine, clone with data, snapshots, going back, structure-only clone, table snapshots, documents); the one extension function (`kingres.lock_table_everywhere`) **W:** waits for the extension to be free (phase 22's change if any, then 23) and takes **0.11** (R-INT-1); the ledger function is **not built** in 0.4.0 (R-P23-2), so `kingres_ledger` gets no new version.
6. **Phase 24** steps 1 to 11, after step 3 of phase 22 and step 4 above: the access rules, **push first** (step 5), the decoder, the incoming side (steps 6 to 8), pull last (step 9, not offered until push exists), `transfer.failoverslots.apply` (`KX` none, it gives way), documents.
6a. **The four issue designs** (57, 58, 59, 61; written 2026-12-06) are independent of phases 22 to 24 and of each other and may be built in parallel by other hands at any time after 0.3.1 is merged; none is on the critical path. Their order of merge is free: each takes the next free entry of section 2.3 at its merge. Two rules: issue 61 is merged after the revisions taken on its branch (its regeneration writes the embedded copy of the contract), and issue 58 takes the next `kingres_timepart` version (expected 0.5) with the release the owner sets (0.4.0, decided 2026-12-06). They are finished before phase 17 starts its release-candidate campaign, so that its settings-gate diff lists the new settings (`analytics.trustedOwners` empty and `kingres_timepart.default_scan_max_mb` 0 are "off"). The release gate of 0.4.0 adds: the matrix tests with rows 19 and 20 (including **a failover started during every step of an adoption**), `TestEmbeddedDocumentIsCurrent`, the install-script test and the upgrade test of `kingres_timepart` on both majors, and the audit details of the trusted owners.
7. **Phase 17** last, after phases 22, 23 and 24 are finished, on the release candidate of 0.4.0: its settings-gate diff lists every switch of 20, 22, 23 and 24 as off, plus one labelled variant "backup on, repository reachable"; the campaign and the soak; the owner decides each regression (R1). **0.4.0 is tagged after it** (R-P17-2), **within a time limit the owner sets when the campaign is planned**; when the limit passes, or the owner says so, 0.4.0 is tagged with what is finished, the release notes say which parts of phase 17 are not done, and the rest goes to 0.4.1 (ADR 0058, second note).
8. **Release gate of 0.4.0:** the matrix tests of 22, 23 and 24 iterating section 4 (including the failover rows 11 and 17), `TestRestoreBreaksTransfer`, `TestWalDeviceAllowance`, `TestTwoBarrierCallers`, `TestInstanceRestoreHoldsOnlyItsGroup`, the upgrade test from 0.3.0 with the three features on, off.

**Critical path of 0.4.0:** phase 22 (the largest, first in the order, with the barrier gate and its cap), then phase 24's **outgoing** direction, and phase 17 after all of them within the owner's limit. The incoming direction of phase 24 (gates **V4** and **S1**) is no longer on the path of the release: if either fails, the outgoing direction ships alone in 0.4.0 (R-P24-3) and the incoming one follows when the gate passes.

**If a gate fails.** V4 fails: the incoming direction waits (T-j) with no date and **the outgoing direction ships alone in 0.4.0** (R-P24-3, decided); 0.4.0 is not held and needs no new ADR for it (ADR 0058, second note). S1 fails: the same shipping rule applies, and the owner decides again with the numbers for the incoming direction (several applier processes, or landing method M1 for small databases). T23 fails: phase 22 does not narrow its decision B-b on its own; the empty-cluster destination waits for the owner. G6 fails (T1 or T3): phase 23's design changes (the closure ladder, the probe) before the closure engine is built. G8: phase 17's correctness chaos on the laptop is reduced to what the contract of 5.3 allows; published figures only from rented machines.

### 6.4 Landing checklist of phase 8 (the placeholders that must be renamed before any release)

**Done on 2026-12-08 on `040-p8merge`** (the merge commit and the renumbering commit that follows it): contract 0.80.0 and 0.81.0 became one revision **0.51.0**; the migrations 0980, 0981 and 0982 became **0056**, **0057** and **0058**; the extension 0.90 became **0.12** (the update script `kingres_shard--0.11--0.12.sql`; `kingres_shard--0.10--0.90.sql` and `kingres_shard--0.90.sql` are gone, the install script `kingres_shard--0.12.sql` is generated by `mk-install-script.sh`); `KS023` to `KS025` stay; the operator-guide chapter is 20. **What phase 24 takes after this: contract 0.52.0, migration 0059** (it held the placeholders 0.49.0 and 0053; the plan above said 0057, but phase 8 has three migrations, not one). The list below is the original checklist, kept as the record of what had to be renamed.

Every item is a placeholder number that exists only on the branches of phase 8 (`p8-int` holds them all) and must not reach a release as it is:

- the contract revisions **0.80.0** (ledger) and **0.81.0** (atomic visibility, which includes 0.80.0) and `ContractRevision` in `ops/dbexport_build.go`;
- the migrations **0980**, **0981** and **0982** of the system database;
- the extension version **0.90** of `kingres_shard`: the files `kingres_shard--0.10--0.90.sql` and `kingres_shard--0.90.sql`, `default_version` of the control file, `KINGRES_SHARD_EXT_VERSION`, the version handshake in the update script, the `Makefile` and `meson.build` lists, the generator `mk-install-script.sh` and the tests that name it. The version is the next free one at the merge (R-INT-1); a release with `0.90` in it is a mistake;
- the version rules of `kingres/api/scripts/check-contract.mjs` (the entries `0.80.0` and `0.81.0`), the counts of `internal/httpapi/contract_test.go` (273 operations after the merge of kingres-18 on 2026-12-04), `web/tests/contract-0-4.test.ts`, `web/tests/ledger-0-11.test.ts` and `web/tests/kind-labels.test.ts`, and the changelog sections 0.80.0 and 0.81.0 of `kingres/api/README.md`;
- the default version of `kingres_shard` in `kingres/packaging/release/upgrade-manifest.in.json` (it names the version of the control file; `TestTheInputOfTheManifestMatchesTheTree` of `kingres-release-tool` fails on `p8-int` while the control file says the placeholder 0.90, and that is the intended guard: the manifest takes the real version in the landing commit, never the placeholder);
- the chapter number of the operator guide ("18. Atomic visibility" after the merge of 2026-12-04; phases 16 and 20 hold 16 and 17);
- the generated files (`operations_gen.go`, `operations.generated.ts`, `schema.d.ts`), regenerated and never merged by hand.

## 7. Open points for the owner not yet in a design's questions

Decided by the owner on 2026-11-30 (second round) and removed from this list: phase 8 gives the extension numbers up (R-INT-1); 0.3.0 ships the console upgrade with the backup confirmed by the administrator (R-INT-2); a total cap per minute on the barrier (R-INT-3); the stored LDAP password ships in 0.3.0 (R-P16-1); the operator ships without upgrades if phase 19 has not accepted the container requirements, and 0.3.0 is not held (R-P21-4); the outgoing live transfer ships alone if V4 or S1 fail (R-P24-3); 0.4.0 waits for phase 17 within a limit the owner sets (R-P17-2); the choice at switch-on on a shared WAL device (R-P22-3); phase 23's ledger function with the release that calls it (R-P23-2).

What is still open:

1. **The time limit of the wait for phase 17** (R-P17-2): a date or a number of rig-days from the start of the campaign. The owner sets it when the campaign is planned; until then 0.4.0's date is not fixed.
2. **The order of merges inside 0.3.0 and 0.4.0** as the tables of section 2 expect it (19, 21, 20, 16; 22, 23, 24). The owner may prefer another; the tables follow the merge order whatever it is.
3. **Optional:** a rule that a closure task of phase 23 cannot be paused at all. The design already limits what a paused closure holds (phase 23 5.4), so nothing in the plan needs the rule.
4. **When the ledger function of phase 23 ships.** It ships with the release that calls it, together with the decision L-1 (clone of a database with an empty ledger); that release and decision are not set, and the next `kingres_ledger` version is taken then.

Requirements on other lines of work that are not owner points (section 5): phase 19 (container variant, `backup.restore.cluster` and `transfer.abandon` in `mixed` and in its stop state, the wording of its allow-list, two preflight messages; none of it holds 0.3.0, because with R-P21-4 the operator ships without upgrades if it is late) and phase 8 (gate on its own objects, next free versions at its merge, its migration numbers).

## Decision of 2026-12-03: Kubernetes upgrades in 0.3.0

Phase 19's image variant (G0: `Await image`, `awaitingServer`, `driver: operator`, `approvedBy`, requirements A1 to A4 of the phase 21 design) is not part of 0.3.0, and with it phase 21's update controller. The fallback R-P21-4 applies: 0.3.0 ships the chart and the operator without upgrades; the operator reports `UpgradeUnsupported`; a cluster of pods is upgraded by the manual image-change procedure of [guide/kubernetes.md](../guide/kubernetes.md), which `deploy/test/upgrade/test-upgrade.sh` tests on kind (older and newer image, pods one at a time, the manager leader last, extensions updated in every database). G0 and the operator's update controller are built together for 0.3.1 or 0.4.0. Consequences for the plan: phase 21's tests T7 and T35 leave the 0.3.0 gate; phase 19's console upgrade offers no cluster of pods in 0.3.0.

## Decision of 2026-12-05: the credential store is 0.4.0 work

Section 3.6 and the row "Shared credential store" of section 3 assumed that phase 16 builds the store in 0.3.0. That did not happen: the stored LDAP bind password was held out of 0.3.0 (ADR 0062) and 0.3.0 shipped the v1 secret store only. The store is now designed in [credential-store-040.md](credential-store-040.md) and decided in [ADR 0067](../adr/0067-one-credential-store-sealed-per-server-and-bound-to-where-a-secret-may-be-sent.md) (accepted 2026-12-05; owner answers Q1 B, Q2 A, Q3 A, Q4 A, Q5 A). It is **0.4.0 work and the first item of the release**: store v2 with kinds (design 13, step 1) is built first because phases 22 and 24 wait for it, and the 0.3.1 hook of phase 16 reads it. Allocation: one `kingres_cp` migration (`NNNN_credstore`, number and the REST contract revision taken at merge from the 0.4.0 block) and the new setting `secrets.keyFile`. Phase 22 deletes its credstore and phase 24 gets the binding and the closed statement connection (notes of the same date in their designs). The anchor credentials of the ledger stay as they are.

## Landing note of branch p23-impl (2026-12-03)

Branch `p23-impl` was merged with `kingres-18` on 2026-12-03. It keeps its placeholders: REST contract **0.43.0** (kingres-18 stands at 0.38.0; 0.39.0 to 0.41.0 are held for release 0.3.0, 0.42.0 for phase 22) and `kingres_shard` **0.11** (`kingres_shard--0.10--0.11.sql`; the ADR number **0054** of this phase is taken on the main branch (it stands at 0060), so at landing the ADR takes the next free number, 0061 at the time of writing, and its links and the ADR index are edited; phase 22 or phase 8 may take 0.11 first, then phase 23 renumbers its script and its tests in merge order, rule 2.1.2). The changelog of the contract keeps 0.43.0 above 0.38.0. At landing the numbers are taken in merge order and this table is edited.

**Second merge (2026-12-04).** `kingres-18` was merged again (phases 19, 16 in its minimal form, 21 and 20; contract 0.41.0 with 257 operations, migrations to 0049, ADR 0061 and 0062). The branch still takes no final number. The numbers the branch uses, for the coordinator to renumber at landing: REST contract **0.43.0** (279 operations and 220 paths after the merge: 257 of `kingres-18` and the 22 of this phase; the changelog sits above 0.41.0, and 0.42.0 stays free for phase 22); migration **0095_p23_clone_snapshot.sql** (one trigger `task_exclusion_p23` of its own, beside `task_exclusion_upgrade` of 0048 and `task_exclusion_warmup` of 0049, so none of the three replaces a function of another); exclusion codes **KX017 to KX019** (`KX012` to `KX016` are taken by phases 20 and 22; `IsExclusionCode` is the class rule and rejects only `KX000`); `kingres_shard` **0.11**; ADR **0054**, which at landing takes the next free number (0063 after 0061 and 0062); the problem codes, the alert kinds (six), the task kinds (eight) and the audit actions of the phase in the enums of the contract; chapter **18** of the operator guide (`kingres-18` has chapters 16 for phase 16 and 17 for phase 20). The task kinds of the other phases were each placed for the rules of this phase (`internal/task/exclusion_p23_test.go`): `cluster.upgrade` and `wal.move` are in the layout set; `ldapSecret.*`, `upgrade.fetch`, `memory.run`, `memory.apply` (it stages and restarts nothing) and `warmup.install` act in no database and are refused by none of the rules. The eight kinds of this phase are now in the `giveWayKinds` of phase 20 (design section 24).

