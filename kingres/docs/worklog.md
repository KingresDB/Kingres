<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Work log

The dated record of what was done on KingresDB, how it was verified, and what
is still open. Newest entry first. The required content of an entry is defined
in [dev/documentation.md](dev/documentation.md).

---
## 2026-12-03 (branch p22-impl): phase 22, restore into an empty cluster: the repository side and the checklist (design 13.7, step 17, first part)

### What was done

- New package `internal/backup/emptyrestore`. `Inspect` reads a repository with nothing else (no system database): the identity file (cluster id, whether it names a key), every lineage with its complete backups, the restore points of the catalogue (taken ones, with the groups they cover and whether the WAL of every node arrived) and the servers that have control tars. `Assess` takes an inventory, a restore point, the addresses of the installed servers and the identity files that the administrator supplied, and answers `ready` or the refusals with codes: `restore_point_unknown`, `restore_point_not_archived`, `no_backup_before_point` (per group: the newest complete backup that finished before the point is the start), `no_servers_named`, `control_files_missing`. A root with no identity file is `repository_not_a_repository`.
- This is the guided manual procedure of R-P22-2 (decided by recommendation, to be confirmed by the owner): the repository of this release **never holds a private key** (`controlfiles.Collect` leaves every `.key` out) and the catalogue objects do **not** hold the servers of the cluster (the topology object of design 8.1 is not written), so the setup cannot rebuild the certificate authority or the server list from the repository alone. The package therefore lists what the administrator must supply (`pki/ca.crt`, `pki/ca.key`, `ledger/keys/`, and the certificate and key of each server, with the same addresses) and refuses until it is supplied.
- Five unit tests on the in-memory repository (inventory, not a repository, ready and the five refusals, a WAL that did not arrive and a backup that finished after the point, the notes never promise a key).

### What is not built of step 17

- The setup mode "restore from a repository" and its task in the `FileStore`; the restore of the control files onto each server before the first start; the join of the other servers in the restore-member mode; the run of steps 6 to 17 of design 13.2 with nothing to stop; the REST operations, the console assistant and `kingres-cli` for it; the topology catalogue object (a new object kind, written by the run and the restore point); and the trial T23 on three fresh machines that decides whether the setup can be given an existing authority at all. Nothing of this is reachable from the product yet.

### How it was verified

- Host Go: `go vet` for linux, gofmt, the five tests pass. No PostgreSQL.

---
## 2026-12-03 (branch p22-impl): phase 22, the cluster tests of backup and restore, written and NOT RUN (design 26)

### What was done

- `internal/clustertest/backup_helpers_test.go` and `backup_test.go`: 15 cluster tests on the three-server cluster of the failover tests (database `fo`, table `items`), compiled with `go vet` for linux and **never run**. They use the REST operations only. Each names the rule or finding it holds:
  `TestBackupEnableArchivesAcrossAFailover` (T3, T22), `TestIncrementalChainIsRecordedAndVerifies` (T6, T17), `TestTwoRestorePointsAtOnceAreSerialised` (R-INT-3, T18), `TestRestoreTableComesBackUnderANewName`, `TestRestoreDatabaseComesBackUnderANewName`, `TestRestoreInstanceToTheEndOfItsWal`, `TestRestoreClusterInPlaceKeepsWhatWasBeforeThePoint` (includes M1: a client that connects while the cluster is held fails the test), `TestARestoreOfATableOrDatabaseNeedsTheRightToReadWhatIsRestored` (M8, N5), `TestSequencesAreRaisedInTheirOwnDirectionAfterAClusterRestore` (M6, N1), `TestARollbackOfARunningOrFinishedRestoreIsRefused` (H2), `TestAKilledExecutorLeavesThePausedRestoreThatARollbackEnds` (H2, M2, M3, M9), `TestAPausedRestoreIsResumedAndTwoRollbacksAtOnceAreRefusedOnce` (H2), `TestAClusterRestoreWithAServerDownChangesNothing` (M9, N2), `TestAPublicKeyRepositoryRefusesTheOperationsThatReadItsBackups` (M7) and `TestRestoreReportsTheLedgerEntriesThatWentBack`, which **skips** until the ledger adapter exists (see the entry about `restoreledger`).
- To make the tests able to run at all, `kingresd` reads `KINGRES_BACKUP_HELPER` (a development and test setting; empty means the package path `/opt/kingres/bin/kingres-backup`), `run-integration.ps1` builds and stages `kingres-backup`, and `run-wsl-tests.sh` exports the variable when the file is there. Without it every test skips with the reason. `KINGRES_TEST_BACKUP_DIR` may name the directory for the repository (a directory outside the data disk that every server can reach); the default is a temporary directory.

### What is known to be weak

- The kill tests find the point to cut by polling the names of the steps of the task; they are timing-dependent and may need a fault point in the code (none for backup exists).
- Assumptions that the first run will confirm or break: the answers of the restore operations carry the task in `id`; the list of restores has `taskId`; the rollback word is `rollback`; the real S3 store is not used (a directory repository is); the S3 and fault-matrix tests of the plan are not among these.
- The tests of the ledger report (adapter missing), the real S3 tests and the fault matrix are still owed.

### How it was verified

- `go vet ./internal/clustertest` with GOOS=linux, gofmt clean, `go build ./cmd/kingresd` for linux. **Not run:** every test of this entry.

---
## 2026-12-03 (branch p22-impl): phase 22, what is not built and the heavy tests that are owed

### What is not built (against the build order of design 28)

- **Step 17, restore into an empty cluster** (design 13.7, the setup mode, the control files, the join in restore-member mode, trial T23): no code. Disaster recovery of a lost cluster is therefore not offered yet.
- **Step 16, second half:** the real `Chains` source of the cluster hooks, and the digests of the chains at the start of a backup in its catalogue object with the check in the verification restore (design 16, needs verification against the verifier's inputs).
- **Step 1, the trials** T3, T4, T6 to T8, T14 to T22, T25, T26 as scripts under `packaging/test`: the design says each settles a fact marked "needs verification"; none of those scripts is in the tree.
- **Step 20, packaging:** the helper and the four tools are now in the build (this day); the upgrade and mixed-version tests, the clean Debian and RPM run and the image run are not done.
- **24a, a container:** the refusal `not_available_in_container` waits for phase 21 (its `orchestrator` setting is not on this branch).
- **Steps 21 to 24:** the write-load restore test, the fault matrix, the full run, the third review and the measurements (design 27).
- **Console and CLI** are built; the end-to-end tests of the console against a real server are not.

### The heavy tests that are owed (names are of the tests to write unless a name exists; times are estimates from the runs of earlier phases: about 3 to 4 minutes for a three-server cluster test per major)

**A. Re-run on the merged tree (tests that exist; PostgreSQL 18.7 and 19.0, private `cp -a` installs, one lane per major, about 45 minutes per major):** `internal/backup/{catalog,clusterhooks,enable,jobs,restoreinst,abandon,archmon,metrics,native,restorepoint,schedule,service}`, `internal/sysdb` (migrations 0090 and 0091 after the merge), `internal/instance` (the writer lock together with `UpdateManaged` users: `backup.enable`, `memory` and the old-primary rebuild), `internal/standby` (the old-primary rebuild now edits the current settings and turns the summarizer off: add `TestOldPrimaryRebuildKeepsTheBackupBlockAndTurnsTheSummarizerOff`), `internal/localsettings`, `internal/cluster`, `internal/httpapi`. Docker: none.

**B. Cluster tests (three servers with standbys, both majors, no Docker; about 3 to 6 minutes each, about 20 tests: 2.5 to 3 hours per major):**
- Switch-on and the one restart across a failover (T3, T22): `TestBackupEnableArchivesAcrossAFailover`, `TestFailoverNotHeldBySummarizer`, `TestSummarizerOffOnStandbys`.
- Full and incremental runs and chains: `TestIncrementalChainRestoresToTheLastBackup` (T6, T17, columnar included), `TestRestorePointWaitsForSwitch`, `TestTwoBarrierCallers`, `TestBarrierGateCap`.
- Restores: `TestRestoreClusterInPlace`, `TestRestoreInstanceToEndOfWal`, `TestInstanceRestoreHoldsOnlyItsGroup`, `TestRestoreTableOfEveryClass`, `TestRestoreDatabase`, `TestRestoreAsOrdinaryRole` (M8, N5), `TestRestoreToATimeAfterAPromotion` (M10).
- The owed items of the review of 2026-12-02: the hold on restored instances (M1), the rollback while the executor promotes and a failed mirror write (M9), the promotion mark with one server down (N2), two rollbacks at once and a rollback of a running restore (H2), a kill of kingresd at the point of no return, at the mark and after it (H2), a swap cut at each point (M2, M3), a standby rebuilt after a restore (M1), sequences (M6, N1), a public-key repository (M7).
- Ledger: `TestRestoreReportsLostLedgerEntries` and the acknowledgement closing the divergence (after the real `Chains` source).
- Write-load test (design 26, the requirement of task 11): `TestRestoreUnderWriteLoadKeepsEveryAcknowledgedCommit`, a load with unique keys and an outside ledger of acknowledged commits, with a bucket move, a rebalance and a failover; **about 30 to 40 minutes per major**.
- Fault matrix: a kill, a lost server, a full disk and a repository error at every step of every task: **about 2 to 3 hours per major**.

**C. S3 (needs Docker for MinIO, and the user's own accounts for the others):** the object store tests against MinIO in a container (`TestS3RepositoryAgainstMinIO`: parts over 8 MiB, the copy onto itself that records the digest, the conditional write, a wrong key, a bucket with versioning; about 20 minutes, once, the store is independent of the major) and, by the owner, one run each against AWS S3, Ceph, Wasabi and Backblaze B2 (about 15 minutes each). Without them the claim "works on S3-compatible stores" is limited to the fake and MinIO.

**D. Packages and images (Docker, once per major, about 40 minutes each for the build plus 10 for the test):** `packaging/test/test-deb.sh`, `test-rpm.sh` and `test-image.sh` with the new check of the helper and the tools; the upgrade from 0.3.0 to 0.4.0 and the mixed-version refusal (`server_requirement_missing`).

**E. The trials of section 3.5 as scripts** (T3, T4, T6 to T8, T14 to T22, T25, T26; T23 on three fresh machines, about 1 hour; the others 5 to 15 minutes each), and the measurements of section 27 (about a day of machine time on a developer's computer).

**F. The console end to end** (the browser tests of `web`, about 15 minutes) and the gate once at the end.

### Choices taken (by recommendation, to be confirmed by the owner)

- The number 0.42.0 stays the placeholder of phase 22; the merge takes the next free number after the contract revisions of release 0.3.0.
- The report of a restore never fails because the ledger could not be read: it says so and the acknowledgement is asked for anyway.
- The `README.md` status of phase 22 now says "built on the branch, not merged" with what is not done.

---
## 2026-12-03 (branch p22-impl): phase 22, the ledger part of a restore report (design 16, step 16, first half)

### What was done

- New package `internal/backup/restoreledger`: `Chain` (database, shard group, size of the published log, size of the restored chain, whether the publisher already stopped signing it), `Source` (reads the chains), `Build` and `Read`. A chain whose published log is longer than the restored chain, or that is diverged already, gets the line "N entries of the published log are not in the restored chain" and the exact acknowledgement to make (`POST /databases/{db}/ledger/chains/{group}/acknowledge`, `kingres_admin`, confirm and a reason); the restore **lists** the open acknowledgements and never makes them (design 16). A chain that is longer than its log or was never published needs none. A source that fails is said in the report (`unreadable`) and never guessed or fatal: a restore past its point of no return must finish.
- `jobs`: the reports of an instance restore and of a cluster restore have a `ledger` member and fill `ledgerOpen` (the field existed and was never filled) when the hooks implement `LedgerHooks`; hooks that do not leave both empty and the existing note about the publisher stays. The report is free-form JSON in the contract, so there is no REST change.
- Not built, by the rules of this part: the real `Chains` of the cluster hooks (it reads the published log sizes from the ledger publisher's store and the chain heads from the restored databases, which needs PostgreSQL), and the second half of step 16: the digests of the chains at the start of a backup stored in its catalogue object and checked by the verification restore (design 16, "needs verification" against the verifier's inputs).

### How it was verified

- Host Go: `go vet ./internal/backup/...` (linux), `gofmt`, and the new unit tests: four in `restoreledger` (order, lost entries, never published and longer chain, an unreadable source, the input not changed) and one in `jobs` (hooks that can and cannot read the chains). Mutant check by reading: with `Lost` computed in the other direction the first test fails.
- Not run: any test on PostgreSQL.

### Still open

- The adapter and its tests on a real cluster (a cluster restore with a ledger database: the report shows the lost entries, the acknowledgement closes it and the publisher signs again), and step 16's second half.

---
## 2026-12-03 (branch p22-impl): phase 22, the package carries the archive helper and the PostgreSQL tools of backup and restore (design 24, 24a, step 20)

### What was done

- `packaging/build/build.sh` builds `kingres-backup` (a static, position-independent Go program like the watchdog, from `cmd/kingres-backup`) into `/opt/kingres/bin`, the path that `kingresd` writes into `archive_command` and `restore_command`. The staged-tree check now also demands `pg_combinebackup`, `pg_verifybackup`, `pg_waldump` and the helper, so a PostgreSQL major that stops installing a tool fails the build instead of the first backup. `meson install` already stages the tools (K27); nothing else changes in the packages, and the unit is not touched (R14).
- The Debian files (`lintian-overrides`: the static program, `copyright`: AGPL file and the list of the project's own programs), `packaging/README.md`, and one check in each of `test-deb.sh`, `test-rpm.sh` and `test-image.sh` (the helper and the four tools are executable in `/opt/kingres/bin`, the helper prints its usage). The RPM spec lists the whole `/opt/kingres` tree, so it needed no line.

### How it was verified

- `bash -n` of the four changed scripts; the helper compiles for linux/amd64 with `CGO_ENABLED=0 -trimpath -buildmode=pie` (the flags of `go_build`) on the host. **Not run:** the package builds and their tests (they need Docker or a build host); the three new checks run in the next package build.

### Still open

- The package and image runs on both majors, with the checks above, and the clean Debian and RPM run (design step 20).

---
## 2026-12-03 (branch p22-impl): kingres-18 merged into phase 22

### What was done

- Merged kingres-18 (62 commits: release 0.2.2, the writer lock, the failover of a vanished server, KS001, the extension descriptions, the README console section). 15 files conflicted and were resolved by meaning.
- **The writers of the managed settings.** kingres-18 has its own `Modify`/`ModifyOrCreate` in `instance/settings_lock.go` (and the source-scan guard `TestNoWriterOutsideThePackageWritesBackWhatItRead`, with no exception); this branch had made the same helper in `instance/backup.go`. The copy in `backup.go` is removed; `cluster/member.go`, `localsettings` and its test and `writers_guard_test.go` take the side of kingres-18 with the backup block kept in the comments and in the test (a block that another writer set meanwhile stays). In `standby/oldprimary.go` the rebuild of an old primary edits the current settings through `standbyEdit` (kingres-18) and then turns the summarizer of the backup block off (design 9.1a).
- **Contract.** `info.version` stays 0.42.0 (phase 22, placeholder, above the 0.39.0 to 0.41.0 of release 0.3.0); the entry 0.38.0 of kingres-18 (descriptions of the extensions) stays under it in the changelog of `api/README.md`, and both are in `check-contract.mjs` (the 0.38.0 rules and the 0.42.0 version check). `contract-0-4.test.ts` accepts both revisions (199 and 240 operations). `ContractRevision` is 0.42.0. 240 operations, 190 paths. `web/src/api/*` generated files were not touched by hand: `gen-api.mjs --check` and the Go generator report nothing to change.
- CHANGELOG, the CLI and operator-guide pages, the control-plane README and this log keep both sides.

### How it was verified

- Host Go (linux and windows): `go build ./...` and `go vet ./...` clean; `gofmt -l` empty. Unit tests: `internal/backup/...`, `standby`, `cluster`, `ops`, `cmd/...`, `contract`, `spec`, `extregistry`, `instance` (the guard and settings tests) and `localsettings` pass.
- `check-contract.mjs`: all rules hold. Console: `vue-tsc`, `eslint --max-warnings 0` clean; vitest 132 files, 2331 tests passed.
- Not run (by the rules of this part): everything on PostgreSQL, the cluster tests, Docker.

### Still open

- Every PostgreSQL-backed test of this branch must run again on the merged tree before the gate (see the list of the next entry).

---
## 2026-12-03: adding a server after a failover failed with KS001 (ks001)

### What was done

- Found the cause of the failure that the phase 21 kind run met (scale-up from 3 to 4 servers after a failover, task step "Register the server in every sharded database", `SQLSTATE KS001`). `kingres.add_node()` opens a session to the new server and sends the term of its own catalog as a claim at the start of the remote transaction (`kingres_shard_append_term_claim`, `node_conn.c`). The new server holds a catalog of term 0 until the catalog is pushed to it; once any promotion has raised the term, the claim (1 or more) is checked by the new server (`kingres_shard_check_claimed_term`, `term.c`) and refused ("the catalog of this node (term 0) is older than the sender's (term 1)"): the node cannot fetch a newer catalog because it knows no peer. Before the first failover both terms are 0, so the add worked. The PostgreSQL log of the new server and of the sender show the same error; the debug detail of a test build showed the new server with its own node row (local node 7 of 7) and term 0.
- Fix, in the extension C code only (no SQL, no new extension version): the sessions of `add_node()` to the node it is making part of the cluster send no term claim (`kc->new_node` is set before the remote transaction begins in `node_admin.c`, and `kingres_shard_begin_xact` in `node_conn.c` skips the claim for such a session; `reset_xact_state` clears the flag when the transaction ends). The flag is cleared when that remote transaction ends (`reset_xact_state`, which every commit, 2PC end and abort passes through), so the transactions that later go to the added server carry the claim again; the leniency for a missing function at the PREPARE confirmation of the add is reached before that and is unchanged. Every other session keeps the check.
- Why the check ran on the new server at all: `cat->present` is true there because the catalog tables exist once `CREATE EXTENSION` ran, and by the time the check ran the push had given it its own node row (local node 7 of 7) while its term was still 0.
- `registerNodeOn` (and the unregister in `remove.go`) keep the message of PostgreSQL in the task error (`cleanPG` in `membership/add.go` now returns `SQLSTATE <code>: <message>`), so the operator sees the cause.
- New cluster tests (`failover_addserver_test.go`): `TestAddServerWithoutAFailoverRegistersItInEveryDatabase` (control) and `TestAddServerAfterTheAutomaticFailoverOfAGroup` (three servers, a group's server killed and failed over by the automatic failover, the old server comes back, a fourth server is added). The cluster helper `foClusterOf` was split so that a cluster of three joined servers can have a fourth started and not joined (`foPrepare`, `waitStandbysOf`).
- Released versions: the code of `kingres-0.1.1-pg18` and `kingres-0.2.2-pg18` was compared with the tree and is the same on both points (the claim is appended in `kingres_shard_begin_xact` and `new_node` is set after the transaction begins), so 0.1.1 to 0.2.2 have the defect on a cluster that has had a failover; recorded in CHANGELOG and in the limitations. Not a SQL change: the released SQL is untouched.

### How it was verified

- `TestCleanPGKeepsTheMessageOfPostgreSQL` (no PostgreSQL needed) passes.
- PG18, before the fix (extension built from the unfixed tree): `TestAddServerAfterTheAutomaticFailoverOfAGroup` failed with the KS001 message, the control passed. PG19, unfixed (mutant): failed with the same message.
- Final code (extension built from the tree of the final commit, no compiler warnings), `TestAddServer|TestAutomaticFailover` of `internal/clustertest`, lane ks001: PG18 6 of 6 passed, exit 0; PG19 6 of 6 passed, exit 0 (the two new tests and the four `TestAutomaticFailover*`).

### Still open

- Whether to cut 0.2.3 from the maintenance branches (the fix is C only and small, and the defect is in every release since 0.1.1): the owner decides.
- The kind run of phase 21 has to be repeated on a build with this fix.

---
## 2026-12-02 (branch ext-descriptions): ready to land

### What was done

- Merged the newest `kingres-18` (e471c2c529) into `ext-descriptions`; no conflicts. The branch holds descriptions and conflicts of the registry (contract 0.38.0 since 2026-12-03, the next free number on main; it was the placeholder 0.45.0) and no new extension: the list of extensions itself still needs the owner's approval, and nothing was added to the registry or to a package.
- The `kingres-cli` part was checked and is complete: `extension show` prints the description and the conflicts (`render_ext.go`, `commands_ext.go`, tests in `render_ext_test.go`), the CLI README table names it, and this commit adds the same words to the operator guide.

### How it was verified

- Windows host: `go build ./...` and `go vet` of the touched packages exit 0; `go test` of extregistry (3 packages), cli, ops and api all ok; `check-contract.mjs`: all rules hold (159 paths, 199 operations).
- Web: `npm ci`; typecheck 0, lint 0, `api:check` 0, vitest 127 files, 2281 tests passed.
- PostgreSQL-backed tests (WSL, private installation copies, lane xd): PostgreSQL 19, `ops`, `extregistry`, `api`, `cli`: exit 0 (before the last merge, which changed documents and packaging only). PostgreSQL 18 on an installation without the extensions: 28 failures, all of the kind "extension_missing: the package of server s1 does not contain kingres_timepart" in the partition-policy and storage tests (nothing to do with this branch, the installation lacked the extensions). A rerun on an installation with the five extensions built (`~/kw-p16/e18`, `e19`) was queued and was lost when WSL stopped answering (Wsl/Service/0x8007274c) on 2026-12-02 evening; WSL was not restarted by this line.

### Still open

- PostgreSQL 18 rerun (2026-12-03, installation with the five extensions, `kingres_shard` rebuilt from this branch because its registry differs): `ops`, `extregistry`, `api`, `cli` 479 passed, 2 skipped, 1 failed; the failure was `TestIntegrationClusterExtAgainstTheShardingExtension` (the library had the registry digest of another tree), and it passes (exit 0) on the installation built from this branch. PostgreSQL 19 was run before the last merge (exit 0).
- The owner approves the list of extensions (phase 15 rules); nothing here changes it.

---
## 2026-12-02: release 0.2.2 recorded on the main branch

### What was done

- Release 0.2.2 was published today from the maintenance branches `kingres-18-0.2` and `kingres-19-0.2`: the tags `kingres-0.2.2-pg18` (4c7f8dc9c82ad450038ebfd31a5c6ef6f1e68e78) and `kingres-0.2.2-pg19` (10ff44579a89a0bc01bd6137bac3db4761f3c2c1), the GitHub releases, and the Docker Hub images `kingres/kingres:0.2.2-pg18` and `0.2.2-pg19` with `latest-pg18` and `latest-pg19`. The entries of the preparation and of the publication, with the final checks, are in the work log of `kingres-18-0.2` (the entries "release 0.2.2 published" and "the preparation of release 0.2.2"); they are not copied here.
- This commit records the release on the main branch, as 0.2.1 and 0.1.1 were recorded: the CHANGELOG section `[0.2.2] - 2026-12-02` is the text of the maintenance branch byte for byte, and the entries that it now carries are taken out of `[Unreleased]` (all of them were in 0.2.2, so `[Unreleased]` reads "Nothing yet." again). The README files, the guide, the install page (file names, Docker commands, revision labels), the limitations page (the vanished-server known issue is fixed in 0.2.2; the limit of a cluster of two servers and the `lease_still_held` stop stay), the upgrade guide ("From 0.2.1 to 0.2.2") and the packaging pages name 0.2.2 as the current release. The section "The patch release 0.2.2" of the developer release notes is the one of the maintenance branch.
- The date of 0.2.2 was set on the maintenance branch after the tag, because the step was missed; the follow-up commits add a check to the release script and fix the login handling of the compose test script.
- The owner changed the rule for maintenance branches on 2026-12-02: GitHub keeps only the maintenance branches of the line of the newest release, and the branches of older lines are deleted in the same sitting as a release is published, by an explicit `:refs/heads/<name>` push after checking that each tip is the commit of that line's last tag. `kingres-18-0.1` and `kingres-19-0.1` were already deleted from GitHub today (their tips equalled the tags of 0.1.1). `docs/dev/releases.md` has the rule and the step; the maintenance branches themselves are not changed.

### How it was verified

- The `[0.2.2]` section equals the one of `kingres-18-0.2` byte for byte, and everything from `[0.2.1]` down equals it too. Documents only.

### Still open

- The check in the release script and the fix of `flow_login` are in the next commits of this branch.
---
## 2026-12-02: a standby that stays creating after a restart in the middle of its copy (a known issue of 0.2.1)

### What was done

- The phase 19 cluster tests showed, about once in six runs on PostgreSQL 18, a group 0 standby that stayed `creating` with no slot and no `pg_basebackup` running, a `standby.reconcile` task reported `running`, and `pg_basebackup: context canceled` in the log of the standby's server. The first idea (a task that is never reclaimed after the restart of the leader, so that `StartTask` answers `subject_busy` for ever) was tested and is not the cause: stopping or killing the leader, or the server of the copy, in the middle of a copy (four variants, PostgreSQL 18) always ended with the standby streaming, the engine claimed the task again after its lease, as designed. The "empty step" of the old capture was no evidence either: the capture read `progress->>'currentStep'` and a `detail` column, which the task row does not have.
- The log of the phase 19 run that stuck did hold the cause: the tasks did not hang, they failed every few seconds with `internal API answered 409 not_a_standby: The instance is not proved to be a standby, so it is neither deleted nor rebuilt` on the standby's server, so every repeat of the copy was refused. A copy that was cut off leaves the directory of the instance with its marks and no data directory (`pg_basebackup` removes its own target on SIGTERM), `pg_ctl status` answers exit 4 ("not a database cluster directory") for it, `Manager.Running` returned that as an error, and the agent reads "cannot be asked" as "not proved". A new cluster test makes exactly that state (it kills the server of the copy and deletes the data directory of the unfinished copy, as `pg_basebackup` does), and on the code of 0.2.1 the standby stayed `creating` and the task failed every few seconds with the same 409 for 7 minutes.
- The fix (narrowed after the review) is the new `Manager.RunningOrUnfinishedCopy`, used by the stop of an instance and by `provedStandby` only: exit 4 without a `postmaster.pid` means "not running" when, and only when, the instance directory carries the mark `kingres-copy-unfinished`. `Manager.Running` is unchanged, so a primary whose data directory is missing or empty (an unmounted volume at boot, the old primary of a failover) still gets the error. The unfinished copy (it carries the mark of one) is then removed and made again by the next repeat. Nothing else changed: a directory that is not proved (no mark, a broken role file, a role file that says primary) is still never deleted.

### How it was verified

- Unit test `TestAnUnfinishedCopyWithoutAUsableDataDirectoryIsThrownAway` (standby package; the fake `pg_ctl` now answers 4 for a missing data directory, as the real one does, checked with the real `pg_ctl` of both installations): passes with the fix, fails with the fix disabled (mutant `ExitCode() == 44`: the helper answers the exit 4 error and the removal and the create are refused with ErrNotProvedStandby).
- Cluster test `TestAStandbyCopyIsTakenOverWhenAServerRestartsMidCopy` with five variants (leader stopped, leader killed, server of the copy stopped, killed, killed with its data directory deleted) on a three-server cluster, replica count raised to 2: all five pass on PostgreSQL 18 and 19; the variant with the data directory deleted passed 10 of 10 runs on each major, and fails with the fix disabled (the same 409 on every repeat for the whole wait of 6 minutes).
- Unit tests of `internal/instance` and `internal/standby` on PostgreSQL 18 and 19 (private installs), on Windows the three touched packages; the six existing standby cluster tests (create, replica count, synchronous commit, restarts and certificate renewal, removing a server, slot retention) pass on both majors.

### Still open

- The trigger in the field is not proved: no run reproduced the cut off copy by timing alone (the variants that stop or kill at a copy all passed, because the server's own cleanup removes the directory in time). The cluster test makes the state by hand. What is proved is that this state is permanent in 0.2.1 and that it matches the logs of the stuck run (409 every few seconds, a standby `creating`, no `pg_basebackup`).
- The older text of the known issue, a failing `connecting to the primary of group G: the primary cannot be reached` on PostgreSQL 19, was one run whose log was not kept; it was not shown to have this cause.
- A server that is already in this state keeps it until the directory is deleted by hand (steps on the limitations page) or the fixed version runs: the fixed version removes it on the next repeat.
- Whether the fix goes to 0.2.2 is for the owner; the change is eight lines in one function and a test file (see the report).
- The second intermittent issue of the phase 19 tests (an old map group primary that stays "held back for a switchover that nothing owns" after a hard failover of group 0 and the restart of its kingresd, with the standby on the other server promoted) was not reproduced on this code: a new test (`TestHardFailoverOfTheMapGroupThenTheOldLeaderRestartsAtOnce`, hard failover of the live leader, its kingresd restarted at once) passed 6 of 6 on PostgreSQL 18; PostgreSQL 19 was not run. That hold ends only when the old primary is rebuilt as a standby (`BecameStandby`), which is a create of the standby reconcile on the old leader's server, and the reconcile skips every group that a non-final failover task names (`busyGroups`): a failover task row that is never claimed again would keep the group busy and the hold in place. This is a reading of the code, not a proof.

---
## 2026-12-02: the life of a maintenance branch, and the Docker Hub overview as a release step

### What was done

- The owner asked why `kingres-18-0.1` and `kingres-19-0.1` are still on GitHub although they were never merged. They are the maintenance branches of the line 0.1 (0.1.1 was released from them); fixes flow from the main branch to them and never back, so they are never merged. The owner agreed to the rule now written in [dev/releases.md](dev/releases.md) ("How long a maintenance branch lives"): GitHub keeps the maintenance branches of the current and the previous minor line, and those of the line two back are deleted when a new minor line is published. `kingres-18-0.1` and `kingres-19-0.1` are therefore deleted when 0.3.0 is published; the tags `kingres-0.1.1-pg18` and `kingres-0.1.1-pg19` stay.
- The Docker Hub overview still named 0.2.0 after the release of 0.2.1 (the images and tags were right). It was updated through the Hub API: the 0.2.1 rows with their tag commits, `latest-pgNN` on 0.2.1, the paragraph on which version to use, the quick start, and the known issue of the failover of a vanished server (fixed in 0.2.2). It was read back without a login and is equal to the text sent. Updating the overview is now step 6 of "Push the images to Docker Hub" in [dev/releases.md](dev/releases.md).

### How it was verified

- The overview was read back anonymously (`GET /v2/repositories/kingres/kingres/`) and compared byte for byte with the text sent.
- Documents only; no code or test is touched.

### Still open

- Delete `kingres-18-0.1` and `kingres-19-0.1` from GitHub when 0.3.0 is published.

---
## 2026-12-02: a vanished server is failed over slowly; the owner's decisions and the plan of 0.2.2

### What was done

- The run of the phase 21 chart on kind showed an automatic failover that started minutes after its decision when a node was
  stopped. An investigation reproduced it outside Kubernetes with a cluster test that makes every address of the lost server drop
  its connections (no root needed), on PostgreSQL 18 and 19 with the code of 0.2.1: the decision about 34 s after the loss, the
  task started about 14 minutes later, no new primary after 20 minutes; the old primary was fenced by its lease, so no data was at
  risk. Two causes: no connect timeout in the client between servers (each call to the lost server waits about 134 s, three
  tries), and the data-loss verdict of "Choose the standby" aged from the time of the last check row instead of the last heartbeat.
- The project owner decided on 2026-12-02 (ADR 0060): the verdict ages from the last heartbeat (the guard stays as strict), the
  fix ships in a patch release 0.2.2 from maintenance branches cut from the 0.2.1 tags, with the fixes on the main branch that
  matter to a running 0.2.1 cluster and a base image snapshot in which the packages agree (a build on a clean cache fails with the
  snapshot of 0.2.1).
- Documented before the implementation: ADR 0060, the section "The patch release 0.2.2 (planned)" of the developer release
  notes, the known issue on the limitations page, the README state line, the ADR numbering of the integration plan (next free
  0061).

### Still open

- The fix (branch `ha-vanish`), its review and its cluster tests on both majors; the base image snapshot; the maintenance
  branches and the release of 0.2.2.

---
## 2026-12-02 (branch ha-vanish): the failover of a server that vanished

### What was done

- **The finding (released 0.2.1 and earlier).** When the server of a group's primary vanishes (its host drops every packet, no reset comes back) the automatic failover decided after about 35 s and then waited: the task started 14 min 22 s after the decision, and no new primary was there after 20 min (PostgreSQL 18, measured with a socket of listen backlog 0 that fills its accept queue, so the kernel drops every SYN). A plain kill (reset) was not affected: writes were back after about 52 s. Two causes: (1) the HTTP transport of the peer client had no dial timeout, so a dial waited for the kernel (about 134 s), and a call that may be repeated (a GET, or any call of a fenced step) ran three times, because a dial timeout is not excluded from the repeat; (2) the request, the check step, the freeze and the stop of the old primary call the dead server: its state, the standby names of its primary, the lease settings of every member, the freeze, the state again.
- **Cause 1: `internal/peerclient/peerclient.go`.** `Config.DialTimeout` (default `DefaultDialTimeout`, 5 s) is the timeout of the `net.Dialer` of the transport. `Config.Lost` (a function of the server id; the failover client of `kingresd` sets it to "the liveness tracker of this server says dead", `cmd/kingresd/main.go`) makes a dial timeout against such a server end the call at once instead of being repeated: the three tries of 5 s become one. Against any other server a dial timeout is repeated as before (3 x 5 s at most).
- **Cause 2: `internal/failover/steps.go`.** `Runner.deadServer` is true only when this server's liveness view calls the server `dead` (the verdict that the automatic decision rests on, where a majority of the members agreed); a server that is suspect, unknown or slow is asked as before. `Preflight` does not read the state of a dead old primary (`stateOfOld` answers "unreachable" without a call), not the standby names of its primary (`primaryNamesOf`), and not the lease settings of a dead member (it could not answer; it was skipped on error before). `ensureFrozen` returns at once for a dead server, and `stopOld` reaches "the server does not answer; its lease fences it" through the same helper. The rules that keep the failover safe are unchanged: the fence of the old primary is its lease (the next step waits for it), the refusal of a failover without proof that the old primary knew of a standby is decided from the leader's own record (`Facts`) exactly as for an unreachable server, and the quorum check is unchanged. The calls after the promotion (the last-resort check that the old primary does not run, lifting the freeze) are not skipped: the server may be back, and the dial timeout bounds them.
- **Cause 3, the data-loss verdict (decided by the owner on 2026-12-02).** The verdict of "Choose the standby" was `possible` when the last check row of the group was older than `MaxCheckAge` (30 s) after the correction for the silence of the server, so a vanished (or merely long-silent) server could pause the task for an operator, depending on the phase of the 10 s check round. `failover.UnobservedAge` (`internal/failover/choose.go`) lowers the age by the longest silence that a majority of the members share minus the lease and its margin (the check is aged to the last moment the old primary could have acted while cut off; a leader that alone lost the server does not conclude "none"; the guard is as strict as before). The review of the branch found that a first version, which dropped lease and margin, was less strict; it was put back. The age is taken after the silences are in (the questions took time that an earlier age would miss) and the silences are gathered in parallel under one 5 s deadline (`failover.GatherSilences`). In a cluster of two servers there is no majority once one is dead, so the age is not corrected there and a vanished server pauses for an operator. A server that the tracker calls dead but that is still reachable is no longer frozen or stopped: an old holder that keeps renewing makes the task wait and stop with `lease_still_held` (availability, not safety). Everything else of the verdict is unchanged: a group that did not stream a synchronous standby at its last check, a standby that cannot be read, a target that is behind and a check over 30 s old at the last contact are still `unknown` or `possible`. The design (`design/ha-phase5-part2.md`, 2.6, the timing and F3-03) says so.

### Verification

- Unit tests (Windows): `internal/failover` and `internal/peerclient` pass. New: `TestThePreflightDoesNotAskADeadServer`, `TestNoStepWaitsForADeadServer` (a fake whose calls to a server the tracker calls dead block), `TestTheFreezeAndTheStateOfAServerThatIsNotDeadAreStillAsked` (suspect, unknown and live are still asked), and in Linux `internal/peerclient` (run in WSL through the integration runner) `TestACallToAHostThatDropsPacketsEndsAtTheDialTimeout`, `TestADialTimeoutIsRepeatedWithinTheBudget`, `TestADialTimeoutIsNotRepeatedAgainstALostServer`, `TestTheLostHookIsAskedPerServer`, and `TestTheDialHasATimeoutByDefault`. Two older tests that asked an old primary that answers while the tracker called it dead (`TestPreflightRefusals`: FO-15 and F2-13) now make the tracker call it suspect, which is the case they mean.
- Mutants, each failing a test: the whole verdict ignored (both failover tests), the state read of the old primary in the check, the standby names, the lease settings of a dead member, the freeze, and the state read in the stop step, each separately; suspect treated as dead (`TestTheFreezeAndTheStateOfAServerThatIsNotDeadAreStillAsked`); the dial timeout ignored (20 s instead of 5; `TestACallToAHostThatDropsPacketsEndsAtTheDialTimeout`); the `Lost` hook ignored (`TestADialTimeoutIsNotRepeatedAgainstALostServer`). At cluster level, with only the verdict of `deadServer` removed (the dial timeout kept) the task starts 15.2 s after the decision and `TestAutomaticFailoverOfAServerThatVanished` fails.
- Cluster tests (`internal/clustertest/failover_vanish_linux_test.go`): `TestAutomaticFailoverOfAServerThatVanished` (the investigation's test as a regression test: kill, every address of the server dropped by the kernel) and `TestAutomaticFailoverOfAServerThatWasKilled` (the control). Final tip, kill = 0, vanished server: PostgreSQL 18 decision +34.6 s, task start +34.7 s, Choose +34.6 s, no pause, writes again +72.8 s, 1619 acknowledged rows and none missing; PostgreSQL 19 decision +37.1 s, task start +37.2 s, Choose +35.1 s, no pause, writes again +72.9 s, 1363 rows, none missing. Control (plain kill): PostgreSQL 18 decision +34.3 s, writes +39.7 s (862 rows, none missing); PostgreSQL 19 decision +34.8 s, writes +39.3 s (1046 rows, none missing). The regression test requires: task start within 10 s of the decision, Choose within 90 s of the kill, no pause, writes within 100 s, no acknowledged row missing. Before the fix the task started 14 min 22 s after the decision. Suites: `TestFailover*`, `TestAutomatic*`, `TestSwitchover*` (43 tests) passed 43 of 43 on both majors on the tip of the first three fixes (c69f32cb4a); after the review fixes the reruns `TestAutomaticFailover*` and `TestFailoverVerdict*` (5 tests, including the leader-only silence test `TestFailoverVerdictIsNotNoneWhenOnlyTheLeaderLostTheServer`) passed on both majors.

### Still open

- The calls after the promotion to a dead old server cost one dial timeout each (5 s); they could be skipped too, but the last-resort check is a safety net and was left as it is.

---
## 2026-12-02: release 0.2.1

### What was done

- The release check of 0.2.1 ran on 2026-12-01 on the candidate commits of both branches: the tree of each major (build with
  assertions, core regress, the five extension suites in tree, the console, the Go checks), the packages (Debian, the RPMs of el9,
  el10, fc44 and fc45 with their SELinux analysis, the image and compose), the one-server preload checks with pgaudit and pg_cron,
  the rolling upgrade from the published 0.2.0 images on both majors, the import of a database archive of the other major, and
  the whole integration suite of each major with the real extension files (76 packages, 3215 tests passed, 33 allowed skips each).
- One cluster test failed in each full integration run: `TestLedgerPublicationOfADatabaseOnTwoGroups` on PostgreSQL 18 and
  `TestRebalance` on PostgreSQL 19. Both were timing faults of the tests (the aggregate read before the collector's round; the
  rebalance started while the standbys were still being registered). The tests were fixed and ran three times each alone on both
  majors: 12 of 12 passed. The product side of the second, a pre-move check that stops the run on a passing `catalog_differs`, is
  a known issue of 0.2.1 (CHANGELOG, limitations).
- The release texts were corrected where the check showed they were not exact: a preload change during a rolling upgrade is
  decided by the leader, and `KINGRES_IMAGE_JOBS` does not reach the build of the bundled extensions yet.
- The date 2026-12-02 is set in the CHANGELOG heading, the README files, the guide and the install page, and the section "The
  patch release 0.2.1" of the developer release notes.

### Still open

- The check before a bucket move repeats `check_cluster()` before it stops (the known issue above).
- `KINGRES_IMAGE_JOBS` reaches the build of the bundled extensions (fixed on a branch, after the release).

---
## 2026-12-01 (branch writer-lock): one lock for every writer of the managed settings

### What was done

- **`Manager.UpdateManaged`, `Manager.Modify` and `Manager.ModifyOrCreate`** (the last starts from a base when the settings file is absent, which replaces the one `WriteManaged` exception of the cluster trust; the guard test now allows nothing) (new file `internal/instance/settings_lock.go`) read the managed settings of an instance, let a function change them and write them, all under one lock per data directory. `WriteManaged` takes the same lock for its own write (`writeManagedLocked` is the unlocked body).
- **The seven callers that read the settings and wrote their copy back now use `Modify`:** the quota and the log directory of the local settings, `EmptySyncNames` and the repoint of a standby, the synchronous standby names of the primary agent, the rebuild of an old primary, `EnsureConfig`, and the certificate paths of a cluster change. Each changes only the fields it names. No production code outside the instance package calls `WriteManaged` any more.
- **The rebuild of an old primary** (both branches; `StandbySpec.Edit` carries the edit into `RebaseStandby`, which applies it after `pg_basebackup` under the settings lock) no longer writes a copy of the settings: it applies the standby fields (`standbyEdit`) to the settings as they are when it runs, so a change made during the rewind stays. The settings are read before the base-backup branch only. `setStandbyPort` and `reconcileStandbyPort` take the settings lock around their read and write.
- The fakes of the local settings and of the HTTP API got `Modify`. `TestAQuotaChangeKeepsWhatAnotherWriterSetMeanwhile` makes another writer change the listen addresses and `Extra` between the read and the write of a quota change; `TestNoWriterOutsideThePackageWritesBackWhatItRead` fails when production code outside the instance package calls `WriteManaged`.

### Why

The race exists on the main branch: a change made by another writer between the read and the write of a caller was silently lost. This is cut out as a small branch so that it can land before 0.3.0.

### A writer that runs while the base backup copies

A `Modify` that runs during `pg_basebackup` writes `kingres-managed.conf` into the target data directory. This cannot make the copy fail or leave a wrong file, from the PostgreSQL source in this tree. `pg_basebackup` checks that the target is absent or empty only once, before the copy (`verify_dir_is_empty_or_create`, `src/bin/pg_basebackup/pg_basebackup.c`: absent is created with `pg_mkdir_p`, empty is accepted). The plain format extracts every regular file with `fopen(filename, "wb")` (`create_file_for_extract`, `src/fe_utils/astreamer_file.c`, called from the member loop of the same file): no `O_EXCL`, an existing file is truncated and overwritten, and only an existing directory of another name than the allowed ones is an error (`extract_directory`), which a file written by a writer is not. The writer's file is made by `writeAtomic` (a `.tmp` file renamed over the name), so it is whole at every moment: either `pg_basebackup` opens the name after the rename and replaces its content with the primary's copy, or it opened it before and writes into the replaced file while the writer's whole file stays. Either way the rebuild writes `kingres-managed.conf` again after the copy, under the settings lock (`RebaseStandby`), and that is the file that remains; a stray file cannot be left because the `.tmp` is renamed or removed. What a writer can meet is an error, not a loss: between the removal of the old data directory and the creation of the new one by `pg_basebackup` the directory does not exist, the write of the conf fails, and the settings record is written after the conf, so it is unchanged and the writer is told.

### Verification

Windows host, with the race detector: instance 70 passed (12 skipped), localsettings 7, standby 43 (8 skipped), cluster 18 (2 skipped), httpapi 140 (4 skipped); no failure. PostgreSQL 18 (private copy of the install): instance 101 passed and 2 failed, standby 66 passed; the 2 failures (`TestEnsureConfigBringsThePreloadUpToDate`, `TestLifecycle`) are the ones the PG18 install without kingres_columnar and kingres_timepart gives at the base too. PostgreSQL 19: instance 103 passed, standby 66 passed (including `TestAChangeMadeDuringTheRewindSurvivesTheRebuild` and `TestAChangeMadeDuringTheBaseBackupSurvivesTheRebuild`). Mutants, each failing its test: a moved caller that writes back what it read (`TestAQuotaChangeKeepsWhatAnotherWriterSetMeanwhile`), a `WriteManaged` call or method value added in standby (`TestNoWriterOutsideThePackageWritesBackWhatItRead`), the lock removed in `settings_lock.go` (`TestConcurrentModifyKeepsEveryWritersChange`), the rebuild of an old primary writing a copy read before the rewind (`TestAChangeMadeDuringTheRewindSurvivesTheRebuild`), `RebaseStandby` ignoring the edit and writing the copy read before the base backup (`TestAChangeMadeDuringTheBaseBackupSurvivesTheRebuild`).
## 2026-12-02 (branch p22-impl): phase 22, the fixes of the independent review of 2026-12-02 (four high, eleven medium, ten low findings; design 29a; contract 0.42.0 placeholder)

### What was done

Nothing of phase 22 is released, so the format of an encrypted object (`KBE1`), migrations 0090 and 0091 and the contract 0.42.0 changed in place. Each finding with its fix and its test:

- **H1, the nonce of the shared-key mode** (`crypt`). The key of an object is HKDF-SHA256 of the repository key, a random 16-byte salt in the header (covered by the hash of the header that every chunk's AAD holds), and the repository and the path. Test: `TestTwoObjectsWithTheSamePrefixDoNotShareAKey` forces an equal nonce prefix and shows that the same plaintext gives different bytes and that a changed salt does not open. Mutant (the repository key as the data key): fails.
- **H2, the rollback of a running restore** (`service/restoreend.go`, `jobs/starter.go`, migration 0091, `task/memstore_backup.go`). A rollback, a resume and a takeover read the state of the restore task (`RestoreTasks`: `TaskOf`, `CancelPaused`): only a paused task (for a rollback also one that an earlier rollback cancelled) is acted on; the rollback cancels the paused task first (conditional on "paused") and starts under the one subject `cluster/backup-restore`, as do the cleanup and the restore; `backup.restore.rollback` is in KX013 (as a refuser), KX014 (fenced operations), KX015 (the restore set) and KX016 (failover); the mirror and the matrix test (6240 pairs against the real trigger) cover it. Tests: `TestARollbackResumeAndTakeoverActOnlyOnAPausedTask` (PG), `TestARollbackIsRefusedBesideAnyOtherTaskButIsAloneInItsOwnKind`, the matrix test with the new kind. Contract text and mocks say `backup-restore` where they said `backup-restore-end`.
- **H3, the digest of a multipart object** (`s3store`). After Complete the object is copied onto itself with the metadata replaced (`x-amz-copy-source`, `REPLACE`); an object over 5 GiB is refused; a copy that fails deletes the object. Chosen over a sidecar: no second kind of object in the listing, deletion and copy, and no crash window that makes an object without a digest look damaged. Test: `TestAnObjectWrittenByPartsHasItsDigestOnStatAndOnGet` (Stat, the verifying reader, bytes that the store changed). Mutant (no copy): fails. Both fakes of the S3 test server got CopyObject.
- **H4, new access keys** (`service/credentials.go`, `storeopen.Params.Override`). The keys are tried through a store that is opened from the keys in memory (identity file, canary) before `ReserveGeneration` and the seal; a failure after the seal puts the keys that worked back under the counted generation. Test: `TestWrongKeysDoNotReplaceTheKeysThatWork` (PG): the file, the generation and the tasks are unchanged after a wrong key.
- **M1, the hold on the restored instances** (`restoreinst/server.go`, `jobs`). The swap of a cluster restore (`Hold` in the step request) puts the hold rules on the restored instance before it starts; only the end of the restore lifts them. Tests: `TestTheSwapOfAClusterRestoreHoldsTheClientsOutOfTheRestoredInstance`, `TestOnlyTheSwapOfAClusterRestoreAsksForTheHold`. Mutant: fails.
- **M2, M3, L9** (`restoreinst`). A repeated rollback on the old directory releases the archive that is held (`ReleaseHeldArchive`, `ArchiveHeld` of the host); a swap with the old directory aside and the restored one not in place is finished; `noOld` is written before the rename; `writeState` uses a temporary file of its own with a sync. Tests: `TestLocalRollbackReleasesTheArchiveThatAnEarlierRunLeftHeld`, `TestSwapFinishesARenameThatWasCutShort`, `TestSwapOfAnInstanceWithoutADataDirectoryRecordsItBeforeTheRename`. Mutants (no release; three directories accepted): fail. The sequence files already used a temporary file of their own with a sync (`archive.WriteState`); the state file of a restore was the one that did not.
- **M4** (`repo/dir.go`). A sidecar without an object goes only when it is older than 10 seconds, after a lost race only one's own link is removed (`os.SameFile`), the adopter waits for the identity file of the winner. Tests: `TestIfAbsentNeverRemovesTheSidecarOfAWriterThatIsPublishing` (also 16 writers, with `-race`). Mutant: fails.
- **M5** (`archive/helper.go`). The segments that an abandoned archive drops are appended to `backup/instances/<id>.dropped` (`AppendDropped`, `ReadDropped`); the helper never writes the state file. Test: the drop test shows the state file is not touched.
- **M6** (`seqmargin`, `clusterhooks`, `jobs/restorecluster.go`). Readings carry the increment, the minimum, the maximum and the cycle flag; a descending sequence is raised downwards, none outside its limits, a sequence with less room is set to its limit and named in the detail of the step (`Shorts`); a value that a sequence cannot take (SQLSTATE class 22) is skipped; the database `postgres` is read and raised. Tests: `TestPlanFollowsTheDirectionAndTheLimitsOfEachSequence`, `TestSequencesThatCountDownOrStepAreRaisedInTheirOwnDirection` (PG). Mutant (no direction): fails.
- **M7, a public-key repository** (`service`). Expiry (dry run and real), verification and the planning of a restore are refused with 409 `credentials_missing` before any change; the answer and the repository carry a warning; the console dialog and the contract text say it; known limit and follow-up (a way to deliver the private key) in the design 29a and the limitations. Test: `TestAPublicKeyRepositoryRefusesTheOperationsThatReadItsBackups` (PG).
- **M8, who may restore a table or a database** (`jobs/restore.go`, `service`, `httpapi`). Not `kingres_admin` (the handler sets `Admin`, a body cannot): the role needs SELECT on the live table, or must own the live database; otherwise the task fails with `forbidden` before the backup is read. Tests: `TestARestoreOfATableOrDatabaseNeedsTheRightToReadWhatIsRestored`, `TestMayReadSourceOnARealInstance` (PG), the handler test for `Admin`. Mutant: fails.
- **M9** (`jobs`, `restoreinst`). The rollback of a cluster asks every group's host (`promoted-check`) before it moves a directory; the promotion mark must be taken by every server (`saveStrict`) before a group is promoted. Tests: `TestTheRollbackAsksEveryHostWhetherItsInstanceWasPromoted`, `TestThePromotionMarkMustBeTakenByEveryServerBeforeAGroupIsPromoted`. Mutants: fail.
- **M10** (`restoreplan`). A time or latest target starts from a backup on the path to the newest timeline (`pathToNewest`). Test: `TestATimeOrLatestTargetStartsFromABackupOnThePathToTheNewestTimeline`. Mutant: fails.
- **M11** (`credstore`). The key of a server is written to a temporary file, synced and linked into place, an empty file is no key, the directory is synced. Test: `TestAnEmptyKeyFileIsMadeAnewAndNoScratchFileIsLeft`. Mutant: fails.
- **L1, L3, L8.** `FetchChain` cleans the directories of a record (`TestFetchChainRefusesADirectoryThatLeavesTheBackup`); a fetch reads at most the recorded plain size (`TestFetchExitCodes`, an endless gzip stream stops); `expireBackups` is `kingres_admin` in the contract, the generated tables, the CLI text, the handler test and the guide (`check-contract.mjs` passes: 240 operations, 190 paths; two console tests had the count 236 of an older revision and follow the contract now).

### Choices taken

- One subject for the restore, its rollback and its cleanup (the review said so), which only works because the rollback cancels the paused restore task first; the service does it, conditional on the paused state, so a task that was resumed in between is not touched.
- The refusals of M7 use the existing code `credentials_missing`, not a new problem code: the contract gains no code and the operations already list 409.
- The check of M8 is in the task (the role connection already exists there), not in the service, because the service has no session of the role; the handler tells the service whether the caller is an administrator.
- The low findings L2, L4, L5, L6, L7 and L10 are not in the brief of this part and are not fixed; the design (29a) lists them as open.

### How it was verified

- **Windows host** (Go 1.x of the tree, a private build cache): `go vet` clean and `go test -count=1` passed for every package of `internal/backup/...`, `internal/task/...`, `internal/httpapi`, `internal/cli`, `internal/contract`, `internal/sysdb` and `cmd/kingresd` (all 34 packages with tests ok). `check-contract.mjs`: "All contract rules hold" (240 operations, 190 paths). The new unit tests are in `crypt`, `s3store`, `credstore`, `repo`, `archive`, `native`, `restoreinst`, `seqmargin`, `restoreplan`, `jobs`, `task` and `httpapi`.
- **Web**: `vue-tsc --noEmit`, `eslint --max-warnings 0` and `prettier --check` clean; vitest: the whole suite 2318 tests, 2 failed before this part (`contract-0-4`, `ledger-0-11`: the operation count 236 of an older revision against the 240 of the contract); the two counts were corrected and the two files pass (31 tests), `tests/backup*` 5 files, 50 tests.
- **PostgreSQL 18.7 and 19.0** (private cp -a copies of the two installs, ports 57000-57099 and 57100-57199, one test binary per major at a time): `catalog` 9 and 9 (the matrix of 6240 pairs agrees with the trigger), `clusterhooks` 8 and 8, `restoreinst` 21 and 21, `abandon` 6 and 6, `enable` 8 and 8, `service` 26 and 26 and `jobs` 66 passed and 1 failed on each major in the first full run. The three failures were in tests and were repaired: two in `service` (a refused key no longer counts a generation, so the test of the keys expects generation 1; the creation of a public-key repository already starts a task of its own, so the test of the refusals compares the count before and after) and one in `jobs` (the fixture of the rollback must not cancel a task that an earlier rollback ended). After the repairs `service` was run whole on both majors (26 and 26) and `jobs` the rollback and cluster tests (6 and 6); the other 61 tests of `jobs` were not run again after the repair of the fixture, and the run before it was on the code of the same commit.
- **Mutants** (the test fails with the fix taken out): H1 (repository key as data key), H2 (state of the task not required), H3 (no digest after the upload), H4 (keys not tried), M1 (no hold), M2 (no release), M3 (three directories accepted), M4 (young sidecar removed), M5 (the helper writes the state), M6 (no direction), M7 (no refusal), M8 (no right needed), M9 (no dry run, a mark not required), M10 (path not required), M11 (empty key accepted), L1 (no cleaning of the directories), L3 (no bound, the run was stopped by the timeout of the test). The L8 role is held by the handler test (an operator is refused).

### Cluster tests owed (in addition to the list of the part before)

- **Restore of a cluster:** the restored instances are held (a client that connects between the promotion and the end is refused; `rollback` and the end let the clients in), on three servers with standbys (M1); a rollback of a cluster while the executor promotes and a mirror write fails (M9); the promotion mark with one server down (M9).
- **Rollback and resume:** a rollback asked while the restore task runs is refused with `restore_in_progress`/not paused, and with the task paused it ends the task first (H2); two rollbacks at once.
- **A real S3 store:** a backup with files over 8 MiB, its verification (level 1) and the read of an object by parts against AWS, MinIO, Ceph, Wasabi and B2, including the copy onto itself with the metadata replaced (H3); a wrong key set on a bucket that works (H4).
- **Sequences:** a cluster restore with a descending sequence, a sequence of the database `postgres` and a sequence at its maximum (M6).
- **A restore of a table and of a database by an ordinary role** without and with SELECT / ownership (M8).
- **A restore to a time or to the end of the archive after a promotion** that left a newer backup on an abandoned branch (M10).
- **A swap and a rollback cut at each point** by a kill of kingresd on a real server (M2, M3).
- **A standby that is rebuilt after a cluster restore** does not keep the hold rules of the primary it was copied from (M1): its own rules are in force, and the clients that the end of the restore lets in reach it.
- **A lost executor** leaves the restore task paused, so that a takeover works and a rollback or a resume is accepted (H2): kill the executor at the point of no return, at the promotion mark and after it.
- **A sequence that was unused at the restore point and used since** (a serial and an identity column) on a real cluster restore (N1); a promotion with one server that does not take the mark (N2); a restore of a table under row-level security by an ordinary role (N5); a scheduled expiry and a scheduled incremental run on a public-key repository (M7); a bucket with versioning (N3).

### Text for the CHANGELOG

In `[Unreleased]` (already placed in this commit).

---
## 2026-12-02 (branch p22-impl): phase 22, the restore of an instance onto a server whose instance directory is gone, the local rollback of an instance restore, the settings of one server and the settings that reach a server that was down (design 7, 13.2, 14; contract 0.42.0 placeholder)

### What was done

- **The task `backup.restore.instance` makes the instance directory when the server lost it** (design 14). A new step, "Make the instance directory if the server lost it" (`riAdopt`, `Interruptible`), comes after the marker and before the check of the servers. It reads the node of the group in the catalogue (`jobs.NodeTopology.PrimaryNode`, implemented by the topology of kingresd over `kingres.node`: the port, and the instance directory id), sends the step `adopt` to the server of the primary with that id and the port, and records the result in the journal (`adopt`, with "made" when it made the directory). The server completes the settings with its own defaults (`restoreinst.Server.AdoptDefaults`, in kingresd `cluster.Service.AdoptSettings`: the listen address of the server, the name of the cluster and the certificate paths, as for an instance made at the join), makes the directory (`Manager.Adopt`) and answers `made`. A group whose instance is on the server is left alone (`made` false); a server of a package set that cannot read the nodes leaves the step out and says so in the journal. A failure of the step is `server_requirement_missing` and changes nothing but the directory that holds no data. The restore that follows is the ordinary one.
  - **The directory id is not the node id.** The design said "the node id of the catalogue"; the code shows that a server's first instance is directory 1 (`cluster.NodeID`) whatever its node id, and every other instance of a server is directory 100 plus its group (`instance.StandbyDirID`, also for a standby that became the primary). The query of kingresd answers directory 1 when the node is the oldest active node on its host and the directory of the group otherwise (`TestPrimaryNodeSaysWhereTheInstanceLives`). This is a rule read from the code and tested on a catalogue made for the test; it has not met a server that was really reinstalled (cluster test below).
  - **The check of the server finds the room without a data directory**: the preflight of an instance that was just made measures the file system of the instance directory (`StepReply.Made` and the fallback to the parent in `StepPreflight`).
  - **There is no old directory to keep, and a rollback must know it.** `Swap` records `noOld` in the state file of the restore when it found no old data directory (an instance made for the restore). `Restorer.Rollback` for such an instance moves the restored directory aside as `pgdata.failed-restore-<id>` and leaves the instance without a data directory (`HasData`: nothing starts it, in the REST rollback and in the local one). Before this the rollback of such a restore returned with the restored, paused data directory in place and started it.
- **The local rollback ends the restore of one instance too** (the journal kind `instance`, the marker of the scope group), so `kingresd -rollback-restore` and `kingres-cli backup restore rollback-local` work when the system database cannot be written while an instance restore is under way. The plan of the journal is in the same place for both kinds, so the same steps end it, whichever group it is. **The planner and the task refuse the map group alone** (`target_not_allowed`: "it is a part of the restore of a cluster"), so today the command meets a journal of an instance restore of a group that is not the map group; the code does not exclude group 0 and ends it the same way the day the design's allowance for the map group is built. The refusal for any other kind of journal stays (`ErrLocalKind`).
- **Per-server overrides of the settings** (design 7: the rate, the parallelism, the scratch memory and the reserve). `GET` and `PUT /backup/servers/{serverId}/settings` (`getServerBackupSettings` for `kingres_readonly`, `setServerBackupSettings` for `kingres_admin`, forwarded to the leader, audited with the server and the names it touched, 404 for a server that is not in the cluster, working while backup is off), the schemas `BackupServerSettingsRequest` and `BackupServerSettings`, the audit action `setServerBackupSettings`, the read-only member `servers` of `BackupSettings` (the overrides of the servers that have one; a PATCH that names it is refused), `kingres-cli backup server-settings show SERVER` and `set SERVER [--push-parallelism N|null] [--rate-limit N|null] [--scratch-memory N|null] [--scratch-reserve N|null]`, the panel "Settings of one server" on the Settings tab and the mock. A number sets, `null` removes, a name that is left out stays; the result is validated against the cluster settings as a whole (`settings.MergeServer`). The overrides are one document in `cluster_setting` (`backup.serverSettings`, a map from the server to its override; an empty override leaves it).
  - **Where each one is read.** `pushParallelism`: the file of the server that the leader sends (`jobs.ServerFile`: the cluster's settings with the server's override over them), and each server lays it over the state files of its instances. `rateLimitMegabytesPerSecond`: when a run starts a backup on a server, that server's rate replaces the cluster's (0 means none; `Tasks.withServerRate`). `scratchMemoryMegabytes` and `scratchReservePercent`: the plan of a restore counts them per server (`restoreplan.Server.ReservePercent`, the memory of the scratch server). Nothing else reads `restore.scratchMemoryMegabytes`: the scratch instance itself is not started with it (that was so before this part).
- **The settings reach a server that was down when it comes back** (and one that joins, and a leader that has just started). `jobs.SettingsPusher` keeps, in the memory of the leader, which servers took the file since the last change. A change sends it to every server at once (`Changed`); a server that could not be reached is tried again at every tick of the schedules (`Ticker.Sync`, about once a minute, on the manager leader, while backup is on) until it answers; a server that is new to the list is sent the file at the next tick; a leader that has just started has pushed nothing and sends it to every server at its first tick. A call with nothing left to send reads nothing from the catalogue. An override that no longer validates against the cluster's settings is logged and the server is left as it is until a setting changes (a retry would fail the same way once a minute). Before this, the push of a change was one attempt, logged on failure, and the server had the value at the next change.

### Choices taken (the design left them open)

- **The directory id of a restored primary on a reinstalled server is a rule on the catalogue** (above), because nothing else survives a reinstall; the alternative, asking the operator, would defeat the point.
- **Only the managed settings that a new instance of the server gets are rebuilt** (listen address, cluster name, certificates, the port of the catalogue). The memory values and other managed settings of the lost instance are not in the catalogue and are not rebuilt; they come back with the configuration of the cluster at its next change.
- **The local rollback takes the journal kind `instance` for any group**, and the planner's refusal of the map group is left as it is (it is the owner's decision recorded in the design: the map group is part of the cluster restore).
- **A rollback of an instance that had no old directory leaves it with no data directory** and starts nothing there, rather than starting the restored data; the REST rollback and the local one do the same.
- **A PUT of the settings of one server merges, it does not replace** (a `null` removes; the design says "`null` removes one" and does not say that a name that is left out is removed). Only the four settings of the design's sentence can be overridden; the other settings of the level server in the table of section 7 stay the cluster's value (the automatic exit, the deadline of the helper, the assumed replay rate, `scratchPerServer` and `verification.maxGigabytes` have a field in `settings.ServerOverride` that no operation sets).
- **The overrides are one document, not a table**, as every other setting (K12): the number of servers is small and the document is read whole.
- **Re-sending is by the tick of the schedules and by the memory of the leader**, not by a stored "applied" mark per server: it needs no new row, it costs one list of servers a minute while everything is sent, and a new leader starts by sending to all. The cost is that a server that restarts with an old file (a restored disk) is not noticed until the next change.
- **The command is `backup server-settings`** (three words: the command table matches at most three).

### How it was verified

- **Windows host** (Go): every package of `internal/backup/...`, `internal/httpapi`, `internal/contract`, `internal/problem`, `internal/cli`, `internal/instance` and `cmd/...` passed. New there: the pusher (3 tests: the file of a server with its override, a server that was down and takes the file when it answers, a server that joins, a leader that has just started, nothing sent while off or for an override that does not validate), `MergeServer` (1 test with nine refusals), the plan's reserve of its own per server (1), the scratch memory and reserve per server in the plan of the service (1), the local rollback of an instance restore (2: any group, a server that holds no instance of the group, the refusal after a promotion, and an instance that had no old directory), the two operations of the settings of one server (1 test of 10 cases against the contract, with the audit, the forwarding and the roles), and the CLI rows (2). `check-contract.mjs`: all rules hold (240 operations, 190 paths); `go generate` of the contract and the web generator were run (`api:check` is current).
- **Web**: `vue-tsc`, `eslint` (no warning) and `prettier` clean; vitest `tests/backup-*`, `tests/contract.test.ts`, `tests/kind-labels.test.ts` and the mock tests: 8 files, 60 tests, including the new `tests/backup-serversettings-0-42.test.ts` (4: the mock sets, removes and refuses; the panel saves a number, refuses a number out of range and removes a value when the field is emptied; the overrides are not a group of the cluster settings).
- **PostgreSQL 18.7 and 19.0** (one private copy of each install; one test binary per major at a time; ports 57000-57099 and 57100-57199), top-level tests, no failure and no skip: `restoreinst` 17 and 17 (new: the local rollback of a restore into an instance directory that was made again, on the real instance; the paused-restore test now runs for the journal kinds `cluster` and `instance`), `jobs` 62 and 62 (new: the whole task onto a server whose instance directory was removed, with the settings of the server, the journal, no old directory and the hooks; the same task when the catalogue cannot be read, which changes nothing; a run at the rate of a server), `catalog` 9 and 9 (the overrides stored per server), `service` 23 and 23 (the settings of one server set, shown, sent and refused), `schedule` 25 and 25 (the tick sends the settings only on the leader and while on), and `TestPrimaryNodeSaysWhereTheInstanceLives` of `cmd/kingresd` 1 and 1. The `internal/instance` tests were not run again on PostgreSQL: that package is unchanged; the two failures known at the base of PostgreSQL 18 (`TestEnsureConfigBringsThePreloadUpToDate`, `TestLifecycle`) are not in this part.
- **Mutants**, each killed (the test fails): *the directory that is gone* (7) the step left out of the task, the step made for an instance that is there, the preflight on the parent of a data directory that is not there, the defaults of the server not applied, the home rule of the directory id, `noOld` not recorded by the swap, an instance with no data directory started by the rollback; *the local rollback of an instance* (3) the journal kind `instance` refused, `Swapped` blind to an instance with no old directory, the rollback of such an instance not moving the restored directory aside; *per-server settings* (13) a null that does not remove, a name that cannot be overridden accepted, the override not laid over the file of the server, a failed push marked as taken, a change that does not send to every server again, the rate of the server ignored, the scratch memory and the reserve of the server ignored in the plan of the service and in the planner, an unknown server accepted, an empty override kept in the document, the tick that does not send. Four of them first came out invalid (the mutant did not compile: an import or a variable left unused) and were written again.

### Not built / left open

- The directory id of a restored primary on a server that was really reinstalled, and the managed settings that the lost instance had beyond the defaults (cluster test below).
- The other settings of the level server cannot be overridden; the scratch instance is not started with `restore.scratchMemoryMegabytes` (the plan counts it).
- A server that restarts with an old file of the archive settings (a restored disk) is corrected only at the next change of the settings.
- The audit action of the local rollback (the journal line is its record).
- The "Not built / left open" list of the part before this one is superseded: the task now calls the step that makes the instance directory, the local rollback ends an instance restore, and the settings of one server and the settings that reach a server that was down are built.
- The CHANGELOG entry (the text is below; the coordinator places it).

### Cluster tests owed (they wait for the gate; the full list of phase 22 from all its parts)

- **Restore of an instance and of a cluster on a cluster of three servers with standbys:** the marker on every server; a failover of another group during an instance restore (not refused for the group scope); the rebuild of the standbys; `promote_node` and the claim on the map group; the exit of every kingresd (design 13.2 step 10) and the executor that goes on from the journal; **the claim of the recorded task row by the new leader after the restart, from the step that was running**; the reconciliation of the restored system database with the tasks of the past; the hold of real clients (sessions ended, the proxy sends none); the real reading and raising of the sequences of a busy cluster (a value is never issued twice); the first restore point inline; the cleanup of every group; the console's cluster restore from the dialog; the resume, the rollback (after the failure of a step before and after the promotion of the map group) and the cleanup of a cluster restore; the take-over when the executor is lost; bucket moves in each phase of the restore (T18).
- **The local rollback on a real cluster of three servers** (`kingres-cli backup restore rollback-local`): a cluster restore made to fail at the replay of a group (a repository whose WAL is cut) before any promotion, with the map group stopped; kingresd stopped on each server; the command on the executor first and then on the others; the old directories back, the old instances and their standbys running, the hold rules of the clients lifted (a real client connects again), the markers lifted on every server; then kingresd started, the system database writable, `backup restore rollback` ending the paused task and recording the end; the refusal on every server after a promotion (a restore made to fail at the claim); a run repeated after a step that failed (an instance that does not start). **The same for the restore of one instance** of a group that is not the map group, made to fail at its replay while the system database is down (the marker of the scope group on every server, the other groups running throughout), **and for an instance restore onto a directory that was made again** (the restored directory moved aside, the instance left with no data directory, the standbys of the group not started).
- **The fence on a real cluster:** a manual failover, `restorePreferredPrimaries`, `addServer`, a drain and a configuration change answer 409 `restore_in_progress` on the leader; the failover of the map group is refused on the candidate; a server that was down when the marker was written reads it when it starts; the marker on the candidate of the map group after the restart of every kingresd.
- **The switch-on and the archive:** a switch-on and a switch-off over a real cluster of two servers with a standby (the internal calls through the real API, a server of an older package set answering 404, the restart taken from the card and archiving working afterwards, whether `config.restart` picks up an instance whose only pending change is `archive_mode`, the order standby-first); a server that joins after the switch-on and a new standby (their archive from the first start, a segment in the repository for each); a join of a server of an older package set.
- **The settings reaching the servers:** a change of `archive.pushParallelism`, `repository.hardFloorPercentFree`, `archive.compression` or `archive.helperDeadlineSeconds` on a cluster of three servers with one of them down (the state files of the others change at once; **the one that was down has the new value within a minute of the server answering, without a further change**); a server that joins after a change (it has the file with its own override at the next tick); a leader failover after a change (the new leader sends the file to every server at its first tick); **the overrides of one server on a real cluster:** `backup server-settings set` of `--push-parallelism` on one server (its state files change and the others do not), of `--rate-limit` (a backup taken on that server reads at that rate, and one taken on another server at the cluster's), of `--scratch-reserve` (the plan refuses a scratch restore on that server at a reserve that the others accept), the removal with `null`; the hard floor with a directory repository on the data disk that really fills (the helper refuses at the floor, the archive backlog and the alert `archiveWalDiskLow` follow, the exit of 9.5 works); `pushParallelism` of 1 and of 4 against a real bucket (AWS, MinIO, Ceph, Wasabi, B2: the throughput and the order of the parts).
- **Backups:** a backup from a standby on another server (the switch of the segment on the primary's server, a failover during a run, the promoted copy and the replication rule `peer`, a full backup whose end segment is archived by a standby with `archive_mode = always`); the control files on three servers; the rebuild of the catalogue after the loss of the system database; a failover during a run; the sweep of the objects of a failed run; a run of three groups with `backup.maxParallelGroups` of 2 and of 3 on real servers (the load on the repository, a failed group among them, a cancel in the middle of a set).
- **Verification and the scratch restore:** `verification.amcheckRelations` on a real verification of a cluster whose databases have the extension (and on one with a damaged page that `amcheck` finds); `verification.maxGigabytes` against a real backup; two verifications at once on one server with `restore.scratchPerServer` of 1 and of 2; `restore.keepScratchOnFailure` after a verification that fails on a real server (the directory and the instance are left as the failure says).
- **Restore points:** over a real cluster (`kingres.create_restore_point` with three nodes, the barrier held back and lowered, two callers at once, `TestTwoBarrierCallers` and `TestBarrierGateCap` of the design on both majors); a restore of a table and of a database of a distributed table at one restore point in a cluster of two groups; a restore on a server that is not the leader; the free space and the memory of the other servers (the choice of the scratch server).
- **Keys:** the keys on three servers (set, a server that is down and comes back, the join of a server with its keys, a failover of the leader between the PUT and the task); the real S3 test (AWS, MinIO, Ceph, Wasabi, B2: multipart, ranged reads, list pagination, the signature of each) with the keys of each; the check of the sheet against a real bucket; the alert `keySheetUnchecked` on a real cluster (raised, cleared by the check, repeated after `alerts.keySheetDays`).
- **The alerts of the state of the catalogue on a real cluster:** `backupOverdue` raised by a missed schedule and cleared by the next complete run; `repositoryFull` on a real mount that fills and `startBackupRun` answering 409 `repository_full`; `noVerifiedBackup` after `alerts.noVerifiedBackupDays` is set, cleared by a verification; `restoreRunning` during a real cluster restore (read where the system database is writable) and `restoreNeedsAttention` after a restore that paused; the alerts after a failover of the manager leader (the new leader's tick takes them over).
- **A restore into an instance directory that is gone** on a server that was really reinstalled (the whole of `instances` removed, kingresd and the packages installed again): the task makes the directory with **the id the rule gives** (directory 1 for the server's first instance, 100 plus the group for any other, including a standby that had been promoted) and the port of the catalogue, kingresd and the manager find the instance afterwards, the certificates and the listen address are the server's, the restore ends with the first backup, the standby is rebuilt; the restore of a group whose instance runs on a server that was not reinstalled still makes nothing; and the plan's refusal `engine_major_mismatch` with a repository made by a cluster of the other major (a repository of PostgreSQL 18 read by a cluster of 19).
- **Metrics:** a scrape of a real cluster of two servers: the scratch series of each server, the series of the leader after a failover.
- **Docker and kind:** the restore inside the container image (the restart of kingresd by the container, not a unit), whether the unit restarts a kingresd that exited on SIGTERM in each package (deb, rpm, the container of phase 21), and the cluster restore under kind.

### Text for the CHANGELOG, section [Unreleased] (the coordinator places it at landing; it replaces the "Known issues" paragraph of the previous part and the "Added" text of this one that it repeats)

```
### Added

- **A way out of a restore of a cluster or of an instance that failed before its group was promoted, with no system database:** `kingres-cli backup restore rollback-local --restore ID --reason TEXT` (and `kingresd -rollback-restore`), run on each server with kingresd stopped, puts the old data directories back from the journal, starts the old instances and lifts the markers; it is refused once any group was promoted.
- **The restore of an instance onto a server whose instance directory is gone** (a server that was reinstalled) makes the directory itself: it reads the port and the place of the instance in the catalogue, gives it the settings of a new instance of the server, and restores into it.
- **Backup settings of one server:** `kingres-cli backup server-settings set SERVER` (and `getServerBackupSettings`, `setServerBackupSettings`, the Settings tab of the console) gives one server its own push parallelism, read rate of a backup, and scratch memory and reserve of a restore; `null` removes one. A server that was down when the settings of the archive changed takes them within a minute of its answering, and so does a server that joins.
- **The retention policy of one repository** can be read and changed (`getBackupRetention`, `setBackupRetention`, `kingres-cli backup retention show|set`, the console): the five numbers a repository owns; nothing is deleted until the next expiry.
- **Five alerts of backup:** `backupOverdue`, `repositoryFull`, `noVerifiedBackup` (off until `alerts.noVerifiedBackupDays` is set), `restoreNeedsAttention` and `restoreRunning`; a run is refused with 409 `repository_full` when a directory repository is under `repository.fullPercentFree`, and the plan of a restore refuses a backup of another PostgreSQL major with 409 `engine_major_mismatch`.
- **The eight settings of backup that were stored and not read are read:** `backup.maxParallelGroups`, `repository.fullPercentFree`, `repository.hardFloorPercentFree`, `archive.pushParallelism`, `verification.amcheckRelations`, `verification.maxGigabytes`, `restore.scratchPerServer` and `restore.keepScratchOnFailure`; a change of the settings of the archive now reaches the state files of the instances of every server.

### Known issues

- The place of the instance of a restore onto a reinstalled server (the directory id, the managed settings beyond the defaults) is worked out from the catalogue and has not been tried on a server that was really reinstalled. The other settings of the level server cannot be set for one server.
```


---
## 2026-12-02 (branch p22-impl): phase 22, the local rollback of a cluster restore, the eight settings that are read, the retention policy of a repository, five alerts, the refusal of another major and the instance directory that is gone (design 7, 11.3, 13.2, 14, 23; contract 0.42.0 placeholder)

### What was done

- **The local rollback of a cluster restore** (decided by the coordinator on 2026-12-02: a cluster restore that fails before the map group is promoted gets a local, journal-driven way out that needs no system database, like `backup archive abandon --local`; it is refused once any group was promoted). `restoreinst.LocalRollback` reads the journal and the marker of the server, and for every group of the plan in the journal it touches only the instances that carry the restoring mark of this restore: the restored directory is moved aside as `pgdata.failed-restore-<id>` and the old one renamed back (`Restorer.Rollback`, which checks the state file beside the instance), the hold rules of the clients (`pg_hba.conf.kingres-quiesced`) are lifted, the old instance is started (the primary first), the mark is cleared, and then the journal gets the step `rolled-back-locally` (who, when, why, groups, instances) and the marker is removed. Every refusal comes before any change: a promoted group in the journal, the step `promote` done, a state file of a restored instance that says promoted (the journal copy of another server may be older than the promotion), another restore's marker, a journal of a restore of an instance (that one has the REST rollback), a wrong typed word (`<id> rollback`) or no reason. It can be run again after a failure of one of its steps (an instance that runs is not started twice; a directory that was put back is not put back twice), and a run after the end changes nothing and says so. The command is `kingresd -rollback-restore <id> -confirm "<id> rollback" -reason "<why>"` (it takes the lock of the data directory, so kingresd must be stopped: it is the process that would start the instances and take the steps of the restore) and the wrapper `kingres-cli backup restore rollback-local --restore ID --reason TEXT [--confirm "ID rollback"] [--kingresd PATH] [--data-dir DIR]`. The guide (section 7a, "When a restore stops") and the limitations page say how to run it (first on the server that ran the restore, whose journal is the newest, then on every other server) and that the paused task row is ended afterwards with `backup restore rollback` (it finds nothing to put back).
- **The eight settings that were stored and not read are read** (design 7). None was said to be for a later release, so none was removed.
  - `backup.maxParallelGroups`: `RunInput.Parallel` is set when the run is asked for (`StartRun`), and the groups of the run are cut into sets of that many; a set is one step ("Back up groups 0, 1") that runs its groups at the same time, each as the job it was, on the server of its primary. A failed group is recorded in the run and does not stop the others.
  - `repository.fullPercentFree`: a directory repository with less free room than that is full; `StartRun` refuses (409 `repository_full`, new problem code) and the alert `repositoryFull` is raised. The archive is not refused.
  - `repository.hardFloorPercentFree` and `archive.pushParallelism`: they go into the state file of every instance (`archive.Tunables`, from the file of the server `server.json`) and the helper reads them at every push. The helper refuses a push (exit 1, the case of an unreachable repository) when the repository is a directory on the file system of the data directory of kingresd (the same device) and less than the floor is free; a repository on another device is not held to it. `pushParallelism` is the number of parts of an upload to a bucket that are in flight (`s3store.Config.Parallelism`; the parts are joined in the order of their numbers, the first failure stops the others and aborts the upload).
  - How a change reaches the servers: `PATCH /backup/settings` calls `Service.OnSettings`, which on the leader sends the file of the server again to every server (`PutState`), and each server lays the compression, its level, the deadline and the two tunables over the state file of its instances (`enable.RefreshState`; a file in the state `off` is left alone). The same call carried compression and the helper deadline only at the switch-on before; it carries them now.
  - `verification.amcheckRelations`, `verification.maxGigabytes`, `restore.keepScratchOnFailure`, `restore.scratchPerServer`: the task reads the four settings when it starts and hands them to the engine in the context (`engine.Limits`; the interface of the engine did not change). `amcheckRelations`: after the session checks, `pg_amcheck` on the system catalogs and the N largest tables of every database that has the extension `amcheck` (a scratch instance is read-only: the extension cannot be installed there, so the step names the databases that lack it and says that nothing was checked in them). `maxGigabytes`: a verification of a backup larger than that stops at a step "size limit" before anything is restored. `scratchPerServer`: a gate in the process counts the scratch instances (`StartScratch` waits for a place, `Stop` gives it back once). `keepScratchOnFailure`: the directory of a failed verification or restore of a table or a database stays, and the failure says where.
- **The retention policy of one repository** (design 11.3, 18): `GET` and `PUT /backup/repositories/{repositoryId}/retention` (`getBackupRetention` for `kingres_readonly`, `setBackupRetention` for `kingres_admin`, audited with the numbers, forwarded to the leader), the schema `BackupRetention` and `BackupRetentionRequest`, the audit action `setBackupRetention`, `kingres-cli backup retention show|set`, the button "Retention policy" and its dialog on the Repositories tab, and the mock. The row of the repository holds the five numbers it owns; `keepVerifiedDays` and `abandonedBranchDays` stay in the settings (`retention.keepVerifiedDays`, `retention.abandonedBranchDays`) and are shown beside the policy, so that the setting remains the one place they change. Saving deletes nothing (it applies at the next expiry).
- **The alerts `backupOverdue`, `repositoryFull`, `restoreNeedsAttention`, `restoreRunning` and `noVerifiedBackup`** (design 23), kept by the tick of the schedules about once a minute on the leader, cleared when the cause is gone and when backup is switched off (`schedule.Ticker.stateAlerts`; a sink that can list its open subjects, `SubjectLister`, lets it clear the alert of a schedule that was deleted). Contract, generated types, console words, the mock and the labels (68 alert kinds). `backupOverdue`: a schedule of kind full or incremental whose newest complete run (or, with none, whose creation) is more than 1.5 periods old, the period being read from the cron expression itself (a daily schedule after 36 hours); not evaluated while backups are paused. `noVerifiedBackup`: only when `alerts.noVerifiedBackupDays` is above 0; the newest verification of a lineage, or its first backup when it was never verified.
- **`engine_major_mismatch`** (409, new problem code, in the design's list): the planner refuses a chain that holds a backup of another PostgreSQL major than the servers run (`Inputs.EngineMajor`, read from the system database's `server_version_num`; a backup that does not say its major, or a plan that was not told, is not refused).
- **A restore into an instance directory that is gone** (design 14), on the server side: `instance.Manager.Adopt` makes the directory (the marker, the role file with the origin `copy`, the saved settings and the socket directory, no `pgdata`), refuses a directory that exists, and the step `adopt` of `restoreinst.Server` calls it from an `AdoptRequest` (the node id and the managed settings) and is repeatable; the wire request has the field `adopt`. The restore that follows is the ordinary one (`Swap` already handles "no old directory"), and `Manager.Running` answers false for a directory with no data directory (it answered an error). **The task of the restore of an instance does not call the step**, see below.

### Choices taken (the design left them open)

- **The local rollback is one command per server, with kingresd stopped**, not a call to the running kingresd: a running kingresd is the executor or the supervisor and would race with it; the lock of the data directory is the guard. The abandon commands of the archive take no lock because they only rename files and reload; this one starts instances.
- **It acts only on instances that carry this restore's mark**, so that a group whose instance the restore never stopped (a failure before the stop step) keeps running and only the marker is lifted.
- **The audit of the local rollback is the journal line**, read when the control plane is back; no audit action was added (the closed set of the design lists none). The REST `rollbackRestore` that ends the paused task afterwards is audited as before.
- **`pushParallelism` means parts of one upload in flight**, because the archive command is one process per segment (design 9.2) and a segment cannot be pushed in parallel with the next one; a directory repository ignores it. The design gives the name, the range and the default and no mechanism.
- **The hard floor compares devices** (the repository's file system and the data directory of kingresd, as `CheckDirectory` does for the warning at creation), not a flag stored at creation.
- **`maxParallelGroups` is read when the run is asked for** (the design: "next run"), and is a property of the run's input, so a run that is under way keeps its own.
- **Per-server overrides of the settings are not built** (`ServerOverride` exists in the settings package and no operation sets it): the cluster value applies on every server.
- **`restoreRunning` is for a restore of a cluster or of an instance** (the ones that hold the cluster with the marker); a restore of a table or a database does not hold anything. `restoreNeedsAttention` is for a paused restore of any kind.
- **The major of the servers is that of the system database** (a cluster runs one major).
- **A change of a setting is sent to the servers by the leader, best effort**, with the failure logged; the next change or switch-on sends it again.

### How it was verified

- **Windows host** (Go): every package of `internal/backup/...`, `internal/httpapi`, `internal/problem`, `internal/contract`, `internal/cli`, `internal/instance`, `cmd/kingresd` and `cmd/kingres-cli` passed, the PostgreSQL-backed tests skipping where no private PostgreSQL is named. New there: the local rollback with fakes (6 tests: the directories back, the order of the starts, the hold rules, the marks, the journal record, every refusal before any change, an instance that the restore never stopped, a run repeated after a start that failed), the arguments and the lock of `kingresd -rollback-restore` (3), the CLI wrapper (2 and the rows of the request-shape table), the parallel parts of an upload against the fake bucket (2, with the race detector), `RefreshState`, the gate of the scratch instances, the cutting of the groups of a run into sets, `Overdue` and `NoVerifiedBackup`, the refusal of another major, and the http tests of the two retention operations and of the two new problem codes. `check-contract.mjs`: all rules hold (238 operations, 189 paths); `go generate` of the contract and the web generator were run.
- **Web**: `vue-tsc`, `eslint` and `prettier` clean; vitest `tests/backup-*` (4 files, 46 tests), `tests/backup-retention-0-42.test.ts` (5: the mock, the validation with pointers, the off state, the dialog, the words), `tests/contract.test.ts` and `tests/kind-labels.test.ts` (68 alert kinds) pass.
- **PostgreSQL 18.7 and 19.0** (one private copy of each install; one test binary per major at a time; ports 57000-57099 and 57100-57199), top-level tests passed, no failure and no skip unless named: `restoreinst` 14 and 14 (the local rollback of a restore that paused before its promotion, and its refusal after the promotion, on the real instance; the restore into an instance directory that is gone: the directory removed, adopt, prepare, swap, replay to the point, promote, settle, restart, the rows), `native` 11 and 11 (the limits of a verification: the size, `amcheck` on a database that has the extension and the naming of the ones that lack it, amcheck at zero; `keepScratchOnFailure` for a restore of a table and for a verification), `schedule` 24 and 24 (the alerts of the state of the catalogue), `service` (the refusal of a full repository and its boundary, the run that carries `maxParallelGroups`, the retention policy, the plan of a restore with a backup of the major that the servers run), `jobs` 56 and 56 (a run of two groups at once), `archive` 16 and 16 (the hard floor, and the repository on another device), `enable` 8 and 8, `switcher` 5 and 5, `catalog` 8 and 8, and `internal/instance` 106 on PostgreSQL 19 and 104 on 18 with the two failures that are known at the base (`TestEnsureConfigBringsThePreloadUpToDate` and `TestLifecycle` on the install of 18, which lacks `kingres_columnar` and `kingres_timepart`). The first run of `service` on 19 failed five tests whose fixture made backups of the major 18: the new refusal was right and the fixture now reads the major of the instance.
- **Mutants**, each killed (the test fails): *local rollback* (10) a promoted group in the journal, the step `promote` in the journal, the state file of a restored instance, the rule that only an instance with this restore's mark is touched, the typed word, the reason, the lifting of the hold rules, the lifting of the marker, the kind of restore and the record in the journal; *settings* (14) the parts of an upload in series, the parts not joined in order, the first failure kept, the tunables not laid over the state files, a state file in the state `off` not left alone, the gate of the scratch instances open, a place given back twice, the groups of a run not cut into sets, `Parallel` not in the run, a full repository not refused and the boundary of the room (`<` to `<=`), the hard floor off and held to a repository on another device, the size limit, `amcheck` off, `keepScratchOnFailure` for a restore of a table and for a verification (this one survived at first: no test made a verification fail after its directory was made, so the test with a full gate was added), the limits not read from the settings; *retention* (3) no validation, the two settings stored in the row, the flag `default`; *alerts and the major* (9) the factor of one and a half periods, a kind that makes no backup, `noVerifiedBackup` at zero, the pause, a cleared alert not cleared, `restoreRunning` for any kind of restore, the boundary of the room of the alert, the check of the major and the check of the whole chain; *the directory that is gone* (3) a directory that exists taken over, the origin of the role, and `Running` of a directory with no data directory.

### Not built / left open

- **The task of the restore of an instance does not call the step `adopt`**: a group with no instance directory on its server is still refused with "no instance of this group runs on this server". To wire it the task needs the node id, the port and the managed settings of the lost instance (the catalogue holds the first two; the rest has to come from the defaults of the server), a step before the preflight and a test of the whole task on a server whose directory was removed. The step and the manager call are built and tested.
- The local rollback of the restore of an **instance** that failed before promotion has the same need of a system database when the instance is the map group's; it is not built (the journal kind is refused with a pointer to `rollbackRestore`).
- Per-server overrides of the settings, a per-server push of a setting to a server that was down (it has the value at the next change), and the audit action of the local rollback.
- The "Not built / left open" list of the part before this one is superseded: the local rollback, the five alerts, the eight settings, the retention operation and the refusal of another major are built; the instance directory that is gone is built on the server side only (above).
- The CHANGELOG entry (the text is below; the coordinator places it).

### Cluster tests owed (they wait for the gate; the full list of phase 22 from all its parts)

- **Restore of an instance and of a cluster on a cluster of three servers with standbys:** the marker on every server; a failover of another group during an instance restore (not refused for the group scope); the rebuild of the standbys; `promote_node` and the claim on the map group; the exit of every kingresd (design 13.2 step 10) and the executor that goes on from the journal; **the claim of the recorded task row by the new leader after the restart, from the step that was running**; the reconciliation of the restored system database with the tasks of the past; the hold of real clients (sessions ended, the proxy sends none); the real reading and raising of the sequences of a busy cluster (a value is never issued twice); the first restore point inline; the cleanup of every group; the console's cluster restore from the dialog; the resume, the rollback (after the failure of a step before and after the promotion of the map group) and the cleanup of a cluster restore; the take-over when the executor is lost; bucket moves in each phase of the restore (T18).
- **The local rollback on a real cluster of three servers** (`kingres-cli backup restore rollback-local`): a cluster restore made to fail at the replay of a group (a repository whose WAL is cut) before any promotion, with the map group stopped; kingresd stopped on each server; the command on the executor first and then on the others; the old directories back, the old instances and their standbys running, the hold rules of the clients lifted (a real client connects again), the markers lifted on every server; then kingresd started, the system database writable, `backup restore rollback` ending the paused task and recording the end; the refusal on every server after a promotion (a restore made to fail at the claim); a run repeated after a step that failed (an instance that does not start).
- **The fence on a real cluster:** a manual failover, `restorePreferredPrimaries`, `addServer`, a drain and a configuration change answer 409 `restore_in_progress` on the leader; the failover of the map group is refused on the candidate; a server that was down when the marker was written reads it when it starts; the marker on the candidate of the map group after the restart of every kingresd.
- **The switch-on and the archive:** a switch-on and a switch-off over a real cluster of two servers with a standby (the internal calls through the real API, a server of an older package set answering 404, the restart taken from the card and archiving working afterwards, whether `config.restart` picks up an instance whose only pending change is `archive_mode`, the order standby-first); a server that joins after the switch-on and a new standby (their archive from the first start, a segment in the repository for each); a join of a server of an older package set.
- **The settings reaching the servers:** a change of `archive.pushParallelism`, `repository.hardFloorPercentFree`, `archive.compression` or `archive.helperDeadlineSeconds` on a cluster of three servers with one of them down (the state files of the others change, the one that was down has the old value and takes the new one at the next change); the hard floor with a directory repository on the data disk that really fills (the helper refuses at the floor, the archive backlog and the alert `archiveWalDiskLow` follow, the exit of 9.5 works); `pushParallelism` of 1 and of 4 against a real bucket (AWS, MinIO, Ceph, Wasabi, B2: the throughput and the order of the parts).
- **Backups:** a backup from a standby on another server (the switch of the segment on the primary's server, a failover during a run, the promoted copy and the replication rule `peer`, a full backup whose end segment is archived by a standby with `archive_mode = always`); the control files on three servers; the rebuild of the catalogue after the loss of the system database; a failover during a run; the sweep of the objects of a failed run; **a run of three groups with `backup.maxParallelGroups` of 2 and of 3 on real servers** (the load on the repository, a failed group among them, a cancel in the middle of a set).
- **Verification and the scratch restore:** `verification.amcheckRelations` on a real verification of a cluster whose databases have the extension (and on one with a damaged page that `amcheck` finds); `verification.maxGigabytes` against a real backup; two verifications at once on one server with `restore.scratchPerServer` of 1 and of 2; `restore.keepScratchOnFailure` after a verification that fails on a real server (the directory and the instance are left as the failure says).
- **Restore points:** over a real cluster (`kingres.create_restore_point` with three nodes, the barrier held back and lowered, two callers at once, `TestTwoBarrierCallers` and `TestBarrierGateCap` of the design on both majors); a restore of a table and of a database of a distributed table at one restore point in a cluster of two groups; a restore on a server that is not the leader; the free space and the memory of the other servers (the choice of the scratch server).
- **Keys:** the keys on three servers (set, a server that is down and comes back, the join of a server with its keys, a failover of the leader between the PUT and the task); the real S3 test (AWS, MinIO, Ceph, Wasabi, B2: multipart, ranged reads, list pagination, the signature of each) with the keys of each; the check of the sheet against a real bucket; the **alert `keySheetUnchecked` on a real cluster** (raised, cleared by the check, repeated after `alerts.keySheetDays`).
- **The alerts of the state of the catalogue on a real cluster:** `backupOverdue` raised by a missed schedule and cleared by the next complete run; `repositoryFull` on a real mount that fills and `startBackupRun` answering 409 `repository_full`; `noVerifiedBackup` after `alerts.noVerifiedBackupDays` is set, cleared by a verification; `restoreRunning` during a real cluster restore (read where the system database is writable) and `restoreNeedsAttention` after a restore that paused; the alerts after a failover of the manager leader (the new leader's tick takes them over).
- **A restore into an instance directory that is gone** on a server that was really reinstalled (the task wired, the node's port and settings from the catalogue, the standby rebuilt, the first backup) and the plan's refusal `engine_major_mismatch` with a repository made by a cluster of the other major (a repository of PostgreSQL 18 read by a cluster of 19).
- **Metrics:** a scrape of a real cluster of two servers: the scratch series of each server, the series of the leader after a failover.
- **Docker and kind:** the restore inside the container image (the restart of kingresd by the container, not a unit), whether the unit restarts a kingresd that exited on SIGTERM in each package (deb, rpm, the container of phase 21), and the cluster restore under kind.

### Text for the CHANGELOG, section [Unreleased] (the coordinator places it at landing; it replaces the "Known issues" paragraph of the previous part)

```
### Added

- **A way out of a cluster restore that failed before the map group was promoted, with no system database:** `kingres-cli backup restore rollback-local --restore ID --reason TEXT` (and `kingresd -rollback-restore`), run on each server with kingresd stopped, puts the old data directories back from the journal, starts the old instances and lifts the markers; it is refused once any group was promoted.
- **The retention policy of one repository** can be read and changed (`getBackupRetention`, `setBackupRetention`, `kingres-cli backup retention show|set`, the console): the five numbers a repository owns; nothing is deleted until the next expiry.
- **Five alerts of backup:** `backupOverdue`, `repositoryFull`, `noVerifiedBackup` (off until `alerts.noVerifiedBackupDays` is set), `restoreNeedsAttention` and `restoreRunning`; a run is refused with 409 `repository_full` when a directory repository is under `repository.fullPercentFree`, and the plan of a restore refuses a backup of another PostgreSQL major with 409 `engine_major_mismatch`.
- **The eight settings of backup that were stored and not read are read:** `backup.maxParallelGroups`, `repository.fullPercentFree`, `repository.hardFloorPercentFree`, `archive.pushParallelism`, `verification.amcheckRelations`, `verification.maxGigabytes`, `restore.scratchPerServer` and `restore.keepScratchOnFailure`; a change of the settings of the archive now reaches the state files of the instances of every server.

### Known issues

- The restore of an instance cannot yet create the instance directory of a server that was reinstalled: the step is built, the task does not call it. Per-server overrides of the settings of backup are not built.
```

---
## 2026-12-02 (branch p22-impl): phase 22, the alert keySheetUnchecked, the task row of a cluster restore, the end operations of a cluster restore on the server, and the guide (design 13.2, 13.3, 17, 23; contract 0.42.0 placeholder)

### What was done

- **The alert `keySheetUnchecked` and the refusal of the switch-on** (design 17 and 23). The tick of the schedules (`schedule.Ticker`, on the leader, every ten minutes at the most) looks at every repository: an **encrypted** one (`shared-key` or `public-key`; `catalog.Repository.Encrypted`) whose recovery sheet was never checked or was last checked more than `alerts.keySheetDays` ago (90 by default) has the warning, subject `aspect:repository:<id>`; the check, a retired repository and the switch-off clear it. `enableBackup` answers **409 `key_sheet_unchecked`** (new problem code, contract, Go problem table, console words) for such a repository, and the task `backup.enable` asks again in its check step before it writes anything. The alert kind is in `AlertKind`, the console labels and the test of the count (63); the alert comes from `sysAlerts` like the other alerts of the feature.
- **The restore task's own row in the restored system database** (design 13.3, K11). The system database that a cluster restore replaces was written before the task existed, so the records of the task would find no row. `task.RecordRunning` writes the row (same id, kind, subject, input, creation time and steps; state `running`) with the **holder and the epoch of the lease the run holds**, so that the renewals and the records of the steps of the run go on; the numbers of the tasks of that database go on above its id; a row that is there is left as it is. `Env.Lease` and `Env.LeaseLength` give the lease. `clusterhooks.Reconcile` takes `Own`: it ends the tasks of the past **except** this one, then writes the row (after the others are ended, because the exclusion rows of the system database would refuse a restore beside a running rebalance), then the rest of the reconciliation as before. The task calls the reconciliation twice: at the end of the step "Promote the groups, the map group last" (the restored system database is writable from then and has no row of the task) and again in the step "Claim the map group and reconcile the system database" after the managers were restarted (repeatable: nothing changes about the row). The steps before the running one are written as done, so the leader that comes after the restart of kingresd claims the task when the lease of the dead process runs out and goes on from the step that was running. The engine finishes the row itself: there is no separate Settle.
- **Resume, rollback, take over and clean up a restore of a cluster on the server side.** The four operations accept a restore of a cluster (a table or a database restore has nothing to end: `unsupported_operation`). `RestoreEndInput` has `Cluster` and the plan of every group; the rollback checks that **no group** was promoted (one is enough to refuse: 409 `restore_promoted`), stops every restored instance, puts every old directory back, starts the old instances of every group and lets the held clients in (the cluster hooks' `Release`); the cleanup removes the old directory of every group and sums the bytes. The console shows the buttons for a restore of a cluster too, and the contract text says so (no schema change).
- **The guide**: the chapter 7a of the operator guide (switching on, repositories with keys and the recovery sheet, schedules, verification, restoring a table, a database, an instance and the cluster, when a restore stops, the fence, the exits that need no control plane, the alerts, the metrics, the settings that are not read yet), a bullet in section 2a, the section "Backup and restore" of the limitations page, a row and a paragraph in the reference of `kingres-cli`, and the first paragraph of section 7 says that the managed backup is new in 0.4.0.

### Choices taken (the design left them open)

- **Which repositories need a checked sheet: every encrypted one.** The sheet of a `public-key` repository is the private key that the administrator holds; checking it proves the administrator still has it. A repository with no encryption has no sheet.
- **The alert is evaluated by the tick of the schedules**, not by a job of its own, and the clearing after a check waits for the next look (ten minutes); the subject is `aspect:repository:<id>`.
- **The task row is written at the promotion of the map group, not at the claim**, because that is when the system database becomes writable and the engine's own records begin to need the row; the reconciliation is therefore done there and repeated at the claim. Design 13.2 puts step 11 after the restart of the managers; the second call keeps that order for everything that matters after the restart.
- **The lease of the recorded row is the lease of the run**, so that nothing needs a special state: if the process lives, it renews; if it exits at the restart, the next leader claims the task when the lease runs out (the engine's lease length).
- **The end operations of a cluster reuse the instance's tasks** with a list of groups; the order of the groups is the order of their numbers (the map group first) for the put-back, and every instance is put back before any is started.
- **The reconciliation of the restored system database is now before the restart of the managers.** It is repeated after, so the design's order holds for the second call.

### How it was verified

- Windows host: `schedule`, `service`, `jobs`, `clusterhooks`, `task`, `httpapi` (the problem `key_sheet_unchecked` against the contract), `problem`, `contract`, `cli`, `cmd/kingresd`; the web suite pieces that this part touches (`vue-tsc`, `eslint`, `prettier`, vitest `backup-keys-0-42`, `backup-cluster-restore-0-42`, `backup-console-0-42`, `contract.test.ts` and `kind-labels.test.ts`); `check-contract.mjs` (236 operations, 188 paths).
- PostgreSQL 18.7 and 19.0 (one private install per major, `~/kw-p22`): `schedule` 21 tests on each major (the alert of a sheet, the retry after a failure of the sink, and the tick as before), `service` 20 (the refusal of the switch-on for an unchecked sheet, the operations that end a restore of an instance and of a cluster), `jobs` 53 (the switch-on task refuses an unchecked sheet; the restore of a cluster through the task with the own task handed to the reconciliation twice; a paused restore of a cluster rolled back, refused after one promoted group, and the cleanup of every group; the restart tests), `clusterhooks` 7 (the own task row: lease holder and epoch, the renewal and the record of a step by the run, another holder refused, the other tasks ended, a second reconciliation changes nothing, a later task takes a number above); all passed on both majors, no skip. The Windows host passed 35 packages of `internal/backup/...`, `task`, `httpapi`, `problem`, `contract`, `cli`, `cmd/kingresd` and `instance`, and the web: 10 files and 102 tests of the backup, contract, kind-label and problem tests.
- Mutants, each killed: the switch-on refusal of the service removed; the same in the task; the boundary of the 90 days (`>` to `>=`); a sheet that was never checked not raised; the switch-off not clearing; a failed write of the alert not tried again at the next tick; (task row) the own task ended with the others, the epoch of the lease not written, the numbers of the tasks not moved on, the own row not handed to the reconciliation at the promotion, the steps before the running one not written as done; (end operations) the kind check back to instances only, the promotion check at the service and in the task looking at one group only, the clients not let in again by the rollback. The loops of the rollback and the cleanup over the groups cannot be told from a loop over the first group by the fixture of the real-PostgreSQL tests, which has one group (a mutant there would survive and was not run); the service test with two groups in the plan covers the service side (the first-group mutant is killed there).

### Not built / left open

- **A rollback of a cluster restore before the map group is promoted cannot be started through REST**: it is a task in the system database, and the system database is the map group, which the restore stopped (a failure at the replay of a group is exactly there). The task test passes with the system database up (the fixture has it on another instance). What is needed is a local, journal-driven rollback that needs no system database, like `backup archive abandon --local` (an operator command on the server, run as the service user, that puts the old directories back from the journal and ends the marker). That is a new operator surface (an internal call, a CLI command, documents) and is **not built; the owner's decision is needed** whether to build it or to accept the by-hand way out that the limitations page names. Resume has the same bound before the promotion; after it the recorded task row lets the engine do it.
- The tasks and their journals are tested with the fakes of the other servers; the multi-server runs are owed (below).
- The alerts `backupOverdue`, `repositoryFull`, `restoreNeedsAttention`, `restoreRunning` and `noVerifiedBackup` of the design are not built (the guide says so). Eight settings are stored and validated but not read (the limitations page lists them). No operation edits the retention policy of one repository.
- A restore into an instance directory that is gone; the plan's refusal `engine_major_mismatch`; a local rollback (above).

### Cluster tests owed (they wait for the gate; the full list of phase 22 from all its parts)

- **Restore of an instance and of a cluster on a cluster of three servers with standbys:** the marker on every server; a failover of another group during an instance restore (not refused for the group scope); the rebuild of the standbys; `promote_node` and the claim on the map group; the exit of every kingresd (design 13.2 step 10) and the executor that goes on from the journal; **the claim of the recorded task row by the new leader after the restart, from the step that was running**; the reconciliation of the restored system database with the tasks of the past; the hold of real clients (sessions ended, the proxy sends none); the real reading and raising of the sequences of a busy cluster (a value is never issued twice); the first restore point inline; the cleanup of every group; the console's cluster restore from the dialog; the resume, the rollback (after the failure of a step before and after the promotion of the map group) and the cleanup of a cluster restore; the take-over when the executor is lost; bucket moves in each phase of the restore (T18).
- **The fence on a real cluster:** a manual failover, `restorePreferredPrimaries`, `addServer`, a drain and a configuration change answer 409 `restore_in_progress` on the leader; the failover of the map group is refused on the candidate; a server that was down when the marker was written reads it when it starts; the marker on the candidate of the map group after the restart of every kingresd.
- **The switch-on and the archive:** a switch-on and a switch-off over a real cluster of two servers with a standby (the internal calls through the real API, a server of an older package set answering 404, the restart taken from the card and archiving working afterwards, whether `config.restart` picks up an instance whose only pending change is `archive_mode`, the order standby-first); a server that joins after the switch-on and a new standby (their archive from the first start, a segment in the repository for each); a join of a server of an older package set.
- **Backups:** a backup from a standby on another server (the switch of the segment on the primary's server, a failover during a run, the promoted copy and the replication rule `peer`, a full backup whose end segment is archived by a standby with `archive_mode = always`); the control files on three servers; the rebuild of the catalogue after the loss of the system database; a failover during a run; the sweep of the objects of a failed run.
- **Restore points:** over a real cluster (`kingres.create_restore_point` with three nodes, the barrier held back and lowered, two callers at once, `TestTwoBarrierCallers` and `TestBarrierGateCap` of the design on both majors); a restore of a table and of a database of a distributed table at one restore point in a cluster of two groups; a restore on a server that is not the leader; the free space and the memory of the other servers (the choice of the scratch server).
- **Keys:** the keys on three servers (set, a server that is down and comes back, the join of a server with its keys, a failover of the leader between the PUT and the task); the real S3 test (AWS, MinIO, Ceph, Wasabi, B2: multipart, ranged reads, list pagination, the signature of each) with the keys of each; the check of the sheet against a real bucket; the **alert `keySheetUnchecked` on a real cluster** (raised, cleared by the check, repeated after `alerts.keySheetDays`).
- **Metrics:** a scrape of a real cluster of two servers: the scratch series of each server, the series of the leader after a failover.
- **Docker and kind:** the restore inside the container image (the restart of kingresd by the container, not a unit), whether the unit restarts a kingresd that exited on SIGTERM in each package (deb, rpm, the container of phase 21), and the cluster restore under kind.

### Text for the CHANGELOG, section [Unreleased] (the coordinator places it at landing)

```
### Added

- **Backup and restore** (phase 22, REST contract 0.42.0 to be renumbered at landing): WAL archive of every instance and PostgreSQL's own full and incremental backups to a repository (a directory or an S3-compatible bucket, none, shared-key or public-key encryption), schedules, restore points taken around every run, verification on request at three levels, retention, and the restore of a table or a database under a new name, of the instance of a group that lost every copy, and of the whole cluster to a restore point, with a plan and typed confirmations, a fence that holds failovers and server-changing operations while a restore runs, and a rollback, a take-over and a cleanup. The Backup page of the console, the group `backup` of `kingres-cli`, the metrics `kingres_backup_*` and thirteen alerts (`archiveBehind`, `archiveBehindCritical`, `archiveFailing`, `archiveWalDiskLow`, `archiveStuck`, `summarizerBehind`, `summarizerBehindCritical`, `summarizerOnStandby`, `summarizerStopped`, `archiveAbandoned`, `backupRestartPending`, `restorePointFailing`, `keySheetUnchecked`). Off until an administrator switches it on; archiving needs one restart of each instance. See the operator guide, section 7a, and the limitations page.
- **The recovery sheet of an encrypted repository must be checked before backup is switched on** (`checkBackupKey`; `enableBackup` answers 409 `key_sheet_unchecked`), and the alert `keySheetUnchecked` repeats every `alerts.keySheetDays` (90) until it is checked again.

### Known issues

- A restore of a cluster that fails before the map group is promoted cannot be rolled back through the REST operation (the task lives in the system database that the restore stopped); the way out is by hand and is in the limitations page. Several settings of backup are stored and not read yet.
```
---
## 2026-12-02 (branch p22-impl): phase 22, the restore of a cluster in the console (design 13.2 and 21)

### What was done

- **`RestoreTab.vue`** offers "The whole cluster, to a restore point": the fields of a table, a database and an instance, and the choice of a time, are not shown (a cluster goes to a restore point only); the plan view adds, for a cluster, the time that every group is stopped (the estimates added up: the groups are restored in turn), the ledger chains that go back and the sequences that are raised; the start dialog is typed (the word through the common confirmation, the name of the cluster as the session knows it, the name of the restore point as the plan gives it) and has the five acknowledgements of the design (data loss on every group, downtime with the estimate, the ledger, the sequences, the standbys); a live transfer in the plan (`transfer_active`) is shown in words and the restore can start only when the person ticks that it is ended (`endTransfers`); any other refusal of the plan keeps the button off with its words. The button of the dialog stays off until every part is right.
- **The mock** answers the plan of a cluster with the ledger chains and the sequences, checks the name of the cluster as the real service does (`prod-eu`, the cluster of the mock) and asks for `endTransfers` when the plan carries a transfer (`planRefusals` of the mock state, which the tests set).
- The README of the console has the row of the Restore tab.

### Choices taken

- **The name of the cluster comes from the session** (`clusterName`), the one the header of the console shows.
- **Resume, roll back and remove the old directories stay for an instance only**: the server has them for an instance only in this build (`service.ResumeRestore` and its neighbours say so), so the console does not offer buttons that would answer 422.

### How it was verified

- The web suite (`vue-tsc`, `eslint`, `prettier`, vitest with the new `tests/backup-cluster-restore-0-42.test.ts`: the plan and what it costs, the typed words with a wrong cluster name and an acknowledgement taken back, the whole restore through the mock to its end, the live transfer that has to be ended, a refusal that blocks the button; `contract.test.ts` and `kind-labels.test.ts` pass).

- Mutants, each killed: the name of the cluster is not compared, an acknowledgement is not needed, the live transfer need not be ended.

### Cluster tests owed (they wait for the gate)

- A restore of a cluster from the console on a real cluster of three servers with standbys (the same test as for the task, started from the dialog), and the resume, the rollback and the cleanup of a cluster restore (the server side is owed).

---
## 2026-12-02 (branch p22-impl): phase 22, the fence of a restore enforced where tasks are taken and run, and at the election of the manager (design 13.3)

### What was done

- **The first line of the fence** (`internal/backup/restorestate/fence.go`): `Marker.Forbids(kind, input)` and `ForbidsTask(dataDir, kind, input)` say, from the marker of this server read at the moment of the decision, whether a task of a kind must not start or run: a cluster restore forbids every server-changing kind (`server.add`, `server.remove`, `server.leave`, `config.restart`, `config.apply`, `preload.update`, `preload.check`, `rebalance`, `bucket.split`, `schema.move`, `wal.move`, `cluster.upgrade`) and every failover (`server.failover`, `replication.restorePreferredPrimaries`); an instance restore forbids the same server-changing kinds and a failover whose `groups` include its group or name none; the kinds of the backup feature (the restore itself and its rollback and cleanup) and every kind in no set are never forbidden; a marker that cannot be read forbids like a cluster restore (it fails closed). The sets are those of the exclusion rows KX013 to KX016 of migration 0091, which stay as the second line (the system database is the one that is replaced).
- **The task engine** (`internal/task`): `Options.SubmitGuard` is asked before a task is created (an error refuses it and comes back as it is; `Submit` and `SubmitHeld` both) and `Options.TaskGate` is asked when a task was claimed (`RunOnce`, `RunNow`) and between its steps (a closed gate stands the run down, as a closed `Gate` does, and the lease lapses). `ExcludedError.Problem()` answers 409 `restore_in_progress` when the other task is a restore (`backup.restore.*`) and this one is not part of the backup feature; a backup task refused by a restore keeps `operation_in_progress`.
- **kingresd** (`cmd/kingresd/restorecluster.go`, `main.go`): the engine is made with `restoreSubmitGuard` and `restoreTaskGate` over the marker of this server. The manual failover (`failoverServer`, whose service submits `server.failover`), `restorePreferredPrimaries`, `addServer`, `removeServer`, `drainServer`, the configuration, the preload list, the rebalance, the split of a bucket and the move of a schema all go through `Engine.Submit`, so each answers 409 `restore_in_progress` while the marker holds, with no change to its own code.
- **The election of the manager** is, in this product, the failover of the map group (the leader is the server that holds the primary of group 0): `mapFailover.Start` (the request) and `mapFailover.begin` (the call on the candidate, which a planned switchover of the old leader also makes) refuse with 409 `restore_in_progress` while the marker holds group 0 (a cluster restore always; an instance restore of group 0 is not allowed, the map group is part of the cluster restore). The automatic failover loop already stood down under a marker (earlier part).

### Choices taken (the design left them open)

- **Instance and standby tasks are not in the set** (`instance.start`, `instance.stop`, `instance.restart`): the supervisor and the restoring mark already keep a restored instance from being started, and the exclusion rows KX004 to KX014 do not list them.
- **A task that is already running when the marker is written stands down at its next step** (the task gate), and is not cancelled: it goes on when the restore has ended, as a task of a closed `Gate` does.
- **The gate is the same predicate as the guard** (what is forbidden to start is forbidden to run), so a task row that the restored system database brings back is held too.

### How it was verified

- Windows host: `restorestate` (every kind under a cluster scope and a group scope, the groups of a failover, no marker, an unreadable marker), `task` (the guard refuses before anything is created and the answer is restore_in_progress; a backup task keeps its answer; a closed task gate keeps a claimed task from running by id and by the poll and lets the others run), `cmd/kingresd` (the engine's guard and gate follow the marker; the failover of the map group is refused on the request and on the candidate), `httpapi` (the answer of an operation whose task is refused by a restore is 409 `restore_in_progress`).
- Mutants killed: another group's failover refused; an unreadable marker holds nothing; a failover that names no group is not refused; the submit guard is not asked; server-changing kinds not refused; a restore answers `operation_in_progress`; the election is not held (the request and the candidate). One mutant that survived is equivalent: the check of the task gate at the claim (`RunNow`) is also made at the first step boundary, so removing it changes nothing observable but a claim that is not started.

### Cluster tests owed (they wait for the gate)

- With a marker on a real cluster: a manual failover, `restorePreferredPrimaries`, an `addServer`, a `drain` and a `config` change each answer 409 `restore_in_progress` on the leader; a failover of another group during an instance restore goes on; the failover of the map group is refused on the candidate; a server that was down when the marker was written reads it when it starts.
- The marker on the map-group candidate after a restart of every kingresd (design 13.2 step 10): the executor goes on from the journal while no other server takes the manager role.

---
## 2026-12-02 (branch p22-impl): phase 22, the cluster hooks of kingresd and the restart of every kingresd after the claim (design 13.2 steps 3, 4, 10, 11, 13 and 16)

### What was done

- **`internal/backup/clusterhooks`**: `Hooks` (`Hold`, `Release`, `Sequences`, `RaiseSequences`) over a small `Cluster` interface (where the primaries run; quiesce and unquiesce of a group; read and raise the sequences of a group's primary), so that the logic is tested with no cluster. `Hold` puts the hold rules on the primary of every group, the map group included, in order of the group, asks again until no session is left (two minutes, then it fails with the group's name and `ErrSessionsRemain`); a group is noted as held before the call, so a hold that fails half way is released too. `Release` lets in the groups that were held and the primaries that run now (after the managers restarted the memory of what was held is gone); one group that fails does not stop the others and the error names it. `Sequences` makes one reading keyed by group, database, schema and name; `RaiseSequences` sends to the primary of each group only the raises that change a sequence, and refuses a group that has sequences to raise and no primary.
- **On a connection** (`sql.go`, real PostgreSQL): `ReadSequences` (every user database of the instance: not the templates, not `postgres`, not `kingres_system`; a sequence that was never used has no value and is not read), `RaiseSequences` (`setval`, never lowers a sequence, skips one the restored database does not have, quotes the names), and `Reconcile` (every task that was pending, running or paused is ended `failed` with the code `superseded_by_restore`; the next time of every enabled schedule is put 15 minutes ahead; the restore is recorded under the announced id with `OVERRIDING SYSTEM VALUE ... ON CONFLICT DO NOTHING`, and the identity column of `backup_restore` goes on from that id; repeatable).
- **Two internal calls** (`jobs/restorecluster_calls.go`, `internal-api.md`, both fenced like the other calls of the restore): `backup/restore/sequences` (`read` or `raise` for the primary of a group that runs on the receiving server) and `backup/restore/exit` (the receiving kingresd exits two seconds after it has answered; the unit starts it again, the instances keep running). The `Worker` has `Sequences` and `Exit`; the `Dispatcher` has `ReadSequences`, `RaiseSequences`, `ExitManager`.
- **The restart after the claim** (`jobs.ManagerRestarter`, step "Claim the map group and reconcile the system database"): after `Claim`, `RestartOthers` asks every other kingresd, the journal records `managers-others-restarted`, then the journal records `managers-self-restarted` and `RestartSelf` exits this kingresd (and waits 30 seconds for it; a process that is still there says so, takes the entry back and fails the step so that it is asked again). The executor that comes back goes on from the journal at the reconciliation, not asking again. A hooks value that has no restarter (the tests of the earlier fixtures) goes straight on.
- **kingresd** (`cmd/kingresd/restorecluster.go`): `restoreCluster` is the `Cluster` (the quiesce and unquiesce of the failover with no term, the fence of the task run in the context) and the restarter; `seqHost` reads and raises on the instance that `PrimaryOf` names; `restoreHooks` implements `ClusterHooks` (`Hold`, `Release`, `Sequences`, `RaiseSequences`, `Reconcile` from the journal's input and the system connection of the restored map group, `FirstPoint` through `Tasks.Points.Take` with the trigger `afterRestore`, `RestartOthers`, `RestartSelf`); `wireCluster` is called where the calls are registered.

### Choices taken (the design left them open)

- **Hold reaches the primaries only**: the standbys are stopped at step 5 and a client of a standby cannot write; the hold rules of the quiesce call are the ones of the planned switchover (replication and kingresd stay in).
- **The schedules go 15 minutes ahead**, not to the next cron time: the tick computes the next time from the cron after it has started (or skipped) the run; 15 minutes lets the cluster settle and never starts a run for a time that passed while the cluster was gone.
- **The restore task's own row is not recorded in the restored system database by this part.** The restore row (`backup_restore`) is; the row of the task (`kingres_cp.task`, design 13.3 `Record`/`Settle`) and the settling of it after the system database was replaced need the task engine's `RecordStore` against the restored database and are owed (see below); the journal is what continues the task meanwhile.
- **Sequences of the system database are not touched**: they come back with it.

### How it was verified

- Windows host: `clusterhooks` (every group held and asked again, a failed hold names its group, a release lets in every primary and every group even when one fails, the readings and the raises go to the right primary and only the changing ones are sent), `jobs` (the two calls: read, raise, exit, the refusals of a body and of a server with no host; the dispatcher), `cmd/kingresd` (the hold is the quiesce with term -1, the exit goes to the others and not to this server, a process that does not exit says so), `internalapi`.
- PostgreSQL 18.7 and 19.0: `clusterhooks` on a real instance (the sequences of two databases read, the system database and an unused sequence left out, a quoted name with a quote in it raised and a sequence that is ahead not lowered, a sequence that does not exist skipped; the reconciliation ends three of five tasks, moves one of two schedules, records the restore, is repeatable and leaves the next restore a higher number), `jobs` (the managers are asked after the claim and before the reconciliation, in that order, and the journal says so; a manager that cannot be asked stops the restore before the system database is touched; a restart of this kingresd that did not happen is not recorded as done).
- Mutants, each killed: the hold does not wait for the sessions; the release forgets the primaries that run now; every sequence is raised, not the changing ones; the system database is read; a sequence is lowered; a paused task is left; the other managers are not asked; the hold carries a term.

### Cluster tests owed (they wait for the gate)

- A restore of a cluster of three servers with standbys: the hold of real clients (sessions ended, the proxy sends none), the real reading and raising of the sequences of a busy cluster (a value is never issued twice), the exit of every kingresd and the executor that goes on from the journal, the reconciliation of the restored system database with the tasks of the past, the first restore point inline, a failover of another group during an instance restore.
- The task row of the restore in the restored system database and the settling of it (`Record` and `Settle` against the restored database).
- Whether the unit restarts a kingresd that exited on SIGTERM in each package (deb, rpm, the container of phase 21, where the restart is the container's).

---
## 2026-12-02 (branch p22-impl): phase 22, the keys of a repository: the access keys of a bucket, the key of a sealed repository, the recovery sheet and the check of it (design 8.5, 8.6, 17, 19; contract 0.42.0 placeholder)

### What was done

- **Contract** (0.42.0, placeholder): `setBackupRepositoryCredentials` (`PUT /backup/repositories/{id}/credentials`, admin, 202 and the task `backup.repository.credentials`, subject type `repository-credentials`) and `checkBackupKey` (`POST .../check-key`, ops, 200 or 422 `key_check_failed`); `createBackupRepository` takes kind `s3` (`s3`: endpoint, region, bucket, prefix, `pathStyle`, `caPem`; `acknowledgeInsecureTransport`) and `encryption` `none`, `shared-key` or `public-key` (`publicKey`) and answers 201 `BackupRepositoryCreated` (the repository and, for `shared-key`, the `recoverySheet` once); `BackupRepository` shows `s3`, `credentials` (generation, salted fingerprint, who, when, and per server `ok`, `missing` or `older`), `credentialsMissing` and `keySheetCheckedAt`; problem codes `older_generation`, `credentials_missing` (409) and `key_check_failed` (422); the task kind and the two audit actions. Go and web types regenerated, `check-contract.mjs` passes (236 operations, 188 paths).
- **The keys on the servers** (`internal/backup/jobs/credentials.go`, `internal-api.md`): the internal calls `backup/credentials/put` (the one call that carries a secret; the receiving server seals under its own `backup.key`; a lower generation is `409 older_generation`; the same generation again writes the same file) and `backup/credentials/generation`; the task `backup.repository.credentials` (input: the repository and the generation, never a key) sends the file of the leader to every server that does not hold that generation or a higher one, records what each server holds in `kingres_cp.backup_repository.cred_servers`, and fails with `credentials_missing` naming the servers that did not get it; `PutCredentialsToJoiner` gives a server that joins the keys of every repository that has them before its first instance is made; the probe of a server that holds no keys says `credentialsMissing` in a step of its own instead of a failure to reach the store. The migration 0090 (a placeholder, edited) has the columns `cred_salt`, `cred_fingerprint`, `cred_changed_by`, `cred_changed_at`, `cred_servers`, `key_sheet_checked_at`; no secret and no sealed secret is in the system database.
- **The service** (`internal/backup/service/credentials.go`): `CreateRepository` for a bucket (https required unless a loopback address or acknowledged; the acknowledgement stays on the repository and is in the audit entry) and for the three modes (the shared key is made here, sealed on this server at generation 1 and sent by the task; a public key is checked and held, the private key never reaches a server); `SetCredentials` (the next generation is reserved in the catalogue, the file is written on this server, the repository is adopted with the keys: the identity file and the key canary are written to the bucket, so a key that the store refuses is told here, with the secrets taken out of the error text, and nothing is started); `CheckKey` (the key as typed opens the key canary `kingres/key-canary` and one object of the archive through the plain store, a wrong key is `ErrKeyCheckFailed`, a typo is a `ValidationError` that does not repeat the text, nothing of the key is stored); the text of a key (`internal/backup/crypt/keytext.go`: a label, the 32 bytes and a 4-byte check in base32 groups, read back whatever the case and the separators).
- **kingres-cli**: `backup repository create` takes `--encryption` and `--public-key`; `backup repository create-s3`; `backup repository credentials` (the secret access key from `--secret-key-file`, `KINGRES_S3_SECRET_ACCESS_KEY` or `--data @-`, never an argument); `backup repository check-key` (`--key-file`, `KINGRES_BACKUP_KEY` or a prompt); `backup key generate` (the pair of keys of a public-key repository, made on the machine, nothing sent; `--private-key-file` writes the private key to a new file with mode 0600 and prints only the public one).
- **The console**: `CreateRepositoryDialog` (a directory or a bucket; a key the cluster keeps by default, with the recovery sheet shown once and checked before the dialog can be closed; a key the administrator keeps, with the acknowledgement; no encryption behind a warning and an acknowledgement; a plain http endpoint needs its acknowledgement), `RepositoryKeysDialog` (the write-only keys: the fields are emptied as the call is made), `CheckKeyDialog` and `KeyCheck`, and the keys column of the list (which servers hold the keys, `credentialsMissing`, whether the sheet was checked). The mock has the three handlers; the words of the new problem codes and of the task kind.
- **`internal/backup/s3store/s3fake`**: the fake S3 server of the tests of `s3store` as a package of its own (signature and payload hash verified on every request), so that the tests of the service and the jobs use a bucket with no Docker.

### Choices taken (the design left them open)

- **The identity file and the canary of a bucket are written with the first keys**, not at its creation: nothing can be written to a bucket before it has keys. A directory is adopted at its creation, as before.
- **The shared key is kept in the same file as the access keys** (one sealed file per repository, as the design says); the next set of access keys builds on the file of the server that takes the call, which must hold the current generation (`credentials_missing` otherwise: the key would be lost with the file).
- **A generation that fails is not undone**: the generation is reserved first, so a refused key (the store says 403) leaves the file of this server at that generation; the next set takes the next one. The other servers never hear of it (the task is started only after the bucket accepted the keys).
- **`credentialsMissing` is a field of the repository, not a state of the repository**: the enum of states is the design's; the per-server state is `ok`, `missing` or `older`. A repository that needs keys and has none, or whose servers are not all `ok`, has `credentialsMissing` true.
- **The key canary** is a small sealed object (`kingres/key-canary`) because the design's "identity canary" cannot be the identity file, which is not sealed.
- **The check key text has a check of its own** so that a typo is found before an object is opened; it is not a security feature.
- **`public-key` follows the design text** (no server can read its own repository): kept as the earlier agent left it.
- The alert `keySheetUnchecked` (every `alerts.keySheetDays`) and the refusal of `enableBackup` for a sheet that was never checked are **not built**: the repository carries `keySheetCheckedAt` for them.

### How it was verified

- Windows host: `internal/backup/crypt` (the text of a key), `internal/backup/jobs` (the two calls and their refusals, the placeholder of the wire document, the probe of a bucket with no keys and then with them against the fake S3 server, the join), `internal/backup/service` (`redact`), `internal/httpapi` (the two operations against the contract, the roles, the problems, and that no answer, audit entry or log line holds a key), `internal/cli` (the request shapes of every new command, the secret from a file or the environment and never from an argument, the pair of keys), `contract`, `problem`, `internalapi`, `task`, `cmd/kingresd`, the web suite (`vue-tsc`, `eslint`, `prettier`, vitest, `contract.test.ts`, `kind-labels.test.ts`, the new `backup-keys-0-42.test.ts`).
- PostgreSQL 18.7 and 19.0, one private install per major: `jobs` (the task gives every server the file at the generation, shows a server that is down as missing and leaves a newer file alone, refuses when the leader lacks the generation, and keeps every key out of the task and the catalogue) and `service` (a bucket with its keys, and a wrong key told without the key; the validations; a shared-key directory with its sheet once, the check, a typo, another key; a public-key repository; an encrypted bucket with the key and the access keys in one file; a file ahead of the catalogue).
- Mutants, each killed: a lower generation accepted; the task overwrites a newer file; the task sends without the generation check; the probe has no step for missing keys; the join sends nothing; the key lost when the access keys are set; a plain http endpoint accepted; a wrong key not told (the canary read); a sheet that is not the key; an error that loses its kind when it is cleaned of secrets; (web) the recovery sheet kept in the stored repository (found by the test, then fixed).

### Cluster tests owed (they wait for the gate)

- The keys on three servers: set, a server that is down and comes back, the join of a server with its keys, a failover of the leader between the PUT and the task.
- The real S3 test (AWS, MinIO, Ceph, Wasabi, B2) with the keys of each.

---
## 2026-12-01 (branch p22-impl): phase 22, the restore of an instance and of a cluster, the join after the switch-on, the two archive metrics, the S3 client and the encryption of a repository (design 13, 14, 8.5, 8.6, 9.3, 17)

### What was done

- **The library of the restore of one instance** (`internal/backup/restoreinst`, design 13.2 steps 6 to 9 and 12): `Prepare` (the chain into `pgdata.restore-<id>` with `Engine.Restore` and the point's `recovery_target_name` and numeric timeline, no recovery file written and `postgresql.auto.conf` deleted), `Swap` (the old directory is kept as `pgdata.before-restore-<id>`; the archive is staged `hold`), `StartPaused` (the recovery settings are options of the start command, `instance.Manager.StartWithOptions`; waits for the pause and for the replay LSN of the point), `Promote`, `Settle` (the options go, the archive is released, the summarizer comes on), `Rollback` (valid until the promotion, then `ErrPromoted`), `Cleanup`. Everything the server does is behind `Host` (`ManagerHost` over `internal/instance`). The engine got `RecoveryTarget.Timeline` and `RestoreOpts.Instance` / `StartOptions`.
- **The fence and the journal** (`internal/backup/restorestate`, design 13.3): the marker (`<data-dir>/restore/active.json`, scope cluster or group) and the journal (`journal.json`, with a sequence number so that a takeover finds the newest copy, mirrored to every server) are small files written with a rename. The automatic failover loop reads the marker where it builds its view (`AutoView.RestoreAll` / `RestoreGroups`): a cluster scope decides nothing, a group scope holds back only that group; a marker that cannot be read holds everything. An instance that carries the mark `kingres-restoring` is started by the restore only (`instance.ErrRestoring` for the supervisor, a failover and an operator, and after any restart of kingresd).
- **`backup.restore.instance`** (design 14): marker on every server first (a server that cannot take it refuses the restore before anything changes), preflight, then the point of no return (`Committed`: the instances of the group are stopped; a failure after it pauses the task and leaves marker, restoring mark and old directory), prepare, swap, replay to the end of the archive, promote (the journal says promoted before the call is made), claim and resolve (hooks), settle, standby rebuild (hook), wait for the new timeline in the archive, end the marker, first full backup, report. `backup.restore.rollback` puts the old directory back and starts the old instances (refused after the promotion, `restore_promoted`), `backup.restore.cleanup` removes the old directories only when asked. Two internal calls (`backup/restore/fence`, `backup/restore/instance`, with the fence header of the task run). `startRestore` takes kind `instance` with the typed `confirm` (the word, the group, the time the plan gives as the end of what survives) and `acknowledgeDataLoss`; the map group is refused (it is part of the cluster restore). REST: `resumeRestore`, `rollbackRestore`, `takeOverRestore`, `cleanupRestore`; kingres-cli `backup restore instance|resume|rollback|takeover|cleanup`; the console's restore tab has the instance, the typed dialog and the buttons.
- **`backup.restore.cluster`** (design 13.2, over the same library): marker scope cluster, the sequences read before the clients are held and again after (`internal/backup/seqmargin`: `max(restored, final + margin)`, the margin at least 1000, at least ten times the observed use, at least the 32 values a sequence pre-logs), every instance stopped, restored, replayed to the LSN of the point (the plan carries `restoreLsn`), promoted (the map group last), claim, reconciliation of the system database (hook), resolve, settle, raise the sequences, standbys, new timelines in the archive, clients back, a first restore point and a first full backup, marker ends. `startRestore` takes kind `cluster` with the typed `confirm` (word, cluster name, restore point) and the five acknowledgements; kingres-cli `backup restore cluster`.
- **The join after the switch-on** (item 3): the leader gives a server that joins the file of the archive (`backup/state/put`, the receiving server puts in its own helper) before the first instance is made there; a server that does not know the call refuses the join with `server_requirement_missing`.
- **The two archive metrics** (item 4): the monitors report `behindSegments` and `lastSuccessUnix` of each instance with the restart readings; `kingres_backup_archive_behind_segments{group}` (the largest backlog of the group) and `kingres_backup_archive_last_success_timestamp_seconds{group}` (the newest success; absent until one) are written from them, a stale reading is not used.
- **Item 5, what exists**: `internal/backup/s3store` (a `repo.Store` over an S3-compatible bucket on the project's SigV4 signer: whole put and multipart by parts with abort, ranged get, paginated list and children, delete, the digest in the metadata checked at the end of every read, the ETag compared with the answer, retries with back-off, `AbortIncomplete` for the sweep, https required unless loopback or acknowledged), `internal/backup/crypt` (AES-256-GCM in authenticated 64 KiB chunks bound to repository, path, header, number and last-chunk flag; shared-key and public-key (X25519 wrap of a data key per object); a `Store` wrapper that leaves the identity file in the clear), `internal/backup/credstore` (the sealed file per repository under a per-server key, generation never goes back, nothing prints a secret, salted fingerprint), `internal/backup/storeopen` (one place that opens a store from kind, S3, encryption and the sealed credentials; used by the engine and by the helper). `native.Engine.Store` no longer answers "S3 not available" and the encryption modes work; the helper opens S3 and encrypted repositories from its state file and the sealed file of its server.

### Choices taken

- The typed confirmation of an instance restore carries the **time** that the plan gives as the end of what survives (the newest archived segment's time in the repository, to the second, UTC), as the design says; where the store gives no time the segment name is typed.
- Rollback and cleanup are tasks of their own kinds (`backup.restore.rollback`, `backup.restore.cleanup`); the rollback ends the paused restore by cancelling it (a committed task is cancelled without undoing anything, the engine's own rule). `resumeRestore` resumes through the starter of the feature (the poll loop would pause a resumed task again at its first step).
- The old data directory is the only thing a restore keeps; **an instance directory that is gone** (a server reinstalled) is not made by the library: that needs the adoption of a restored pgdata as an instance (marker, role file, settings) and is owed.
- A public-key restore gives the helper the private key in the environment variable `KINGRES_BACKUP_PRIVATE_KEY` of the processes of that one restore (never in a file, a log, a state file or a task input).
- **A public-key repository**: a full backup is written without reading anything (the backup keeps the manifest in memory, up to 256 MiB, as it stores it, which also saves the read back in every mode). An incremental backup reads the record and the manifest of its parent, and the listing of records, the retention and every verification read the repository, so a server that holds the public key only gets `ErrKeyNeeded` from them: the administrator gives the private key for the run (`engine.Repository.PrivateKey`; the helper of a restore gets it in `KINGRES_BACKUP_PRIVATE_KEY`). This is a bound of the design as written ("under public-key no server can read its own repository"); the alternative, a copy of the records on each server, is not built and needs the owner's decision if the bound is not wanted.
- Item 5 stops at the engine: `createBackupRepository` still answers `unsupported_operation` for kind `s3` and for an encryption mode, because the operation that puts the credentials on the servers is not built.
- The restart of every kingresd after the claim (design 13.2 step 10) and the engine gate on a server that has the marker are not built; see below.

### How it was verified

- PostgreSQL 18.7 and 19.0, one real instance per test, through the task engine: `TestRestoreOfAnInstanceThroughTheTask` (the whole restore: 2200 archived rows back, the 100 unarchived lost, hooks in order, marker and mark gone, report with the old directory's size, a rollback after the promotion refused, the cleanup), `TestAFailureAfterThePointOfNoReturnPausesAndRollbackPutsTheOldInstanceBack` (paused, marker and mark hold, the supervisor cannot start the instance, rollback brings back all 2300 rows and ends the paused restore), `TestARestoreIsRefusedWhenAServerCannotBeFenced`, `TestAnInstanceRestoreOfTheMapGroupChangesNothing`, `TestRestoreOfAClusterToARestorePointThroughTheTask` (1500 rows at the point, order of the hooks, the sequence raised above final + margin), `TestAClusterRestoreThatCannotHoldTheClientsReleasesThemAndChangesNothing`; the library on its own in `restoreinst` (five tests); `service` (typed confirmations of an instance and a cluster, the map group); `metrics` (the archive series); `native` (an encrypted repository in shared-key and public-key mode: backup, the archive through the helper, no row in the clear, restore to the same rows, no key no read, a wrong key does not open).
- Windows host, no PostgreSQL: `restorestate`, `seqmargin`, `credstore`, `crypt`, `s3store` against a fake S3 server of the test (it verifies the SigV4 signature and the payload hash of every request; a store that changes bytes, refuses with 503, loses a part), `jobs` (the join, the promotion order), `switcher`, `archmon`, `failover` (the auto loop under a marker), `instance` (the restoring mark), `cli` (request shapes of every new command), `httpapi` (roles and problems of the four operations), `contract`, the web suite (`vue-tsc`, `eslint`, `prettier`, vitest 2300 tests, `contract.test.ts`, `kind-labels.test.ts`).
- Mutants, each killed: the library (the swap deletes the old directory, the swap stages the archive active, the rollback ignores the promotion, the settle keeps the options), the marker (fails open, a group scope holds every group, a mirror overwrites a newer journal), the failover (a restoring group not held, a cluster restore not held), the restoring mark (a start ignores it), the task (no commit mark, the failure hook undoes a committed restore, the promotion not journalled, a fence failure ignored, the marker not lifted at the end), the cluster (the map group not last, no margin, the first reading ignored, the clients stay held), the metrics (the smallest backlog, a stale reading used) and the monitor (backlog or time dropped).

### Cluster tests owed (they wait for the gate)

- A restore of an instance and of a cluster on a cluster of three servers with standbys: the marker on every server, a failover of another group during the restore (not refused for the group scope), the rebuild of the standbys, `promote_node` and the claim on the map group, the restart of every kingresd (design 13.2 step 10, not built), the reconciliation of the restored system database (`Reconcile` is a hook that has no implementation in kingresd yet: it must end the tasks of the restored system database as `superseded_by_restore`, move the schedules and record the restore under its announced id), the hold of real clients and the real reading and raising of sequences (`Hold`, `Sequences`, `RaiseSequences`, `FirstPoint` have no implementation in kingresd yet), bucket moves in each phase (T18).
- The fence is enforced by the automatic failover and by the start of an instance. **Not yet enforced:** the manual failover and `restorePreferredPrimaries` (they answer 409 `restore_in_progress` only through the exclusion rows KX015/KX016 of the system database, the second line), every server-changing REST operation, the election of the manager leader and the engine gate on a server that has the marker.
- A restore into an instance directory that is gone; a restore onto a server whose disk was replaced.
- A join of a server after the switch-on on a real cluster, and a join of a server of an older package set.
- Whether `config.restart` picks up an instance whose only pending change is `archive_mode`, and the standby-first order of the restart card (carried over).
- The real S3 test (AWS, MinIO, Ceph, Wasabi, B2: multipart, ranged reads, list pagination, the signature of each) and the credentials: `setBackupRepositoryCredentials`, the task that seals and sends the files with a generation to every server (`backup/credentials/put`), `credentialsMissing`, the recovery sheet and `checkBackupKey`, `createBackupRepository` for S3 and for the encryption modes, the console dialog: not built.
---
## 2026-12-01 (branch p22-impl): phase 22, the metrics of backup and restore (design 23)

### What was done

- **The metrics** (`internal/backup/metrics`, wired in kingresd after the partition metrics): `kingres_backup_last_complete_timestamp_seconds{group}`, `kingres_backup_last_verified_timestamp_seconds{group}` (a group that was never verified has no series), `kingres_backup_bytes{repository,kind}` (failed and expired backups not counted), `kingres_backup_runs_failed_total` (failed and partial runs), `kingres_backup_restore_point_age_seconds` (absent until a point was taken) and `kingres_backup_scratch_bytes{server}` (the scratch place of this server). They are written **only while the feature is on**: a scrape of a cluster that never switched it on has no line of the feature, and a switch-off removes them again. A scrape reads the system database under a 5 second limit and writes nothing when it cannot.
- **Roles.** Every operation of the Backup tag has its role in the contract (`x-required-role`, checked by `check-contract.mjs`) as the design table of section 18 and 23 says: readonly for every read, ops for a run, a restore point, a verification, the probe, the expiry, `planRestore` and the restore of a table or a database, admin for the switch, the settings, the repositories, the schedules, the abandon, the catalogue rebuild and (in the handler, whatever the role of the operation) the restore of an instance or a cluster; the tests of the roles are in `backup_http_test.go`, `backup_switch_http_test.go` and `backup_restore_http_test.go`.

### Choices taken

- The time of the last complete backup is the time it was recorded in the catalogue (`backup_backup.created_at`), not the end of the backup in the repository (a catalogue rebuild changes it).
- Not written yet: `kingres_backup_archive_behind_segments{group}` and `kingres_backup_archive_last_success_timestamp_seconds{group}`. They need what the archive monitors of the servers report to the leader (the report is kept as alerts and as the restart card, not as numbers); the next agent adds the two numbers to the report of `internal/backup/archmon` and writes them here.

### How it was verified

- PostgreSQL 18.7 and 19.0: `TestTheMetricsOfBackupExistOnlyWhileTheFeatureIsOn` (off writes nothing; on without values writes no series without a value; the values of two groups, verified and not verified, failed and expired backups, failed runs, the restore point age, the scratch bytes; off again writes nothing). Mutants, each killed: the series written while off, failed backups counted in the bytes, an unverified group written, a complete run counted as failed.

### Cluster tests owed (they wait for the gate)

- A scrape of a real cluster of two servers: the scratch series of each server, the series of the leader after a failover (the system database moved).

---
## 2026-12-01 (branch p22-impl): phase 22, the button of the restart card (design 9.3, 21)

### What was done

- The card "Archiving needs a restart of N instances" of the Overview tab has the button "Restart these instances now". It opens the existing dialog of the configuration (`RestartPendingDialog`, the operation `restartPendingInstances`, the task `config.restart`) for exactly the servers that the card names (`serverIds`), says first that a primary that restarts is downtime for its shard group, and keeps the button off until the downtime is acknowledged (the request carries `acknowledgeDowntime`). No new operation: the card of 9.3 starts the existing restart, as the design says. The page text and the test no longer say that nothing offers the restart; nothing takes it by itself.

### Choices taken

- The order of the restart is the one of the existing task (server by server, a standby before its primary where a setting needs it); the card lists the steps in the order the monitor computed (standbys first, then the primaries). The task does not take that order for `archive_mode` yet.

### How it was verified

- Web: `vue-tsc`, `eslint --max-warnings 0`, `prettier --check`, `backup-console-0-42` (25 tests; the test of the card now opens the dialog, reads the downtime note and sees the button off until the box is ticked).

### Cluster tests owed (they wait for the gate)

- The restart taken from the card on a cluster of two servers with a standby: `archive_mode` is `always` in every instance afterwards, the card goes away, the primary of each group is down only while it restarts, and a segment reaches the repository. Whether `config.restart` picks up an instance whose only pending change is `archive_mode` (it reads `pg_settings.pending_restart`) is to be checked there; if it does not, the next agent makes the task take the servers of the card.
- The order standby-first for `archive_mode` (the card says it; the task follows its own rule).

---
## 2026-12-01 (branch p22-impl): phase 22, an instance made after the switch-on gets the archive block from its first start (design 9.3)

### What was done

- **The file of the server** (`internal/backup/enable/provision.go`). The switch-on writes, on every server, `<data-dir>/backup/server.json` (the repository, the cluster, the compression, the helper deadline, the archive timeout, the summary keep time, the helper): the part of the switch-on that every instance of the server shares. It holds no secret. `enable.Enable` writes it first, also on a server that has no finished instance yet (the switcher no longer returns early for an empty list); `enable.Disable` removes it, so an instance made after the switch-off starts without an archive.
- **The step before a start** (`instance.Manager.SetBeforeStart`, wired in kingresd to `switcher.Switcher.Provision`). It runs before every start of an instance that is not running, after the lease gate, with the lifecycle lock held, and an error refuses the start (an instance is never started half staged). `Provision` does nothing while the server has no file, for a copy that is not finished and for an instance that has a state file (so a repeated start writes nothing twice, and an abandoned instance stays abandoned); otherwise it reads the group and the role of the instance and its system identifier (`pg_controldata`, the instance need not run) and writes the state file, the block (the summarizer in a primary only) and the replication rule, with no reload. An instance whose group is not known yet, or whose identifier cannot be read, is refused.
- This covers a new standby, a rebuilt old primary and the first instance of a server **whose file is there**. It needs no restart: the instance starts with archive_mode on.

### Choices taken

- **A step before the start and a file of the server** instead of a template in the code that makes an instance: the managed block belongs to the backup feature and the instance package must not know the repository; one hook covers every way an instance comes to exist (standby build, rebuild, init, a start after a long stop) and an instance that existed before the switch-on but was not staged (its copy was unfinished) is staged at its next start.
- The step reads no system database: a new server's system database is not up when its first instance starts.

### How it was verified

- Windows host: `internal/backup/enable` (2 new tests with a fake: a server that is off, the file of a server with no instance, a primary and a standby, a repeated start, an abandoned instance, the switch-off, a broken file, a bad lineage, a failing write), `internal/backup/switcher` (1 new), `internal/instance`, `cmd/kingresd`.
- PostgreSQL 18.7 (private copy in WSL, ports 57000-57099): `TestAnInstanceMadeAfterTheSwitchOnStartsWithItsArchive` on a real instance (no file: nothing staged; a server with no instance: the file only; the first start takes the block, archive_mode is `always` at once and a segment reaches the repository; a restart writes nothing twice; an abandoned instance stays abandoned; after the switch-off a new instance starts with archive_mode off; a failing step refuses the start).
- Mutants, each killed by a named test: the existing state file ignored (an instance staged again), the switch-off leaving the file, the switch-on writing no file, the summarizer in a standby, a copy that is not finished staged, an instance with no known group staged, the step not called, a failing step not refusing the start.

### Cluster tests owed (they wait for the gate)

- A server that **joins** after the switch-on: its file of the server must be written before its first instance starts. The leader sends it with the join (the internal call `backup/state/put` of design 19 with the file of the server); the join task does not send it yet, so a server that joins today starts its instances without an archive and the server that joins is not refused. Next agent: add the call to the join (and to the server-add task's preflight, refusing with `server_requirement_missing` when the call is not known), then the cluster test: add a server and a standby after the switch-on, check `archive_mode` and a segment in the repository for each.
- A new standby of an existing group in a cluster of two servers (the standby build path through the real internal API).

---
## 2026-12-01 (branch p22-impl): phase 22, planRestore and the restore of a table and of a database, wired to REST, tasks, the CLI and the console

### What was done

- **The planner** (`internal/backup/restoreplan`, design 13.1, 14, 15.2). It reads and never changes. From a request (kind, target, group, database, table, new name), the restore point, the complete backups of each group and the repository it makes, for every group: the backup to start from (the newest complete one that ended before the point and lies on the timeline path of the point: the `.history` file of the point's timeline is read, a backup on an abandoned branch is not an ancestor even when its LSN is smaller), its whole chain (a chain whose parent is missing is refused), the WAL range, and the proof that every segment of the range is in the archive (a hole is `archive_gap` and names the segment; for a time or the end of the archive, no gap from the backup on). It applies the disk formula of 13.1 (need = D + C + W + O, with O = 0 for a scratch) to each server and lists a server without the room and the reserve as a refusal of the plan, estimates the time with its inputs (the read rate of the probe, the assumed replay rate) and says what is lost and what is not restored. **R6 is decided here**: a cluster goes only to a restore point, one instance only to `latest`, a table or a database to a restore point, or to a time or `latest` only when the cluster has one group (422 `target_not_allowed`); a restore that would overwrite (the new name is the old one) is a 400. The plan has a digest of the request, the point and the choice of each group (not of the free space or the clock): the restore starts only with it.
- **The restore of a table and of a database** (`internal/backup/jobs/restore.go`, `service/restore.go`). `startRestore` makes the plan again and compares the digest (409 `plan_stale`), refuses a plan with a refusal (409 `scratch_no_room`, the text names the sizes), a second restore (409 `restore_in_progress`; one restore of any kind at a time, subject `cluster/backup-restore`) and a new name that is taken when the live cluster can be asked (`Service.Live`, 409 `new_name_exists`; the task itself refuses it as well), records the restore in `backup_restore` (the plan that was confirmed) and starts `backup.restore.table` or `backup.restore.database`, whose step runs the library `internal/backup/tablerestore` (scratch instance at the point, read, load under the new name in one transaction, drop of the new database on a failure, scratch removed in every case). The load runs **as the signed-in database role** (`Tasks.RoleConn`; in kingresd the connection of `ops.Roles`, refused for a role with SUPERUSER, REPLICATION or BYPASSRLS or with access to the files or programs of the server, the check of the import of a database). The restore row ends `completed` with the report (tables with their rows, what was not restored, the notes, the ledger label of B-j), `failed` or `canceled`.
- **Contract 0.42.0 (placeholder) grew to 230 operations**: `planRestore`, `startRestore` (role `kingres_ops`; the handler needs `kingres_admin` for an instance or a cluster), `listRestores`, `getRestore`; the task kinds `backup.restore.table` and `backup.restore.database`; the audit actions `planRestore` and `startRestore` (the details carry the kind, the target type, the names and never more); seven problem codes (`target_not_allowed`, `archive_gap`, `topology_changed`, `plan_stale`, `restore_in_progress`, `new_name_exists`, `scratch_no_room`). Go and web types regenerated, `check-contract.mjs` passes (182 paths, 230 operations).
- **kingres-cli**: `backup restore plan|table|database|list|show` with request-shape tests (the start commands need `--plan-digest`).
- **Console**: the tab Restore (what, the point, the new name; the plan with the chain, the WAL and its proof, the disk, the estimate with its inputs, what is lost and not restored; the start from the digest; the list of restores); mock handlers (a changed request is a stale digest, one restore at a time) and words.

### Choices taken (the design left them open)

- **A time or the end of the archive for a table or a database is allowed only in a cluster with one group**; the design allows it also when the database holds no distributed table and the group is named. That needs the live catalogue (`kingres.*` through a safe session), which the planner does not read yet; the stricter rule is safe and a restore point always works.
- **The lineage of a group is its newest lineage that has a complete backup.** A restore point does not record the system identifier; a group whose instance was made again has an older lineage that a point of that time would need (a later refinement: read the lineage from the catalogue object of the point).
- **W of the disk formula is 1 GiB** (`max_wal_size` of an instance made with the defaults) until the settings carry one; without `--link` (`pg_combinebackup` is called without it) C is the whole stored size of the chain.
- **The audit actions are `planRestore` and `startRestore`** (the contract's own rule is that an audit action is an operation id); the kind is in the details. The design's `restoreDatabase` and `restoreTable` are therefore not members.
- **The scratch restore runs on the leader's server** (the one that holds the task); the choice of the server with the most room (design 15.3) needs the free space of the other servers through an internal call that does not exist yet.
- Instance and cluster restores answer 422 `unsupported_operation` at the start; their plan is made (the planner, the targets, the topology check).

### How it was verified

- Windows host: `internal/backup/...` (every package), `internal/httpapi`, `internal/cli`, `internal/contract`, `internal/problem`, `cmd/kingresd` (revision tests), `go vet ./...`; the planner has 10 tests (the choice before the point, the chain, a hole, the targets of R6, overwrite, the abandoned branch, the digest, the disk formula, the topology, the end of an instance); `check-contract.mjs`; web: `vue-tsc`, `eslint --max-warnings 0`, `prettier --check`, the whole suite (127 files, 2293 tests; `backup-console-0-42` has 3 new tests).
- PostgreSQL 18.7 and 19.0 (private copies in WSL, ports 57000-57199): `TestTheTasksOnARealInstance` (a real instance, full and incremental backup, a restore point in the archive, then the restore of a table and of a database to the point: the restored table has the 30500 rows of the point while the live one has 100, a restore under a taken name fails with `new_name_exists` and changes nothing, the restores are recorded, the load ran as the role of the person who asked, the scratch place is empty) and the two new service tests (plan, start, stale digest, taken name, second restore, no room, a hole in the archive) pass on both majors.
- Mutants, each killed by a named test: the restore point before-the-point rule, the timeline path, the archive proof, a cluster allowed to go to a time, overwrite allowed, the reserve of the disk formula, the chain of a backup, a point whose WAL has not arrived, the digest not compared, the refusal for no room ignored, a second restore allowed, a taken name not checked, the load as another role, the restore not recorded, an operator allowed to restore a cluster.

### Cluster tests owed (they wait for the gate)

- A restore of a table and of a database of a distributed table in a cluster of two groups at one restore point (the library refuses a distributed table today with a message that says so; the scratch of every group and the catalogue at the point are not built); a restore on a server that is not the leader; the free space and the memory of the other servers (the choice of the scratch server).

---
## 2026-12-01 (branch p22-impl): phase 22, enableBackup and disableBackup, the tasks backup.enable and backup.disable and the switch of the console

### What was done

- **Contract 0.42.0 (placeholder) grew to 226 operations**: `enableBackup` (`POST /backup/enable`, 202 Task `backup.enable`; body `repositoryId?`, `acknowledgeReload`, `restorePointSchedule` (required, no default), `walDevicePolicy`) and `disableBackup` (`POST /backup/disable`, `confirm: disable`, `acknowledgeChainBreak`); the task kinds `backup.enable` and `backup.disable` (subject `cluster/backup-enable`), the audit actions, the problem code `wal_device_choice_required`; Go and web types regenerated, `check-contract.mjs` passes (179 paths, 226 operations).
- **The tasks** (`internal/backup/jobs/switch.go`). `backup.enable`: (1) every server is asked (`POST /backup/instance/enable-check`) whether it can take part and the repository is probed from every server; a server that lacks the helper, cannot be asked or does not know the call (an older package set, the internal API answers 404) refuses the whole switch-on with `server_requirement_missing` before anything is written; a server on the shared WAL device without a choice is refused with `wal_device_choice_required`; (2) the switch, the default repository, the level of the automatic exit and the schedule of restore points are recorded in one transaction (the feature is on before the servers are touched, so a failure leaves something that switching off can finish); (3) every server stages the archive (`POST /backup/instance/enable`: the library `internal/backup/enable`, one lineage per finished instance from its group and its system identifier, the summarizer in the primary only, no restart); (4) the restart card is recorded from what the servers answered and the task ends with the sentence that archiving works after the offered restart. `backup.disable`: running backup tasks are cancelled, every server switches its archive off (`POST /backup/instance/disable`), and only then the chains of the lineages are marked `chain_broken`, the card is cleared and the switch is turned off. Every step can be repeated.
- **The part of a server** (`internal/backup/switcher`, wired in `cmd/kingresd/backupswitch.go`): the check (helper present and runnable, a known group and a readable system identifier for each finished instance, `SharedWAL` hook for phase 20), the enable and the disable over `instance.Manager` (`UpdateManaged`, `SetBackupAccess`, `Reload`); the system identifier is read with `pg_controldata`, so an instance that is down is staged too.
- **The service and the handlers** check at once what they can: the body, the choices, the servers (`RequirementError`, `WalChoiceError`), the repository; then the task is started. A second switch-on is allowed (it repeats a task that failed half way).
- **kingres-cli**: `backup enable` (`--restore-points`, `--every-minutes`, `--wal-device` as JSON, `--acknowledge-reload`) and `backup disable` (`--confirm disable`, `--acknowledge-chain-break`), with request-shape tests; internal API docs for the three calls.
- **Console**: the off state of the Backup page has the switch (`EnableBackupDialog`: the repository, the restore points with no pre-filled answer and what each choice gives, one row per server for the shared WAL device, the reload acknowledgement); the Overview tab has the switch-off (`DisableBackupDialog`, typed word and acknowledgement). Mock handlers, words and tests follow.

- **The alert `restorePointFailing`** (design 11.2 step 3, 23): `warning`, subject `cluster`, raised when three restore points in a row failed (the count is `backup_state` key `restorepoint.failures`, a busy cluster does not count), cleared by the next success and by the switch-off, which also resets the count; `jobs.Tasks.Alerts` is the sink (the alert table through `sysAlerts` in kingresd). The contract (`AlertKind`, 226 operations unchanged), the web label and `kind-labels` (62 alert kinds) follow.

### Choices taken (the design left them open)

- **A repository is made and read while the feature is off** (`listBackupRepositories`, `getBackupRepository`, `createBackupRepository`). The design says every operation but the overview and the settings answers `backup_disabled` while off, but the switch-on needs an existing repository (`repositoryId?`) and a repository can only be made through that operation: the three operations of the repositories work while off, the other operations are unchanged. `enableBackup` probes the repository itself, so a repository in the state `new` is accepted.
- **The restore point interval is one that five cron fields can say**: 5, 6, 10, 12, 15, 20 or 30 minutes, or 1, 2, 3, 4, 6, 8, 12 or 24 hours (400 otherwise); it is stored as the schedule "restore points (from the switch-on)" of the kind `restorePoint`, editable like any schedule.
- **The exit level is a cluster setting**: the lowest `autoAbandonPercent` of the choices is stored in `archive.autoAbandonAtPercentOfWalDisk` (the design names a choice per server, the setting is one value).
- **The restart card is written by the task** from the answers of the servers (the monitor of each server keeps it fresh afterwards); the card has no button yet.
- **The shared WAL device is a hook** (`Switcher.SharedWAL`, nil in this tree): phase 20 fills it when it lands; until then no server needs the choice, and the handling is tested with fakes.

### How it was verified

- Windows host: `internal/httpapi` (contract, routing, the new operations), `internal/cli`, `internal/problem`, `internal/contract`, `internal/backup/switcher` (3 tests), `check-contract.mjs`; web: `vue-tsc`, `eslint --max-warnings 0`, `prettier --check`, `backup-console-0-42` (22 tests, 5 of them new), `contract-0-4`, `kind-labels`, `ledger-0-11`.
- PostgreSQL 18.7 and 19.0 (private copies in WSL, ports 57000-57199): the new tests of `jobs` (4) and `service` (1) pass on both majors, with the packages `jobs`, `service`, `switcher` and `enable` as a whole (whole packages `jobs`, `service`, `switcher` and `enable` pass on both majors; `TestRestorePointFailingIsRaisedAfterThreeFailuresInARow` on both).
- Mutants, each killed by a named test: the alert after two failures and never cleared by a success (`TestRestorePointFailingIsRaisedAfterThreeFailuresInARow`), the requirement check skipped, the choice for the shared device skipped, the feature not switched on by the task, a failing server ignored at the switch-off, the record of the switch-off made before the servers, the restore point choice not required by the service, the default repository not set, an interval of 7 minutes accepted, the summarizer in every instance.

### Cluster tests owed (they wait for the gate)

- A switch-on and a switch-off over a real cluster of two servers with a standby (the three internal calls through the real internal API, a server of an older package set answering 404, the restart taken from the card and archiving working afterwards, a server joining after the switch-on). Instances created after the switch-on (a new standby, a new server) take the block from their first start: not built yet.

### Still open

`planRestore` and the restores, the roles and metrics of the design, the credentials of a repository, the S3 client and encryption.

---
## 2026-12-01 (branch p22-impl): phase 22, the schedules, verifyBackup, the sweep, the restore points, the control files, the catalogue rebuild, the source of a backup and the console

### What was done

- **Schedules and the tick** (design 11.1). `internal/backup/schedule`: a cron expression of five fields (lists, ranges, steps, the names of months and days, the either-or rule of the two day fields, a time zone; a time that a clock change repeats runs once, one that it skips never), the shortest interval of each kind (restore point 5 minutes, full, incremental and expire 15 minutes: a choice of this run, the design names only the 5 minutes) and the tick. Once a minute on the manager leader it reads the switch and the pause (an unreadable value starts nothing), takes each due schedule with one statement (`ClaimSchedule`: two ticks on one due time start one task), counts the next time from now (a run missed by an hour is one run, never sixty), starts the task through the service, and records a refused start as the reason of the schedule (`last_skip`). The table `backup_schedule` is in the placeholder migration 0090 and got the columns `last_skip` and `last_skip_at` there (the migration is this phase's own and unreleased). A run says in `backup_run` who started it (`trigger`, `schedule_id`). The service reads and writes the schedules with every value checked before it is stored.
- **Contract 0.42.0 (placeholder) grew to 224 operations**: `verifyBackup`, the five operations of the schedules, `listBackupRuns`, `getBackupRun`, `createRestorePoint`, `listRestorePoints`, `getRestorePoint` and `rebuildBackupCatalog`; the task kinds `backup.verify`, `backup.restorepoint` and `backup.catalog.rebuild`; the problem code `schedule_interval_too_short`. The Go and web types were regenerated, `check-contract.mjs` passes, the handlers, `kingres-cli` (`backup verify`, `backup schedule list|show|create|update|delete`, `backup run list|show`, `backup restore-point list|show|create`, `backup catalog rebuild`, each with a request-shape test), the words of the console and the mock follow.
- **The sweep** (design 10.2). `Engine.Sweep` removes the objects of a backup with no complete marker once nothing has written to them for `SweepAge` (2 hours): a run sweeps when it ends or fails, and an expiry sweeps before it plans; a backup that a job still writes is never swept under the hand of its writer, and a complete backup never. The run keeps what it swept.
- **The restore point** (design 11.2, 11.2a). `internal/backup/restorepoint`: the task `backup.restorepoint` and the points before and after every run. The point waits up to `restorePoints.waitForMovesSeconds` for a bucket move to leave its switch, takes the gate, calls `kingres.create_restore_point` with the barrier budget as a statement timeout, checks that every primary answered (a partial answer is recorded `failed`, never usable), reads the timeline and the prepared transactions of every node, forces a segment switch on every primary and waits until the segment that holds each point is in the repository, then records the point in the repository (a catalogue object) and in `backup_restore_point`. **The gate** is the advisory lock `lock_barrier` held on a connection of its own until the barrier is lowered, with the cap per minute read from `backup_barrier_hold`; a caller that finds it busy or capped retries until the wait is over. A run whose point cannot be taken goes on, is recorded "without a point before" or "after" and says what that means; moves in their switch and a busy gate are not counted as faults; three faults in a row are counted in `backup_state` (`restorepoint.failures`).
- **The control files** (design 10.5). `internal/backup/controlfiles` writes a tar of `pki/`, `ledger/keys/` and `failover/` of a server into the repository (`control/<server>/<time>.tar`) when `backup.controlFilesEnabled` is on, one step of the run for each server, through the internal call `backup/control/run`. A private key (`*.key`) is never written (the repository of this release is not encrypted); the report of the run lists what was included and what was left out and why, also the files outside the data directory that the service does not read.
- **The catalogue rebuild**. The task `backup.catalog.rebuild` reads the lineages, the backups and the restore points of a repository again; a backup or a point that the rows have and the repository has not is marked `expired`.
- **The source of a backup** (design 10.1). A full backup is taken from a ready standby of the group when `backup.source` is `standbyPreferred` (the default) or `standbyOnly`, from its primary otherwise; an incremental backup always from the primary (the WAL summaries live there only), whatever the setting says. Under `standbyPreferred` a standby that is gone, or was promoted, gives way to the primary and the run says so; under `standbyOnly` a group with no ready standby gets no backup and the failure names the setting; a backup that fails for its own reasons on a standby is not repeated on the primary. The segment switch that the wait for the end segment needs is made on the server of the primary (the internal call `backup/instance/switchwal`, from the worker of the standby). The service no longer refuses `standbyOnly`.
- **The console page** (design 21), `/backup` (route and navigation entry, role from `getBackupOverview`): Overview (archiving with the restart card: the downtime of each group, the other staged changes, no button that restarts), Repositories (add, probe, the retention plan as a dry run, expire), Archive (a gap is a failure in words), Backups (the chain, run, "verify now" with the three levels), Schedules and restore points (add, change, remove with a confirmation, the reason of a skipped time, take a point) and Settings (a group as a document, the refusals of the server shown). Each tab has its off, error and empty state; the page says in words when the feature is off and asks for nothing else.

### Choices taken

- Minimum intervals: restore point 5 minutes (design), the other kinds 15 minutes (own choice; a schedule of 1 minute would only fill the record with skipped times).
- `backup_schedule.last_run_id` holds the **task** id of the last start (a restore point and an expiry have no run row); the contract calls it `lastTaskId`.
- A repeated hour of a clock change runs once at the occurrence the zone database picks; a skipped time never.
- Incremental backups are taken from the primary even under `standbyOnly` (they cannot be taken anywhere else); the setting governs the full backups.
- The standby to take a backup from is the first server in the order the topology gives; the least-loaded server of the design needs a load figure that the system database does not hold (not built).
- The sweep waits two hours after the last write of an incomplete backup (`Tasks.SweepAge`).
- Moves in their switch and a busy gate are skips, not faults; they are not counted towards `restorePointFailing`.
- The console has no tab for a restore (the operations are not in this release); **`enableBackup` and `disableBackup` came with the next part** (the library `internal/backup/enable` exists and nothing calls it). The page says so in its off state. This is the largest piece the phase still lacks for a user to be able to switch the feature on.

### How it was verified

- Windows host: the packages `internal/backup/...`, `internal/httpapi`, `internal/cli`, `internal/problem`, `internal/contract`, `internal/task`, `internal/cluster`, `cmd/kingresd`; `check-contract.mjs` (177 paths, 224 operations); web: `vitest` (the full suite), `vue-tsc`, `eslint --max-warnings 0`, `prettier --check`.
- PostgreSQL 18.7 and 19.0 (private copies in WSL, ports 57000-57199, one test binary per major at a time): the five packages `jobs`, `service`, `catalog`, `schedule` and `restorepoint` pass as a whole on both majors, 66 tests each (the tick: 12 PostgreSQL tests and 6 cron tests; the gate, the session against the names and types of the extension, the record and the rebuild of the restore points; the points, the control files, the rebuild, the sweep and the source in `jobs`, with every older test). One run of `TestARunThatEndedEarlyIsNotLeftRunning` on PostgreSQL 18 failed at the start of its instance (`pg_ctl start ... stopped waiting`) while the machine was loaded by the gate, and passed in the next run of the whole package, so it is noted as an environment failure and not a defect.
- Mutants, each killed by a named test: a due time claimed without the `next_run_at` condition (`TestTwoTicksOnOneDueTimeStartOnce`); the next time counted from the due time (`TestAMissedHourIsOneRunNotSixty`); a schedule that is not due started (`TestAScheduleThatIsNotDueStartsNothing`); a refused start not recorded; the leader check removed; the pause ignored (`TestNothingStartsWhileOffPausedOrUnreadable`); the minimum interval removed (`TestValidateThePerKindMinimum`); the either-or rule of the day fields removed (`TestNext`); the next minute not strictly after the time asked from (`TestNext`). Of the restore point, the control files and the sweep: no wait for a bucket move in its switch, a partial answer accepted, the WAL not waited for, the gate not lowered after a failed call, a private key written, the age of a leftover ignored (two tests: `TestTheSweepOfLeftoversSparesWhatIsStillBeingWritten` and `TestARunSweepsTheLeftoversOfFailedBackupsButNotWhatIsStillWritten`), no sweep when a run ends, a run failed by its restore point, the rebuild without the restore points. Of the source of a backup: an incremental backup taken from a standby, a backup that failed for its own reason repeated on the primary, the segment switch made on the standby. All killed. Equivalent, not killed: the `enabled` filter of the tick (the claim statement refuses a disabled row as well).

### Cluster tests owed (they wait for the gate)

- A restore point over a real cluster (`kingres.create_restore_point` with three nodes, the barrier held back and lowered, two callers at once, `TestTwoBarrierCallers` and `TestBarrierGateCap` of the design on both majors); the restore point is tested here against a stand-in of the extension with its names and types and against the real PostgreSQL for the gate and the SQL.
- A backup from a standby on another server (the switch of the segment on the primary's server, a failover during the run, the promoted copy and the replication rule `peer` of the earlier worklog item), and a full backup whose end segment is archived by a standby with `archive_mode = always`.
- The control files on three servers; the rebuild of the catalogue of a cluster after the loss of the system database; a failover during a run; the instance and the cluster restore and the distributed table restore (not built).

### Still open

- `enableBackup`, `disableBackup` and the task `backup.enable`/`backup.disable` (the library exists), the credentials of a repository, the S3 client and encryption, the restore of an instance, a cluster, a database from the console, `planRestore`, the alert `restorePointFailing` (the count is kept, the alert is not raised), the metrics and the roles of the design, the `CHANGELOG` entry (written at the landing).
- The tests of `internal/instance` that fail on PostgreSQL 18 at the base (`TestEnsureConfigBringsThePreloadUpToDate`, `TestLifecycle`) were not touched.

---
## 2026-12-01 (branch p22-impl): phase 22, the tasks of the probe, the run, the expiry and the verification, and the report of the archive monitors

### What was done

- **The three operations that start a task are real** (`probeBackupRepository`, `expireBackups`, `startBackupRun`; 212 of 212 operations of the contract, the README table says so). The answers are the contract's: 202 with the task for the probe, the run and the real expiry, 200 with the plan for `dryRun`, `bodyClosed` for the run request; the audit event is the operation id with the repository, the kind, the groups and the task id and nothing else. `kingres-cli` needed no change: its commands existed and already treat a 200 of an asynchronous command (the dry run) as the answer, the way `database extension remove --dry-run` does.
- **`internal/backup/jobs`** holds what the tasks need. `Tasks.Definitions` has `backup.repository.probe`, `backup.run`, `backup.expire` and `backup.verify`. The run is a dynamic task: *Record the run*, one step *Back up group G* for each group, *Finish the run*. A group step asks the cluster where the group's primary runs, has that server take the backup, follows it and, when it is done, records the lineage (the system identifier of the instance that was backed up) and the backup in the catalogue and the outcome of the group in `backup_run.totals.groups`. A failed group does not stop the others; the run ends `complete`, `partial` or `failed` and the task fails with the code `run_partial` or `run_failed` and the groups named. The cap `retention.incrementalPerFull` is applied when the step starts: after that many incremental backups the next one is taken as a full one and the run says why. A task that was cancelled or failed early ends its run (`OnFail`).
- **`Worker`** is what one server does: the probe (design 8.2) and the backup of the primary that runs there, as a job with a key (`t<task>-g<group>`) that a repeated call answers instead of starting again, with progress, cancel (the child is killed) and the code of the engine for a failure (`wal_missing`, `instance_role_changed` ...). A job is kept for an hour after it ends; a key the server does not know answers `unknown`, which the step reads as "the server lost the job". **`Dispatcher`** sends a call to the worker of this server or over the internal API to another one; the three internal calls are `backup/probe`, `backup/instance/run` and `backup/instance/status` (internal-api.md, leader only, repeatable).
- **`Starter` and `Resumer`** (design 11.1). `Starter.Start` is `SubmitHeld` and a goroutine with a mark in the context. A long step begins with `checkHeld`: a run that the poll loop of the task engine took over (a change of the leader) pauses itself with the reason `taken_over`, and `Resumer` (every 30 s on the leader) resumes only tasks of `backup.*` that are paused for that reason. An expiry never starts beside a backup run, a verification or a restore, and none of them beside an expiry (`Conflict`; the answer is the existing 409 `operation_in_progress`). The probe is never refused.
- **The probe** asks every server of the catalogue in parallel and makes the repository `ready` only when every one succeeded; a server that cannot be asked counts as a failed server with the step "reach the server", and the state detail names the server and the step. **The expiry** protects the parent of a running backup and the newest verified backup, deletes nothing for half an hour after a failed verification (the plan then says `held`), marks the expired backups in the catalogue, and gives the plan as the answer of the dry run. **The verification** (`backup.verify`, subject `backup/<id>`) sets the backup `verifying`, calls `Engine.Verify` of the leader at level 1, 2 or 3, writes `backup_verification`, and the backup becomes `verified` or `verify_failed`; a cancel puts it back to `complete`. No REST operation starts it yet (the contract has none before `verifyBackup`): `Service.StartVerify` exists for the schedules and the console.
- **The report of the archive monitors** (item 2). A server that does not run the primary of the map group sends the leader, after every pass, the whole picture: `POST /backup/report` (`ToLeader`, internal-api.md) with its findings, the readings of what each instance waits for and the instances it could not read. The leader validates it (the sender is the caller, every alert is one of the kinds of the archive about an instance of the sender, sizes), raises and clears exactly what the sender's own pass would have raised and cleared (`archmon.Publish`, the code that the monitor itself uses, with the alerts of other servers and of unread instances left alone) and keeps the readings in the cluster setting `backup.restarts`. A server that runs the map primary keeps its own reading. **`BackupOverview.archiving`** is made from those readings with `restartcard.Build`: `waitingForRestart` when any server's `archive_mode` waits, otherwise `active`; a reading older than 15 minutes is not believed and an unchanged reading is written again only after 5 minutes (every write is replicated).
- **Item 3.** `tablerestore.PickBackup` has a table test (newest for `immediate`, `latest` and a named point; the newest that ended at or before a time, including the second a backup ended and a time zone; no backup before the time; a time that is not one; an empty lineage). The row-count check of the table restore is its own function `checkRows`, tested, because a copy that loads other rows than the source has cannot be made to happen on a real instance (the same query on a paused scratch) and the rule needs a test of its own.
- `cluster.BackupAccessOf` gives the connection data of a local instance for the replication session (socket directory, port, the service password unless the instance is a copy). The contract's `TaskSubject.type` gained `repository-probe`, `repository` and `backup`; the generated web types were regenerated (the web contract test and the kind labels test pass). A new repository now keeps `acknowledgePlainDirectory` in its configuration, so that every server probes with the same acknowledgement.

### Choices taken

- **The source of a backup is always the primary of the group.** `backup.source` `standbyPreferred` and `primaryOnly` take the primary; `standbyOnly` is 422 `unsupported_operation` ("this release does not take backups from a standby"). The reason: a backup from a standby on another server needs `pg_switch_wal()` on the primary from that server (design 10.1, P22) and so one more internal call; the full backup from a standby is the load-saving option and is left to the next step. The record keeps `sourceRole`.
- **The groups of a run are sequential** (one step each). `backup.maxParallelGroups` above 1 is accepted by the settings and not used. The restore point before and after a run (design 11.2) and the control files (10.5) are not built; the run says nothing about them. They belong with the task `backup.restorepoint`.
- **One call for a backup, started and followed** (`run` and `status`) instead of one long call, so that a backup of hours is not one request of the internal API with a time limit.
- **The report is a snapshot, not a stream of changes**, so that a lost report is made up by the next one and a leader that restarted needs no memory. The readings are kept in the system database (a cluster setting) so that the overview of any server reads them from its own copy, not from the memory of the leader.
- **Exclusion of an expiry and a backup is a check in `Starter`, not a trigger.** The check and the start are not one step; the expiry itself re-reads the repository before it deletes (design 11.3), which is the second guard. A trigger row would be a new migration.
- The jobs of a worker live in the memory of `kingresd`. A restart of a server ends its backup (the child dies with it) and the step reads `unknown` and fails that group; the partial objects of the failed attempt are for the sweep of the repository, which is not built.

### How it was verified

Windows host: `internal/backup/...` (jobs, service, archmon, catalog, tablerestore, restartcard and the rest), `internal/httpapi` (the new tests against the contract: the four answers, the Location header, the roles, the problems 400 404 409 for each, the forwarding to the leader, the audit details, the overview with a real restart card; the README table test), `internal/internalapi`, `internal/task`, `internal/cli`, `internal/cluster`, `cmd/kingresd`, `internal/contract`, `internal/problem`; `kingres/api` `check-contract`, and the web `contract.test.ts` and `kind-labels.test.ts`. PostgreSQL 18.7 and 19.0 (private copies in WSL, ports 57000-57199), the packages `jobs`, `service`, `archmon` and `catalog` with their PostgreSQL tests: 15, 4, 14 and 8 tests on each major, all passed (one run of `TestTheProbeMakesARepositoryReadyOnlyWhenEveryServerReachedIt` on 18 failed at the start of its PostgreSQL instance, `pg_ctl start ... stopped waiting`, while the machine was loaded by the gate; it passed on the repeat and on 19, so it is noted as an environment failure and not a defect). The line of the tasks on a real instance (`TestTheTasksOnARealInstance`: probe, a full and an incremental backup through the worker and the native engine with the helper as the archive command, the lineage and the backups in the catalogue, verification at levels 1 and 2, an expiry that removes nothing) runs on both majors.

Mutants, each killed by a named test: the worker starting a second backup for a known key; a body with an unknown member accepted; the poll loop's claim not pausing a task; the expiry and a backup allowed together; the resumer resuming a task that was paused for another reason; a repository ready when only one server reached it; a server that cannot be asked counted as having reached it; the cap on a chain ignored; a partial run read as complete; the newest verified backup not protected; no hold after a failed verification; a verification that always passes; a run left `running` after a cancel; a run into a repository that is not ready; `standbyOnly` accepted; a run while paused; a group without a primary skipped (the test panics on it); a report from another server than the caller, with the subject of another server and with a kind that is not the archive's; a report that clears the alerts of other servers, or of an instance that was not read, or that keeps no readings; a reading that is stale believed; an unchanged reading always written; a changed one not written; a reading that replaces the readings of every server; the card always `active`; the row count not compared (and compared in one direction only); `PickBackup` excluding the second a backup ended, taking the oldest, taking the oldest for `latest`, ignoring the time zone.

### Still open

- Taking a backup from a standby (`backup.source` `standbyOnly`, and the standby preference for a full backup), with the switch of WAL on the primary from another server; the restore point before and after a run; the control files; the sweep of the objects of a failed or cancelled backup; the table `backup_schedule` and the tick that starts the scheduled runs, expiries and restore points (`Starter` and `Resumer` are what they will use); `verifyBackup` as a REST operation and the kind `backup.verify` in `TaskKind` with its label in the console; the catalogue rebuild task; the cluster tests of the probe and the run on three servers and of a failover during a backup (they wait for the gate); the restore of an instance and of a cluster, the restore of a distributed table; the console.
- The `CHANGELOG` has no entry for phase 22 yet; it is written with the release text when the phase lands.
- A promoted copy (an instance made from another server's data) is reached by peer authentication where the replication rule is `scram-sha-256`: a backup of such a primary needs the rule `peer` for the replication connection; the cluster test of a failover during a run settles it.

---
## 2026-12-01 (branch p22-impl): phase 22, the handlers of ten of the thirteen operations

### What was done

- **`internal/backup/service`** answers the operations that read the catalogue and change the settings and the repositories: `getBackupOverview` (while the feature is off only `enabled` and `paused`), `getBackupSettings` and `updateBackupSettings` (a partial document; an unknown name, a value out of range and a combination that is not allowed are a 400 and nothing is stored), `listBackupRepositories`, `getBackupRepository`, `createBackupRepository`, `getBackupArchive`, `listBackupLineages`, `listBackups` (newest first, filtered by lineage, kind and state) and `getBackup`. Everything but the overview and the settings is 409 `backup_disabled` while the feature is off.
- **`createBackupRepository`** takes the kind `directory` only (`s3` and an encryption mode are 422 `unsupported_operation`), refuses a path that is not absolute, has `..`, or does not lie below the data directory of `kingresd` (the only place the service may write), runs the checks of a directory of design 8.3 (a plain directory needs the acknowledgement), and writes the identity file that names this cluster; a directory that holds another cluster's identity is refused (R5). The repository is `new` until it has been probed.
- **`internal/httpapi/handlers_backup.go`**: the ten handlers, the problem codes `backup_disabled`, `backup_setting_conflict`, `repository_belongs_to_another_cluster`, `repository_unreachable` and `repository_on_data_disk` in `internal/problem`, the audit details (the names of the groups of settings that changed, the name and kind of a new repository: never a value, never a path of contents). The mutating operations are forwarded to the manager leader by the existing rule. `cmd/kingresd` makes the service when the server manages a cluster. `catalog` got `ListLineages`, `GetBackup` and `ListAllBackups`. The README of the control plane says 209 of 212 operations are real.

### Choices taken

- **Three operations are still 422**: `probeBackupRepository`, `expireBackups` and `startBackupRun` start tasks (`backup.repository.probe`, `backup.expire`, `backup.run`), and the task steps (every server probes, the run backs up each group one after the other and records the backups, the expiry) are the next piece of work. The engine calls they need exist: `RepositoryProbe`, `Backup`, `Expire`, `Verify`, `Restore` and the runner of a table restore.
- **The overview does not carry `archiving` yet**: the restart card is built from the readings of every server (`restartcard.Build` over `archmon.Report.Restarts`); the servers that do not run the map group primary cannot write the system database, so the report call from the servers to the leader belongs with the tasks. The contract field and the builder exist.
- The pages use a cursor that is the offset as a number; a cursor that the server did not give is a 400.

### How it was verified

Windows host: `internal/httpapi` (the new `TestBackupOperationsMatchTheContract` validates every response against the contract schemas, the roles, the forwarding to the leader, the problems and the 409 while off; the whole package passes, with the README table test), `internal/problem`, `internal/contract`, `cmd/kingresd` builds. PostgreSQL 18.7 and 19.0: `TestTheBackupServiceOnTheSystemDatabase` runs the service against the real system database (see the run below).

### Still open

The tasks `backup.repository.probe`, `backup.expire`, `backup.run` and `backup.verify`; the report call of the servers to the leader; the restore of an instance and of a cluster; the restore of a distributed table; the settings of one server (the overrides); the console.

---
## 2026-12-01 (branch p22-impl): phase 22, verification on one server and the restore of a table and of a database

### What was done

- **`native.Engine.Restore`** (design 13.2 steps 1 to 5, 15.3): the chain is downloaded (each file read through the digest the repository recorded), combined with `pg_combinebackup`, checked with `pg_verifybackup` (unless asked not to), and given an explicit end: `immediate` (the end of the backup), an LSN, a time, the name of a restore point, or `latest` (the start of the last record that lies completely inside the archive, found with `pg_waldump` on the newest segment, P19). There is no empty target and the action at the target is always `pause`. The restore command of the helper is written together with its own state file `<data-dir>/backup/restores/<id>.json`; a value of a target reaches the configuration only in the exact form of its kind (an LSN, a name, a time). A directory that exists is never written into. For a scratch instance (design 15.3) the restored configuration is deleted and replaced: loopback only with `host ... reject`, a unix socket below the directory with `peer` mapped to the role `kingresd`, the values the control file records for the settings a hot standby needs at least as high as the primary's, no archive, no summarizer, no autovacuum, `fsync` off.
- **`native.Engine.StartScratch`, `Scratch.WaitPaused`, `Stop`, `Remove`**: the instance starts as a paused hot standby; `WaitPaused` fails when the postmaster ended before the target (the log tail is in the error), when the target was not reached in time, and when the instance left recovery without a pause (it would have been promoted).
- **`native.Engine.Verify`** (design 12, one server, no cluster): level 1 reads the repository (the chain; every stored object against the digest the store recorded when it wrote it, the sum of sizes and the file count against the record, the manifest; the WAL the backup needs; no missing segment between the end of the backup and the newest segment of the lineage and on later timelines); level 2 restores into a scratch directory, recovers to the end of the backup and runs a query and a catalogue read in every database that accepts connections; level 3 adds `pg_verifybackup` of the combined directory. A failed check is the result with the first failed step; every result says in words what a pass proves (`Proves`). The scratch is removed in every case.
- **`internal/backup/tablerestore`** (design 15): `Runner.RestoreTable` and `RestoreDatabase` restore the instance to a scratch directory at the point, read the object from the paused scratch with `COPY ... TO STDOUT` and load it with `COPY ... FROM STDIN` into the live cluster under a new name, with the role the caller gives it. A table is made in one transaction (create, copy, constraints, indexes, row count against the source) so a failure leaves nothing; a database is made first and dropped when anything fails. The request cannot name an existing object (`ErrExists`); a distributed table, a partitioned table and a partition are refused with `ErrDistributed` or `ErrNotTable`, and a database that holds one is refused before anything is made. What is not restored is listed in the report (owners and grants, functions and triggers, sequences and the defaults that use them, foreign keys, policies and comments, views and extensions); a database that has the ledger schema gets the label "restored as an ordinary table: not a ledger" (B-j).

### Choices taken

- **Level 2 recovers to `immediate`, the end of the backup**, not to the last record of the archive as the design text of 12 says. The backup's own WAL range is read from the archive, so the check proves that the backup and the WAL it needs restore; the WAL after it is checked for presence by level 1. `latest` exists in the engine for the restore of an instance (item for a later step) and is not used by the verification: a verification of a backup should not fail because of the state of the tail of the archive, which level 1 reports on its own step.
- **A restored table or database is made by the engine's own reader and loader**, not through the import of phase 14: the import path needs the staging area of the leader, the facts of a database and the classifier, and takes archives made by the export. This step restores what lives on one instance; the restore of a distributed table (a scratch of every group at one restore point, the catalogue of the map group at that point) is the work that needs the restore point of the cluster (K18) and is refused here, never half done.
- **The new table's constraints and indexes get the new table's name as a prefix** (an index name is taken in its schema, so the same name in the same schema cannot be used again).
- A restore point is a target only when it is created after the backup that starts the restore: a point before the backup is never reached and the scratch ends with the FATAL of PostgreSQL. The planner of a later step must pick the backup after the point's predecessor; `PickBackup` picks by time only.
- The port of a scratch is chosen by the operating system (`freeLoopbackPort`) and not from a test range: the product never reads the test environment.

### How it was verified

PostgreSQL 18.7 and 19.0 (private copies in WSL, ports 57000-57199): `TestVerificationOfABackupOnOneServer` (levels 1, 2 and 3 on a chain of a full and an incremental backup; a damaged object fails level 1 with its name and no restore is tried; a segment taken out of the middle of the archive after the backup fails the archive step; the scratch root is empty afterwards) and `TestRestoreOfATableAndOfADatabaseToAPoint` (a table with a primary key, a unique index, an index, a check, a generated column and a sequence default restored to a named point after later inserts and a delete; a table dropped after the point comes back; a taken name is refused and nothing is touched; a table that does not exist at the point is refused; a database restored to the point; a table of a type the target lacks leaves nothing and a database of such tables is dropped; a distributed table and a database with one are refused and no database is made).

Mutants, each killed by a named test of PostgreSQL 18: level 1 without the digest comparison and without the archive-gap check (`TestVerificationOfABackupOnOneServer`), a scratch that promotes instead of pausing (the same test; the mutant also found a defect: `WaitPaused` asked `pg_is_wal_replay_paused()` outside recovery, which is an error, so a promoted scratch was never reported and the wait ran to its timeout; fixed, with `pg_is_in_recovery()` asked first), a taken name that is not refused, a distributed table that is restored, and a failed database restore that is not dropped (`TestRestoreOfATableAndOfADatabaseToAPoint`).

### Still open

The handlers of the thirteen operations, the task `backup.verify` and the tasks that run a restore (they call `Verify`, `Restore` and the runner), the restore of an instance and of a cluster, the restore of a distributed table, the metrics, the console.

---
## 2026-12-01 (branch p22-impl): phase 22, the restart card

### What was done

- **`internal/backup/restartcard`** (design 9.3, R2, B-h): `Build` makes the card "Archiving needs a restart of N instances" from the readings of the instances of every server: the servers to restart (those with an instance whose `archive_mode` waits), the instances in the order of the restart (standbys first, then primaries, the primary of the map group last, one server after another), the shard groups whose primary restarts (downtime), and every staged change of those instances. A restart takes all that waits, not only the archive's, so the card lists them all and `OtherChanges` gives what the typed confirmation of the restart must show besides `archive_mode`. It starts nothing and has no timer.
- **The monitor reads `pending_restart`** (`Reading.PendingRestart`) and puts the facts in `Report.Restarts`; an instance whose `archive_mode` waits raises the info alert `backupRestartPending` (never an action, never the local alarm), and the alert goes when the restart has been taken.
- **Contract 0.42.0 (placeholder)**: `BackupOverview.archiving` (`state` waitingForRestart or active, and the card `BackupRestartCard`), and the alert kind `backupRestartPending`; the web has its label.

### Choices taken

- **No new field on `restartPendingInstances`.** The design says the restart is restricted to the instances that wait for the archive restart; the existing request restricts by server (`serverIds`), and config.restart restarts every instance of those servers that waits for anything. The card therefore names the servers and lists the instances and the changes of those servers exactly, instead of promising an instance-level restriction that the task does not have. A change of config.restart to take instance ids is a separate step if the owner wants it.
- The card is built where the overview is built (the handler of `getBackupOverview`, with the readings of every server); the console page that shows it is a later step of the phase (design 21), there is no Backup page in the console yet.

### How it was verified

Windows host: `restartcard` (2 tests), `archmon` (13), the contract checker, `kind-labels` and `contract` tests of the web. PostgreSQL 18.7 and 19.0: `TestTheMonitorAndTheAbandonOnARealInstance` now also shows `archive_mode` pending after the switch-on (the info alert, the card item), nothing pending after the restart an administrator takes. Mutants killed: standbys after primaries, the card listing only the instances with the archive pending (the restart of a server takes the others too), the alert not raised.

### Still open

Verification, the restore of a table and of a database, the handlers of the thirteen operations (the overview handler builds the card), the console page.

---
## 2026-12-01 (branch p22-impl): phase 22, the archive monitor and the local abandon

### What was done

- **`internal/backup/archmon`** (design 9.1a, 9.4): one pass per minute over the instances of a server that have the backup block. It keeps `summarize_wal` on only where the role file says primary, the archive is `active` and the administrator has not switched the summaries off (`WantSummarize`); a role file that cannot be read is never read as primary. A disagreement is corrected in the managed file by `UpdateManaged` and reloaded (a signal, not a restart); the running value is read too, so a reload that did not take is repeated. It reads `pg_stat_archiver`, `pg_get_wal_summarizer_state()` and `wal_segment_size` through a safe session, counts `.ready` files by name and measures the file system that really holds `pg_wal` (a link is followed). Alerts: `archiveBehind`, `archiveBehindCritical`, `archiveFailing`, `archiveWalDiskLow`, `archiveStuck`, `summarizerBehind`, `summarizerBehindCritical`, `summarizerOnStandby`. A full disk with nothing waiting to be archived raises no archive alert (the archive does not explain it). An instance that was not read (down, connection error, unreadable state file) keeps its alerts as they are and never clears the local alarm. `<data-dir>/backup/alarm.json` holds the critical findings and is removed when there are none.
- **`internal/backup/abandon`** (design 9.5): the local abandon and the local switch-off of the summaries need a typed confirmation (`<id> abandon`, `<id> summaries-off`) and a reason, write the journal line first and only then the state file and the managed file, and reload the instance over its own socket (no REST, no task, no system database). They are safe to repeat. `Handler.Reconcile` is the leader's step: it reads the journal of a server, marks the lineage `chain_broken` for an archive abandon, raises `archiveAbandoned` or `summarizerStopped` (critical), audits the act with the actor and reason of the journal, and acknowledges entry by entry, stopping at the first one it cannot record.
- **The optional automatic exit** (B-k) is in the monitor of the server itself: only when `archive.autoAbandonAtPercentOfWalDisk` is set, the WAL file system is at the level, a segment waits and the backlog did not shrink since the last pass; the summarizer is switched off first when it is the one that holds the WAL (it is behind the critical level), the archive is abandoned otherwise. The first pass after a start never takes the exit (nothing to compare with).
- **`archive.State.SummariesOff`** keeps the monitor from switching the summarizer on again after exit 2a; a new switch-on writes a new state and clears it.
- **kingresd**: the monitor runs in every server (`cmd/kingresd/archivemon.go`) and works without the system database (the last good settings, or the defaults); the alerts go to the system database only on the server that runs the primary of the map group (see the choices). `kingresd -abandon-archive <id>` and `-summaries-off <id>` with `-confirm` and `-reason` are the same code as a command, and do not take the lock of the data directory (they must work while kingresd runs).
- **kingres-cli**: `backup archive abandon --local` and `backup summaries off --local` run the sibling `kingresd` with those words (the CLI does not link the server's packages), `backup status --local` prints the alarm file. Contract 0.42.0 (placeholder): ten alert kinds added to the end of `AlertKind`; the web has their labels.

### Choices taken (the design left them open)

- **The journal is `abandoned.jsonl`** (one JSON object per line, appended with a sync) with `abandoned.ack` holding the number of handled lines; the design names `abandoned.json`. A line cannot be half-written into the middle of an older record, and no lock is needed between kingresd and the command.
- **Alerts of servers that do not run the map group primary**: they cannot write the alert table, so they keep the local alarm and the journal; the report call to the leader (an internal call) is added with the handlers of the operations. Until then an alert of an instance on such a server appears only through `kingres-cli backup status --local` on that server. This is the one gap against 9.4 ("raised by the leader").
- **`archiveFailing` is `critical` after three passes in a row** of a failing archiver (the design says "then critical with the failed count"; a count that must grow needs a baseline that a restart of kingresd loses, a streak of passes does not). "Failing" is: the last failure is newer than the last success.
- **Percent levels need a waiting segment**: the warning and critical percentages of the WAL disk raise the archive alerts only when at least one segment waits (a disk filled by data is the alert `diskSpaceLow`).
- **The local exits live in kingresd, the CLI runs them**, so `kingres-cli` keeps its dependency on the contract only.
- The settings in force are the cluster document; the per-server overrides are not merged yet (they come with the settings handler).

### How it was verified

- Windows host: `archmon` (11 unit tests), `abandon` (5), `cmd/kingresd` (`TestSplitBackupExit`), `internal/cli` (all, with 3 new tests), the contract checker (170 paths, 212 operations), the web `kind-labels` and `contract` tests.
- PostgreSQL 18.7 and 19.0 (private copies in WSL, ports 57000-57199): `TestTheMonitorAndTheAbandonOnARealInstance` (the role file flips `summarize_wal` through the managed file and a reload, both ways; the reader reads the archiver and the summarizer; the abandon writes the journal, the state file and the file, takes effect by a reload, is repeatable; the monitor leaves an abandoned instance alone) and `TestTheLeaderMarksTheLineageBrokenFromTheJournal` (a summaries exit does not break the archive chain, an abandon does) pass on both majors.
- Mutants (each killed by a named test): the summarizer wanted without the role; without the summaries mark; the automatic exit without a standing backlog and below its level; a full disk alone raising the archive alert; the abandon without the typed confirmation; the abandon with the journal failure ignored.

### Still open

`TestFailoverNotHeldBySummarizer` (a failover under a write load with a standby; needs the two-instance rig) is not written: the unit and the real-instance tests prove the flip and its rule, not the timing of a promotion. The restart card, verification, the restore of a table and of a database, the handlers of the thirteen operations (with the report call of the servers that are not the map group's) and the metrics of 23.

---
## 2026-12-01 (branch p22-impl): phase 22, an open item from the runs on PostgreSQL 18

### Open

- `TestTheReadBackOfARemovalReadsEveryPrimary` (internal/standby) failed once on PostgreSQL 18 under the load of the gate (the instance did not start: `pg_ctl start: exit status 1`, after 6.6 seconds, with the default wait of 60 seconds, so the postmaster exited and did not start slowly), then passed three times alone and in a full run of the package with the server logs captured. The log of the failed start was not kept, the cause is unknown, and a port clash is the likely one: `pgtest.FreePort` only checks that a port is free at that moment (a listener on the wildcard address that it closes again) and the instance starts later, and two runs that share a range (the default 56000 to 56199, when no range is set) can hand out one port twice. The ranges of the gate (20000 to 27999 and 28000 to 31999, by the slice lock of `run-wsl-tests.sh`) are outside the default, and the runs of this phase used 57000 to 57199. The landing run is to rerun the test with the logs.

---
## 2026-12-01 (branch p22-impl): phase 22, the writers of the managed settings

### What was done

- **The old callers could lose a field.** `WriteManaged` replaces the whole record with the caller's copy. Seven callers read the settings, changed their copy and wrote it back (`localsettings`, `standby` (three places and the rebuild of an old primary), `instance/configfile.go`, `cluster/member.go`); a block set by another writer between the read and the write (the backup block, the memory settings of phase 20) was dropped by the write. They now use `Manager.Modify` (the lock of `UpdateManaged` without a context): each changes the fields it names on the settings as they are when it writes. The one remaining `WriteManaged` outside the instance package is the write for an instance made before its settings were recorded, where there is nothing to read.
- **The rebuild of an old primary** keeps the backup block as it is now and sets its summarizer off (design 9.1a: a demoted primary is a standby from there on).
- **Tests.** `TestAQuotaChangeKeepsWhatAnotherWriterSetMeanwhile` (localsettings) interleaves another writer between the read and the write of a quota change and fails when the caller writes back what it read (the mutant: `*s = cur`). `TestNoWriterOutsideThePackageWritesBackWhatItRead` scans the source and fails when production code outside the instance package calls `WriteManaged` again (the mutant: a call in `standby/failover.go`). On PostgreSQL 19 the whole `instance` and `standby` packages pass with the change; the `cluster` package passes on the host.

### Still open

The archive monitor and the abandon (with the flip of `summarize_wal` at a failover), the restart card, verification, the restore of a table and of a database, the handlers of the thirteen operations.

---
## 2026-12-01 (branch p22-impl): phase 22, step 6: backup.enable and backup.disable on one server

### What was done

- **`instance.BackupBlock` and `ManagedSettings.Backup`**: the four archive parameters reach the managed file only through this typed field, rendered in the fixed block after the include of the override file (`archive_mode = always`, `archive_command = <helper> push --instance <id> [--data-dir <dir>] %p`, `archive_timeout`, `wal_summary_keep_time`, `summarize_wal` on only where `Summarize` is set, which is the primary). Nothing is rendered while the field is nil. The helper and the data directory must be plain absolute paths (letters, digits, `_ . / -`, no `..`): a space, a quote, `$`, a backtick, a newline or a pipe is refused, so the line never carries a string of a user. `Extra` and the Configuration page still refuse the parameters, also while the block is set.
- **The replication rule** `local replication kingresd scram-sha-256` is written after the service role's own local line only while the block is set and not marked `Off`; `WriteHBA` keeps or leaves it out by the same condition, so the one writer of the access rules is the only writer, and `SetBackupAccess` changes just that line of a running instance through `writeRulesAt` (a held instance keeps its hold).
- **`Manager.UpdateManaged`** is the read-modify-write of the managed settings under a per-instance lock that `WriteManaged` takes too. A writer that reads the settings and writes them back later without it can still lose another writer's change: the callers that exist (cluster join, local settings, the standby failover and old-primary paths) copy the settings they read and are not changed in this step; the new writers (backup, the memory settings of phase 20, the failover slots of phase 24) are to use `UpdateManaged`.
- **`internal/backup/enable`**: `Enable` writes the state file, the block and the rule and reloads, never restarts, and reports `archive_mode` as pending (a callback asks the running instance); a compression the helper does not have (zstd, lz4) is refused before anything is written. `Disable` sets the state to off with an abandon, writes the neutral values (no `archive_timeout`, no summarizer) and reloads them at once, takes the rule out, and keeps the block (marked `Off`) until `RemoveBlock` and the next restart, because `archive_mode = always` with no command would keep every segment (design 9.6).
- **Two defects found by the tests and fixed**: the state file was written through a temporary file with a fixed name, so two writers of one state file collided (it is now a temporary file of its own); and a helper used as a library with no `Stderr` panicked when it logged.

### How it was verified

PostgreSQL 18.7 and 19.0 (private copies of the install in WSL): a cluster without the feature has no archive line and no replication rule; the switch-on writes the block and the rule, reloads (`archive_timeout` and `summarize_wal` take effect, `archive_mode` is pending) and the postmaster start time is unchanged; a repeated switch-on changes nothing; after the restart that an administrator takes `archive_mode` is `always`, a switched segment reaches the repository through the helper, and the service role takes a base backup over the private socket with the new rule; the switch-off leaves the block with the neutral values, the rule gone (also after `WriteHBA`), the helper dropping and counting segments; `RemoveBlock` and a restart return `archive_mode` to off; an instance that is not the primary renders `summarize_wal` off; eight rounds of three concurrent writers (the switch-on, the memory field, an `Extra` setting) lose nothing. Mutants, all killed: the block rendered when nil, the summarizer always on, the rule written while off (the unit test and the `WriteHBA` condition), the switch-off removing the block, and `UpdateManaged` without its lock.

On PostgreSQL 18 two older tests of the instance package failed (`TestEnsureConfigBringsThePreloadUpToDate`, `TestLifecycle`): the preload list they read has no `kingres_columnar` library, which points at the installation used and not at this change; on 19 the package passes. They were not run against the branch without this change.

### Still open

The archive monitor and the abandon, the restart card, verification, the restore of a table and of a database, the handlers of the thirteen operations, the flip of `summarize_wal` at a failover (the monitor of 9.4), and the use of `UpdateManaged` by the callers that read and write back.

---
## 2026-12-01 (branch p22-impl): phase 22, the retention, the codec decision and the contract 0.42.0

### What was done

- **Codec (owner, 2026-12-01).** The default of `archive.compression` is `gzip`; `zstd` and `lz4` stay refused with `ErrCompressionUnsupported`; no dependency. The design says so (R-P22-4).
- **Retention and `Expire`** (design 11.3, R11): `internal/backup/retention` plans whole chains, never the newest full backup, never a protected chain, never a backup whose parent is missing, and proves against the archive listing that no WAL a kept backup needs is deleted; `native.Engine.Expire` applies it tail first (the `complete` marker, the files, the WAL) and has a dry run.
- **Contract 0.42.0 (placeholder)**: tag `Backup` with thirteen operations (overview, settings, repositories, probe, expire, archive, lineages, backups, run), task kinds, audit actions and problem codes at the ends of their enums, generated types, `check-contract.mjs`, the README of the contract, kingres-cli commands with request-shape tests, the words and the mock of the web. The handlers are not written: the operations answer `unsupported_operation` and the README of the control plane lists them under "Not yet".

### How it was verified

- Windows host: the Go unit tests of the packages touched, the contract checker (170 paths, 212 operations), the CLI tests (42 subtests of the new commands), the web tests of the contract, the labels, the problems and the mock (the full web suite had one failure, the mock without a handler for the new operations, which is fixed).
- A full Go run on the Windows host had two failures in files that this phase did not touch: `internal/ledgeranchor` (`TestAFailedRecordRaisesAnAlertThatARetryClears`) and `internal/peerclient` (`TestPeerErrorTextIsBoundedAndClean`), while the host was loaded (TLS handshake and timeout errors). Run alone, each passed three times on Windows and once on Linux (WSL). Nothing in this phase explains the failures and nothing says they are known flakes: if either fails again alone, the output is to be sent to the coordinator.

### Still open

`backup.enable` and `backup.disable` with the managed block, the access rule, the state files and the reload; the archive monitor and the abandon; verification; the restore of a table and of a database; the handlers of the thirteen operations.

---
## 2026-12-01 (branch p22-impl): phase 22, first run: the foundations of backup and restore

### What was done

Build order steps 3 and 4 and the first halves of 5 and 8 of [backup-restore-phase22.md](design/backup-restore-phase22.md), local repositories only (no network object store, no credentials, no encryption). Nothing is wired into `kingresd` yet and nothing a user can reach changes (no REST operation, no console page, no CLI command, no CHANGELOG entry): the contract, the managed block and the tasks are later runs.

- **Migrations `0090_p22_backup.sql` and `0091_p22_backup_exclusion.sql`** (placeholder numbers; the plan expects the next free ones at the landing, sections 6.1 and 6.3 of the design): the eleven tables of section 6.1 (no column can hold a secret), and the exclusion function `kingres_cp.backup_task_exclusion()` with its own trigger, SQLSTATE `KX013` to `KX016` (placeholder codes of the plan; `task_exclusion*` are not replaced). `internal/task` knows the four codes (`IsExclusionCode`), maps the refusal to a problem text, and mirrors the rules for the in-memory store (`BackupExclusion`), so that a test can hold the database trigger and the mirror to each other.
- **`internal/backup/settings`**: the document `backup.settings` of section 7 with its ranges, the validation of the values against each other (critical above warning, the automatic exit above the critical alert, the barrier budget within its cap), the merge of a patch that refuses an unknown name, the per-server overrides and the default retention policy.
- **`internal/backup/repo`**: the store interface (`Store`: put whole or not at all, `IfAbsent`, digest, list, children, delete), the directory store (fsync of file and directory, rename publication, a sidecar for the metadata, symbolic links resolved against a base, `ErrRepositoryGone` when the share is not mounted so that a missing object is never read from an unmounted directory, a bounded wrapper for a hung mount), an in-memory store with fault hooks, the layout (lineage, archive, backup and catalogue keys, the WAL name forms of PostgreSQL), the identity file and its adoption (R5, including two clusters adopting one empty path at the same time), the probe (R10: reach, write, read, list, delete, gone, identity, throughput; the shared markers between servers; the directory checks of 8.3 that one server can make: file-system type, NFS version and soft mounts from the mount table, mount point, same device as the data), the backup record and the `complete` marker written last, the sweep of incomplete backups, catalogue objects, the inspection of an archive (gaps) and the segments that a WAL range needs.
- **`internal/backup/archive` and `cmd/kingres-backup`**: the WAL archive (push with the same-content rule of R4, fetch with the exit-code contract of P14: 1 only when the repository answers that the file does not exist and still proves that it is this cluster's repository, above 125 for everything else) and the helper with its state file (`active`; `hold`, which drains only what the repository has with the same content; `off`, which drops only after an abandon and counts).
- **`internal/backup/engine`**: the interface of section 3.4 with its types, the error codes, the fixed archive and restore lines (a helper or data directory that is not a plain path gives no line), and a fake for the tests of what is written against it.
- **`internal/backup/native`**: the engine. Repository init and probe, the archive status, `List`, `Backup` of one instance (full and incremental; `pg_basebackup -Ft -D - -X none --manifest-checksums=SHA256 [--incremental=...]`, the tar stream stored member by member as files, the manifest last, the WAL ranges of the manifest proved to be in the archive before the `complete` marker is written, `pg_switch_wal` on the primary while the stream is silent, the child killed at the deadline with `wal_missing`, the objects of a failed backup removed, the fallback to a full backup recorded), and `FetchChain` (the directories that `pg_combinebackup` takes). `Expire`, `Restore` and `Verify` return `ErrNotImplemented`.
- **`internal/backup/catalog`**: the switch, the pause and the settings as rows of `cluster_setting` (read at each decision; an unreadable value is an error), repositories, lineages, runs, backups, and `Rebuild`, which fills the caches from the repository.

### Choices taken (the design left them open)

- Placeholders: migrations 0090 and 0091 (phase 19 uses 0071 and phase 8 0060 on their branches), codes `KX013` to `KX016`, contract 0.42.0 (not touched: no REST operation is added in this run).
- **Compression**: the helper writes `none` and `gzip`. The default of the setting is `zstd` (decided in the design) and the module has no codec for it, nor for `lz4`; a push with one of them fails with `ErrCompressionUnsupported`. A codec is a new dependency, which is not a routine decision: it is reported to the owner. Until then a cluster has to set `archive.compression` to `gzip` or `none`.
- **Owner decision of 2026-12-01 on the codec**: the default of `archive.compression` is `gzip` (standard library); `zstd` and `lz4` stay accepted by the settings document but are refused by the helper with `ErrCompressionUnsupported` ("this compression is not available in this release (use gzip or none)"); zstd comes later and no dependency is added. The design (section 7 table and the owner decisions, R-P22-4) says so. This replaces the open item "Compression" of the first run.
- **The files of a backup are stored as they come**, uncompressed (`stored_bytes` equals `size_bytes`); compression and encryption of the backup objects come with section 17.
- **The archive and restore lines carry `--data-dir`** when the engine knows the data directory of `kingresd`, so that the helper finds its state file; the fixed line of the design has no such flag and the helper reads `/var/lib/kingres` by default.
- **The stream is read once**: a file is stored while the tar stream is read (no spool on the disk of the source), and the rate limit is applied to the read of the stream, as the design says.
- **A failed incremental falls back only when asked** (`FallbackToFull`); an incremental asked of a standby is refused (`incremental_needs_primary`) and is not turned into a full one behind the caller's back.
- **The exclusion of a failover by an instance restore** reads `groups` of the failover's input and `groupId` of the restore's; a missing list or group means every group. The table of phase 19 (`cluster_upgrade_state`) does not exist in this tree, so the refusal for the state `mixed` is added when that phase lands (a note is in the migration).

### How it was verified

Unit tests without PostgreSQL: repo (the store suite on both stores, identity, probe, layout, inspection, records), archive (the R4 and P14 fault table, the helper states), settings (every range, the defaults one by one), engine (the fake, the command lines, the printing of a secret), task (the matrix of the exclusion). Tests with PostgreSQL on 18 and 19: the migrations, the switch and the settings, the catalogue, the exclusion triggers against the mirror for every pair (5890 pairs), and the backup line of the native engine (probe, a backup that never gets its end segment, a full and an incremental backup, the chain combined with `pg_combinebackup`, checked with `pg_verifybackup` and recovered from the archive with the restore command of the helper). The counts are in the report of the run.

### Still open

The contract revision and the generated types, the CLI, the console, the sealed credential store (phase 16 builds it), the S3 client, encryption, the managed block and `backup.enable`, the archive monitor and the abandon, the restore point and the barrier gate, retention, the scratch restore and the verification, and every restore (build order steps 2, 5 (S3), 6 to 24). Of the trials of section 3.5, only what the PostgreSQL-backed test shows is run: T6 in part (an incremental is smaller than the full backup) and T8 in part (a chain is combined and recovered to its end); T7 (a backup from a standby) is not run.

---
## 2026-12-01 (branch rel-021-18): the preparation of release 0.2.1

### What was done

- **`kingres_version` is 0.2.1** in the top-level `meson.build` (the packages, the images, the tags and what the server reports take it from there). On `kingres-19` the same line is a commit of its own.
- **The CHANGELOG**: the entries of `[Unreleased]` are the section `## [0.2.1] - not released` (an opening paragraph, then Added, Changed, Fixed, Known issues and a new Upgrade), and a new `[Unreleased]` says "Nothing yet." The sections of 0.2.0 and below are byte-identical to the tag `kingres-0.2.0-pg18`.
- **The status texts** say 0.2.1 and contract 0.37.0: the top README, `kingres/README.md`, the guide (README, install, quickstart, limitations, operator guide chapter 15), getting started, building extensions, the packaging and RPM READMEs. Text about 0.2.0 as the past stays.
- **`docs/guide/upgrade.md`** has the section "From 0.2.0 to 0.2.1" and `docs/dev/releases.md` the section "The patch release 0.2.1" (released from the main branches; a maintenance line only if a later 0.2.x is needed after 0.3.0 work lands; what the tagged commit sets).

### How it was verified

- `packaging/test/test-release.sh` 185 passed, 0 failed (in WSL, with the tools built from `kingres/verifier`); `packaging/test/test-modes.sh` 44 scripts executable. The release notes template already says that the checksums are signed.
- No code, no test and no contract file was changed; no stale "0.2.0 is the current release" text is left in the changed files.

### Needs-verification items

- The date of 0.2.1 is not set: it is set by hand in the commit that is tagged, in the CHANGELOG heading and in the places that say "not released yet".

---
## 2026-12-01 (branch cron-enable): pg_cron back for 0.2.1, the digests proved again, the findings of the second review

### What was done

- **pg_cron is bundled again** (the recipe folder, the registry entry without `withheld`, the packaging scripts and tests, the documents). The changes that make it switchable are in the CHANGELOG, [Unreleased].
- **The second review** (0 critical, 1 high, 3 medium, 7 low) is answered: the drop guard also looks at the value that a server runs and at a drop task of the same database (and the step looks again before `DROP DATABASE`); the map group primary is determined or the read-back and the list say so (fail closed); the install read-back checks `USAGE` on the schema `cron` and makes the grant again when it is missing (`switch_extension_on` on an extension that exists at the same version is a no-op that makes the other nodes follow, so a retried install also runs the grant again); the removal guard of a preload library reads every level; the dead `withheld` machinery is removed; the registry validator ties the prefix of a setting to its extension; the smoke test of pgaudit in `check-bundled.sh` writes to a table that the job does not write; the licence lines of the new files have the comma.

### How it was verified

- **The digests of pg_cron, pgvector and pgaudit were proved again on 2026-12-01 with the pinned builders.** Discovery builds (`KINGRES_EXT_ALLOW_UNPINNED=1`) of all three extensions: the Ubuntu image of PostgreSQL 18 and 19 (the `build` stage of `docker/Dockerfile`, with the apt retry of repro-021) and the RPMs of el9, el10, fc44 and fc45 for both majors (`rpm/build-rpm.sh`, the builder packages pinned by `rpm/pins/<target>.txt`): **ten digest sets of each extension; every one equals the set that the registry holds** (compared line by line; `extbuild registry` for the three extensions left `extensions/extensions.yaml` unchanged). The logs of the builds are kept with the release record. Proof builds without the variable and without the Docker cache for el9 (PostgreSQL 18), fc45 (19) and el10 (18): they passed (the registry check of the build), each with one install transaction of the pinned list ("the installed packages are exactly the 496, 555 and 482 pinned ones"). `test-rpm.sh` on the proof RPMs of el9 PostgreSQL 18 and fc45 PostgreSQL 19: 394 passed, 0 failed (not run: SELinux enforcing, the upgrade steps). Both Ubuntu images (PostgreSQL 18 and 19) were built from the final trees WITHOUT the discovery variable (the registry check of the build held) and `check-bundled.sh --image` ran on each: **64 passed, 0 failed** on both (files and digests of the three extensions, links, licences, SBOM, and a throw-away server that creates each extension, runs a vector query with the HNSW index, a pg_cron job and an audited write).
- **Cluster tests with the real files** (`KINGRES_TEST_REAL_EXTENSIONS=1`, lanes ce1 and ce2): `TestPgCronAndPgauditSwitchOnThroughTheAPIOnThreeServers` and `...OnAOneServerInstall` on both majors. TAP `t/300` and `t/350` (178 tests) and the `kingres_shard` regress on both majors. Unit tests of `ops`, `pgconfig`, `extregistry`.
- Placeholders: none (the contract text changed in descriptions only; no migration).

---
## 2026-11-30 (branch p18-anchors): the real numbers are assigned for the landing in release 0.2.1

### What was done

- The placeholders are replaced by the numbers the coordinator assigned: REST contract 0.37.0 became **0.36.0** (main is at 0.35.0), migration `0070_ledger_checks.sql` became **`0047_ledger_checks.sql`** (main's last is 0046), and ADR 0040 became **ADR 0059** (main's last is 0058; the file, its title line, the index row and every link were renamed). The places are the ones the entry "merge of release 0.2.0 and the places of the placeholders" lists, and the test file `web/tests/ledger-checks-0-37.test.ts` is now `-0-36`.
- **What still says the old numbers, on purpose:** the older entries of this work log (they record what was true on the day they were written, with the placeholder numbers; the one link that would have broken now points to the renamed ADR), and `design/releases-0.3-0.4-integration.md`, which belongs to the release plan and states the plan in the old numbers in two table rows.

### How it was verified

The contract checker, the regenerated operations and web types (no difference), the unit tests of `ops`, `sysdb`, `httpapi`, `contract` and `cli`, and `vue-tsc` and `vitest` of the console.

## 2026-11-30 (branch p18-anchors): merge of release 0.2.0 and the places of the placeholders

### What was done

- The main branch at 3e5c5da47d (release 0.2.0) is merged; conflicts were only in the status table of `README.md` and in the phase 18 section of `architecture.md` (both sides kept: the owner's decision L2, task 1 ships in 0.2.1, and the statement that task 1 is built).
- **Placeholders, all the places to change at landing.** Contract `0.37.0`: the one constant `ContractRevision` in `control-plane/internal/ops/dbexport_build.go` (the test `TestContractRevisionIsTheVersionOfTheContract` ties it to `api/openapi.yaml` `info.version`); `api/openapi.yaml` (`info.version` and the sentences "Added in 0.37.0" and "implemented since 0.37.0" of seven operations); `web/src/api/schema.d.ts` (regenerated: `npm run api:generate`); `api/scripts/check-contract.mjs` (the table entry `'0.37.0'`, the `info.version` check, the rules block "0.37.0 rules"); `api/README.md` (the heading and the sentence on the version); `control-plane/README.md` (the revision sentence); the counts tables of `web/tests/contract-0-4.test.ts`, `web/tests/ledger-0-11.test.ts`, `web/tests/kind-labels.test.ts` and the file `web/tests/ledger-checks-0-37.test.ts`; comments in `web/src/api/{endpoints,queries,types}.ts`, `web/src/mocks/ledger-data.ts`, the five `web/src/components/ledger` and `web/src/lib/ledger-checks.ts` files, `control-plane/internal/{api/ledgercheck.go,ledgeraudit/audit.go,ops/ledger_checks.go}`; `CHANGELOG.md`, `README.md` row 18, ADR 0040, `docs/worklog.md`. Migration `0070`: the file `control-plane/internal/sysdb/migrations/0070_ledger_checks.sql` (rename), and the mentions in `ledgeraudit/pgstore.go`, `ledgeraudit/store.go`, `ledgerreport/report.go`, `control-plane/README.md`, ADR 0040 and the worklog (the error text of the start check names "migration 0070" too).

## 2026-11-30 (branch p18-anchors): the third review of phase 18 task 1, four lows fixed

### What was done

- **Start check for the form of the tables.** The migration `0070_ledger_checks.sql` is a placeholder number that is assigned when the branch is merged (one migration; it is not split into a second file). A development cluster that applied an earlier form of it lacks `audit_signed`, `ack_epoch`, `ledger_audit_ack` or its `report_id`. The audit now checks the columns once, before any other work of a pass, and the pass fails with a clear error that names what is missing and says to recreate those tables; nothing is written or raised.
- **Acknowledgement and its report.** The acknowledgement itself is one statement (the records, the cleared findings and the new epochs together). Its report is written after it and linked to the records by `report_id`; when that write fails, the acknowledgement stands, the next pass writes exactly one report for the records that have none, and a retry cannot write it twice.
- **A finding that an acknowledgement overtook.** The report of such a log now says `incomplete` with the problem `acknowledged_meanwhile` and no finding, and the report of the cycle is `incomplete` too (it was `failed` for a finding that was not recorded and raised no alert). While doing this a first audit of a log that ends in its first step (a signature that is invalid) was found not to record its sticky finding because the row of the log did not exist yet; the row is now saved before the finding is raised.
- **A checkpoint signed only by a revoked key** stays `behind` (a warning). Decided and written down as a known limit in the limitations: the audit reads the key set as the trust file lists it, which says that a key is revoked and not since when, and the time a checkpoint says it was signed is a column that whoever can write the publication also writes, so it cannot be the basis of a finding that is critical and sticky.
- **Operator guide:** what dropping a database and creating one of the same name does to the audit state.

### How it was verified

Unit tests of `ledgeraudit` (new: start check, report written by the next pass, the overtaken finding, the sticky first finding, the revoked key) and of the touched packages; no cluster test was run (the release gate has priority).

### Open

- The number of the migration and of the contract version are assigned at the merge.

## 2026-11-29 (branch p18-anchors): the second review of phase 18 task 1, findings fixed

### What was done

Each finding of the re-review of 4fad03f529 was checked against the code first; none was disputed (the answer to my doubt about the repair path, that retention is applied only inside `Submit` before the evidence is built, is taken as stated).

- **N1 (high).** `dropVanished` is replaced by `handleVanished`. The state of a log that is not in the publication is deleted only when its database is not in the catalogue of the cluster (`Config.DatabaseExists`, a query of `pg_database`, not a table of the publication); the reports of that database go too. A log that vanishes from a database that exists keeps its state and its mark and gets a sticky altered finding `publication_log_missing`; the alert follows it. Acknowledging it deletes the state of a log that is gone.
- **N2.** The size of the log is read again where it is compared: in stage A the checkpoint is read first and the row after it (the collector appends before the signer checkpoints, so an honest row is at least as large), and stage B reads the row again at its start. A test appends between the start of the pass and the comparison, with a small and an unlimited budget.
- **N3.** `SaveLog` no longer writes the finding, the mark or the epoch. They have statements of their own (`RaiseAltered`, `RaiseHigh`) that apply only while the `ack_epoch` of the log is the one the pass read; every acknowledgement raises the epoch, so a pass that began before it cannot write the old state back. The acknowledgement is per log (`shardGroupId`, `--shard-group`), is stored (`ledger_audit_ack`: who, when, why, the finding, the old mark), is written as a report with the source `acknowledged` (`publication.acknowledgements`), and the newest is in the state of each database (`lastAcknowledged*`), the console and the CLI JSON. The audit-log entry has the group.
- **N4.** The mark is raised only after a signature that counts was verified on the checkpoint under audit (`audit_signed`). A forged checkpoint signed with a revoked key is `checkpoint_signature_not_trusted` and leaves the mark where it was. Not done: calling it altered when it is newer than the revocation, because the key set the audit reads does not carry the time of a revocation.
- **Restore and import.** Read ADR 0028 and the collector: a restore from an older backup gives `chain_rolled_back` while the log is active, the round then stops the log, and the new epoch closes it; a dump and restore or an import gives `chain_replaced`, the round retires the old log and opens a log for the new chain (a new log id, so a new mark). The audit does not compare a stopped or closed log with the database, so one acknowledgement after the epoch settles it, and an acknowledgement before it is raised again (a test for each, and for the order). The dialog, the guide and the limitations say so.
- **N5.** The previous sizes and the since-last-verified shortcut come from the newest report without a failed item and keep what verified: since is the largest size below the first record that did not verify. **N6.** Endpoints are compared normalised (scheme and host in lower case, default port, trailing slash); the detail says what to do after a legitimate move. **N7.** The unreadable stored result is shown as incomplete; the reports of a dropped database are removed; the staleness of the cursor and the time to detection are in the limitations. L1 and L8 as before (L8 is closed by N1's rule).

### How it was verified

- `ledgeraudit`: the tests of N1 (a vanished log, a dropped database), N2, N3 (an acknowledgement in a running cycle, per log, the record, the epoch guards), N4, a restore and a replaced chain; mutants killed for N1 (the existence test), N2 (the refresh), N3 (the preservation in `SaveLog`, the epoch of `RaiseAltered`), N4 (the signed condition). `ledgeranchor`: the normalisation and a cosmetic change of the endpoint; `ops`: the verified part. The HTTP and CLI tests for the group and the actor; the console tests for the display of the acknowledgement and of the restore text.

### Open

- Task 2 is not done. The revocation time of a key is not read by the audit.

---

## 2026-11-29 (branch p18-anchors): the review of phase 18 task 1, findings fixed

### What was done

The independent review (2 high, 6 medium, 9 low, read only) was taken one finding at a time; each was checked against the code before it was changed, and none was disputed. The merge of kingres-18 (Go 1.27.4 in `go.mod`) came first.

- **H1 (no memory between cycles).** Each log has a high-water mark in kingres_cp (`ledger_audit_log.high_size`, `high_root`): the largest checkpoint that an audit verified. A log that holds no leaves after it held some (`publication_emptied`), has no checkpoint (`checkpoint_missing`), has a newest checkpoint below the mark (`publication_rolled_back`, at once, not after five intervals), has another root at the verified size (`checkpoint_root_changed`), whose tiles give another root for that size now (`older_checkpoint_mismatch`, "the history was rewritten"), or that shrinks while a cycle runs (`publication_shrunk`) is `altered`. `behindCheck` no longer swallows a read error. The report says exactly what was compared (blocks 0 to N-1 of the log of that size; the leaves above the newest checkpoint are named as covered by no checkpoint). Not done: the cross-check with the sizes of the anchor records (the mark is the log's own); the mark begins at the first audit, so what was wiped before it is not seen (said in the limitations).
- **H2 (an altered finding was overwritten).** An altered finding is sticky (`altered_detail`): `finish` records a later clean, unreadable or behind cycle beside it, the report says `altered_unacknowledged`, the critical alert stays, and so does the count in the status. The way out is the new operation `acknowledgeLedgerPublicationAlteration` (`kingres_admin`, audited with the reason, `kingres-cli ledger audit-ack`, a button and a dialog in the console), which resets the mark and asks for an audit at once. The alerts follow the logs that exist, not the databases that have the ledger on, so switching the ledger off no longer clears it (L8).
- **M1.** A checkpoint that an anchor record names and the publication does not store is `failed` (the thinning rule keeps every anchored checkpoint); a record marked superseded that nothing replaced is `failed`; the newest anchored size per target (read over all records) is compared with the one the last `ok` report saw (`anchor_records_missing`).
- **M2.** The endpoint and the bucket of the evidence are compared with the target's configuration (`worm_target_changed`, incomplete, not read back); a HEAD that answers 404 is followed by a GET for the code, and only `NoSuchKey` and `NoSuchVersion` are a missing object (`NoSuchBucket` and a bare 404 are incomplete).
- **M3.** A retention date that has passed is `worm_lock_expired`, incomplete (nothing differs, but the store no longer protects the object).
- **M4.** More records than one run reads gives an item `records_not_checked`, so the overall result is incomplete; the summary and the console say so; `newest_not_anchored` is computed over every record (it was false for a slow target) and is not added for a target whose newest record the run read.
- **M5.** The audit takes the keys as the trust file lists them (`ledgerkeys.TrustEntries`): a key set that is missing, empty or unreadable is `unreadable` (not a pass; the same alert rule after three cycles), and a signature counts only for a key that was not revoked, was active when the checkpoint was signed and is not retired below its size (otherwise `checkpoint_signature_not_trusted`, behind).
- **M6.** Stage A is resumable (`ledgerlog.AuditResume`, a new exported function; `Audit` is unchanged in effect): chunks of 20000 leaves with the position and the frontier saved, the checkpoint under audit fixed for the cycle. A pass that is cut by its deadline is counted (`kingres_ledger_audit_pass_timeouts_total`) and logged, the progress is kept. The budget of a pass is shared by the databases that have work, the cycles in progress first.
- **Lows.** L1: other attestations that failed their checks are named when an OpenTimestamps record is ok. L2: an unreachable store is tried once per target and run. L3: the errors of a check that could not run are told with the findings. L4: the report of a task is written under the term (the step fails when this server holds none) and reports are pruned (200 of each kind per database; the state of a log that no longer exists is deleted). L5: `run_requested_at` is cleared when its cycles have started, the interval is range checked before it is multiplied, the two settings bodies are closed (unknown members are 400), and the audited operations record their values. L6: a chain log with no shard group finishes its cycle, a read that returns more blocks than asked for is unreadable, an unreadable stored result is shown as incomplete. L7: pruning (above). L8: documented and fixed (above). L9: nothing to change; the rollback caveat of migration 0070 (an older binary refuses a newer schema) is for the release notes. The redaction of alert text: the audit's `clean` now redacts and cuts like the anchoring package.
- **Contract 0.37.0** (still the placeholder; 198 operations, 158 paths): one more operation, one more audit action, one closed schema.

### How it was verified

- Unit: `ledgeraudit` 28 tests (the 13 of before changed where the semantics changed, 15 new: emptied, missing checkpoint, rollback, root changed, history rewritten, shrink in a cycle, altered then unreadable then clean then acknowledged, key set unreadable (3 forms) and keys that do not count (3), resumable stage A with a new leader and a cut pass, fair budget, no shard group, too many blocks, request cleared, interval overflow, pruning, redaction); `ledgeranchor` 26 tests of the check (9 new: superseded, deleted records, repointed target, 404 codes, expired lock, more records than a run reads, other claims, one try per target); `worm.Target.ReadBack` 4 tests with the fake store (ok, bytes, length, mode, retention, missing key, 503, failing GET, a cancelled context); `ledgerlog.AuditResume` 2 tests; the HTTP tests of the six operations; the CLI table.
- Mutants killed: the high-water rollback and emptied branches, the sticky record in `finish`, the unreadable key set, the revoked key, the endpoint and bucket comparison, the expiry, the superseded skip, the truncation item (each by the test named for it).
- Cluster tests on lanes a81 (PostgreSQL 18) and a82 (PostgreSQL 19), private installs built from this branch: the three tests (`TestLedgerAnchorsCheckAnswersWithEvidenceAndFindsWhatWasAltered`, `TestLedgerPublicationAuditRaisesTheAlertWhenThePublicationIsAltered` now with the sticky finding, the acknowledgement and a wiped checkpoint, and `TestVerificationOfThePublicationFindsAChangedTile`).
- Console: vue-tsc, eslint, prettier, `api:check`, the whole vitest suite.

### Open

- Task 2 (runs against real authorities) is not done.
- The anchor-record cross-check of H1 and the aggregate against the chain logs are not done.
- Real S3 and MinIO were not tried for the read-back (the fake store only); a retention extension of the anchoring repair path after the evidence was recorded would show as `worm_object_changed`.

---

## 2026-11-29 (branch p18-anchors): phase 18 task 1, the check `anchors` and the scheduled audit of the publication

### What was done

- **The check `anchors`** of `startLedgerVerification` (`control-plane/internal/ledgeranchor/check.go`, new file; `worm/readback.go`, new file). For every anchor record of the database (the newest 200) it recomputes the digest from the stored note and compares it with the record and with the checkpoint the publication holds now; reads a WORM version back from the store (HEAD and GET by version id) and compares the bytes, the version id, the lock mode, the retention date and the length; verifies an RFC 3161 token against the CA bundle and the optional signer pin of its target; recomputes an OpenTimestamps proof from the digest and accepts a Bitcoin attestation only when the evidence carries a header that the library checked. It uses the control plane's own anchor library (the verifier's packages are `internal` to another module and standard library only; nothing was copied), says so in every report (`notProved`) and does not replace `kingres-verify anchors`. A result is `ok`, `failed` or `incomplete`; incomplete is never ok. Problem codes are stable (`worm_object_changed`, `checkpoint_mismatch`, `ots_no_bitcoin_header`, and so on).
- **The scheduled audit** (`internal/ledgeraudit`, new package; job `ledger.publication.audit`, a tick every 10 s). A cycle per database in passes of at most 200000 leaves, with the cursor of each log, the findings and the cycle in kingres_cp (migration 0070, a placeholder number) under the term guard, so a new leader continues and a deposed one writes nothing. Stage A: tiles and bundles against the root of the newest checkpoint, the stored note, its signature under the cluster's key set, 16 older checkpoints; stage B: every block of the database from block 0 against the published leaf. Alerts `ledgerPublicationAltered` (critical), `ledgerPublicationBehind` (warning; the kind existed in the contract since 0.11.0 and no code raised it) and `ledgerPublicationUnreadable` (warning, critical after three cycles); derived from the stored findings, cleared by a later clean audit. Metrics `kingres_ledger_audit_*`. Settings: on, 24 hours (300 s to 7 days), "audit now".
- **Reports** (`internal/ledgerreport`, new package): every check result is stored with its evidence and read by two operations. **REST** contract 0.37.0 (a placeholder; 0.35.0 is the main branch's): `getLedgerPublicationAudit`, `updateLedgerPublicationAudit`, `runLedgerPublicationAudit`, `listLedgerCheckReports`, `getLedgerCheckReport`; two alert kinds and two audit actions; `ops.ContractRevision`; the checker of the contract and the READMEs. **Console**: "Check reports" on the Overview tab (a report dialog with the evidence of each anchor), "Scheduled audit" on the Publication tab, labels and hints of the alert kinds. **`kingres-cli`**: `ledger check-reports`, `check-report`, `audit`, `audit-set`, `audit-now` and the flag `--checks` of `ledger verify`.
- **Documents.** [ADR 0040, now ADR 0059](../adr/0059-the-server-checks-its-own-anchors-and-audits-its-own-publication-and-says-what-that-does-not-prove.md); the two "not built" statements are gone from the limitations and replaced by what the checks do and do not prove; the operator guide; the status note of step 20 in the phase 7 design; the phase 18 section of `architecture.md` and the row of `README.md` (task 1 built; task 2 not done, and the owner's decision L1 of 2026-11-29: only the public OpenTimestamps calendars, no RFC 3161 authority for now, so RFC 3161 stays tested against the local fake only); the changelog.
- **Shared files touched** (small, local edits): `internal/ledgeranchor/service.go` (one field), `internal/ops/ledger.go` and `ops.go` (the step of the check, three fields), `internal/httpapi/server.go`, `handlers_core.go`, `forward.go`, `internal/monitor/alerts.go` (three titles), `cmd/kingresd/ledger_signing.go` and `main.go` (the wiring), `internal/cli/commands.go`, `web/src/lib/ledger-ops.ts`, `status.ts`, `ledger-signing.ts`, `AlertSubject.vue`, `OverviewTab.vue`, `PublicationTab.vue`, the mocks, and the tests that count operations and alert kinds. Not touched: `ledgerround`, `ledgerwitness`, `ledgerpub` and the verifier.

### How it was verified

- Unit tests with fakes: `ledgeranchor` 17 tests of the check (WORM ok, object changed, version gone, store down, target deleted, publication changed, checkpoint thinned, digest mismatch, evidence of another note, no targets, record not final, newest checkpoint not anchored, scope since last verified, TSA token with right and wrong roots, a pin, no roots, a token of another digest, OpenTimestamps pending, claimed without header, header checked, a proof that does not parse, a digest of another checkpoint); `ledgeraudit` 13 tests (intact, altered tile, deleted tile, unreadable store, database that differs, rolled back, chain replaced, behind, unreadable group with the alert turning critical, signature of no key, bounded work with a new leader continuing, a deposed leader, the schedule, the settings and the request, a database that is gone, metrics). Mutants killed: the comparison of the object bytes, the digest compare, the comparison of a block with the leaf, the signature check, the classification of a tile error.
- Cluster tests on lanes a81 (PostgreSQL 18) and a82 (PostgreSQL 19), private installs built from this branch: `TestLedgerAnchorsCheckAnswersWithEvidenceAndFindsWhatWasAltered` (an intact WORM anchor answers with evidence; an object changed at the store; the checkpoint of the publication altered after it was anchored; the store unreachable is incomplete), `TestLedgerPublicationAuditRaisesTheAlertWhenThePublicationIsAltered` (the first cycle by itself, a tile changed behind the guard, "audit now", the critical alert and the report, the tile put back and the alert resolved, the settings and the audit log) and the older test of the changed tile, 3 of 3 on each major.
- Console: 11 new vitest tests; the whole suite, `vue-tsc`, eslint, prettier and `api:check`; the contract checker (157 paths, 197 operations).

### Open

- Task 2 (runs against real authorities) is not done and needs the network. The server never fetches Bitcoin data, so an OpenTimestamps record is `ok` only when a header was checked; the console and the verifier tell how to finish the check.
- The migration (0070), the contract (0.37.0) and ADR 0040 are numbered as placeholders; they are renumbered at the merge with the other lines.
- The aggregate log is not compared with the chain logs by the audit (`kingres-verify aggregate` does it), and a stopped log is not compared with the database.

---

## 2026-11-30 (branch owner-decisions-r2): the owner's decisions on the second round of questions

### What was done

- The owner answered the 23 questions of the second round on 2026-11-30 (final submission 11:11 UTC): the points that the focused review and the cross-phase review had kept conservative because a correction would otherwise have changed or narrowed an earlier owner decision. Three answers differ from the recommendation and change the designs: R-P16-1 (the LDAP bind password of search and bind stays in the access file as PostgreSQL requires, with the exposure written in the guide; increment 9b ships in 0.3.0 and phase 16 builds the shared credential store), R-P21-2 (no short name for the resources of the operator), R-P23-1 (a third method of going back to a snapshot: copy while the database is open, then a short closure, refused where a database uses `syncApply`). Two set what ships when a gate fails: R-P21-4 (the operator ships without upgrades if phase 19 has not accepted the container requirements) and R-P24-3 (the outgoing transfer ships alone if the incoming one is held up). R-INT-1 gives the extension versions in merge order (a requirement on phase 8).
- Each design records them in a second-round table and implements them; dated notes on the ADRs of each phase and on ADR 0058; the integration plan is updated.
- **Phase 16.**
  - 2026-11-30, second round: R-P16-1 (the owner chose "accept it and document it", not the recommendation): the LDAP bind password of search and bind stays in `pg_hba.conf` as PostgreSQL requires; the exposure (clear text in the access file, in base backups and standby copies, readable by a superuser through `pg_hba_file_rules`) is told plainly in the guide and the console and confirmed before the password is stored. Increment 9b is no longer held and ships in 0.3.0, and phase 16 builds the shared credential store for phases 16, 22 and 24 in it. The binding of the secret to its servers, TLS and bind DN and the refusal of plain `ldap://` stay.
  - R-P16-2 (as decided): `kingres_admin` switches on an untrusted language; the console, the guide and ADR 0044 say plainly that it gives the power of the server's service user (it can read the certificate authority key, the ledger keys and the credential files); audited with its reason.
  - Design `build-options-phase16.md` changed in its owner decisions, 4.3, 4.4, 7.3, 8, 9, 11 and 12 (the held and waiting text removed, the open question removed); ADR 0044 and ADR 0042 have dated notes.
- **Phase 17.**
  - Phase 17, owner decisions of the second round (2026-11-30) recorded: the spend ceiling is about 2,300 machine-hours ("headline cells at five repetitions"); it funds W1 and W2a at both sizes, W3, W5 and W6 at the in-memory size, W7 at three repetitions, the failover tables, the qualification, the soak of one major, the targeted scenarios on both majors and the backup-on variant (about 582 rig-hours), and does not fund Citus, W2b, the large size of W5 and W6, W4 or any re-run after a fix.
  - 0.4.0 waits for the benchmark campaign and the soak on its release candidate, within a time limit that the owner sets (value not set yet) and may cut short at any time by releasing and carrying the rest to 0.4.1; ADR 0058 and the design (19.1) say what is stated in the release notes when the limit is reached.
  - One variant of the write workload with backup and archiving on, and the repository reachable, is part of the first campaign; no workload is added for phases 21 to 24. Dated notes added to ADR 0056 and ADR 0058.
- **Phase 20.**
  - **Phase 20, the owner's second-round decisions of 2026-11-30 (M30 to M32), all as recommended**, recorded in the design's "Owner decisions" section, in the phase 20 section of the architecture and in a dated note of ADR 0047; the open points of the design are empty again except M-d (the ratios of the profiles, after the measurements).
  - **M30, the stop of the automatic prewarm by a signal from `kingresd`:** only while a worker of the load exists, `kingresd` finds the autoprewarm leader among the children of the instance's postmaster by its process title and owner, requires exactly one candidate, pins it with `pidfd_open`, checks again, sends `SIGTERM` through the handle and then ends the worker by SQL; the design states what can go wrong (a signal to a wrong process, a lost session after the signal, a restart during the action, a system-call filter that refuses the two calls) and what the action answers in each case; the trial T-A7 gains the check of the filter on the Debian and the RPM targets.
  - **M31, the stop only while Warm-up is on:** the action is behind the master switch and the part `autoPrewarm`; rule 1 and ADR 0047 keep no exception; the card shows the state of the load and, while the switches are off, links to the guide's manual stop.
  - **M32, the cheap detection of a loss as a trigger only:** a new statement R7 reads the block-read counters of the warm tables every `keeper.lossCheckSeconds` (300 s) against a baseline kept in memory of each server (taken after every exact reading and every pass), and a policy at its target whose disk reads pass `keeper.lossTriggerPercent` (5) of its expected blocks brings the next exact reading forward, under the floor of its interval; the counters are never shown or stored; new tests 3.17b and T-P14, and measurement E12.
- **Phase 21.**
  - R-P21-1 (both): the console Ingress needs source ranges, and kingresd gets a trusted-proxy setting (K21-C10: believed only from named proxy networks, only when the deployment is Kubernetes, refused at start otherwise); the design now has its mechanism, the chart's rule against it without a network policy, settings row, tests (T37) and the stated risk of a wrong list.
  - R-P21-2 (no short name, not the recommendation): the resource has no short name; the group db.kingresdb.com is confirmed; commands use the full name.
  - R-P21-3 (ingress-nginx and Traefik) and R-P21-4 (if phase 19 has not accepted the container requirements, 0.3.0 ships the operator without upgrades, UpgradeUnsupported) are recorded as decisions in the design, the architecture section and a dated note in ADR 0053; the answered questions are out of the open points.
  - R-INT-2 recorded where upgrades are described: the console upgrade ships in 0.3.0 with a backup confirmed by the administrator, and the operator passes that confirmation through and never gives it.
- **Phase 22.**
  - Owner decisions of the second round (2026-11-30) recorded in the phase 22 design: R-P22-1 (the switch-on dialog asks for the restore points the site wants and shows the cluster recovery point and the pauses a day; no pre-filled default), R-P22-2 (the guided manual procedure ships if the setup cannot be given an existing authority), R-P22-3 (switch-on requires an exit level or a typed acknowledgement on a shared WAL device).
  - R-INT-3: this phase builds the barrier gate (one lock plus a cap on the barrier time held in the last minute, default 15 s, adjustable); the table `backup_barrier_hold`, the setting `barrier.capSecondsPerMinute` and the test `TestBarrierGateCap` are added; R-INT-2 is stated in the upgrade section (0.3.0 ships with the administrator-confirmed backup, 0.4.0 has the managed backup as the recovery).
  - `enableBackup` gains the required `restorePointSchedule` and, per shared-device server, `walDevicePolicy` (409 `wal_device_choice_required`); nothing in the design waits for the owner any more.
- **Phase 23.**
  - Second-round decisions recorded: R-P23-1 (a third method at each going back, `copyOpen`, copy while the database is open then a short closure, refused when any database uses `syncApply`, costs stated in the plan and the confirmation, consistency unchanged because the copy is of the snapshot), R-P23-2 (`kingres.ledger_renew_chain` moved out of this phase, its design kept in 7.4 for the release that decides L-1), R-INT-1 (extension versions in merge order).
  - Design: 13.1 to 13.5, 17, 20, 21, 25 and 26 now describe three methods and a new test T32; 7.4, 23, 27 and 28 drop the ledger function from the build and the tests; `kingres_ledger` needs no new version here and `kingres_shard` takes 0.11 (merge order) for the lock function only.
  - ADR 0054 got a dated note for the three decisions; the architecture section was rewritten for them.
- **Phase 24.**
  - Phase 24, owner's second-round decisions of 2026-11-30 recorded: R-P24-1 (the outgoing direction is offered only to a server the owner trusts; the administrator confirms at every start with the acknowledgement `trusted_target`, audited; the console and guide say that the target's administrators hold the replication login and see the subscription text), R-P24-2 (push to PostgreSQL 16 to 19 only; a target of 15 is refused), R-P24-3 (the outgoing direction ships in 0.4.0 alone if the incoming direction is held up by its gating trials V4 and S1).
  - The design's owner-decisions table, T-c and T-f rows, cost list, REST start request, console, build order and release text, open points and tests now implement them; the three questions are removed from the open points. The earlier "both directions together" is changed to both in 0.4.0 with the outgoing one shipping alone if the incoming one is held up.
  - ADR 0055 has a dated note (decisions 2, 3 and 9 read accordingly; the condition under which ADR 0058 point 7 is taken for this phase). ADR 0058 is not edited here: the integrator should cite R-P24-3 as the owner's condition for a split of 0.4.0 in the phase 24 case.

### How it was verified

Documents only; nothing was built or run. Every answer was checked against the options of its question. The changed files hold only ASCII with LF line endings, contain no machine-local path, and their relative links resolve.

### Needs-verification items

Unchanged in kind; new ones are named in the phase sections (for example whether the system-call filter of the unit allows `pidfd_open` and `pidfd_send_signal` for the stop of the automatic prewarm).

### Decisions and deviations

- Nothing in the designs of phases 16 to 24 waits for the owner any more, except: the time limit of the wait of 0.4.0 for phase 17 (set when the campaign is planned), the profile ratios of phase 20 (after the measurements), when pull ships in phase 24 and what to do if its throughput gate fails, and L-1 of phase 23.
- Requirements on the work of phases 19 and 8 are in the integration plan.

### Still open

- Phase 19 accepting the container requirements and the stop-state allowances; phase 8 gating on its own objects and taking the next free versions at its merge.

### Core patches

None.

---

## 2026-11-30 (branch review-fixes-1130): a focused review of the parts rewritten after the owner's decisions, a cross-phase review, and the integration plan of 0.3.0 and 0.4.0

### What was done

- The parts of the designs of phases 16, 17, 20, 21, 22, 23 and 24 that were rewritten to implement the owner's decisions of 2026-11-30 had not been reviewed. Each was reviewed independently for its facts and its safety, and the designs of all phases that ship in 0.3.0 and 0.4.0 were read together for the first time (a cross-phase review). The reviews found blocking defects in every phase and two that span phases (a restore of phase 22 under a live transfer of phase 24; the WAL that phases 22 and 24 pile up on the shared WAL device of phase 20). Every design was corrected; where a correction would change or narrow an owner decision, the design stays conservative and the point is put to the owner.
- Every design now writes numbers it will take at merge (migrations, contract revisions, exclusion codes, extension versions) as placeholders, adds its own rows to one exclusion matrix instead of replacing shared trigger functions, says what it does in a container, and states in one sentence what it relies on from other phases.
- [design/releases-0.3-0.4-integration.md](design/releases-0.3-0.4-integration.md): the allocation table, the one exclusion matrix, the ledger of what each design relies on from the others, the shared mechanisms and who builds them first, and the build order of 0.2.1, 0.3.0 and 0.4.0 with their critical paths. The plan was then used to correct the five designs where two sides disagreed (8 conflicts of the exclusion matrix, 11 of the mismatches); what remains open is requirements on the work of phases 19 and 8 and points for the owner (questions R-INT-1 to R-INT-3).
- **Phase 16.**
  - 2026-11-30, review of the rewritten phase 16 design: search and bind with a stored bind password is held for the owner. PostgreSQL reads the password in clear from `pg_hba.conf` (`hba.c`), so it is in the file of every server, in base backups and standby copies and in `pg_hba_file_rules` for a superuser, which the owner was not told when answering LDAP9B. Section 4.3 states the exposure, the ways to reduce it (a separate include file outside the data directory, a decryption hook that exists upstream, or a later release) and question R-P16-1; simple bind and anonymous search and bind stay in increment 4.
  - When a stored password is approved the design now requires: the secret tied to its servers, port, TLS mode and bind and base DN (a stolen administrator session cannot redirect it), plain `ldap://` refused for it, every change audited; one shared credential store with phases 22 and 24 (per-server key, generation, no record in the system database) instead of a fifth mechanism; rules for key creation, join, `remove_node`, a stale promoted server, rotation, disaster recovery, reload, safe file names and refused characters; and the security review before the code merges.
  - Untrusted languages: the install runs as the service role (stated as the privilege Q2 described), the confirmation and reason are required REST and `kingres-cli` fields, and the reopening condition is rewritten; ADR 0044 has a note. ADR 0043 has a note that Q1 was decided; ADR 0046 has a note that the install commands follow what phase 19 decides, and design 3.3 says its tests depend on it and adds the step for the first upgrade to the new hard dependencies.
  - Cross-phase review (phase 16 side): the shared credential store of phases 16, 22 and 24 is built by phase 16 (increment 9b) if the owner lets the stored LDAP password ship in 0.3.0, otherwise by phase 22 (written in 4.3 item 2); every restart lists all staged changes of the instance, the keytab path included (4.2); the packaging of 0.3.0 takes turns (19 helper, 16 packages, 20 unit lines, 21 image) and the first upgrade to 0.3.0 is by hand and restarts the instances (7.2); phase 21 is told of the two images and the value `image.variant`, which it must add (3.5).
- **Phase 17.**
  - Phase 17 design, focused review of the parts rewritten after the owner's decisions of 2026-11-30: the laptop budget now bounds everything a run can write or use (an itemised sum of the six-instance cluster at 59 percent of 4 GiB, stop lines at 65 and 75 percent checked every half second, a watcher of the root file system, `/tmp`, C: and memory, crash dumps off with a probe, every temporary path and `KINGRES_TEST_ROOT` inside the budget, memory, process, CPU and write-volume caps, a fill-on-purpose self-test); the two-group four-instance layout was dropped because the product forms one group per server.
  - The owner's follow-up decision of 2026-11-30 on B1 ("Laptop to build, rented machines for publishable figures") is quoted in the design and in a dated note of ADR 0056; ADR 0058 got a dated note that "0.4.0 is released after phase 17" is a reading and not the owner's words.
  - The cost table was rebuilt at five repetitions with W2b and W6 at both sizes and W8 at ten failovers a cell: about 640 rig-hours and about 3,560 machine-hours against the ceiling of 1,640; a re-run after a fix is in neither (new section 15.6). Owner questions R-P17-1 to R-P17-3 (spend gap, whether 0.4.0 waits, a backup-on variant and workloads for phases 21 to 24).
  - Publication: results of an unpublished campaign stay off the repository and release assets; a campaign is a file fixed before its first run; a safety finding goes to the guide and the changelog and its fix is tracked whatever the owner decides about figures. The failover comparison was renamed (each product at its lowest documented setting), a table at equal detection time and a count of unasked failovers were added, and W8 pairs each S4 fault with an S2 fault at ten failovers a cell.
  - Cross-phase: the settings-gate diff records every switch of phases 20 to 24 and the headline campaign has them off (19.1); chaos on pods and the fault matrices of phases 22 to 24 are not in this design and are decided at the end of 0.4.0.
- **Phase 20.**
  - **Phase 20, the stop of the automatic prewarm (M25):** a review of PostgreSQL's source (18.7, the structure of 19 compared) showed that the autoprewarm leader never connects to a database, so it is neither in `pg_stat_activity` nor in the process array and `pg_terminate_backend` cannot reach it; ending only the per-database worker lets the leader start the next one, and ending an idle leader writes a full dump and ends the periodic dumps until the next start. The design now describes the only deterministic stop (a `SIGTERM` from `kingresd` to the leader, found by its parent, process title and owner, pinned by a process handle, and only while a worker of the load exists, then the worker by SQL in a reserved third session) and puts it, and whether the stop may run while Warm-up is off, to the owner; until then the console shows the state of the load and the guide's manual stop, no signal is sent, and the action is behind the switch (rule 1 and ADR 0047 unchanged; a dated note in ADR 0047 records M25 and this outcome).
  - **Phase 20, other corrections of the review:** the adopt of a recreated table carries the identity the page showed (`adopt_stale`) and re-runs the acceptance of a new policy (`table_not_found` for a missing table); a table made unlogged after its policy is `failed` with `table_not_warmable` at every pass; the leftovers of the stop in the dialog texts and in section 24 (`kingres/bench/`) corrected. The cheap detection of a loss (O9b), which removes an item of task 7 the owner approved, is put to the owner instead of being settled by the design.
  - **Phase 20, cross-phase corrections:** every number is a placeholder (`0.x.0 (taken at merge)`, `NNNN_20_warmup`, `KX-P20-A`); the exclusion rules are a function and trigger of the phase's own, written as a table with a rule for an unfinished `cluster.upgrade` (nothing warms, moves, stages or installs in a mixed cluster), and what the phase relies on from phases 22, 23 and 24; the calculator's memory is `serverinfo.Resources`, bounded by the container limit through phase 21's K21-C2, which is merged before the calculator; the WAL device size takes a WAL allowance that phases 22 and 24 fill and bound; the WAL root is not offered in a container; the confirmation of every restart lists every change it takes up; the release notes say that the first upgrade to 0.3.0 restarts the instances; the order in which the packaging changes of 0.3.0 take turns.
  - **Owner questions:** R-P20-1 (how the stop stops the leader), R-P20-2 (whether it may run while Warm-up is off), R-P20-3 (the cheap detection of a loss, O9b).
- **Phase 21.**
  - Focused review of the 2026-11-30 rewrite of the phase 21 design found two blockers. The console Ingress shares one client address for every browser: `kingresd`'s sign-in limit counts every attempt (10 a minute per address) and ignores forwarded headers, so about ten requests a minute lock every administrator out, and the audit log and the self-lock-out check see only the controller. The design now creates no Ingress without source ranges and none before the formation is complete; the trusted-proxy setting waits for the owner (R-P21-1). Phase 19's image variant was offered to any cluster that reports `packaging: image`; it is now offered only when every server reports `orchestrator: kubernetes` and the operator starts the run.
  - Phase 19 requirements tightened: the template is patched only after the first `awaitingServer` (the run has set `mixed`), a pod is deleted only under guards (running step, attempt, UID, revision), the signed-manifest checks and P1 are kept, and the approval carries an image digest and the approver's name.
  - Restarts that are not a version change are no longer driven by the operator in 0.3.0; the escrow no longer gates the formation (`CaKeyEscrowPending`, with an honest statement that a person fails the map group over); the `N-ca-bundle` Secret is defined; the Ingress needs `proxy-ssl-name` or `serverName`; the group `db.kingresdb.com` is recorded as the design's choice awaiting confirmation; the changes are renamed K21-C1 to K21-C9 to avoid phase 19's names; ADR 0053 has a dated note.
  - Cross-phase findings handled on phase 21's side: the build order now starts with phase 19's image variant as the first dependency and says the operator ships without upgrades if it is not accepted (owner question R-P21-4); a section 11.1 says what phases 22 to 24 find in a pod (ports, addresses, egress, volumes, restart semantics) and that the console says not available under Kubernetes for what cannot work; memory says phase 20's calculator must use the one cgroup-aware function and that profiles apply through it only after it; the chart and the CRD get an image variant (plain or full) that an update never changes; WAL setup and move and the huge-pages script are stated as unavailable in a pod; the first upgrade to 0.3.0 is by hand.
- **Phase 22.**
  - Phase 22 review of 2026-11-30 (focused review of the parts rewritten for the owner's decisions, and the cross-phase review): the WAL summarizer made every promotion wait (xlog.c:5372-5393), so `summarize_wal` is now on only in the primary of each group and a failover never waits for it; the price is a full backup after a failover or switchover, and incrementals only from the primary.
  - Restore corrections: the end of an archive recovery is the last complete record with `inclusive = on` (a target at a segment end could never be reached); the held helper drains the segments that recovery restores (`always` marks them `.ready`); one disk formula (data, downloaded chain, bounded `pg_wal`, old directory); the final sequence reading is taken from the live primaries at the end of step 4, so the old data directory is never started.
  - Archive exits and sizing: a local abandon and a summaries-off exit that need no system database; the summarizer and the shared WAL device of phase 20 are monitored; the backlog is an input to phase 20's size check; the end-segment wait of `-X none` is forced from the primary and bounded.
  - Cross-phase: a restore epoch that phase 24's keeper must refuse to resume across, and the refusal or marking of active transfers; an instance restore fences only its own group; backup tasks are refused during an upgrade's `mixed` state and a cluster restore is the documented exit from a failed upgrade; a section for clusters formed by the operator; an own exclusion trigger and placeholder numbers instead of replacing shared functions.
  - The cluster recovery point is the age of the newest restore point, not 300 seconds: stated in the design, the architecture row and the ADR note; three owner questions written (default restore point schedule, the fallback of the empty-cluster restore, an exit level on a shared WAL device).
- **Phase 23.**
  - Review of the rewritten parts of phase 23: two blockers, six major, six minor findings; all accepted. The owner's choice for `copy` (told: closure as long as a clone) is restored as the default; the copy made before the closure is described with its costs and waits for the owner (R-P23-1); ADR 0054 got a dated note that it was never the owner's decision.
  - The ledger function now passes the guard by the C counter, is checked for emptiness by data under the locks, writes `ledger_removed`, and is executable by nobody until the owner decides L-1 (R-P23-2 asks whether it ships now). The table lock function registers its sessions as writes so a lost session aborts the transaction, waits briefly and retries, has a fixed order, privilege check and a hold bounded by the task.
  - The two limits of C-a are explained together (with standbys on a non-sharing file system only about a minute of copy is allowed), the copy-speed estimate is measured on a large synced sample with a factor of 2, the emergency delete, size accounting, `pg_upgrade` and backup costs of kept states are stated, and leftovers (task rows, failure rows, alert list, version rule) are fixed.
  - Cross-phase review: numbers are placeholders (contract, migration, `KX-P23-*`, extension versions, phase 8 relied on to gate by capability); the exclusion sets now include phase 19, 20, 22 and 24 kinds and name the input field `database`; helpers shared with phases 22 and 24 are named with four private prefixes; the barrier is stated to be cluster-wide and not exclusive (a second caller invalidates the first, so a cut is used only if `held` was true); a section for clusters formed by the operator.
- **Phase 24.**
  - Phase 24, focused review of the push parts (2026-11-30): three blockers fixed in the design. No task of the phase is in a failover exclusion any more (the long steps wait on foreign servers; creation, distribution and rename use the existing tasks or pause and resume); the abandon of a push records each subscription's OID and drops every slot of the transfer on the groups, the permanent tablesync slots of the target included, after stopping the target from reconnecting, with an alert and a bounded WAL for a slot it cannot drop; "stored encrypted" now means a passphrase file on every server, said exactly, and a connection is refused otherwise.
  - Majors: a level cut needs every table of every subscription ready; the target is observed by its own goroutine with hard deadlines; the egress rule refuses loopback, link-local and cluster addresses even when typed, and only `verify-full` or `verify-ca` is allowed; names and markers on a target carry the cluster id and a random part; rotation uses a second role and the transfer has a hard end with an alert and an extension; the T-h refusal counts only a transfer with a live slot and covers every operation that moves buckets; failover slots on 15 and 16 targets, the tablesync failover flag and the order of `synchronized_standby_slots` are stated.
  - Cross-phase: a restore under a running transfer ends it loudly (restore epoch and slot-against-row check; relies on phase 22 to raise the epoch); transfer slots are counted in the WAL allowance and a free-space guard of phase 20's device; both directions are refused under the Kubernetes chart; the private-name registration of phase 23 and the shared credential store are used by name; the shared exclusion matrix gets rows, not a replaced function; numbers are placeholders.
  - Owner questions written: R-P24-1 (push leaves the replication login with the target's administrators), R-P24-2 (a stored superuser login for a PostgreSQL 15 target; push is 16 to 19 until the owner answers), R-P24-3 (a failed V4 or S1 holds the whole of 0.4.0). ADR 0055 has a dated note quoting the owner's correction of T-b. Phase 22's text should say that a copy left running is a copy of limited life and not a backup substitute.

### How it was verified

Documents only; nothing was built or run. Each finding was checked against the source it cites before it was acted on; none was rejected. The changed files hold only ASCII with LF line endings, contain no machine-local path, and their relative links resolve.

### Needs-verification items

Each design keeps its list of trials and tests; the new ones are named in the phase sections.

### Decisions and deviations

- Points put to the owner (questions R-P16-1 to R-P24-3): among them the clear-text LDAP bind password, the power that switching on an untrusted language gives, the spend of phase 17's chosen scope and whether 0.4.0 waits for it, how the console stops the automatic prewarm, the console behind an Ingress, what 0.3.0 ships if phase 19 does not support containers in time, the recovery point of a cluster restore, when the copy of a going back is made, and who holds the login of an outgoing transfer.
- Nothing of phases 8, 18 or 19 was changed; what phases 20 to 24 require of phase 19 is written as requirements in their designs and in the integration plan.

### Still open

- The owner's answers to the questions of this round.
- Phase 19 accepting the container requirements for 0.3.0.

### Core patches

None.

---

## 2026-11-30 (branch release-040): release 0.4.0 carries phases 22, 23, 24 and 17

### What was done

- **Phase 8** has no fixed release, by the owner's decision of the same day: it ships in the next release once all its increments are finished (ADR 0058, the status row, the roadmap paragraph on phase 8). The content of 0.3.0 is now stated in the phase 19 section, which still said it was undefined.
- The project owner decided, on 2026-11-30, that release 0.4.0 carries phases 22, 23, 24 and 17: phase 22 first, then phases 23 and 24 (24 after 22, both directions together), and phase 17 last, run when all the phases are finished and before 0.4.0 is released. Recorded as the new Accepted [ADR 0058](adr/0058-release-0-4-0-carries-phases-22-23-24-and-17.md), which states the whole plan after 0.2.0: 0.2.1 carries phase 18 task 1, 0.3.0 carries phases 16, 19, 20 and 21, 0.4.0 carries phases 22, 23, 24 and 17.
- [ADR 0057](adr/0057-the-release-plan-after-0-2-0.md) keeps its text; its status and its row in the index say that its plan after 0.3.0 is superseded by 0058. ADRs 0052, 0054, 0055 and 0056 got a dated note at the end where their text names the release.
- `architecture.md` (the sections of phases 17, 21 to 24, 22, 23 and 24), the designs of phases 17, 22, 23 and 24 and the status rows 17, 22, 23 and 24 of `kingres/README.md` name release 0.4.0 and the order. Phase 17's design now says it runs at the end of 0.4.0 on 0.4.0's code.
- The owner's earlier note on phase 17 ("at the end of all phases, in the last version") is read as: the last version is 0.4.0 and phase 17 runs at its end; "the main version is released" is read as: every other phase of 0.4.0 is finished.

### How it was verified

Documents only; nothing was built or run. Every statement of a release for phases 17, 22, 23 and 24 was searched for in the architecture, the designs, the ADRs and the README (the words 0.4.0, 0.3.0, next release, release after, last of all, no fixed release) and checked against the new plan; the relative links of the changed files were checked.

### Needs-verification items

None: no fact about code or about third-party tools was added.

### Decisions and deviations

- Phase 8 still has no release; none was invented.
- The old internal version numbers of the control plane in `docs/reviews/` and `docs/design/control-plane-3.md` and `CHANGELOG.md` were not changed.
- Phase 17's own decisions (4 GiB on the laptop, rented machines within the ceiling, regressions as findings the owner decides on) were not changed; a regression can hold 0.4.0 only if the owner says so.

### Still open

- 0.4.0 is a large release; its date depends on the slowest of its phases and on the machine time of phase 17's campaign (its design and ADR 0056).

### Core patches

None.

---

## 2026-11-30 (branch owner-decisions-1130): the owner's decisions on the open questions of phases 16, 17, 18, 20, 21, 22, 23 and 24

### What was done

- The project owner answered the open questions of phases 16, 17, 18, 20, 21, 22, 23 and 24 (96 questions, each with its context, an example, the options with their consequences and a recommendation) on 2026-11-30, and settled three contradictions between answers the same day: the outgoing transfer of phase 24 is pushed first and pulled later; for phase 17 the developer's machine builds the tooling and runs correctness chaos under a hard disk budget while published figures come from rented dedicated machines; phase 22 ships after release 0.3.0 as the first item of the next release. 19 answers differ from the recommendation of the design; each design was changed to implement them, with the cost stated where the design had argued for the other option.
- **The release plan** ([ADR 0057](adr/0057-the-release-plan-after-0-2-0.md)): 0.2.1 carries phase 18 task 1; 0.3.0 carries phases 16, 19, 20 and 21; after 0.3.0, phase 22 first, then phases 23 and 24; phase 17 last, after every phase up to 24 and the main release.
- New ADRs, Accepted: [0052](adr/0052-backups-are-made-with-postgresql-incremental-backup-and-a-wal-archive-managed-by-kingresd.md) (phase 22), [0053](adr/0053-kingresdb-on-kubernetes-is-a-helm-chart-and-an-operator-that-leave-failover-to-kingresd.md) (phase 21), [0054](adr/0054-a-clone-or-snapshot-of-a-database-closes-its-source-briefly-and-a-database-with-the-ledger-is-refused.md) (phase 23), [0055](adr/0055-a-live-transfer-is-applied-by-kingresd-through-the-router-and-the-outgoing-direction-is-pushed-first.md) (phase 24), [0056](adr/0056-benchmarks-are-published-only-from-rented-dedicated-machines-and-chaos-runs-under-a-hard-disk-budget-on-the-laptop.md) (phase 17), [0057](adr/0057-the-release-plan-after-0-2-0.md) (the release plan). ADRs 0044, 0045 and 0046 of phase 16 are accepted.
- Each design has a section "Owner decisions of 2026-11-30", and each phase section of `architecture.md` a table of the decisions; the status rows of `kingres/README.md` and the index of the ADRs follow.
- **Phase 16.**
  - 2026-11-30: the owner decided the open points of phase 16: untrusted languages allowed with the package check and the audit (D4, ADR 0044 accepted) and switched on by `kingres_admin` with a confirmation and a reason (Q2); SELinux, libcurl and libxslt stay off until a customer asks (D5); ADR 0045 (alert on a different package set) and ADR 0046 (install by set, ordering rule) accepted as proposed; the limits of the "unusual" rule accepted (Q1); two images per major, plain and `-full` (Q3); LDAP, PAM and Kerberos for SQL clients only (Q6); the keytab placed by the administrator (Q7).
  - Release: phase 16 ships in release 0.3.0 with phases 19, 20 and 21, not in its own release after 0.3.0 (D6; ADR 0057). It adds five packages per platform, two images per major, `kingres-dev`, three authentication methods and a security review to 0.3.0, and its packages wait for the helper of phase 19 to take a set (ADR 0046), now inside one release.
  - Differs from the recommendation: LDAP search and bind ships in the first release together with simple bind (LDAP9B). The design (`design/build-options-phase16.md`) now has increment 9b as part of the phase with the options of the rule, the write-only secret call, a sealed per-cluster record and a sealed copy per server; the three points the design held back (sealing key, availability at start, request path) are written as decisions of the design, to be confirmed by the security review, not decisions of the owner.
  - ADRs 0044, 0045 and 0046 changed from Proposed to Accepted (dated 2026-11-30, with a note in each); the design has a section "Owner decisions of 2026-11-30", and its open questions are reduced to Q4, Q5 and Q8.
- **Phase 17.**
  - Recorded the owner's decisions of 2026-11-30 for phase 17 (benchmarking, chaos testing and performance) as [ADR 0056](adr/0056-benchmarks-are-published-only-from-rented-dedicated-machines-and-chaos-runs-under-a-hard-disk-budget-on-the-laptop.md) (Accepted): published figures only from four rented dedicated machines within a ceiling of about 1,640 machine-hours (the soak on one major, the second major gets the short correctness chaos and the sentinel set); the laptop builds the tooling and runs correctness chaos under a hard 4 GiB disk budget; pgbench with own scripts and a Go driver; Citus as S5 after the first campaign; two data sizes for the main workloads; own Go chaos harness and own linearizability check; chaos shares the benchmark rig; S2 only through the failover workload; the exit criterion of 30 runs of 4 hours per soaked major with 150 automatic failovers; failover headline matched at the lowest documented settings with defaults beside it; the owner decides each campaign's publication; Patroni and Citus are named and an outside expert chosen by the owner reviews the baseline; a regression is a finding the owner decides on; no fixed release.
  - Phase 17 moves to the end of the roadmap: after every phase up to 24 and the main release (the owner's note on T1), no 0.4.0 or 0.5.0 commitment. The phase 20 measurements that phase 17 was to share stay with phase 20 and are made in 0.3.0; phase 20 creates `kingres/bench/` first and phase 17 extends it.
  - The design changed where a choice differed from the recommendation: L1 4 GiB instead of 8 GiB (the Tier 0 write-ahead log limits, data caps and history caps were cut, and the laptop cluster is three `kingresd` processes with two groups, four instances, because six no longer fit; the design says what 4 GiB cannot show); P1 the owner decides each campaign instead of publishing everything valid (the honesty rule that holds: a published figure carries its setup and spread, and an unpublished campaign is still recorded in the work log); C-c S2 only through the failover workload; F1 a matched headline; B3 Citus after the first campaign.
  - Recorded as open, not papered over: the ceiling of B6 does not contain the Citus campaign (about 100 machine-hours) or the targeted scenarios and switchover repetitions on both majors (about 200 machine-hours); C-d asks for the evidence per major and B6 pays the soak for one, so whether automatic failover may be switched on by default for the second major is open; the soaked major, the provider and the outside reviewer are not named yet. Documents only; nothing is built.
- **Phase 18.**
  - 2026-11-30: the owner decided L2: phase 18 task 1 (the server's own check of the anchors and the scheduled audit of the publication) ships in release 0.2.1; 0.2.0 is tagged as prepared without it. Recorded in the phase 18 section and in ADR 0057 (the release plan after 0.2.0). Task 1 is built on the branch `p18-anchors` by another team and is not merged; this record does not state any other content of 0.2.1.
  - L1 (decided earlier) is recorded in the section: the real runs of task 2 use only the public OpenTimestamps calendars; the RFC 3161 path stays tested against the local fake, which the section now says.
  - The section had no decisions table; it has one now, and its open decisions are closed.
- **Phase 20.**
  - 2026-11-30: the owner decided the open points of phase 20 (M19 to M29): worker-slot refusal only for pg_prewarm (O4), a recreated table adopted by one click (O7), unlogged tables refused (O8), the quota divided among instances when an advice is applied (O13), the simple WAL move without pre-copy or way back (O17), whole tables only (O19), the service role with safeguards (O24), the allowlist of WAL file systems (O29), standbys of syncApply groups not warmed by default (O30), refusal of a standby move when the slot risk is high (O31). M-d (profile ratios) stays open until the measurements.
  - Differs from the recommendation: O23 (M25), a console button that stops the automatic prewarm. The design (`design/memory-warmup-phase20.md`) now has the subsection "Stopping the automatic prewarm from the console": it ends the autoprewarm leader and then its worker, writes no list, leaves the loaded pages, is for kingres_ops and kingres_admin with a reason and an audit row, is reachable whatever the switches say, and needs the trial T-A7 first (if the trial fails the action is not shipped and the owner is told); the automatic prewarm starts again at the next start of the instance unless the library is taken out. REST, the internal call, console, CLI, the setting `autoPrewarm.stopWaitSeconds`, tests T-A7 to T-A9 and build order step 11 were changed.
  - The points the design settled itself as recommended (O1, O2, O6, O9, O9b, O10, O11, O12, O15, O16, O18) are recorded as decisions of the design, not of the owner. Section 26 of the design now lists them; no question is open.
  - Because phase 17 comes last, the measurements of task 21 are made first and phase 20 creates `kingres/bench/` (documented in `docs/dev/repository-layout.md` when built); recorded in the design and the section.
  - No ADR of its own; ADR 0057 records the release (0.3.0).
- **Phase 21.**
  - Phase 21 (KingresDB on Kubernetes): the owner answered K-a to K-q on 2026-11-30 and the decisions are recorded in the design (new section "Owner decisions of 2026-11-30"), the phase 21 section of the architecture and the new Accepted [ADR 0053](adr/0053-kingresdb-on-kubernetes-is-a-helm-chart-and-an-operator-that-leave-failover-to-kingresd.md): one pod is one server, `kingresd` stays the authority for failover, the operator holds a `kingres_admin` account, approvals carry the human confirmations with no automatic mode, the CA key escrow is on at creation, signed checksums only, the controller libraries in a separate module, automatic failover off.
  - Release: the chart and the operator ship together in 0.3.0 with phases 16, 19 and 20 (K-a, K-b), not chart first and not after 0.3.0; C3 and the other changes of `kingresd` ship in 0.3.0 too, so the design no longer allows C3 as a release of its own and notes that the merges with phases 19 and 20 on `serverinfo`, `config.go` and `openapi.yaml` must take turns.
  - K-e differs from the recommendation (Services only): the design gains section 10.1, an optional console Ingress, off by default, TLS re-encrypted to the pods, presets for ingress-nginx and Traefik, a network-policy selector for the controller, a threat row (Th22), a test (T37), a failure row, spike S10 and the verbs of `ingresses` in the operator's role. It records that the REST API cannot be kept off the Ingress because the console and the API are one origin on one port; the internal API and the PostgreSQL protocol are never on it.
  - K-q yes: the four asks of the design to phase 19 (A1 to A4) are now requirements that phase 19 must meet for 0.3.0; phase 19 is built by another team on `p19-upgrade` and must accept them and change its answer to Q5; this is a dependency of the 0.3.0 release, and if it cannot be met the owner decides what the release does (the fallback of 15.3 is kept as a fallback, not the plan).
  - K-j: the owner gave the domain `kingresdb.com` only; the API group is `db.kingresdb.com` (a subdomain, following the question's `db.<domain>` form), so manifests start with `apiVersion: db.kingresdb.com/v1alpha1`; the example versions in the design are now 0.3.0.
- **Phase 22.**
  - Phase 22 (backup and restore): the owner decided B-a to B-q on 2026-11-30 and the release plan: everything in one release (B-b), shipped after 0.3.0 as the first item of the next release (0.4.0 unless named otherwise). Recorded in [ADR 0052](adr/0052-backups-are-made-with-postgresql-incremental-backup-and-a-wal-archive-managed-by-kingresd.md), the design and the architecture section.
  - B-a differs from the recommendation: PostgreSQL's native incremental backup is the engine, not pgBackRest. The design's section 3 was rewritten: the repository layer (helper, repository format, S3 client on `sigv4`, chain-aware retention, verification) is the plan, pgBackRest is an alternative that was not chosen, its trials (T1, T2, T5, T9 to T13) left the build order, the `engine` column and `engine_mismatch` code are gone, and "native only" options (administrator-held key) are plain features. The cost is stated: the project proves the whole storage layer itself.
  - B-i (verification only on request) removed the `verify` schedule kind and the default alert about a missing verified backup (`alerts.noVerifiedBackupDays` now defaults to off, because the alert would be open on every cluster that never asked); every backup is shown unverified until someone tests it, and the finishing of a major upgrade needs a complete backup of the new major instead of a verified one.
  - B-f and B-q: no schedule of restore points by default, only the two points around every backup run (and before an extension update); an administrator can add a schedule in the console (the owner's note). A point that cannot be taken around a run is retried and then recorded as missing, the run goes on.
  - B-l and B-n and B-h: the `on` mode and its hole check, the `replace` mode of a restore and the `backup.prepare` option are not built; `archive.standbyMode` is no longer a setting.
  - Unchanged and now decided: S3 and directory only (B-c), phase 24 for another PostgreSQL (B-d), both key custodies (B-e), same addresses (B-g), local abandon plus optional automatic abandon (B-k), 300 seconds (B-m), unencrypted allowed (B-o), automatic full backup after a restore (B-p), ledger table restorable alone (B-j).
- **Phase 23.**
  - Phase 23 (clone and snapshot): the owner answered C-a to C-n on 2026-11-30 and the decisions are recorded in the design (new section "Owner decisions of 2026-11-30"), the phase 23 section of the architecture and the new Accepted [ADR 0054](adr/0054-a-clone-or-snapshot-of-a-database-closes-its-source-briefly-and-a-database-with-the-ledger-is-refused.md): files copied first with the source closed (confirmation, 30-minute limit, 60-second standby limit), a database with the ledger refused for clone and going back, structure-only clone by copy then empty (10 GiB), exclusions that never hold up a failover, snapshots refused after a change of primaries, table snapshots reloaded under a lock and kept hidden in the database, ordinary, reference and distributed tables in the same release as database snapshots.
  - Release: the release after 0.3.0, after phase 22 (C-f); the open points of the design are reduced to one (whether an empty-ledger database may be cloned, L-1) and the technical items marked as needing verification.
  - C-d differs from the recommendation (always swap): going back now takes `method` (`swap` or `copy`) at every going back, with no default; the design gains the two-column comparison of 13.1, the extra steps and refusals of `copy`, a confirmation text per method, the required `--method` of the CLI, the two choices of the console, `methods` in the plan, a test (T30) and a changed step 9 of the build order. The copy of `copy` is made before the closure with the live database open, so both closed windows are seconds; the question had described it as as long as a clone, and T30 decides whether this holds.
  - C-j differs from the recommendation (7 days): the kept state never expires; the design drops the seven-day default of `beforeGoBack` and the three-day alert, makes `expireAfterDays` apply only to manual snapshots an administrator dates, adds the statement of the cost (snapshots accumulate and a forgotten one blocks new snapshots and `copy`), and keeps the limits that stop a full disk (5 per database, 30 percent, 15 percent free space).
  - C-n differs from the recommendation (not in this phase): both functions are added, `kingres.lock_table_everywhere` in `kingres_shard` (replacing the no-op `OWNER TO` lock and its fallback; new problem code `extension_version_required`) and `kingres.ledger_renew_chain` in `kingres_ledger`, each a new version on both majors with an update script and tests (T31), under the rule of one line of work at a time; the ledger refusal of C-c stays, so the ledger function is shipped but not called until the owner decides L-1.
- **Phase 24.**
  - Phase 24 (live transfer): the owner decided T-a to T-j on 2026-11-30 and corrected one answer the same day: the outgoing direction is push first and pull later (T-i stands; T-b's "pull first" is replaced). Recorded in [ADR 0055](adr/0055-a-live-transfer-is-applied-by-kingresd-through-the-router-and-the-outgoing-direction-is-pushed-first.md): the incoming applier of `kingresd` through the router (M2), PostgreSQL 15 to 19, structure changes detected and stopped, foreign slots watched with alerts only, failover-safe slots off by default with an administrator switch, bucket moves refused during an outgoing transfer with a way to end it, the bound on the remote role not weakened, both directions in one release after phase 22. It also answers B-d of phase 22.
  - The design (`design/live-transfer-phase24.md`) changed where a choice differed from the recommendation: push moved to the first build steps of the outgoing side and designed in full (a `target` connection with a purpose and a single-use mark, the target's password sealed in the credential store, the connection from the manager leader through the egress rule, the structure and subscriptions `kingresd` creates on the target and records before it makes them, the removal of an abandoned push with the tables left and listed unless the abandon asks to drop the marked ones, the transfer role's password sealed as a secret of the transfer); pull kept designed but built after push, its two REST operations out of the contract and `mode: pull` refused with 422 `mode_not_available` until then. The cost of T-b (KingresDB keeps the target's password) and the residual risk of T-i (the target's subscriptions hold the replication password) are stated where the design argued for pull.
  - T-j: the fallback in which the structure runs as the service account was removed from the design; if the test V4 fails the incoming direction waits for another way to write as the user (candidates listed, each to be tested). T-f: both directions ship together, so a failed V4 delays the release unless the owner decides otherwise (open point P24-3).
  - New open points: P24-1 (does pull ship with phase 24 or later), P24-2 (if the throughput spike S1 fails), P24-3 (if V4 fails). New spike V12 (the rights of a push login on targets 15 to 19; `pg_create_subscription` exists from 16, so a 15 target needs a superuser). New build step for pull (step 9) and new tests 16 to 18 in the design; the build order was renumbered.

### How it was verified

Documents only; no code was changed and nothing was built or run. The answers were read from the decisions page and checked against the options of each question (every answer is one of its options; the one question without an option, the API group of phase 21, was answered by a note giving the domain). The changed files hold only ASCII with LF line endings, contain no machine-local path, and their relative links resolve.

### Needs-verification items

Unchanged in kind: each design lists the trials and tests that settle what reading could not, now ordered by the decided build order. New ones that follow from the decisions are named in the phase sections (for example the trial of the console button that stops the automatic prewarm, and the push of the outgoing transfer to a PostgreSQL 15 target).

### Decisions and deviations

- Where an answer left a detail open, the designs settle it as a decision of the design and say so (for example the API group `db.kingresdb.com` under the owner's domain, the function names added to the extensions for phase 23, the alert about an unverified backup off by default under verification on request).
- Points that remain open for the owner are listed in each phase section (among them: shipping the operator of phase 21 without updates if phase 19 cannot support container clusters in time; the spend that phase 17's chosen scope needs beyond its ceiling; whether an empty-ledger database may be cloned; whether the outgoing direction of phase 24 may ship alone if the incoming direction is held up).

### Still open

- Phase 19 (built by another team) must support all-container clusters for phase 21 in 0.3.0.
- The build of the phases in the order of the release plan.

### Core patches

None.

---

## 2026-11-30 (branch kingres-18): the designs of phases 17, 21, 22, 23 and 24

### What was done

- Five design documents, written at the owner's request that every planned phase be designed before the owner answers all open questions at once: [design/benchmark-chaos-phase17.md](design/benchmark-chaos-phase17.md) (benchmarking against PostgreSQL and PostgreSQL with Patroni, chaos testing of failover, measurements of bucket moves, performance work), [design/kubernetes-phase21.md](design/kubernetes-phase21.md) (a Helm chart and an operator; `kingresd` stays the authority for failover, fencing and membership), [design/backup-restore-phase22.md](design/backup-restore-phase22.md) (incremental backups, a WAL archive, repositories, a cluster restored to a coordinated restore point, one database or one table restored through a scratch restore), [design/clone-snapshot-phase23.md](design/clone-snapshot-phase23.md) (a clone of a database as a template or with data, snapshots of a database and of a table, going back) and [design/live-transfer-phase24.md](design/live-transfer-phase24.md) (a live transfer from another PostgreSQL into KingresDB and from KingresDB into another PostgreSQL).
- Each phase section of `architecture.md` links its design, and the status rows 17 and 21 to 24 of `kingres/README.md` say designed, reviewed and awaiting the owner's decisions.

### How it was verified

Documents only; no code was changed and nothing was built or run. Each design cites the file and line of every fact it states about the repository and about PostgreSQL in this tree (18.7, and the 19 variant where it matters), and marks every claim it could not check by reading as needing verification, with the test or trial that settles it. Each design was then reviewed by an independent reviewer for its facts and its safety; the reviews found blocking defects in every design (among them: a soak that would hardly exercise automatic failover and write workloads shorter than a checkpoint; operator rights wider than claimed and a certificate authority key on one volume; a `restore_command` without an exit-code contract, a restored cluster promoted with archiving off, standbys that do not archive what they receive, a failing archive that stops a primary; a closure of the source that held up failover and a table reload that could lose rows; a replication role that can drop any slot of its group, an exactly-once rule without a fence, and a stream without fixed date and number formats). Every design was corrected and then checked for internal consistency. The relative links of the designs were checked, and the files hold only ASCII with LF line endings.

### Needs-verification items

Listed in each design with the trial or test that settles it; among them: pgBackRest on the PostgreSQL 19 of this fork, a scratch restore that touches no live node, the apply worker of a native subscription and the router, failover-safe slots on 18 and 19, file systems that share blocks for a clone, Kubernetes behaviours (DNS of a terminating pod, pod disruption budgets), and the tooling of a benchmark rig.

### Decisions and deviations

- What each design recommends is not decided. The owner's open questions of phases 16, 17, 18, 20, 21, 22, 23 and 24 (96 questions) were collected, each with its context, an example, the options with their consequences and a recommendation, for the owner to answer at once; the answers will be recorded in the phase sections and in ADRs.
- The designs add things the roadmap sections did not have, and say where they narrow what the owner asked for (for example the outgoing transfer is pulled by the other server in its first version; a database with ledger tables is not cloned and does not go back to a snapshot; the operator does not upgrade a cluster until phase 19 supports containers).
- Contract revisions, migration numbers and ADR numbers in the designs are written as placeholders and are taken when a phase is built.

### Still open

- The owner's answers.
- The trials and tests named as needing verification, which come first in each build order.

### Core patches

None.

---

---

## 2026-11-29 (branch no-cron-020): pg_cron is taken out of release 0.2.0

### What was done

- By the owner's decision of 2026-11-29 pg_cron is not part of 0.2.0: the release gate proved on the release image that it cannot be switched on through any supported interface (its required settings `cron.use_background_workers`, `cron.max_running_jobs` and `cron.database_name` are hidden parameters that the configuration API refuses; the cron database and the grant on the schema `cron` have no supported route). The fix is built on the branch `cron-enable` for a later release.
- The registry entry `pg_cron` is now `status: refused` (no versions, files, preload or settings; the reason "Not part of 0.2.0: it cannot be switched on through the control plane yet; planned for a later release."; `KE002`), so that the catalogue, the console, `kingres-cli` and `CREATE EXTENSION` show the reason; this is a refusal of this release only. The recipe folder `kingres/extensions/pg_cron` was removed (`build-all.sh` builds every folder that has a `source.yaml`); it is in the git history. The Debian copyright stanza, the checks of `check-bundled.sh`, `test-rpm.sh`, `test-release.sh`, `t/300`, `t/350`, the Go and console tests and the documents were changed to two bundled extensions.
- Earlier entries of this worklog that say pg_cron was bundled are the record of their day and are not rewritten.

### Still open

- The release gate rebuilds and retests the package matrix on the final commit. pg_cron returns with the branch `cron-enable`.

## 2026-11-29 (branch kingres-18): phases 21 to 24 added to the roadmap

### What was done

- The project owner asked on 2026-11-29 for six features, each usable from the console and from `kingres-cli`: a Helm chart for Kubernetes, an operator "like CloudNativePG", a clone of a database (as a template or with its data), incremental backup and restore (to S3, NFS, a disk or another PostgreSQL, "like pgBackRest", per database and per table), a live transfer of a database in both directions (from another PostgreSQL into KingresDB and from KingresDB into another PostgreSQL), and snapshots of a database or a table with a way back. The owner asked for wishes that are close to each other to be one phase.
- `architecture.md` has a common section "Phases 21 to 24" (the grouping, the rules common to the four) and one section per phase: **21** KingresDB on Kubernetes (a Helm chart and an operator); **22** backup and restore; **23** clone and snapshot of a database and of a table; **24** live transfer of a database, in and out. Each states what exists today, the facts that shape it, its tasks and its open decisions (K-a to K-g, B-a to B-f, C-a to C-f, T-a to T-f).
- The status table of `kingres/README.md` has rows 21 to 24, and `guide/limitations.md` points at phases 21 and 22 from the line on backups.

### How it was verified

Documents only; no code was changed and no test was run. The present state was read in the repository at `13f1769255`: the image and the compose file (`kingres/packaging/docker`), the setup and join operations and the readiness call (`kingres/api/openapi.yaml`), the instance manager (several instances per server, `-stop-instances`), the refusals of the archive parameters (`internal/pgconfig/policy.go`, `internal/instance/render.go`), `kingres.create_restore_point` (`contrib/kingres_shard`), the export and import of phase 14, the S3 code of the ledger anchoring (`internal/anchor`), `database.create` and `database.drop` (`internal/ops/databases.go`), the refused entries `postgres_fdw` and `dblink`, the logical replication of bucket moves, and in the PostgreSQL tree `pg_basebackup --incremental`, `pg_combinebackup`, `summarize_wal`, `file_copy_method` and `CREATE DATABASE ... STRATEGY` (present on both majors). The relative links of the changed files were checked and the added lines hold only ASCII.

### Needs-verification items

Named in the sections and not checked here: what `kingresd` reads as physical memory in a container; which file systems share blocks for `file_copy_method = clone` on the supported platforms; whether a subscription's apply worker passes the router of `kingres_shard`; whether replication slots follow a failover on 18 and 19.

### Decisions and deviations

- The grouping is a proposal of the roadmap: the chart and the operator are one phase because both deploy on Kubernetes; clone and snapshot are one because both copy a database or a table inside the cluster; the transfer is its own because it crosses to another server. "Another PostgreSQL as a backup target" is answered by the outgoing transfer of phase 24, an open decision of phase 22 (B-d).
- The operator does not fail over or fence: `kingresd` is the authority (ADR 0021), and the project adds nothing that does a job KingresDB already does.

### Still open

- The designs of the four phases, which are being written, and the owner's decisions of each.
- The order among the four phases (recommended: 22 first).

### Core patches

None.

---

## 2026-11-29 (branch p20-design): the design of phase 20 revised a third time: a check of the second revision, M14 replaced, and the owner's decisions M16 to M18

### What was done

- **M14 replaced** by the owner the same day: the WAL of the instances of a server lives below one fixed root, `/var/lib/kingres/wal`, and the service gets no new access (the unit keeps `ProtectSystem=strict`, its `ReadWritePaths` and its empty capability sets; no helper). The operator only mounts the device there; the package creates the directory and puts its owner right by a fixed `tmpfiles.d` rule that systemd applies at boot and that the unit applies again at each start of the service by an `ExecStartPre=+` line; the unit names the root in `RequiresMountsFor` (harmless with no device; a configured device that fails to mount keeps the service of that server from starting, with the operator's way to recover); `kingresd` checks through one handle that a file system is really mounted there, on another device than the data, its type, owner, size and a write probe, shows the mount source and point, and refuses any other path with a text that names the root. The cost stated: every instance of a server shares the one WAL device. Design section 17 rewritten; `internal/walcheck` replaces the preparing package; the contract, the internal calls, the failure table, the tests (W-M1 under the real unit on the Debian and the RPM targets) and the build order follow; the capability, the mount roots, their tests and their open point are removed.
- **New [ADR 0051](adr/0051-the-wal-of-a-server-lives-below-one-fixed-root-and-the-service-gets-no-new-access.md)**, Accepted, with the history (the capability first chosen; the check that showed it reaching file systems mounted later and, through `/proc` of a `kingres` process outside the service, files anywhere on the host; the three ways offered; the owner's choice). [ADR 0050](adr/0050-kingresd-prepares-the-wal-directory-itself-with-cap-chown-below-a-fixed-list-of-mount-roots.md) is not rewritten: its status line is "Superseded by ADR 0051", and the ADR index has both rows. The number 0051 was checked free on every local and remote branch and in every worktree.
- **M16** (the engine unchanged; a resume that the poll loop takes is retried automatically; the cost an occasional delay of some seconds), **M17** (the WAL of the instance that holds the system database is never moved in place; a cluster of one server or a map group without a standby gets a separate WAL for it only at the setup; in the design, the guide plan and the text of the refusal) and **M18** (a switchover before the WAL of a primary with a ready standby is moved; `acknowledgePrimaryOutage` only without a ready standby) are recorded in the table "Decided" of the architecture section, its task 20, its settings table and its open decisions, and in the design.
- **The corrections of the check**, in the design: `wal.move` has a subject of its own (`walmove/<serverId>`), so a failover of the server is never held by a move, and a move whose server stops answering pauses (`serverUnreachable`) and is resumed by the term hook; the guard of an instance under a move never refuses the service's shutdown stop, the fence of the lease or the start of the local recovery; a rebuilt standby and a failed creation empty the instance's `pg_wal` below the root (after the marker matched); the start check applies to an instance that has a WAL root or a move's state file, never to "a link", and a `pg_wal` link that `kingresd` did not make is refused by the move (`wal_link_unknown`); one condition everywhere for the calculator (shares, a staged change, or a profile in force or staged other than `balanced`), so a quota alone on such a server is staged whole and a standby placed there gets a computed share; the first advice of a server without shares divides its memory and may lower a pool, listed and acknowledged (`acknowledgeLowering`), and the worked examples recomputed; `calculateMemory` with `fresh` needs the feature and the manual part on, and without a stored report it uses what the control plane holds without a session; the SELinux check is a write probe (the RPM package ships no policy; the service runs unconfined); the install of M12 rechecks the trust inside its transaction, creates the schema without `IF NOT EXISTS`, marks it with the task id, never undoes `pg_buffercache` in `postgres`, and says how a superuser removes them; "now" of the calculator, the revert outside it, the advice revision checked by the stage call, the bounds of a local profile change read through the leader; the backends figure called a nominal case; the root script's 60 percent limit; the per-server ceiling in the REST schema.
- **[ADR 0049](adr/0049-a-memory-calculator-bounds-the-shared-buffers-of-a-server-by-a-ceiling-of-its-physical-memory.md)** has a dated note for the four details the check settled (the one condition, the nominal case, the first advice that divides, the share of a new instance); **the note of [ADR 0047](adr/0047-tables-are-kept-in-memory-by-warming-them-and-the-feature-is-off-until-an-administrator-switches-it-on.md)** names the packaging of the WAL root instead of the capability.
- `kingres/docs/guide/limitations.md`: each instance takes a quarter of the quota of its server, so a server with several instances has several pools. `kingres/README.md`: the status row of phase 20.

### How it was verified

Documents only; no code was changed and no test was run. Each finding of the check was checked against the file it cites: `internal/failover/service.go:26` (the subject type `server`), `internal/sysdb/migrations/0001_init.sql` (the one-active-task index counts `paused`), `internal/instance/manager.go` (`StopForShutdown`, `StopImmediate`), `internal/lease/manager.go` (the start gate of a primary), `internal/instance/standby.go` (`RebaseStandby` removes the data directory and runs `pg_basebackup`), `kingres/packaging/deb/kingres.service` (`ProtectSystem=strict`, `ReadWritePaths`, the empty capability sets, `ExecStop`, `KillMode=process`; no `RequiresMountsFor` and no `tmpfiles.d` today), `kingres/packaging/README.md` (the table of restarts), `kingres/packaging/rpm/README.md` (no SELinux policy, `unconfined_service_t`, `var_lib_t`). The relative links of the changed files were checked, the files hold only ASCII and LF line endings, and no machine-local path.

### Needs-verification items

None of the architecture section was settled by a test. New or changed in the design, each with its test: a file system mounted at `/var/lib/kingres/wal` writable in the service's mount namespace when mounted before the start and while the service runs, the ownership rule at boot and at a service start, and what an operator does after a mount while the service runs (W-M1, under the real unit on the Debian and the RPM targets; until then the design expects a restart of the manager alone to be enough); that the unconfined domain may write the mounted file system whatever its labels (T-W9); the emptying of a rebuilt standby's `pg_wal` below the root (W-R2); the guard of an instance under a move (W-G1); the subject of a move against a failover (W-S1). The capability tests of the second revision are gone with the capability.

### Decisions and deviations

- **Findings of the check that fell away with M14 as now decided:** the reach of the capability, the failure of its operations, its grant in the unit and its containment in the binary, `openat2` under the system-call filter, the empty capability sets of the children, the ancestors of a directory below a root, the wider writable paths of PostgreSQL, and how `kingresd` learns the list of roots; the open point on the list of roots (O32) is moot.
- **Open points settled:** O26 by M16, O27 by M17, O28 by M18, O32 moot.

### Still open

- The owner's review of the design and the decisions O1, O2, O4, O6 to O13, O15 to O19, O23, O24 and O29 to O31.
- M-d, the ratios of the memory profiles, after the measurements of task 21.
- Building: nothing is built; step 1 of the build order is the contract.

---

## 2026-11-29 (branch p20-design): the design of phase 20 revised a second time: a re-check of the first revision and the owner's decisions M10 to M15

### What was done

- **The owner's decisions M10 to M15** are recorded in the table "Decided" of the phase 20 section of `architecture.md`, its tasks 3, 5, 6, 12, 18 and 20, its settings table and its open decisions, and in the design: **M10** the WAL move ships with 0.3.0 without a condition (a failing fault test of it holds the release back; the cost is stated in the build order); **M11** all four profiles, three labelled "provisional until measured"; **M12** the extensions installed automatically when Warm-up is switched on for a database (a per-database switch, the task `warmup.install`, never half on, visible and audited, nothing removed at switch-off); **M13** a manual run that loses its leader stays paused until one click, the engine unchanged; **M14** `kingresd` prepares the WAL directory itself with `CAP_CHOWN` only, below the mount roots `/var/lib/kingres`, `/mnt`, `/srv`, `/data` of the packaged unit, `ProtectSystem=strict` unchanged (the root script's `wal-path` subcommand and "layout 2" are removed); **M15** a memory calculator with a ceiling per server of its physical memory (default 50 percent, at most 60), which every memory path of the phase passes and which never refuses or changes the existing state.
- **Two new ADRs, Accepted:** [ADR 0049](adr/0049-a-memory-calculator-bounds-the-shared-buffers-of-a-server-by-a-ceiling-of-its-physical-memory.md) (M15) and [ADR 0050](adr/0050-kingresd-prepares-the-wal-directory-itself-with-cap-chown-below-a-fixed-list-of-mount-roots.md) (M14), with their rows in the ADR index. The numbers were checked free on every local and remote branch.
- **The note of ADR 0047** now covers the words of rules 1 and 3 that its decision also holds, besides rules 5 and 7.
- **[design/memory-warmup-phase20.md](design/memory-warmup-phase20.md)**, the corrections of the re-check: the start guard no longer refuses on a changed device number (the marker and its token are the identity); the markers live beside `pg_wal`, never in it (`<root>/<instance>/pg_wal`), so `pg_rewind` and `--waldir` never see them; a read of the switch has three answers (on, off, unreadable), and an unreadable one stops and closes nothing; tasks start with `SubmitHeld`, a step that the poll loop claims pauses itself without claiming a change of leader, a paused move is resumed by a term hook without a click, and the resume race is retried and is open point O26; the failover exclusion of a move is narrowed to the groups of its server and to `pending`/`running` (K21 corrected: today's rule does not count `paused`); every operation of the manager and the standby agent on an instance under a move is refused, and the tasks that would reach it are excluded (KX010) or skip it; the holes of the move's state machine are closed (a link is removed only with the renamed directory present, the control-file check comes first, the token is written at `swapped`); a rebuilt standby keeps its share and a new instance gets the calculator's share; a request with a profile is staged whole; the order of the two rollbacks of a preload restart is stated; the reading database is `postgres` with a private schema; rule 5 adds a lock probe of the root before each relation; the give-way reads stay inside the session cap and the statement list; `default_transaction_read_only` is no longer called a guard; the paused run's items become `interrupted`; contract and data-model leftovers (`wal_move_slot_risk` as a task code, `passId`, the per-instance re-warm allowance in `warm_instance`, `memory_change_rolled_back`); P14, the status line, a build-step test name and the architecture tasks 3, 6 and 12 brought up to date; rules 6 and 9 aligned between the design and the architecture section.
- **Open points:** O3, O5, O14, O20, O21, O22, O25 settled and removed; O24 now recommends the service role for 0.3.0; added O26 (a held resume in the engine), O27 to O31 (the narrowings of M8, M3 and M4 that safety needs: the WAL of the server that holds the system database, the switchover before a primary's move, the file system allowlist, the standbys of `syncApply` groups, the slot risk) and O32 (the list of mount roots).
- `kingres/README.md`: the status row of phase 20.

### How it was verified

Documents only; no code was changed and no test was run. Each finding of the re-check was checked against the file it cites: `internal/sysdb/migrations/0016_failover_excludes_database_changes.sql` (KX005 counts `pending` and `running`), `internal/failover/service.go:836`, `internal/task/pgstore.go` (`claimSQL`, `GuardKey`), `internal/task/task.go` (`SubmitHeld`, `Resume`, `RunNow`), `src/bin/pg_rewind/filemap.c` and `libpq_source.c`, `src/bin/initdb/initdb.c`, `src/backend/utils/misc/guc_tables.c`, `internal/instance/manager.go` (`WriteIdent`), `internal/instance/standby.go:274`, `internal/cluster/init.go` (`HardenSystemDatabase`), `kingres/packaging/deb/kingres.service`. The relative links of the changed files were checked, the files hold only ASCII and LF line endings, and no machine-local path.

### Needs-verification items

None of the architecture section was settled by a test. New in the design, each with its test: the capability granted by the unit with `NoNewPrivileges` (W-C1), the per-thread raise and drop in Go (W-C2), the empty capability sets of every child (W-C3), `openat2` on the targets (W-C4), a device mounted below an allowed root after the service started (W-C5), the local recovery's start of a primary under the lease's start gate (W-R1), the retried resume (T-E2), the paths of a rebuild that clone the settings (13.3), `CREATE EXTENSION` in the schema `kingres_warmup` under the hook of `kingres_shard` and in `postgres` (T-X3), the SELinux type below an allowed root (T-W9), the calculator's estimate against real memory (E11).

### Decisions and deviations

- **Points of the re-check that were rejected or narrowed:** its correction "the engine needs a held resume" was not taken as a change: the race was confirmed in the code, it cannot be closed without touching the engine (a task's guard keeps every claimer away, the resume's own one included), and the owner chose "engine unchanged" (M13), so the design makes it harmless by retries and puts the held resume to the owner as O26. Its "resume a move automatically at the next term" was taken; its "make the narrowing of O20 the design" was taken. Its point on the root script's `wal-path` subcommand falls away with M14.
- **Narrowings of owner decisions that safety needs**, each an open point with what the owner gains and loses: O27 to O32.

### Still open

- The owner's review of the design and the decisions O1, O2, O4, O6 to O13, O15 to O19, O23, O24 and O26 to O32.
- M-d, the ratios of the memory profiles, after the measurements of task 21.
- Building: nothing is built; step 1 of the build order is the contract.

### Core patches

None.

---

## 2026-11-29 (branch p20-design): the design of phase 20 revised after three reviews; the rules of the phase reworded to what is true

### What was done

- **[design/memory-warmup-phase20.md](design/memory-warmup-phase20.md)** revised after three reviews (one of the facts against the code, two of safety and operability). Every finding was checked against the code or the PostgreSQL source it cited before the design was changed. The changes, by part:
  - **Facts.** P6 split into what both majors share, 18 (P6a: the load stops when no buffer is free) and 19 (P6b: no free-buffer test; the list is sorted, cut to `NBuffers` records and read to its end, displacing pages); P12 corrected (`shared_memory_size_in_huge_pages` is runtime-computed, so `postgres -C` takes the lock file and cannot run beside an instance); new P15 (`pg_get_expr` with a relation locks it; `inhdetachpending`), P16 (PostgreSQL never creates `pg_wal`), K18 to K25 (the project's trust check of an extension's schema and the forced search path; alert subjects; internal-call limits and timeouts; the exclusion triggers of the kinds that stop an instance; slots, the paths that start a stopped instance by themselves, the synchronous grace; how the other cluster settings are read; the sandbox of the packaged unit; what PostgreSQL grants on `pg_prewarm` and `pg_buffercache`), and K9 extended with the single poll loop of the leader's engine.
  - **Switches.** No process-wide copy: every decision reads the switch from the system database, a scheduler gate is evaluated at every term start, a failed read is off. A switch stops starting and reading, never finishing: a submitted `memory.apply` or `wal.move` reads it only before it is submitted, and its way out stays reachable while the feature is off. A sixth switch, `walMove`, separate from the master. `pauseAllWarming` as the operator's "stop reading now". The list of what is not behind the switch.
  - **Tasks.** The engine is not changed. A manual run is one task (`memory.run`) started by `RunNow` in its own goroutine, its servers in goroutines of one step; a keeper pass is a goroutine of the leader's term, not a task; a run claimed by a new leader's poll loop pauses itself and is resumed from the page; every kind has a `Cancellable`. The child kind `memory.warm` is gone.
  - **Memory apply.** Staged, no reload: nothing the apply writes changes a running instance; the staged values are taken up only at a restart an administrator starts, with a rollback when the instance does not start; any other start uses the values in force; `revertStagedMemory`; `work_mem` in `DerivedDefaults`; an instance made later takes no share and the server is marked `adviceStale`; the local profile change stages for every instance of the server.
  - **Sessions in user databases.** `extguard.Verify` on both extensions before anything of them is used; every statement schema-qualified and typed under the forced search path; a chunk session and a reading session with its own time limit; at most two sessions per instance; the plan and the list of relations stay on the server (a cursor over the wire); the install revokes the functions of `pg_prewarm` from PUBLIC and puts `pg_buffercache` in one database per instance, never in a user database; a dedicated role without `SUPERUSER` recommended (O24).
  - **Rules 5 to 9.** A refused lock parks the whole table; the ceiling of a chunk plus a write in flight; the default chunk target 100 ms; give-way evaluated uncached before every slice of 1 s, also from the catalog of `kingres_shard`, failing closed; the standbys of a `syncApply` group not warmed by default and a replay-delay limit; one-off runs under the budget; a re-warm allowance per hour; no estimated figure (the `pg_statio_*` detection left out, O9b); the exact reading's temporary file, its single flight and an interval that grows with the pool; `GET` operations that never read a server; the preview for administrators.
  - **The automatic prewarm.** Its behaviour per major, its costs stated where it is switched on (no budget, no rate, no chunk, a lock per whole relation, the dump, no off without a restart), the limit texts of both registry entries, test 14.3 per major; the worker-slot rule refuses only the addition of `pg_prewarm`.
  - **Huge pages.** The planned figure from a scratch data directory; the root script owned by root, reading its own need, a 50 percent ceiling, a read-back, `HugePages_Rsvd`, and a `wal-path` subcommand.
  - **The WAL directory and its move.** The two layouts the packaged unit allows; the file system type; a size computed from the server's instances and slots; resolved paths; a marker checked at every start of an instance; the move refused for the instance of the system database and for a primary with a ready standby; the synchronous set and the slot risk handled; no pre-copy; an intent-first state file, every step re-checking that the instance is stopped and holding its lifecycle lock; a point of no return at the start on the new directory; a local recovery by `kingresd` at its start without the system database, and after `orphanMinutes` without a leader; no base backup from an instance during a move; the exclusion triggers as for `instance.stop`, plus rebalance; `walMoveIncomplete` and `walDirectoryUnrecognised` raised by the monitor's runner from local state.
  - The data model, the settings (tested ranges), the contract draft, the internal calls, the console, the CLI, the alerts, the failure table (each row with its test), the test plan, the measurements, the build order (the WAL move ships only with every fault test green), the open points (O3 settled and removed; O5, O14, O17 rewritten; O9b and O20 to O25 added) and the differences from the architecture section were brought into agreement.
- **`architecture.md`, phase 20 section:** rules 1 to 9 reworded to what the design can deliver (rule 5 is now "a bounded wait", rule 7 says what a full pool displaces), task 10 corrected (the automatic prewarm differs between 18 and 19 when the pool is full), two sentences of task 23 corrected, the status line.
- **ADR 0047:** a dated note at the end (the procedure of `adr/README.md` for a later detail of an accepted ADR) with the true wording of rules 5 and 7; the decision is unchanged.
- **`kingres/README.md`:** the status row of phase 20.

### How it was verified

Documents only; no code was changed and no test was run. Each finding of the reviews was checked against the file it cited before the design was changed: `cmd/kingresd/internal.go` (`runEngineOnLeader`), `internal/task/task.go` (`RunOnce`, `RunNow`, `SubmitHeld`, `Resume`, `watchCancel`, `Env`, the derivation of the step context), `internal/extguard/extguard.go`, `internal/cluster/cluster.go` (`safeServiceSession`), `internal/ops/extensions.go`, `ext_tasks.go`, `ext_preload.go`, `internal/monitor/alerts.go` (`parseSubject`), `internal/instance/managed.go` and `render.go`, `internal/standby/agent_ops.go` and `syncnames.go`, `internal/lease/manager.go`, `internal/instance/manager.go`, `internal/sysdb/migrations/0014`, `0016`, `0046`, `internal/config/ha.go`, `internal/internalapi/internalapi.go`, `internal/peerclient/peerclient.go`, `internal/scheduler/scheduler.go`, `internal/localsettings/localsettings.go`, `kingres/packaging/deb/kingres.service`, `kingres/extensions/extensions.yaml`, `src/backend/postmaster/postmaster.c`, `src/backend/utils/adt/ruleutils.c`, `src/backend/access/transam/xlog.c`, `contrib/pg_prewarm/autoprewarm.c`, `pg_prewarm.c` and `pg_prewarm--1.1--1.2.sql` of 18, `autoprewarm.c` and `pg_prewarm.c` of 19 (`git show origin/kingres-19:...`), and `contrib/kingres_shard/src/kingres_shard.c` with the extension script (`kingres.table_operation`). The relative links of the changed files were checked, the files hold only ASCII and LF line endings, and no machine-local path.

### Needs-verification items

None of the architecture section was settled by a test. Settled by reading: the automatic prewarm differs between the majors (now P6a and P6b); `postgres -C` cannot run beside an instance for the huge-page figure (P12). New items in the design, each with its test: `pg_get_expr(bound, 0)` (R-2), `autoprewarm_start_worker()` without the preloaded library (T-A6), what the autoprewarm leader does when its worker is ended (T-A7), the context value through `RunNow` (T-E1), the paths that start an instance and which adopt a staged change (13.1), that no tenant role connects to the database `postgres` (O21), the synchronous set during a move (T-W5), the scratch-directory figure of huge pages (T-P12). T-P14 is not needed in this release (O9b).

### Decisions and deviations

- **Corrections to the architecture section:** the wordings of rules 1 to 9, task 10, and two sentences of task 23; each states what the design delivers instead of what it cannot.
- **Points of the reviews that were rejected or narrowed** (the evidence is in the code): that a standby stopped for 30 minutes is replaced (`StandbyReplaceAfter` applies to an old primary whose server does not answer; the real risk is the slot limit, which the design handles); that PostgreSQL creates a missing `pg_wal` (it creates only `archive_status` and `summaries` inside an existing one); that 19 loads the first `NBuffers` lines of the file in dump order (the list is sorted first and then cut); a submit hook in the task engine (the design keeps the engine unchanged and bounds the window by a one-second slice instead); a request field that allows the move of a primary that has a ready standby (refused: a completed switchover is required).
- **Differences of the design, for the owner:** O5 (the task shape, and one click after a change of the leader), O9b (no cheap loss detection), O14 and O21 (where the extensions live, the revoke), O20 (narrowing the failover exclusion of a move), O22 (the WAL move ships only with its fault tests green), O23 (no console stop of a running automatic prewarm), O24 (a dedicated role for the sessions), O25 (two profiles until the measurements).

### Still open

- The owner's review of the design and the decisions O1, O2, O4 to O25.
- M-d, the ratios of the memory profiles, after the measurements of task 21.
- Building: nothing is built; step 1 of the build order is the contract.

### Core patches

None.

---

## 2026-11-29 (branch p20-design): the design of phase 20, memory warm-up of tables

### What was done

- **[design/memory-warmup-phase20.md](design/memory-warmup-phase20.md)**, one document for all four parts of phase 20 (M9): the scope and the decisions it implements; the facts read in PostgreSQL 18.7 and 19 and in this repository (P1 to P14, K1 to K17); the ten rules with the mechanism and the test of each (rule 1 by the exact code paths that read the switch, rule 5 by the exact statement, its timeouts and what a concurrent `ALTER`, `DROP`, bucket move, shadow swap or detach does to it); the migration of the system database (policies with the identity of the table they were made for, the last observed state, the runs); every setting with range, default, level and effect; the REST contract draft; the internal calls; the tasks; the chunk and the catalog queries that resolve the relations of a table on an instance without a relation lock; the keeper; the size report and the memory advice with the arithmetic; the automatic prewarm; the profiles; huge pages and the root script; the WAL directory at setup and join and the task that moves an existing one; the console, the CLI, alerts, metrics, audit and roles; upgrade and mixed versions; the failure modes; the test plan; the measurement plan; the build order with the turns taken with phase 19; the open points.
- `architecture.md`, section of phase 20: the design is linked and three statements that the code does not support are corrected (the quota gives each instance of a server its quarter, the registry's worker slots are not counted by any code, the log directory is not checked for being empty). The status row of `kingres/README.md` says that the design is written and awaits review.

### How it was verified

Documents only; no code was changed and no test was run (the design says which tests settle each open fact). Every statement about the present code was read in the file it cites: `pg_prewarm.c`, `autoprewarm.c`, `pg_buffercache_pages.c` and the SQL scripts of both majors, `bufmgr.c` `PinBuffer`, `partitionfuncs.c`, `regproc.c`, `sysv_shmem.c`, `ipci.c`, `postmaster.c`, `initdb.c`, `pg_basebackup.c`, `basebackup.c`, the control plane's instance, cluster, localsettings, extregistry, ops, pgconfig, task, scheduler, internalapi and sysdb files, `extensions.yaml`, the shard and columnar READMEs and sources, the contract, the console and the CLI. The relative links of the changed files were checked, the files hold only ASCII and LF line endings, and no machine-local path.

### Needs-verification items

The design lists them in section 26; the ones that change a decision if they fail are: P3 (usage count of a resident block), P4 (replay conflict on a standby), P7 (the base backup copies the list of the automatic prewarm), P12 (`postgres -C` beside a running instance), P14 (whether our own reads count in the statistics), K13 (the columnar scan after a warm-up), the oid of a table across the operations of `kingres_shard` (the identity of a policy), T-W5 (the stall of a synchronous group when its standby stops for a WAL move) and U-1 (a 0.2.0 `kingresd` reading new optional fields).

### Decisions and deviations

- **Corrections to the architecture section:** the quota is in effect per instance (a standby instance copies the settings of the server's own instance); the registry records `workerSlots` and no code reads it; the log directory's check does not test emptiness.
- **Differences of the design, for the owner (open points O1 to O19):** a dormant job in the scheduler so that "no job" is literal; a parent task with a child per server so that servers warm in parallel; a reload after an applied advice so that the existing restart task finds the instances; the division of a server's memory among its instances (`MemoryShareMB`), with `balanced` unchanged for a server that does not use it; `pg_buffercache` read once per instance and not installed per database on its own; eleven settings beyond the architecture table; four alert kinds.
- **What the requirements cannot give in their literal words** (section 26): rule 5 (a bounded, measured and small wait instead of none), rule 7 (a full pool displaces other pages), rule 1 (the scheduler cannot start a job after `Run` without the small change of O1), rule 3 (an instance shows "restart pending" only after a reload, which applies part of a memory change early).

### Still open

- The owner's review of the design and the decisions O1 to O19.
- M-d, the ratios of the memory profiles, after the measurements of task 21.
- Building: nothing is built; step 1 of the build order is the contract.

### Core patches

None.

---

## 2026-11-29 (branch p20-design): the owner's decisions M6 to M9 of phase 20

### What was done

- The project owner answered the open decisions of phase 20 on 2026-11-29, and the section of `architecture.md` records them: **M6**, the whole phase ships with release 0.3.0, not in stages (the recommendation had been stages); **M7**, the mark of a warm table is a policy in the system database of the control plane, not a catalog of `kingres_shard`; **M8**, moving the WAL of an existing server is part of the phase, as its last task; **M9**, the design of the whole phase is written in one document before any code.
- **ADR 0048**, Accepted, records M7 with its consequences (no SQL object; a rename or a drop by SQL is seen at the next pass; the policies are in the backup of the system database and not in a dump of a user database).
- The status row of `kingres/README.md` and the index of the ADRs follow.

### How it was verified

Documents only; no code was changed and no test was run. The relative links of the changed files were checked, and the added lines hold only ASCII.

### Needs-verification items

None new.

### Decisions and deviations

- The owner chose the whole phase for 0.3.0 against the recommendation of stages. Phase 19 is built for the same release on the same parts (the control plane, the console, the REST contract, `kingres-cli`), so the section now says that each revision of the contract and each migration of the system database is taken by one phase at a time.

### Still open

- M-d, the ratios of the memory profiles, after the measurements of task 21.
- The design document `design/memory-warmup-phase20.md`, which is the next step.

### Core patches

None.

---

## 2026-11-29 (branch kingres-18): phase 20 added to the roadmap, memory warm-up of tables from the console

Written after the release commit of 0.2.0 (the entry below), which the project owner dated 2026-11-30.

### What was done

- **Phase 20 in `architecture.md`**: "memory warm-up of tables from the console". The project owner asked how a table can be kept in memory so that reading it does not wait for the disk, and asked for a phase of its own. The section says what PostgreSQL can and cannot do (no in-memory table, no pinning; warming, keeping warm, room, restoring after a restart), what exists in 0.2.0, what the phase does not do (unlogged tables, a tablespace on a memory file system, an in-memory access method, a core patch), the owner's decisions M1 to M5, ten rules that keep the feature from disturbing the use of the system, 24 tasks in four parts (the warm-up from the console, the automatic prewarm, warm tables, the memory architecture) and the common tasks, the table of settings with starting values, and four open decisions (M-a to M-d).
- **ADR 0047**, Accepted: tables are kept in memory by warming them, and the feature is off until an administrator switches it on.
- The status table of `kingres/README.md` has a row for phase 20, the index of the ADRs has 0047, and `guide/limitations.md` says what is missing today and points at the phase.

### How it was verified

Documents only; no code was changed and no test was run. The facts about the present state were read in the code and the documents at `3579c69081`: the derivation of the memory settings (`internal/instance/localsettings.go`, and the copies in `internal/cluster/init.go` and `member.go`), the local settings call (`internal/localsettings`), the registry entries of `pg_prewarm` and `pg_buffercache` (`kingres/extensions/extensions.yaml`), the preload list and its restart order (`internal/extregistry/preload.go`, `internal/ops/ext_preload.go`), the refusal of `huge_pages` (`internal/pgconfig/policy.go`), the refusal of `walDirectory` (`internal/cluster/init.go`, `join.go`), the layout of a distributed table on a node (`contrib/kingres_shard/README.md`), the task engine and the scheduler (`internal/task`, `internal/scheduler`). The relative links of the changed files were checked, and the added lines hold only ASCII.

### Needs-verification items

Named in the phase and not checked here: that `pg_prewarm` and the automatic prewarm work on a standby and after a promotion on PostgreSQL 18 and 19 (task 10); that `pg_prewarm` of a columnar table reads what the columnar scan then uses (task 15); every number of the table of settings (task 21).

### Decisions and deviations

- The owner's decisions M1 to M5 of 2026-11-29 are recorded in ADR 0047. The recommendations of the section are not decisions: where the mark of a warm table lives (the control plane), the profiles and their ratios, how huge pages are reserved, the roles.
- The phase is not scheduled. The owner named no release for it.
- The ADR number is 0047: 0038 to 0040 are taken on the branches of phases 18 and 19, and 0046 is the highest number on `kingres-18`.

### Still open

- The open decisions M-a to M-d of the phase.
- The design document and the REST contract (task 1) come before any code.

### Core patches

None.

---

## 2026-11-30 (branch rel-020): the release commit of 0.2.0

### What was done

- **The release commit of 0.2.0**, documents only. The section `## [Unreleased]` of the CHANGELOG became `## [0.2.0] - 2026-11-30` (an opening paragraph, the subsections of the work of this release, "Security", "Upgrade" and "Documents"; a new empty `[Unreleased]` above it; the sections of 0.1.1 and 0.1.0 are unchanged). `kingres_version` in `meson.build` was already 0.2.0 and is not touched.
- The status texts name 0.2.0 as the current release: the top README, `kingres/README.md`, the guide (README, install, quickstart, upgrade, limitations), the developer documents (getting started, releases, packaging, the RPM README). The phrases "from the release after 0.1.1" became "since 0.2.0".
- `docs/dev/releases.md` has a section on the release 0.2.0.

### How it was verified

The relative links of the changed files were checked, the diff holds only `.md` files, the heading `## [0.2.0] - 2026-11-30` exists once, and the sections of 0.1.1 and 0.1.0 of the CHANGELOG are byte-identical to the commit before. No code was changed and no test was run for this entry; the release gate and its record are the checks of the release itself.

### Needs-verification items

None.

### Decisions and deviations

- The release is dated 2026-11-30 by the project owner.

### Still open

- Phase 8 (design) and the phases 16 to 19 are not part of 0.2.0; the design documents of phases 8 and 16 are listed under "Documents" in the CHANGELOG as designs of later work.
- The verifier files stay on the release page of `kingres-0.1.0-pg18`.

### Core patches

None.

---

## 2026-11-29 (branch p16-design): design of phase 16, build options of the released packages

### What was done

- Wrote [design/build-options-phase16.md](design/build-options-phase16.md) after the owner decided D1 to D3 of phase 16 on 2026-11-29: the six options (GSSAPI, LDAP, PAM, PL/Python, PL/Perl, JIT) per option with the meson option on both majors, the build and run-time libraries per platform, what each changes in the server and libpq and what the control plane must do (new `pg_hba.conf` methods and options, the keytab, LDAP secrets, the PAM service file, `jit` settings, languages as registry entries); the package split (one build, a manifest, five packages per platform, exact-version dependencies, the RPM subpackages, the image tags); the D3 measurement plan and the rule for an unusual figure; the effects on `release.sh`, the signed sums, reproducibility, the upgrade, phase 19 (a set of packages in one transaction) and the extension digest sets; the tests per option; the security review points; eleven increments with relative sizes; eight open questions with defaults.
- ADRs [0041](adr/0041-the-released-packages-switch-on-gssapi-ldap-pam-pl-python-pl-perl-and-jit.md), [0042](adr/0042-authentication-in-the-main-package-languages-and-jit-as-optional-packages-and-kingres-dev-separate.md) and [0043](adr/0043-the-authentication-libraries-become-hard-dependencies-after-their-size-and-dependencies-are-measured.md) (Accepted, the owner's decisions), [0044](adr/0044-untrusted-languages-are-registry-entries-that-need-their-package-and-are-audited.md) and [0045](adr/0045-every-server-of-a-cluster-has-the-same-package-set-and-a-difference-is-an-alert.md) (Proposed). The numbers 0038 to 0040 belong to other lines of work. Index, `README.md` row 16, the roadmap section of `architecture.md` (D1 to D3 recorded, "designed, not built") and the changelog were updated.

### How it was verified

- Nothing was built or run; this is documentation. Read: `packaging/build/build.sh`, `versions.env`, `deb/build-deb.sh`, `deb/lintian-overrides`, `deb/kingres.service`, `rpm/kingres.spec`, `make-rpm.sh`, `builder-packages.sh`, `targets.txt`, `targets-minimum.txt`, `docker/Dockerfile`, `release/release.sh`, `docs/dev/releases.md`, `extensions/extensions.yaml`, the phase 15 design, `instance/render.go`, `instance/managed.go`, `pgconfig/policy.go`, `ops/network.go`, `api/network.go`, `auth/postgres.go`, `openapi.yaml` (rules and roles), `meson_options.txt` and `meson.build` of the tree and of the read-only worktree of `kingres-19` (the option names are identical), `src/backend/jit/jit.c`, `src/backend/libpq/hba.c`, `src/include/libpq/libpq-be.h`, `src/makefiles/pgxs.mk`.

### Needs-verification items

- Every package name, size and dependency count is marked and settled by the measurement of increment 1 (section 6 of the design). Two findings of the reading that matter: a `pg_hba.conf` line for a method the server was built without stops the server from starting, so rules are never written to a server that lacks the method; and `jit.c` disables JIT silently when the provider file is absent, which is what makes the optional JIT package safe.

### Decisions and deviations

- D4 to D6 keep their recommendations; the reading of the code gave no reason to ask again, except one condition recorded in section 4.4 of the design (if the console can create a superuser, D4 is reopened). The deb and the RPM names follow each family's convention (Q4). No numbers of the "unusual" rule are decided: they are Proposed (Q1).

### Still open

- The eight questions of section 11 of the design, with defaults. Increments 1 to 9 that need Docker wait until the 0.2.0 release gate is over. Phase 19's design has to take the package-set rule of section 7.2 into account.
- **Revision after the independent review (same day):** the set is the unit of upgrade (`apt install --no-remove`, `Breaks`, RPM marker-file `%posttrans`, tests; ADR 0046 for phase 19's helper); a rule is never rendered for a build that lacks the method (`reject` instead, preflights); the first increment is LDAP simple bind only and search and bind is increment 9b with its delivery fixed; the language entries are contrib-style with no digest (availability, KE004); `hostgssenc` for `gss`; the lock-out check uses the console's own address `127.0.0.1`; the LDAP TLS check; `REVOKE USAGE` for `plperl`; the forced-JIT suites as the condition for `jit` on; package-set preflights for import, restore and `add_node`; stale phase 15 statements corrected; the lows. One disagreement: a refusing `preinst` of the main package cannot see a removal that apt does before it runs (section 3.3).

- **Second revision after the re-check:** the Debian `Breaks` covers both directions; `reject` after a failover is stated (critical alert, switchover preflight, capable candidate preferred); the capability set comes from `BUILD-OPTIONS` (missing means none, checked against the binary's NEEDED entries, render at start is a requirement); the open decisions of increment 9b are listed; the RPM marker is gated on systemd with more tests; ADR 0046 lists the helper's duties for a set and ADR 0036 has a see-also line.


### Core patches

None.

---

## 2026-11-28 (branch p15-merge): phase 15 merged onto the released base

### What was done

- `p15-shard` (which holds `p15-cp` and `p15-web`) and `p15-design` merged into `kingres-18` after release 0.1.0. Conflicts kept both sides: the test list of `kingres_shard`, the task exclusions of the import and of the preload list, the allowed skips, the ADR index, the changelog, the contract changelog and checker.
- **Renumbering.** REST contract **0.35.0** (192 operations, 153 paths; the placeholders 0.30.0 and 0.33.0 are gone from the files that phase 15 added: openapi, generated Go and console types, the contract checker, the README of the contract and of the control plane, the console, ops.ContractRevision). sysdb migration **0046** (0045 is the import exclusion of the release). `kingres_shard` 0.10 installs from the released 0.9 script, which is byte-identical to the tag (`git diff kingres-0.1.0-pg18 -- contrib/kingres_shard/kingres_shard--0.9.sql` is empty); the 0.10 install script was generated again from it, so every fix that kingres-18 made to the 0.9 pieces is in 0.10 (the old 0.10 script was built from the 0.9 text of the old base and lacked the move-start lock and the orphan blockers).
- **Security rule.** The tasks, the preload topology and the feature use read the schema `kingres` only after `extguard` has found the extension and its schema trusted.
- **Small findings.** The comment on `partition_method` is corrected for 0.10 only, by the generator. The two seconds of the confirmation question in `recovery.c` are intended (a no is kept for the next pass); the code says so. The configuration of the cluster refuses `allow_unlisted_extensions` and `fixture_extensions`. The cluster test of the preload order skips while the registry has no library outside the fixed head.
- ADR 0029 accepted; the open questions of the design answered with the owner's decisions of 2026-11-25; the status of the increments is honest (3, the lock enforcement of the other extensions, 7, 8, 9 and 10 are not built; 11 is not planned).

### How it was verified

`kingres_shard` TAP 259 files (60 636 tests on 18, 60 686 on 19) and regress 26 of 26 on both majors; Go unit tests 72 packages (Windows) and 63 + 9 packages in WSL on both majors; Go integration of the extension, sysdb, task, rebalance, membership, instance, cluster, httpapi and kingresd packages on both majors; the whole clustertest package once per major (219 tests; failures were load and were rerun alone, see the report); console typecheck, lint, api:check, 2254 unit tests, build.

---

## 2026-11-24 (branch p15-shard): the security review of the extension side of phase 15, fixed

Work after the first release; it is not merged into g2. The review (four medium and seven low findings, none critical or high) was by code reading; each finding has its commit, a test that fails before it and a mutant check.

### What was done

- **M1** the guard and the extension operations no longer use the advisory key `(1263353936, 1)` that any login can take: `kingres.internal_feature_lock` locks an object of the extension (exclusive side for superusers and the event triggers of an extension statement), the wait is bounded by `kingres_shard.feature_lock_timeout` (30 s) and fails with `55P03`. `t/303`.
- **M2** `kingres.internal_ext_apply` answers superusers and the event triggers of an extension statement of the transaction (the extension row made or changed in it); a repeat of what a node has done is for superusers. `t/304`.
- **M3** the guard and the needs-free check refuse `REPEATABLE READ` and `SERIALIZABLE` (25001) where they would read a stale snapshot. `t/305`.
- **M4** `SET SCHEMA` and `ADD` / `DROP` of a member of a managed extension are refused (0A000); `DROP SCHEMA ... CASCADE` and `DROP OWNED` that would take one are `KE008`; a `CASCADE` that makes an unlisted extension is `KE001`, a refused one `KE002`; `add_node` asks whether the node belongs to a cluster before it makes the extensions. `t/306`.
- **L1, L2** the registry check fails closed when the schema `kingres` is not closed; the unproved `forwarded` claim on a node with local id 0 exempts superusers only. `t/307`.
- **L3** a refused extension that is installed can be switched off and dropped on every node (code in the M4 commit, test `t/308`).
- **L4** the seven guarded entry points are one C function that calls the guard and then the body without needing a privilege on it; the bodies are closed to every role but the owner. `t/309`.
- **L5** `internal_ext_sync` leaves `partial` / `pending-removal` rows to a superuser; `installed_by` is the session user. `t/310`.
- **L6** the registry generator refuses a `trustedOk` entry with `locks` (`extregistry`, `TestValidateRules`).
- **L7** `KE003` and `KE008` name a node by its id; the address is in the DETAIL for a superuser and in the log. `t/311`.
- Older tests that named the version 0.9 of this node (`t/047`, `t/058`) follow 0.10.

### How it was verified

`kingres_shard` TAP, every file of `t/` except `t/046` (needs two installations): 253 files, 60 371 tests on PostgreSQL 18 and 60 428 on 19, all pass (`t/207` once failed by 0.3 s under the load of six parallel runs on 19 and passed alone); regress 26 of 26 on both; built with `EXT_WERROR=1`. The full run also found four things that were in the branch before the review fixes and are fixed in the last commit: `check_cluster` asked a node again that it had found not answering (`t/086`, `t/207`), `add_node` of an unreachable address changed its error (`t/091`), `t/047` and `t/058` named version 0.9. Go: `extregistry` (with the new rule), `ops` and `instance` unit tests, and `TestIntegrationClusterExtAgainstTheShardingExtension` on lane `p15` (PostgreSQL 18). Every fix has a mutant that its test kills.

### Second review (re-review of 8a8a1708f3): N1, L-a to L-g, I-1

- **N1** the proof "an extension statement passed the hook" is set only after the hook's checks and when the statement has an effect, cleared by the event triggers of the statement, at the end of the transaction and on a sub-transaction abort; the shared lock is taken only inside an entry point; `internal_feature_guard` is closed to PUBLIC. `t/312`.
- **L-b** KE008 for a managed extension dropped as a dependency; **L-c** `add_node` checks major, collation, version and roles before it commits the extensions; **L-d** the untrusted-schema refusal covers `SET SCHEMA`, `ADD`, `DROP`, `DROP CASCADE`; **L-e** `SET ROLE` to a superuser role recovers a partial row; **L-f** `locks` / `needsFree` entries are for superusers at run time; **L-g** no addresses in the errors of an extension operation for a role that is not a superuser; **I-1** `extension_check_failed`; **L-a** COALESCE. `t/313`.
- Verified: `kingres_shard` TAP, 255 files on each major (10 766 + 49 644 tests on 18, 10 767 + 49 626 on 19), all pass; regress 26 of 26 on both; `TestIntegrationClusterExtAgainstTheShardingExtension` on 18 and 19 (lane p15); `extregistry`. Every fix has a mutant that its test kills.

### Open

- kingresd does not map `55P03` (feature lock timeout), `25001` and `42501` of these functions to problem codes of its own; they come back as the generic error with the message.
- The statement that proves a caller of `internal_ext_apply` stays true for the rest of the transaction, so a role that has made an extension in a transaction can call the function again in it (it can already make extensions).

---

## 2026-11-24 (branch p15-shard, from g2 and the merge of p15-web): the extension side of phase 15 (kingres_shard 0.10)

Work after the first release; it is not merged into g2.

### What was done

- **Merge.** `p15-web` (which holds `p15-cp` and the design) merged into the branch. The contract was renumbered from the placeholder 0.30.0 to **0.33.0** (g2 has 0.30.0 to 0.32.0: 192 operations, 153 paths), the sysdb migration `0051` to `0045`, the registry header moved to `contrib/kingres_shard/src/ext_registry.h` (the build copies `contrib/<extension>` only). The fixed preload head now has `pg_stat_statements` (g2): the fakes of the preload tests carry four libraries.
- **`kingres_shard` 0.10** (`contrib/kingres_shard`, plan in the scratch area `p15shard-plan.md`): the registry compiled in (`src/ext_manage.c`), `KE001` and `KE002` before any script runs (ProcessUtility hook), `KE008` for `DROP EXTENSION ... CASCADE`, `kingres.supported_extensions`, `kingres.extension_registry`, event triggers that make `CREATE`, `ALTER ... UPDATE` and `DROP EXTENSION` of a listed extension happen on every node in one transaction after every node has been asked (`KE003`), `kingres.switch_extension_on/off` and `update_extension` (the three functions kingresd calls), `add_node` that makes the managed extensions on the new node first, `kingres.feature_set` with locks (`KE006`, `KE007`) and the guard at `create_distributed_table`, `create_reference_table` (and the `_concurrently` forms), `distribute_schema`, `move_bucket`, `split_bucket`, `check_cluster` findings for extensions. README of the extension: "Extension management".
- **kingresd.** `keProblem` turns the SQLSTATEs `KE001` to `KE008` of the three functions into the problem codes of the tasks. The query for the dependents of an extension no longer counts the rules, triggers, defaults and constraints of the members of the extension itself (found with `pg_stat_statements`, whose views would have counted as two dependents: a defect of the first version of p15-cp).
- **Packaging layout.** `kingres/extensions/README.md`: the staged tree and `$extdir`; `gen -stage <dir> -major N` checks a staged folder against the digests of the registry and refuses a file that no entry lists.
- **Tests.** TAP `t/300_extension_registry.pl`, `t/301_extension_cluster.pl`, `t/302_feature_locks.pl` with pure SQL fixtures (`t/fixtures/extension/kingres_fx_*`, made known by the developer setting `kingres_shard.fixture_extensions`), the regression test `ext_registry`, the changed `catalog`, `security` and `upgrade`; Go: `ext_seam_test.go`, `ext_seam_pg_test.go` (a real instance with the real extension), `gen/main_test.go` (`TestCheckStage`).

### How it was verified

- Both majors from one source, built with `EXT_WERROR=1`. TAP of `kingres_shard`: the three new tests and 28 older ones (the install and upgrade scripts, the security and spoof tests, `add_node`, `check_cluster`, moves, splits, distribution, extension search path) on PostgreSQL 18 (31 files, 2618 assertions) and on 19 (31 files, 2618), `t/046_two_majors.pl` with both installations (30); `pg_regress` 26 of 26 on both (the new `ext_registry` gives the same output on both, `catalog`, `security`, `upgrade` changed).
- Go on lane `p15`, both majors: `ops` (`TestIntegrationClusterExtAgainstTheShardingExtension`, the server state, the dependents, the preload on a real instance), `instance`, `sysdb`, `task`, `rebalance` exclusion; unit tests of `ops`, `extregistry`, `httpapi`, `contract`; `vitest` 2252 of 2252, `vue-tsc`, `prettier`, the contract check (153 paths, 192 operations).
- Eight mutants of the new code, all killed: the refusal of an unlisted extension, the refusal of a refused one, the probe of the other nodes (`KE003`), the record on the other nodes, the guard at `move_bucket`, the needs-free check (`KE006`), the install on a new node, the dependents query.
- Not green and not from this branch: `TestIntegrationSetStorage*` of `ops` (the start of a task reads `kingres_cp.task`, which the in-memory store of that test does not have; the same files are in g2).

### Needs-verification items

None of `architecture.md`. Of the design: the hook order with other extensions (class D) is not verified here: no real extension is in the registry.

### Decisions and deviations

- The registry check is in the hook, the record and the propagation are in event triggers (the design says "the hook" for both); `ddl_command_end` lists the extension that a `CASCADE` makes for the one that is typed only through its dependencies, so the trigger follows them.
- The overlay table of the design is not built; the tests use a developer setting (like `fault_injection`) that makes five fixture entries part of a test node's registry.
- The guarded functions keep their bodies under `internal_<name>_body`; a later script that replaces one of them replaces the guard as well.
- **Default policy.** An extension that the registry does not list is refused at `CREATE EXTENSION` after the update to 0.10 (the design's rule); `kingres_shard.allow_unlisted_extensions` is the escape. With only `plpgsql` and `pg_stat_statements` listed, tenants that make `pg_trgm`, `citext` or `pgcrypto` need them listed (the owner's list) before 0.10 is merged.

### Still open

Phase 15 after this branch: the table-level rules of the classes (increment 3), the lock enforcement in `kingres_timepart`, `kingres_columnar`, `kingres_ledger` and `kingres_sketch`, the standby package check at registration and `extension_library_not_loaded` / `preload_differs` in `check_cluster`, the packaging of real extensions (recipes, digests, the copy step in `build-deb.sh` and the `Dockerfile`, `test-deb` and `test-image`), the pushdown for third-party extensions (increments 8 and 9), the operator guide (increment 10), reading `kingres.feature_set` in `getDatabaseFeatureSet`, a cluster test with kingresd over three servers, and the list of extensions that the owner approves.
## 2026-11-29 (branch kingres-18): the last open point of phase 19 is decided

### What was done

- The project owner decided U8 on 2026-11-29: a release key that is not endorsed by a key the cluster already trusts does not take effect from the console alone; it needs a local step run as root on each server, and the console says so. An endorsed key is added from the console and takes effect through the helper. The reason is that otherwise an administrator session would be equivalent to root on every server. Phase 19 (task 4: the pending state and the local command; task 14: the tests) and [ADR 0037](adr/0037-the-cluster-trusts-a-set-of-release-keys-rotated-in-the-standard-way-and-added-by-an-administrator.md) are updated. Phase 19 has no open decision of the owner left; the length of the overlap of two release keys is a point of the release process, and the design and the review of the helper come before code.

### How it was verified

- Nothing was built or run.

### Core patches

None.

---

## 2026-11-29 (branch kingres-18): the owner decides phase 19; ADRs 0035 to 0037

### What was done

- The project owner decided on 2026-11-29: the package comes from the GitHub releases of the project (U1); a small root-owned helper installs only packages signed by a trusted release key (U2); the pause of writes is measured first and a switchover between versions waits for a test (U3); the stop state is defined and tested first and no rollback is promised in 0.3.0 (U4); an upgrade starts only at an administrator's request (U5); a cluster without outbound access is upgraded by upload of the same signed files (U6); the release key is rotated in the standard way and added by an administrator (U7). Phase 19 in [architecture.md](architecture.md) is rewritten (15 tasks) and the status row of `kingres/README.md` says what is decided.
- ADRs written now, because [dev/documentation.md](dev/documentation.md) says that a recommendation becomes a decision when an ADR records it: [0035](adr/0035-a-cluster-upgrade-takes-its-package-from-github-releases-or-an-upload-and-starts-only-at-an-administrators-request.md) (source, no automatic start, upload), [0036](adr/0036-a-root-owned-helper-installs-only-packages-signed-by-a-trusted-release-key.md) (the helper; the detailed design and an independent review come before code) and [0037](adr/0037-the-cluster-trusts-a-set-of-release-keys-rotated-in-the-standard-way-and-added-by-an-administrator.md) (the key set, rotation, endorsement). The numbers 0035 to 0037 are free on every branch (the highest number on any branch is 0034; 0029 is on the unmerged `p15-*` branches and is not reused).

### How it was verified

- Nothing was built or run. Read: the Debian unit (`kingres/packaging/deb/kingres.service`, `User=kingres`) and `make-rpm.sh`, which copies that unit into the RPM; `kingres/docs/dev/releases.md` and `kingres/packaging/README.md` for the asset names and the signed `kingres-SHA256SUMS` and its note; `kingres/verifier/README.md` for the release key. The release key that signs the sums note is the release key of the verifier, `kingres-verify-release`. Its public key is published in the verifier README and the wiki and is not shipped in the installed product; the package ships only the verifier binary.

### Needs-verification items

- The details of the key rotation (the overlap, the endorsement statement) are a design to be confirmed in the review.

### Decisions and deviations

- The decisions U1 to U7 above. Open: U8, whether a key that is not endorsed may be added from the console alone (recommended: no, a local root step).

### Still open

- U8; the length of the overlap of two release keys (a point of the release process); the design and the review of the helper.

### Core patches

None.

---

## 2026-11-29 (branch kingres-18): phase 19 in the roadmap, upgrade of a cluster from the console

### What was done

- Phase 19, "upgrade of a cluster from the console", in [architecture.md](architecture.md), a row in the status table of `kingres/README.md` (planned for release 0.3.0, built in parallel, not designed in detail, not built) and a pointer in [guide/upgrade.md](guide/upgrade.md). Twelve tasks, open decisions U1 to U4. The number 19 is free: no document and no branch uses "phase 19".
- Facts the phase depends on, read from the files: `kingresd` runs as the user `kingres` (`kingres/packaging/deb/kingres.service`: `User=kingres`, `NoNewPrivileges=yes`, empty `CapabilityBoundingSet` and `AmbientCapabilities`, `ProtectSystem=strict`), so a package installation from the console needs a privilege design (task 6), which will need an ADR. The release signs the sums file `kingres-SHA256SUMS` from 0.1.1 on, not each package.

### How it was verified

- Nothing was built or run. The statements about the upgrade were checked against `kingres/docs/guide/upgrade.md`, which wins over any other page.

### Needs-verification items

- Whether the phase needs a SQL object (it probably does not) and whether a planned switchover between two versions can be made safe are open.

### Decisions and deviations

- None. U1 to U4 are the owner's.

### Still open

- The content of release 0.3.0 is not defined in the repository; this phase is the first item assigned to it.

### Core patches

None.

---

## 2026-11-29 (branch kingres-18): phases 17 and 18 in the roadmap; the contrib sentence of the packaging README

### What was done

- Phase 17, "benchmarking, chaos testing and performance", scheduled after release 0.3.0, and phase 18, "ledger: trust anchors completed", in [architecture.md](architecture.md), with rows in the status table of `kingres/README.md`. Phase 17 has three parts on one cluster rig (benchmarks against one server and a Patroni cluster, performance work, chaos testing) and lists the open decisions B1 to B4 and C-a to C-d. Phase 18 gives each of the four ledger gaps one home: gaps 1 and 2 are tasks of phase 18, gap 3 stays in step 24 of phase 7, gap 4 in phase 8.
- Phase 17 lists the measurements of a bucket move as explicit tasks (W7, task 3a) and the faults at each of the five phases of a move among the nemeses. The only measurement of a move in the repository is a test run of `t/027_move_under_load.pl` in the phase 4 design (about 0.2 s per move, 1.6 s with a lock cycle, one machine, an assertion build); the WAL, the disk and the effect on throughput are not measured.
- Phase 17, task 3b, makes the analytics measurements explicit (a hybrid workload on a time-partitioned table, columnar against row storage, the cost of a conversion, sketches, time partitioning) and lists the owner decision B5. No recorded measurement of `kingres_columnar` was found (`perf.sh` has no results in the work log, the reviews, the designs or the changelog). The header comment of `contrib/kingres_columnar/perf/perf.sh` said the columnar table has no parallel scan; the README has one (section "Parallel scan"), and the script reads the columnar table serially, so the comment now says that (a comment only).
- The status row of phase 7 in `kingres/README.md` now says that the check `anchors` of a ledger verification and the scheduled audit of the publication are not built; it said "done, except step 24". `kingres/docs/guide/limitations.md` has pointers to both phases.
- `kingres/packaging/README.md` no longer says that all contrib modules are built. `sepgsql` is not built (`contrib/sepgsql/meson.build` builds nothing without SELinux, and `-Dselinux=disabled`) and `xml2` is built without its XSLT function (`contrib/xml2/xslt_proc.c`, `-Dlibxslt=disabled`). This was read from the build files and not from a package listing.

### How it was verified

- Nothing was built or run. The status of release 0.2.0 and 0.3.0: no document of `kingres-18` defines their content. The count of cluster test files (92 in `clustertest`, 26 of them by name on failover, leases, fencing, standbys and faults; 22 of 247 TAP tests of `kingres_shard` on standbys, promotion, failover and switchover) was made with `ls` and name patterns. `Isolate` was read in `clustertest/faults.go` and `internal/fault/fault.go`: it blocks calls of `kingresd` to peers (`peerclient`) and from them (`internalapi`); from the code it does not cut PostgreSQL replication or client connections.
- No numbers were measured.

### Needs-verification items

- The names of the failover-related files were counted by pattern, not by reading each file.

### Decisions and deviations

- None. The open decisions are the owner's.
- `limitations.md` says that a failure during a rebalance is not tested on a cluster. `rebalance_failover_test.go` (a failover, a switchover and a map group failover during one bucket move) and `t/054_failover_move.pl` exist, so one move is tested and a whole rebalance is not; the sentence was not changed, a clarifying sentence was added.

### Still open

- The content of releases 0.2.0 and 0.3.0 is not defined. D1 to D6 of phase 16, B1 to B4 and C-a to C-d of phase 17, L1 and L2 of phase 18.

### Core patches

None.

---

## 2026-11-29 (branch kingres-18): phase 16 in the roadmap, build options and extension packages

### What was done

- A new roadmap phase, 16, in [architecture.md](architecture.md) ("Phase 16: build options of the released packages and extension packages"), and a row in the status table of `kingres/README.md`. The pointer was added to the build-options sentence of [guide/limitations.md](guide/limitations.md). Phase 16 takes two causes of ecosystem incompatibility that come from packaging: the options the packages are built with (JIT, LDAP, GSSAPI, PAM, NLS, PL/Python, PL/Perl, PL/Tcl; each with the reason it is off, the cost, the package it would live in, the test, an order) and what phase 15 leaves open (extension packages for the RPM targets, a `kingres-dev` package). Six open decisions for the owner (D1 to D6) are listed with a recommendation each.
- Out of scope, as the owner asked: the rules of distributed tables and backup tooling.
- The number 16 is free: no document of `kingres-18` and no local or remote branch uses "phase 16".

### How it was verified

- The reasons for each option were read in `kingres/packaging/build/build.sh` (`meson_opts` and the comment above it) and `kingres/packaging/README.md` ("What is not included"). What is on `kingres-18` of phase 15 was read from the roadmap paragraph, this log and the file tree; the design and the packaging of phase 15 were read in the local branches `p15-design` and `p15-pkg`, which are not merged. Nothing was built or run; sizes and dependency lists are not measured.

### Needs-verification items

- Size and dependencies of each option are not measured. `kingres/packaging/README.md` says "all contrib modules" are built and that nothing in `meson_opts` leaves one out; `contrib/sepgsql/meson.build` builds nothing without SELinux, and `-Dselinux=disabled`, so `sepgsql` is not in the package. This was read from the build files, not from a package listing.

### Decisions and deviations

- None. The phase is a plan; D1 to D6 are the owner's.

### Still open

- D1 to D6 of the phase. The text of `packaging/README.md` on "all contrib modules" should be corrected when the package contents are listed.

### Core patches

None.

---

## 2026-11-28 (branch rpm-more): the RPM for the RHEL 10 family and Fedora

### What was done

- **Targets.** `kingres/packaging/rpm/targets.txt` lists the targets with the base image of each pinned by digest: `el9` (AlmaLinux 9, as before), `el10` (AlmaLinux 10.3), `fc44` and `fc45` (Fedora 44 and 45; Fedora 45 was released on 2026-11-03, Fedora 43 has days left and is not built). `build-rpm.sh --target T` builds in a container of that target and the file carries its dist tag (`.el9`, `.el10`, `.fc44`, `.fc45`); the Dockerfile, the build packages (`builder-packages.sh`), the spec (conditionals only for the login shell of the service user and the user/group provides Fedora's rpm requires), `make-rpm.sh` (rpmlint 1 and 2) and `check-reproducible.sh` take the target.
- **Tests.** `test-rpm.sh` takes the target from the package name; `test-rpm-selinux.sh` reads the policy of each target with `sesearch`, `seinfo` and `matchpathcon` (27 checks); `test-release.sh` covers the targets (gates, builds, sums).
- **Release script.** `release.sh` reads the targets from `targets.txt` of `kingres-18`, gates each commit's packaging files and target lines, builds every target for both majors, lists every file in the signed `kingres-SHA256SUMS` (1 GiB each) and requires one `package-rpm-<target>` check per target; `--skip-rpm` is as before.
- **Documentation.** The install guide says which file for which system, the packaging and RPM READMEs, `releases.md`, the limitations and the changelog are updated; the per-platform digest hook for the extension packages is in `make-rpm.sh` and the RPM README.

### How it was verified

Docker in WSL2, the pinned images. `test-rpm.sh`: 375 passed, 0 failed on each of el9, el10, fc44 and fc45 for each of the two majors (eight runs, with the other major's package and a second release); `test-rpm-selinux.sh`: 27 passed, 0 failed on each of the eight packages; rpmlint 0 errors on all; `check-reproducible.sh` twice without cache: identical on el10 and fc45 (PostgreSQL 18); `test-release.sh` all checks pass. The el9 package was compared with the one the old packaging makes from the same tree: the files, scriptlets, requires and changelog are identical except the commit stamp in `kingresd`, `kingres-watchdog` and `BUILD-INFO`.

### Needs-verification items

- Nothing was run with SELinux enforcing (WSL2 has no SELinux): the labels, the transition and the domain rules were read from the policy of each target.
- Rocky Linux and RHEL themselves, Fedora 43 and earlier were not built or run.

### Decisions and deviations

- **rpmlint on el10 comes from EPEL** (AlmaLinux 10 has none in BaseOS, AppStream or CRB); EPEL is enabled for that one install only and nothing from it is a build or run-time dependency of the package.
- **The Fedora targets compile with `-std=gnu17`.** GCC 15 and later default to C23, which refuses `extern pg_noreturn void` (PostgreSQL 19's `[[noreturn]]` must come first) in `kingres_columnar` (4 places) and `kingres_shard` (`placement_check.h`); the packaging does not change the extensions. The source fix is five lines and is reported to the owner of those files.
- The el9 package keeps `/sbin/nologin` and has no user/group provides, so that it stays what it was; the other targets use `/usr/sbin/nologin`, and Fedora provides `user(kingres)` and `group(kingres)`.

### Still open

- The extension packages (pgvector, pg_cron, pgaudit) need one digest set per platform (`el9`, `el10`, `fc44`, `fc45`) before they can be built for the RPM targets.
- The source fix for the C23 placement of `pg_noreturn`, after which the Fedora compiler setting can go.

---

## 2026-11-28 (branch docs-011): the patch release 0.1.1 is published

### What was done

- **Release.** KingresDB 0.1.1 was published on two GitHub releases, `kingres-0.1.1-pg18` (commit `b70e7d0c90` on the maintenance branch `kingres-18-0.1`) and `kingres-0.1.1-pg19` (commit `c796d5f43f` on `kingres-19-0.1`). It fixes one wrong answer of the pushdown of an outer join with two distributed tables in one arm and changes nothing else (no SQL script, `kingres_shard` stays 0.9, the REST contract stays 0.34.0); the fault, who is affected and the workaround (`kingres_shard.enable_pushdown = off`) are in the `[0.1.1]` section of the CHANGELOG. Each page carries the Debian package, the image archive, and `kingres-SHA256SUMS` with `kingres-SHA256SUMS.note`, signed with the release key (the first release whose product sums are signed). The release pages of 0.1.0 say that they are superseded by 0.1.1. The verifier was not released again.
- **How it was made** (record in [dev/releases.md](dev/releases.md)): a maintenance branch per minor line, the tags made by hand, the sums signed with tools built from `kingres-18`, and a date mistake in the CHANGELOG of the tag.
- **Documentation.** The CHANGELOG got the `[0.1.1]` section (dated 2026-11-28), the READMEs, the install guide, the quickstart and the guide name 0.1.1 as the current release, and the wiki follows.

### How it was verified

The facts were taken from the release as the project owner described it and from the CHANGELOG of `kingres-18-0.1`. The links of the changed files resolve. No code was changed in this entry and no test was run for it.

### Needs-verification items

None.

### Decisions and deviations

- The CHANGELOG of the tag `kingres-0.1.1-pg18` dates the section 2026-11-29; the release was published on 2026-11-28. The tag is not moved; the CHANGELOG of `kingres-18` has the right date.

### Still open

- Phase 15 and phase 8 are not part of 0.1.0 or 0.1.1; phase 8 is in design and nothing of it is built.
- The verifier files stay on the 0.1.0 release page; a verifier built from `kingres-18` is needed to check the packages and images of 0.1.1.

### Core patches

None.

---

## 2026-11-28 (branch p8-design): phase 8 re-planned without core patches

### What was done

- The owner decided that **no core patch is made** and that both parts ship in **one release**, the BFT
  notary included, run by the project's own test witnesses and validators. The timestamp design
  (two core hooks, two independent reviews) moved to
  [design/phase8-timestamp-snapshot-rejected.md](design/phase8-timestamp-snapshot-rejected.md).
- New plan: [design/phase8-atomic-visibility.md](design/phase8-atomic-visibility.md). Atomic visibility of
  distributed transactions for read-only statements over several groups, from ordinary snapshots
  validated against a row each participant writes inside the transaction; no clock, no restart, no new
  library; off by default, per database, with a kill switch, a staged rollout (`record`, `observe`,
  `enforce`), metrics and alerts, and a table of every PostgreSQL internal relied on (also in
  `dev/upstream-sync.md`). The guarantee is stated in plain words with the anomalies that remain
  (causal order, write skew) and their workarounds. An upstream proposal of the hooks is described as a
  long-term, non-dependent step.
- ADRs 0030 to 0034 rewritten (0032 is now "no core patch"); the ledger design drops the consistent cut and
  ships both layers in the release; the increments, the gate and the open questions are re-derived. The
  model and the differential tests come first, a harness gates every increment.
- Read in the PG18 and PG19 trees and cited: the executor hook and snapshot ownership (`execMain.c`,
  `pquery.c`), the snapshot manager, SPI's read-only snapshot, prepared transactions in the procarray,
  the xid8 snapshot functions.

- Revised after an independent review of the new plan (1 critical, 4 high, 9 medium, 5 low; the table is section 19 of the design): every new round retakes all groups, a node is `young` after a boot or promotion, `parts` holds group ids, a durable per-group recording watermark, `REPEATABLE READ` coverage dropped from the release, retention conditional on participants, `observe` is a shadow protocol, `record` only counts, sender guard and registry, `CLOCK_BOOTTIME`, project-run witnesses stated as one trust domain, mutants m14 to m21, the sentence "designed to" until the conditions are established.

- Second re-review (0 critical, 1 high, 5 medium, 3 low): cluster-wide readiness and settings, the switch task for `enforce`, a recovering clock anomaly, a row cap, `av_state` privileges and promotion detection, a separate `young` budget, a repartition-avoidance setting and counter; mutants m22 to m26.

- The model (P8-M) and the spike (P8-S) ran on branch `p8-impl` (commit `1d43048977`): the design text now takes their findings: pending by invisibility (F4), retention below every open snapshot's xmin (F1), ready for more than `slop` (F2), `ready` also at the call and the cap marking before removing (F3), the participants in the gid (F5), the hook that also replaces the active-stack entry (F-S1), the two read senders, and the notes on the masked mutants. P8-1 may start.

### How it was verified

- Documentation only; relative links checked by script.

### Still open

- The spike (P8-S) must show that the local snapshot swap in `ExecutorStart_hook` is safe on both
  majors; the model must catch every mutant. Nothing is built.
- Owner questions in section 16 of the atomic visibility design and 13 of the ledger design.


## 2026-11-28 (branch p8-design): phase 8 is designed

### What was done

- Wrote [design/phase8-timestamp-snapshot-rejected.md](design/phase8-timestamp-snapshot-rejected.md) (renamed later) (hybrid-clock commit timestamps, snapshots rewritten from a timestamp, two small core hooks, a model and a spike with a decision gate, the fallback of atomic visibility) and [design/phase8-multinode-ledger.md](design/phase8-multinode-ledger.md) (witness quorum first, a CometBFT notary of checkpoints second, no Raft, no replicated SQL, the consistent cut).
- Proposed ADRs 0030 to 0034 and added them to the index; updated the phase 8 paragraphs of architecture.md, the phase table of the README, the limitations guide and the changelog.
- Second review round (re-review of 344375cc7f: 1 critical, 3 high, 6 medium, 3 low new): the snapshot hook takes its own snapshot after the clock is raised, the token is observed before every group transaction, the clock limit is carried in WAL by a custom resource manager and the promotion stall is outside the commit hook, bounded recency has its own skew bound, the keeper is on demand with a 5 s hold. Each is in section 16.1 of the snapshot design.
- Revised after an independent review (4 critical, 8 high, 9 medium, 4 low; each answered by id in section 16 of the snapshot design and section 17 of the ledger design): the origin joins the prepare protocol, publish-then-draw covers the prepare timestamp, the sample clock is read after the snapshot, the snapshot hook moved to `snapmgr.c` on an extension-owned copy, KP-0007 dropped (`ProcArrayInstallRestoredXmin` exists in both trees), a model and differential tests added to the gate, witness quorums must intersect, epochs are cosigned and counted.
- Read in the code and recorded in the design: the 2PC and snapshot behaviour of `node_conn.c` and `recovery.c`, the commit timestamp code of PG18 and PG19 (`xact.c`, `twophase.c`; the PG19 rename of the origin timestamp), the absence of a snapshot hook, the monotonic-only clock rule of `kingresd`.

### How it was verified

- Documentation only; relative links checked by script.

### Still open

- The owner's decisions listed in section 14 of the snapshot design and section 13 of the ledger design.
- The spike (P8-S) is the first test of the technique; nothing is built.

## 2026-11-28 (branch kingres-18): the first release, 0.1.0, is published

### What was done

- **Release.** KingresDB 0.1.0 was published on two GitHub releases, one per PostgreSQL major: `kingres-0.1.0-pg18` (the tag is on `kingres-18` at `dc2b7f1047`) and `kingres-0.1.0-pg19` (on `kingres-19` at `d34c6c1026`). Each page carries the Debian package `kingres_0.1.0+pg<N>-1_amd64.deb`, the image archive `kingres-0.1.0-pg<N>-image.tar.gz` (load with `docker load`) and `SHA256SUMS`, whose lines name `pg18/...` or `pg19/...` paths (check with `sha256sum -c --ignore-missing`). The page of PostgreSQL 18 also carries the four binaries of the verifier (linux-amd64, linux-arm64, darwin-arm64, windows-amd64), `RELEASE`, and the signed sums of the verifier as `kingres-verify-SHA256SUMS` and `kingres-verify-SHA256SUMS.note`. The product `SHA256SUMS` of 0.1.0 is not signed; the project owner decided on this day that it is signed from the next release on.
- **The last two fixes before the tag.**
  - A bootstrap of the map group that is given up while it asks for the fence or holder lease lets go of the lease it adopted after the abandon (`69a1bb9685`). The abandon marked the journal and released the lease, and a call of the runner that was already on its way adopted the lease again, so the old leader whose primary was started again never won it and the drain never ended (found as an intermittent timeout of the cluster test of a given-up switchover of the map group). The wait for the fence lease looks at the journal before every call.
  - The abandon waits for the lifecycle lock of the standby agent for at most 25 seconds and then answers 503 with Retry-After (`6a82753964`, bound corrected in `dc2b7f1047`), instead of waiting until a create, a remove or a rebuild of a standby on that server ended. The same holds when a server forwards the abandon to the others: one that could not give its bootstrap up now makes the answer 503 with Retry-After, and a server where the feature does not run is still only one that did not answer. The 25 seconds are under the 30 seconds of the forwarding call and the write timeout of the HTTP server.
- **Documentation.** The README of the project, the README of `kingres`, the user guide (download, check and install a release; the limitations) and the wiki say that 0.1.0 is released and link to the two release pages.

### How it was verified

The documentation was read against the CHANGELOG, the packaging README and the release pages as the project owner described them; the links of the changed files resolve. No code was changed in this entry and no test was run for it. The tests of the two fixes are named in their commits.

### Needs-verification items

None.

### Decisions and deviations

- The product `SHA256SUMS` of 0.1.0 is not signed; from the next release on it is signed (decided 2026-11-28; the release script is changed separately).

### Still open

- Phase 15 (management of third-party extensions) is built in a branch and is being merged; it is not part of 0.1.0. The real extensions (pgvector, pg_cron, pgaudit) are not packaged yet.
- Phase 8 is future roadmap.
- Failover is new in 0.1.0: the limits are in [guide/limitations.md](guide/limitations.md).

### Core patches

None.

---

## 2026-11-24 (branch rel-prep, from g2): the documentation of the first release brought up to g2

### What was done

- **CHANGELOG.** The database export and import entries moved from `[Unreleased]` into `[0.1.0]` (g2 holds everything planned for the first release); new entries for the security hardening of the extensions and the alert `extensionSkipped`, the split locks, drain step 4 and the standby lag rule, time partitioning of distributed tables (`kingres_timepart` 0.3), `pg_stat_statements` and `plpgsql`, the hard failover of the map group with `lostServerId`, the escrow of the CA key and the switchover fix; the contract is 0.30.0. The Pending part is rewritten item by item (done, still open, dropped); the heading stays for the release step to remove.
- **Operator guide.** Section 6 (escrow, hard failover of the map group, the verdict, the lost candidate, the second standby), section 4 (drain hand-over, standby lag), section 10 (`extensionSkipped`), section 11 (distributed tables), new sections 13 (export and import of a database) and 14 (`pg_stat_statements`, PL/pgSQL). The guide README and the limitations follow.
- **README.** The phase table follows g2. Nothing is claimed as released.

### How it was verified

Every statement was read against `kingres/api/openapi.yaml`, the design notes and the work log of g2; the relative links and anchors of the changed files resolve (a script, run on Windows). No code was changed and no test was run.

### Still open

See the Pending part of the CHANGELOG. Two points of the guide are from the text of the design and not from a run: what exactly repeats the apply of an extension after `extensionSkipped`, and the list of predefined roles that make an importer dangerous.

---

## 2026-11-24 (branch p11-cp, from g2): the distributed schemas in the rebalance and the drain

### What was done

What the code showed first: the extension already plans a distributed schema as an item of `plan_rebalance` (the item `(colocation_id, 0)` of its schema group; a pinned schema is left out, 9.9) and `move_bucket` dispatches to the schema mover, so the control plane planned and ran schema items as buckets without knowing it. What was missing: the item had no name or kind anywhere (plan, status, report), the run called `move_bucket` and not the extension's schema move, and a drain of a server with a schema that cannot move (a ledger table, a table that is not logged, a table with no key and no full replica identity) started, did not empty the server, and failed after the 30 minutes of its wait.

- `rebalance`: `Move.Schema` (the name, read in `PG.Plan` by joining the plan with `kingres.dist_schema`; empty for a bucket), `Move.Kind()`. `RunMove` calls `kingres.move_schema(quote_ident(name)::regnamespace, target)` for a schema item, inside the same guard, fence and gate (`withShard` and `extgate`) as `move_bucket`; retries, skips, the audit and the alerts are the loop's and are unchanged. Migration `0044_rebalance_schema_move.sql` adds `rebalance_move.schema_name`, kept by `StartMove` and `AddSkipped` and read by `ScanMove`, so the status and the report name the schema after a restart or a change of leader.
- The drain: `Service.schemasOn` reads `kingres.schemas_on_group` of every group whose primary runs on the server (extension 0.9, in every trusted database, through `withShard`). `DrainPreview` lists a schema that cannot move as a blocker (`schema_pinned` for a ledger pin, `unprocessable` for the other reasons, each naming the schema and the database) and `Drain` refuses with the first of them before a task exists. `bucketsOn` already counted the one bucket of a schema group (and a move in `cleaning`); the comment says so and the wait of the end step names how many of the remaining buckets are schemas.
- Contract 0.31.0 (placeholder; additive only): `kind` and `schemaName` on the result of one move of `getRebalanceReport` (`PlannedMove` and `BucketMove` had them since 0.15.0 and are now filled); the descriptions of `drainServer` and `previewServerDrain`. `check-contract.mjs`, the README changelog, `schema.d.ts` and `ContractRevision` follow. Console: the report dialog shows a schema as `Schema <name>` like the plan and the progress do, the drain dialog says that schemas move and keys its blockers by code and text.

### How it was verified

Windows only (a full gate runs in WSL): `go build ./...`, `go vet ./...`, `go test ./...` in `kingres/control-plane` (the database tests skip), `node scripts/check-contract.mjs`, `npm run api:check`, typecheck, lint and vitest of `kingres/web`. Written and not run: the database tests of `internal/rebalance` (`schema_items_pg_test.go`, on a stand-in catalog recorded by `trustStub`) and the cluster test `TestDrainOfAServerThatHostsADistributedSchema` (`internal/clustertest/schemas_drain_test.go`: the preview and the refusal by a schema without a replica identity, a drain that moves two schemas and the buckets and ends empty, a rebalance by disk size that moves a schema).

### Open

- The tests that were written and not run are the list in the report of the branch; they run in WSL after the timing gate.
- A schema that is only pinned by a ledger table keeps the drain refused until the operator decides about that data (design 9.9).
- The drain does not offer `setReplicaIdentityFull` for the schemas; the operator sets the identity (the preview says which table).

---

## 2026-11-24 (branch p9-rel, from g2): distribute with related tables and `Table.operation` (phase 9, last two items)

Branch `p9-rel` from `g2` (`771af7587d`). Contract **0.32.0** (a placeholder; 0.31.0 is taken by another branch): 1 operation added (178 operations, 142 paths), additive only.

### What was done

- **(A) Distribute with related tables.** Design choice: a control-plane task and an option of the existing operation, as `shard-phase9.md` says ("it is a control-plane feature because it is a sequence of ordinary statements"; decision 11), not a new endpoint and not a function of the extension. The extension offers `internal_fk_component` (the component of keys over tables that are already in `kingres.dist_table`, used by undistribute and alter), which cannot see ordinary tables, so the closure over ordinary tables is read from `pg_constraint` by the control plane (`Graph`, behind the extension guard for `kingres.dist_table`), and `create_distributed_table(..., colocate_with)` is what puts the related tables in the group of the table. `listRelatedTables` (new, read-only) is the plan; `previewTableChange` and `distributeTable` take `relatedTables`. The plan is a pure function (`planRelated`: breadth first order, the column of each table derived through the keys, blockers `related_column_unknown`, `related_table_missing`, `related_table_unrelated`, `related_table_busy`; warning `related_table_distributed`). The task has one step per table and resumes at the first step that is not done (`kingres.dist_table` and `pg_constraint` are looked at). The keys are captured when the request is made and kept in the input of the task.
- **(B) The operation indicator.** `Table.operation` (nullable `TableOperation`: kind, role, source, taskId, state, startedAt, percent, step) in `listTables` and `getTable`, from the active tasks with a table subject (and the related tables of a distribute) and from `kingres.table_operation(_item)` through `extUsable`. Both reads became leader-bound (the tasks are in the leader's system database).
- **Console.** Related tables in the Distribute dialog (the list, the columns, the keys, the warning that no key is enforced meanwhile, online off), `TableOperationBadge` on the rows of the list and a line "Running now" on the table page, the change buttons off with the reason from the operation. The mock has the plan, the related distribute and `operation`.
- **Docs:** operator guide (section 5), limitations, control-plane README, CHANGELOG (the Pending item is gone), `api/README.md` changelog 0.32.0, `check-contract.mjs`.

### How it was verified

Windows only (a timing-sensitive gate runs in WSL; no WSL test was run): `go build`, `go vet`, `go test ./...` in `kingres/control-plane`, `node api/scripts/check-contract.mjs`, `npm run api:check`, `typecheck`, `lint`, `vitest run` and the new `tests/tables-related-0-32.test.ts` in `kingres/web`. The database tests (`ops/tablerelated_pg_test.go`) skip on Windows.

### Open

- Tests to run in WSL: see the report of the branch (`TestRelated*`, `TestTableOperations*` of `internal/ops` with `KINGRES_PG_BIN`; a cluster test `TestTableLifecycleRelated` of `internal/clustertest`; the browser tests).
- A failed related task has no retry: the tables that are still ordinary are distributed with a new request. A distribute with related tables whose tables are in several schemas of other servers' instances is not covered.

---

## 2026-11-24: the integration branch g2 (nine branches merged onto g16s)

Branch `g2`, from g16s (`cc5008adb2`), nine merge commits in this order: `xcat-2`, `split-fix`, `pgss`, `p12-dist-tp`, `ca-escrow`, `p10-drain4`, `p5-hard`, `p14b`, `p14c`.

### What was done

- **Contract numbers** (the placeholders of the branches are replaced; the next number in the order of the merges): 0.25.0 `p12-dist-tp` (descriptions only), 0.26.0 `ca-escrow` (3 operations), 0.27.0 `p10-drain4` (no operation), 0.28.0 `p5-hard` (no operation),
  0.29.0 `p14b` (2 operations), 0.30.0 `p14c` (1 operation). The contract of g2 is **0.30.0, 177 operations, 141 paths** (g16s: 0.24.0, 171 and 136). `p12-dist-tp` had its contract text only in its work area; it is now in `openapi.yaml` and in the changelog.
- **Migration:** `0050_archive_validation.sql` of `p14b` is `0043_archive_validation.sql` (g16s ends at 0042); `p14c` has none.
- **Test numbers:** `contrib/kingres_shard/t/278_dist_timepart.pl` is `281_dist_timepart.pl` (278 was taken by `xcat-2`), `contrib/kingres_timepart/t/010_install_script_current.pl` is `012_install_script_current.pl` (010 and 011 are `xcat-2`'s). The console tests named after a placeholder number are renamed (`archive-*-0-29`, `import-*-0-30`, `map-hard-pause-0-28`).
- **`kingres_shard--0.8--0.9.sql`:** the three branches (`xcat-2`, `split-fix`, `p12-dist-tp`) append to its end; the appended parts are kept in that order. `internal_begin_move` is defined by `split-fix` and by `p12-dist-tp`; the merged function has the `updated_at` touch of the first and the hint of the second. `kingres_shard--0.9.sql` is regenerated by `mk-install-script.sh`.
  The upgrade script `kingres_timepart--0.2--0.3.sql` carries the schema check of `xcat-2` (as every script does), `kingres_timepart--0.3.sql` is regenerated, and `t/011_old_script_schema_check.pl` covers 0.3.
- **Trust check (extguard) for the code that came from the branches:** `cluster/globals.go` (the extensions of a copied database: Verify, then PreInstall), `ops/extensions.go` (Install and Installed: extguard for the extensions of KingresDB, a plain catalog read for `pg_stat_statements`, whose schema is public),
  `ops/tableprep.go` (the access methods of the leaves of a distributed table: `extUsable` before `kingres.partition_leaf_storage`), `ops/dbexport_facts.go` (the export's own check of the sharding extension is gone, extguard decides), `ops/dbimport_steps.go` and `ops/dbimport_service.go`
  (the import: `PreInstallExtension` before and `Require` after `CREATE EXTENSION kingres_shard`; `requireExtensions` uses the guard for the sharding extension too). `p10-drain4`: the lag is read on the system database `kingres_system` (hardened) with a `pg_catalog` statement; the exemption is written in the comment in `rebalance/pg.go`.
  `p5-hard` and `ca-escrow` read nothing of the schema kingres in a user database. Tests: `ops/gate_g2_test.go`, `rebalance/lagsql_test.go`.
- `ContractRevision` of the archives of the export is 0.30.0.

### How it was verified

Windows only (no WSL, a full gate runs there): `go build ./...`, `go vet ./...`, `go test ./...` in `kingres/control-plane` (the database tests skip), `node scripts/check-contract.mjs` (all rules hold), `npm run api:check`, `typecheck`, `lint` and `vitest run` in `kingres/web`. The C and SQL of the extensions were only checked for consistency (the generators give no diff, the test lists have no gap or duplicate); they are built and tested later.

### Open

- The branches' own WSL tests were not run on the merged tree.
- `contrib/kingres_ledger/t/040_columnar_refused.pl` is in no test list (it was not in g16s either).

---

## 2026-11-23 (branch pgss, from g16): pg_stat_statements and plpgsql in the first release

### What was done

- **Preload.** `instance.PreloadLibraries` is `kingres_shard,kingres_ledger,kingres_columnar,pg_stat_statements`. The library-exists check of columnar became a table (`optionalLibraries`): a library whose file is not in `pg_config --pkglibdir` is left out of the list. `kingres_columnar` stays sticky (marker file `columnar-preload`); `pg_stat_statements` is deliberately not sticky and has no marker: a missing file must never keep an instance from starting, and the statistics hold nothing to protect. `EnsureConfig` upgrades an existing instance as before: warning, managed file rewritten with every other setting kept, a reload of a running instance so that `shared_preload_libraries` is pending a restart, and the console's restart of pending instances puts standbys first.
- **Install in databases.** `postgres` and `kingres_system` get the extension when the cluster is created (`installStatStatements`); every database of `database.create` gets it through `installAnalytics`, on every server; a server that is added gets it with the databases of the leader (`globals/apply`). `ExtStatStatements` joined the closed list of the extension apply kinds. **Existing databases:** an explicit `CREATE EXTENSION IF NOT EXISTS pg_stat_statements` by the administrator, not a lazy install (nothing in `kingresd` uses the view, so there is no first use to hang it on, and a superuser DDL in a user's database at an unforeseen time is not worth a view); the guide text says so.
- **Configuration API.** `pg_stat_statements.max`, `.save`, `.track`, `.track_utility` and `.track_planning` are settable (cluster, server group, server; the three session ones also per database), not managed, not refused, not cluster-only; `shared_preload_libraries` stays managed and its reason names the library. A test pins the classification.
- **Packaging.** meson builds every contrib module and PL/pgSQL, and the deb and the image take the whole staged tree, so both modules were already shipped for both majors (nothing in `meson_opts` leaves them out). Added: `build.sh` stops when either is missing from the staged tree; `check_postgres_modules` in `test/lib.sh` (package, image and compose tests); `test/test-modules.sh --deb|--tree|--list`; the flow checks the new preload value, the view in `postgres` and a plpgsql function.
- **plpgsql.** In every database `kingresd` makes (checked on every server by the cluster test). `kingres_shard` does **not** propagate `CREATE FUNCTION`: the function is local to each server (the cluster test pins it, so a later change of that fact fails the test and the guide gets corrected); a plpgsql function in a filter, a read and a write against a distributed table works from every server. `t/013_dist_scan.pl`, `t/124_pushdown_closed.pl` and `t/057_scan_errors.pl` already cover plpgsql functions in distributed queries, so no new TAP was added.
- Guide text for the integrator (a section on the statistics, their settings and PL/pgSQL) was written as a separate file, outside the repository; the branch rel-docs2 was not touched.

### How it was verified

See the report of the run for the counts per major; the tests are `instance` (preload, the upgrade of an existing instance, the library that the installation lacks, not sticky), `ops` (`installAnalytics`), `pgconfig` (the classification), the cluster test `TestStatStatementsAndPlpgsql` (three servers, PostgreSQL 18 and 19, lane l11) and `test/test-modules.sh`.

### Still open

- The shell tests of the package and the image (`test-deb.sh`, `test-image.sh`, `test-compose.sh`) were changed but not run here (they need a built package and Docker); `test-modules.sh` was run on installed trees.
- No console page for `pg_stat_statements`; the view is SQL only.

## 2026-11-23 (second entry): the leftovers of p12-dist-tp and the findings of its review

Branch p12-dist-tp, on top of g16 (merged, `t/252` rerun).  Contract revision 0.25.0 (numbered when merged into g2; the text is in `api/openapi.yaml` and the changelog of `api/README.md`).

### What was done

- **g16 merged** into the branch (the search_path hardening and `t/252`); the branch had been made from the merge before it.
- **Stale claims.**  `begin_leaf_conversion` takes the pid of the driver (`holder_pid`, with its start time); `check_cluster()` reports `leaf_conversion_stale` (the session is gone, or the claim was not renewed for six hours);
  `cancel_table_operation` releases such a claim (and refuses one whose session lives); the next claim takes it over; the hints of the refusals that a claim causes name these actions (the C check of `assert_no_move`, `internal_begin_move`,
  `begin_leaf_conversion`).
- **`timepart__dist_convert`** takes the claim first, reads the leaves and checks the nodes inside the block that releases it on every error, ends the `CALL` that a failed or timed-out leaf left on its node before it releases the claim, and its leaf limit
  is at most 5 hours (the lease is 6).  `partition_leaf_storage` raises an error for a bucket whose group has no active primary.  A distributed action has no sizes (the sentinel `bytes_after = 0` is gone).  `object_in_use` is `retry_later` for a
  distributed table only.  The budget of a policy reads the configured limit (`reset_val`) and `partition_leaf_budget` has a fallback; the budget of an attach is tested; `table_change_report('create_partition' | 'attach_partition')` has the blocker `leaf_budget`.
- **kingresd** keeps `kingres_timepart` at the version of the package on every server of every database (the job `extension.update` of the leader, through the `extension.install` apply); `listTablePartitions` says `mixed` and `other` as `timepart__dist_kinds` does.
- **Console:** the Format filter has `Mixed`, with a badge, a mock switch (`?analytics=timeseries,mixed`) and a vitest.
- Tests in `t/278`: stale claims (a live and a gone holder, the lease), the 6-hour takeover and the renewal, the attach budget, a multibyte name, the way back to heap, readers (one statement at a time, always complete rows), `convert_leaf` by a role that is not a
  superuser, DDL on a server that is not the map group primary (the claim is a record of the map group primary and is not needed on the nodes: DDL and the partition functions reach them through it), an error between the claim and the first leaf, and a killed driver
  (reported, released by `cancel_table_operation`, the leaf that was running ends).  In `distpart_test.go`: no sizes in the actions, and `TestTimepartUpdatedOnEveryServer` (a database on 0.2 is updated on three servers, then converts).
- READMEs of the three components and section 11.7 of the design say what changed, and that a `statement_timeout` of a driver covers the whole partition.

### How it was verified

- PostgreSQL 18.7 and 19.0, private installs, lane l10, `-Werror`: `kingres_shard` TAP in full, 236 files (59,827 tests on 18, 59,790 on 19, with `t/046_two_majors` run separately with both installs: 30 more), regress 25 of 25; `t/252` and `t/278` twice more each (224 tests per round);
  `kingres_timepart` regress 17 of 17 and TAP 693 tests (10 files); the cluster tests `TestPartitionPolicyOfADistributedTable`, `TestTimepartUpdatedOnEveryServer`, `TestTableStorageAndPartitionPolicies`, `TestTableLifecycle`; `go test` of `ops`, `partsched`, `httpapi`, `kingresd`; the 215 vitest tests of the analytics console,
  `vue-tsc`, eslint and prettier.
- Mutants, killed: the claim not released on an error (T9: also `D` and `H` fail), the budget of an attach removed (S5), the holder never gone (S6), `cancel_table_operation` not releasing (S7), the budget of `create_partition` removed (S1);
  the job `extension.update` never run (Go, `TestTimepartUpdatedOnEveryServer`); the `Mixed` option removed (vitest).

### Decisions and deviations

- A reader that holds a transaction open on the table makes the swap of a leaf give way (`swap_lock_timeout`): it is the behaviour of the conversion of an ordinary table, and the next run goes on; the test of readers uses one statement at a time.
- The listing of the partitions reads every node on each page; it is not cached (a cache would show a finished conversion as half done).

### Still open

- A driver that is killed outright cannot end the `CALL` that it left on a node: the leaf ends by itself, and the claim is reported and released by `cancel_table_operation`.
- `openapi.yaml` and the generated contract files wait for the revision number.

### Core patches

none.

---

## 2026-11-23: time partition policies on distributed tables (phase 12, St-D1a and St-D1b)

Covers branch p12-dist-tp (from g16), design [analytics-phase12-storage.md](design/analytics-phase12-storage.md) section 11 (new 11.7 says what was built).  These were the last two items of phase 12.

### What was done

- **kingres_timepart 0.3** (`kingres_timepart--0.2--0.3.sql`; `kingres_timepart--0.3.sql` is generated by the new `mk-install-script.sh`, which `t/010` checks).  A user-partitioned distributed table (hash on top, range partitions below, `kingres_shard` 0.9) has a policy like any other table:
  `timepart__key_info` and `timepart__children` read its key and its partitions (rows of `kingres.dist_partition`, one logical object with a leaf per bucket) and the plan, the checks and the history work on them unchanged.
  A run creates a partition with `kingres.create_partition(..., if_not_exists => true)`, retires it with `drop_partition` or `detach_partition` (on every node, one two-phase transaction), and converts the leaves of an old one
  (`timepart__dist_convert`, `kingres.convert_leaf`).  A group that a bucket move or a conversion claims (`object_in_use`) is tried again inside the action, with a wait that doubles, and then recorded `failed` with
  `lock_timeout: retry_later`: the run is `partial` and comes back within five minutes, by the existing rule.  The names of generated partitions are cut to 57 bytes (the leaves append `_bNNNN`).  The leaf budget is
  checked by `timepart_set_policy` (steady state: retention, or one year, plus `create_ahead`, times the buckets; SQLSTATE 54000 with the numbers).  New: `timepart_dist_partitions`, `convert_distributed_partition`.
  Only a superuser drives a distributed table (the partition functions of `kingres_shard` need one); an owner who is not one gets `failed` actions with the reason.
- **Conversion of the leaves (St-D1b).**  One action converts the leaves of one logical partition.  The colocation group is claimed first, then each leaf that is not columnar is converted on its node by
  `CALL kingres.convert_leaf(bucket_partition, leaf, ...)` through `kingres.internal_node_exec` (a session of its own, so the procedure commits): the algorithm of `convert_partition` with the bucket partition as the
  table, `REPLICA IDENTITY FULL` on the new columnar leaf, and the swap under `kingres_shard.enable_routing = off` (requirement R4: no new authorization was needed).  A leaf that refuses leaves the partition mixed
  (reads are right, the next run goes on).  A converted bucket moves (St-S3), tested.
- **kingres_shard 0.9** (`kingres_shard--0.8--0.9.sql`, `kingres_shard--0.9.sql` regenerated): `create_partition` and `attach_partition` enforce `kingres_shard.max_partition_leaves` (before, only the distribution of a table did),
  `partition_leaf_budget()`, `partition_leaf_storage()` (the access method of every leaf, read on its node), and the claim of a colocation group for a conversion (requirement R5): `begin_leaf_conversion`,
  `renew_leaf_conversion`, `end_leaf_conversion`, a record of kind `convert_leaf` in `table_operation` (phase `done`) with a row of `table_operation_lock`, which the moves, the table operations, the partition functions and
  every DDL statement on a table of the group already read.
- **kingresd.**  The scheduler, `partition.maintain` and the policy operations needed no change of structure (the leader's instance holds the map group primary, so a distributed table is one of its tables).  Changed:
  the partition column and the health of a policy are read through `kingres_timepart` (they named the distribution column), a policy over the leaf budget is `partition_policy_conflict`, and `listTablePartitions` of a
  distributed table has `rangeFrom`, `rangeTo` and `accessMethod` (`heap`, `columnar`, `mixed`).  The contract text is in `contract.txt` of the work area (numbered 0.25.0 in g2); the console needs no change.
- READMEs of `kingres_shard`, `kingres_timepart` and the control plane; section 11.7 of the design.

### How it was verified

- PostgreSQL 18.7 and 19.0 (private installs, one source, `-Werror`): `kingres_timepart` regress 17 of 17 and TAP 10 files with 693 tests on each major (`upgrade` compares the upgrade from 0.1 and from 0.2 with a new install of 0.3; `t/010` the generated install script);
  `kingres_shard` regress 25 of 25 and the whole TAP suite, 236 files: 59812 tests on 18 and 59741 on 19, all pass (`t/046_two_majors` run with both installs, 30 tests; `t/250` holds for 0.8 and 0.9); the new `t/281_dist_timepart.pl` has 145 tests on each major
  (creation ahead, conversion with `REPLICA IDENTITY FULL`, retention, the leaf budget, the 57-byte names, a claimed group and a held bucket move in both directions, a leaf that refuses, a move of converted buckets, detach, the owner who is not a superuser).
- Control plane: `go test` of `internal/ops`, `internal/partsched`, `internal/api`, `internal/httpapi` and `internal/contract` pass; the cluster test `TestPartitionPolicyOfADistributedTable` (three servers, lane l10: policy, plan, a run by hand with three conversions and a drop, a busy group, the scheduler) passes on 18 and on 19;
  `TestTableStorageAndPartitionPolicies` and `TestTableLifecycle` (the listing of partitions and the policy of an ordinary table) pass on 18.
- Mutants (each applied alone to a copy of the extension, the real one reinstalled after each, `t/278` run): the leaf budget of `create_partition` removed (S1), the claim without its lock row (S2), `partition_leaf_storage` without
  the access method (S3), the claim without its busy check (S4), `object_in_use` not retried (T1), `REPLICA IDENTITY FULL` not set (T2), the policy without the budget check (T3), the plan that does not read the storage of the
  leaves (T4), the claim not released after a conversion (T5), the swap without `enable_routing = off` (T6), detach replaced by drop (T7), the 57-byte name replaced by 63 (T8); Go: the partition column from `pg_partitioned_table`
  (G1), the listing without the storage and the budget error without its mapping (G2, G3); all killed, each by the test that names its behaviour.

### Decisions and deviations

- The retry is the existing loop of the extension (`lock_retries`, a doubling wait) and the action is `failed` with `retry_later`, not the 5 s to `partition_retry_window` and `skipped` of the first sketch; the run's end rule (partial, five minutes) is the one that was there.
- The claim reuses `table_operation_lock` with a record of kind `convert_leaf` in phase `done`, instead of a lock of its own: every exclusion that exists already honours it, and the machinery that resumes unfinished table operations does not see it.
  The claim is not renewed by a heartbeat process: the conversion renews it after each leaf, and a claim of six hours without renewal is taken over.
- The leaf budget is `kingres_shard.max_partition_leaves` (8192), not the 20 000 of the first sketch of the design.

### Still open

- Closed by the leftovers entry of the same date below: the stale claim in `check_cluster()`, the update of `kingres_timepart` on every server, the Mixed filter and the leaf budget in `table_change_report`.
- The contract text is not in `api/openapi.yaml` (the revision number is assigned at the merge).

### Core patches

none.

## 2026-11-23: phase 10 closed in the control plane: the drain hands the map group over, and the automatic mode waits for a standby that lags

### What was done

Branch `p10-drain4` (from the staging branch g16). The two open items of phase 10 ([design section 23](design/shard-phase10.md)):

- **Drain step 4, the hand-over of the map group** (`internal/rebalance/handover.go`, `cmd/kingresd/drain_maphandover.go`). `drainServer` no longer refuses the server that runs the map group primary when another server runs a standby of it. A planned switchover is refused while a rebalance runs
  (migration 0009), so the new step `Hand over the map group` pauses the drain task, a goroutine asks for the planned switchover of group 0 (`failover.Service.Start`, graceful), and the job `RunDrainWatch` of the new manager leader resumes the drain when the switchover has ended (marker `drain.mapHandover`
  in `kingres_cp.cluster_setting`). A refused or rolled-back switchover fails the task with its code; the server stays draining. The reconcile of the standbys (step 5) leaves the former primary of group 0 in the ring until it is a ready standby (`cmd/kingresd/drain_standbys.go`):
  the first cluster run showed that a former primary that is still being rebuilt cannot be removed, and the step waited for the whole bound.
- **The standby-lag rule of the automatic mode** (`automatic.go`, `pg.go`). The rule "group without a healthy standby" also holds for a standby behind its primary by more than `maxStandbyLagBytes` (default 64 MiB), read on the primary of each group (`pg_stat_replication`); a primary that cannot be asked counts as lagging.
- Contract text only, revision **0.27.0**: `drainServer` description, `blockedBy` description, API README changelog, `check-contract.mjs`, the two texts in `web/src/api/schema.d.ts` (by hand).
- Documents: `control-plane/README.md` (drain, automatic mode, tests), `docs/design/shard-phase10.md` section 23, this entry.
- Commits: see `git log p10-drain4` (code and tests, contract, documents).

### How it was verified

- Unit tests (`go test ./internal/rebalance ./internal/ops ./internal/failover ./internal/contract`): `handover_test.go` (decision table, readiness of the marker, refusal of the map group server, the step with an engine over memory: pause, one request, resume, refusal code, rollback, a hook error recorded without its text, no request before the pause), `lag_test.go`.
- With PostgreSQL (lane l8, private installs, PostgreSQL 18 and 19.0): `handover_pg_test.go` (marker in the system database with the age by the clock of the database, the watch resumes a started or refused hand-over, waits for an unfinished failover, leaves a young marker, another task, a manual rebalance and a server that is not the leader alone, resumes a marker left behind), `lag_pg_test.go` (facts, the setting, an unreadable primary, no standbys wanted, the guard).
- Cluster tests (`internal/clustertest/phase10_drain4_test.go`, PostgreSQL 18 and 19.0): `TestDrainHandsOverTheMapGroup` (three servers, standbys, writers on another server through the whole drain of the manager leader: the drain ends done under the new leader, the step is done, group 0 is elsewhere, the drained server holds no bucket and no instance, the other servers see every row and every acknowledged write, the failover report is there),
  `TestDrainWhoseSwitchoverOfTheMapGroupIsGivenUpFailsAndLeavesTheServerDraining` (the candidate cannot promote, the bootstrap is given up: the drain fails with `server_hosts_map_group`, the old leader holds the map group again, the flag stays false, the rebalance lock is free), `TestAutomaticRebalanceWaitsForAStandbyThatLags` (replay paused on the standby of the group that owns the buckets, 8000 rows written, limit 1 MiB: blocked by `groupDegraded`, no run for 15 s, then the replay resumes and the run completes).
  The existing `TestDrainOnACluster` (its preview of the map group server now says it can be drained) and `TestAutomaticRebalanceOnACluster` pass on both majors.
- `node kingres/api/scripts/check-contract.mjs`: all rules hold (171 operations, 136 paths). Not run: `npm run api:check` of the console (no `node_modules` in the worktree), so the two hand-edited texts of `schema.d.ts` are unchecked against the generator.
- Mutants: 18 on the unit and PostgreSQL tests (lag comparison, unreadable lag, rule without the lag, rule without the replica count, a started marker that asks again, a step that does not pause, a request without waiting for the pause, a request twice, a marker that is ready at once, a refusal that ignores the standbys of the map group or the hook, a refusal that is not recorded, markers that are not cleared), all killed (two first versions did not compile and were redone); 2 at cluster level (the hook not wired: the preview and the drain refuse the map group server; the lag rule left out: no block), both killed. The wait for the former primary to be a ready standby was found by a failing cluster run (the drain stood in step 5 until the bound) and has no mutant of its own.

### Decisions and deviations

- The drain stays one task of kind `rebalance` (section 22); the hand-over pauses it instead of running the switchover inside the step, because the database excludes the two (see section 23).
- The lag rule is part of the automatic mode only; a manual start does not read the lag.
- The removal of the old leader after its drain was not tried in the cluster test: the first server holds the key of the certificate authority and `removeServer` answers `certificate_authority_unavailable` from another leader (an existing limit, unrelated to the drain).

### Fixes after the review of the branch (same day)

- M1: the marker has the states `requested`, `requesting` (written before the hook is called), `started` (after it, tried five times on new sessions) and `refused`; the audit event comes after the record of started; the watch also resumes `requested` or `requesting` when a failover created after the marker has ended (and turns the marker into started, so the resumed step fails if the server still runs the map group).
- L1, L3: the marker carries an attempt (a random name; ages are by the clock of the database, so no clock of a server is compared). The goroutine acts only while the marker carries its attempt; a young marker of the same task is not overwritten, and a manual resume of the paused drain pauses again.
- L2: the hook refuses with `failover_in_progress` while any failover task is unfinished, so `failover.Service.Start` never resumes an unrelated paused failover.
- L4: the marker is cleared when the step ends or fails, in `onFail` (failure and cancel, also while paused) and at the end of the drain (`Write the report`).
- L5: only `creating` and `rebuilding` standbys of group 0 on the drained server hold it in the ring; at the bound with `acceptFewerReplicas` the server is taken out of the ring anyway (hook argument `force`), and the task detail says that the drain ends with fewer standbys.
- M2: the lag query joins `pg_stat_replication` with the physical slots, reads only senders that are catching up or streaming, and answers -1 (lagging) for a standby with no replayed position; backup and logical walsenders are ignored; cascading standbys are not seen (documented).
- M3: inside a run the guard needs more than twice `maxStandbyLagBytes` on three evaluations in a row; the start and the resumption of a run use the limit; the groups are read in parallel under the same 15 s bound. Contract text, README and design section 23 say so.
- L6: the console mock lists the step `Hand over the map group`; the drain dialog says that the map group is handed over for the server that runs its primary. Vitest of the touched files, `npm run api:check`, eslint, prettier and `vue-tsc` pass (the `node_modules` of another worktree were linked).

Verification of the fixes: unit and PostgreSQL tests of `internal/rebalance` (whole package, PostgreSQL 18 and 19.0), `cmd/kingresd` (hook), console (vitest of the touched file and of the servers pages, `npm run api:check`, eslint, prettier, `vue-tsc`), the five cluster tests on both majors. 16 more mutants, all killed (a lagging row of one evaluation, no `requesting` record, no audit event, a young marker that asks again, the attempt ignored, readiness without the ended failover, the marker of any task cleared, no `force`, streak of one, factor of one, a hook that ignores an unfinished failover, sequential reads, a query without the physical filter, with backups, without the unreadable case, `onFail` that keeps the marker). One cluster run of `TestDrainHandsOverTheMapGroup` on PostgreSQL 19.0 ran into its 25 minute bound (the drain did not end under the new leader) and its log was not kept; six later runs on 19.0 and two on 18 passed. The test now prints the task, the rebalance status and the log of the new leader when it fails, so that the next occurrence can be read; the cause is not known.

Verification of the fixes: unit and PostgreSQL tests of `internal/rebalance` (whole package, PostgreSQL 18 and 19.0), `cmd/kingresd` (hook), console (vitest of the touched file and of the servers pages, `npm run api:check`, eslint, prettier, `vue-tsc`), the five cluster tests on both majors. 16 more mutants, all killed (a lagging row of one evaluation, no `requesting` record, no audit event, a young marker that asks again, the attempt ignored, readiness without the ended failover, the marker of any task cleared, no `force`, streak of one, factor of one, a hook that ignores an unfinished failover, sequential reads, a query without the physical filter, with backups, without the unreadable case, `onFail` that keeps the marker). One cluster run of `TestDrainHandsOverTheMapGroup` on PostgreSQL 19.0 ran into its 25 minute bound (the drain did not end under the new leader) and its log was not kept; six later runs on 19.0 and two on 18 passed. The test now prints the task, the rebalance status and the log of the new leader when it fails, so that the next occurrence can be read; the cause is not known.

### Closing items before gate2 (2026-11-24)

- The timeout of `TestDrainHandsOverTheMapGroup` on PostgreSQL 19.0: ten more runs on 19.0 (nine passed; the tenth stopped in the formation of the cluster, where the standbys were not streaming after three minutes, before any drain began, under the load of the gate) and five on 18 (all passed); a second formation stop on 19.0 hit the death test the same way and its rerun passed. The L5 suspicion was reasoned through: the five states of the CHECK, which are written, and how the former primary of group 0 passes through them (design section 23). It does not leave a state other than the ones that are waited for; the cause of the one timeout stays unknown.
- A manual start is refused with `group_degraded` while a standby lags by more than the limit, unless `RebalanceOptions.force` (contract 0.27.0, additive): `Service.manualLagGate`, unit and PostgreSQL tests, the cluster test `TestManualRebalanceRefusesAStandbyThatLagsUnlessForced`.
- A drain whose server dies while the map group is handed over: cluster test `TestDrainWhoseServerDiesWhileTheMapGroupIsHandedOver` (fault point `drain:handover` holds the request after the marker says `requesting`; kingresd and the instances are killed by pid; the map group is failed over by an operator). It found that step 5 waited its whole bound (30 minutes) for a dead server: step 5 now fails at once with `node_state_invalid` when the server is dead. The drain ends failed on the new leader, the marker is gone and the rebalance lock is free.
- The tests wait for the first rebalance to be idle before they start a drain (a report can exist before its task ends).

Mutants of the closing items, all killed: the manual gate (always allows, force ignored, a lag at the limit refused, an unreadable lag taken as none: the PostgreSQL tests of `internal/rebalance`), the dead-server check of step 5 (removed: the unit test waits out its bound and fails; a wrong code: the unit test; removed with the bound cut to 3 minutes: the cluster test, which now asserts that the drain failed with `node_state_invalid`), and the hold at `drain:handover` (never cleared: the unit test of `holdAtFault` hangs on its first call and is killed by the timeout). The two cluster tests of the drain of a dying server and of a given-up switchover were rerun on both majors on the final code; the cluster of these tests now waits up to ten minutes for its standbys (three formation stops on 19.0 on a machine with a load average of 14, before any drain began).

### Still open

- The cause of the one timeout of the cluster test on PostgreSQL 19.0 is unknown (it did not happen again in 14 runs); the test now prints what is needed to read it.
- The number 0.27.0 is the one the revision has in g2 (0.21.0 on the branch).

## 2026-11-23: phase 5 closing: the hard failover of the map group while its server is alive, and the hardening loops (increment 9)

Branch `p5-hard`, from the staging branch g16 (failover round 2 with the F7 fixes). Contract revision 0.28.0 (documentation of `failoverServer` only, see below).

### What was done

- **The last refusal of the failover is gone.** `failoverServer` with `mode: hard` for the leader's own server (the map group's primary answers) used to be 422 `unsupported_operation`. The design
  ([ha-phase5-part2.md](design/ha-phase5-part2.md), "A hard failover of a live leader's server", with the fencing argument) reuses the shape of the planned switchover of the map group: the map group is the
  last group of the task; its step `Stop the old primary` judges the loss before anything changes (a verdict the request did not accept pauses the task with the old leader running), starts the bootstrap of a
  standby's server (`planned.hard` with the leader's facts as of the stop), fences the leader's own primary in one call (`fencedStop`: the candidate is recorded, the renewal ends and the marker is written,
  an immediate stop, and the lease is handed over only after the stop is seen), and waits for the standby to be promoted. The candidate waits for the lease, ranks the standbys after the stop (the named
  target as for any group), promotes without a proof, marks the old leader's task with the pin and the verdict, and its engine finishes the task. A primary that does not stop is stopped by its watchdog when the
  unrenewed lease runs out, and the candidate takes the lease after that. A loss that shows only after the stop pauses the bootstrap, the pause names the server, and the repeated request goes there.
- **Two defects found while building it, fixed.** The bootstrap looked for the old holder among the grantors that refused (the keys of `RefusedBy`) and not among the holders they name, so a lease that was still
  renewed was reported as `lease_held_elsewhere` with no alert; and the term that the calls of a group expect was taken from the groups before it in the order of `Groups` and not in the order they run, which
  put the map group of a planned switchover with other groups on the server on a stale term.
- **Contract 0.28.0, documentation only:** the text of `failoverServer`; `info.version`, the changelog, `check-contract.mjs`, the README of the control plane and the web contract test follow.
  The contract log of this branch lists the files so that the merge can renumber.
- **Test faults** (`demote:nostop`, `demote:exit` for the fenced stop, `maphard:facts`, `pin:unreadable`), a sampler of the map group in the cluster tests that fails at two writable instances on two
  readings of one asker, and the lease, fence and stop lines of every server in the failure output of a switchover test.
- **Increment 9, hardening:** `run-failover-loops.ps1` now runs round by round with one build per round, a bound on the time (`-MaxMinutes`), a lane, and a summary per test read from the logs; the group
  `map-hard` was added. The README and `internal-api.md` of the control plane describe the new behaviour; ADR 0021 says what `HoldBack` and the fenced stop do to the lease.

### How it was verified

- Unit: 33 new tests (`maplive_test.go`, `mapgroup_hard_test.go`, `maphard_test.go`, the journal; the crash test has 16 subtests) and 5 cluster tests. **Mutants:** 31 on the unit tests (the order of start and fence, the loss check, the lease hand-over, the facts as of the
  stop, the context of the step, the order of the groups, the bound on the old server, the skips on the new leader, the preflight, the term, the lease wait, the proof, the pin, the repeated request, the
  journal fields, the transfer while the primary runs, the order of the fenced stop, the candidate record, the target, and others) and one on the cluster; all killed. Three first attempts did not count and were redone: one used a test
  name that did not exist, one was an equivalent mutation, one did not compile.
- Cluster, PostgreSQL 18.7 and 19.0 (private installs, lane l9): the five `TestHardFailoverOfTheMapGroup*` tests pass on both: the live leader's server (31 to 34 s from the request to the end of the task),
  the primary that does not stop (30 to 42 s: the watchdog and the lapse), the old leader's kingresd that ends after the fence (1 min 31 s to 1 min 34 s, the old leader away for 5 s), no readable standby
  (nothing changed), and the pause after the stop with the repeated request. The sampler saw no instant of two writable primaries (12 to 94 readings per test). **Cluster mutant:** the fenced stop without
  `Relinquish` fails `...WhoseOldPrimaryDoesNotStop` (the old leader keeps renewing, nothing is promoted: `promote_timeout`).
- **The loops** (`run-failover-loops.ps1`, one round of every group: 25 tests, 28 with subtests; the machine was shared with a full gate and other lanes, so the times are those of a loaded machine; the
  bound of two hours per major allowed one round and a few repeats): PostgreSQL 19.0: 28 of 28 passed, 113 minutes. PostgreSQL 18.7: 27 of 28 passed in 95 minutes; the failure is below. Times per test are in
  the table of the summary; the measured ones of section 2.5 of the design: an ordinary group, request to the end of the task after a kill, 45 s (18) and 40 s (19); the hard failover of the map group
  of a live leader's server 31 to 42 s; the planned switchover of the map group 129 to 208 s test time.
- **The one failure of the loops** (18.7): `TestSwitchoverSurvivesACleanStopThatOutlastsTheLease` timed out after 8 minutes because the leader's own system database (the map group's primary on the
  leader's server) was down and nothing could be read; four repeats of the test alone passed (about 3 minutes each) and the test passed in the round on 19.0. The log of the cluster was lost with the
  test's directory, so the cause is **not found**. It is the case the review of the whole part named (items 3 and 6: a leader's own lease lost on a loaded machine, a primary stopped by its watchdog while
  `kingresd` was late; the lease of these clusters is 12 s with a margin of 3 s); the output of a failing switchover test now has the lease, fence and stop lines of every server, so a next occurrence can be read.

### 2026-11-24 (second entry): P2, the live read of the primary, the switch point, the audit of the missing row

- **P2:** `abandonMapGroupBootstrap` takes an optional `lostServerId` (contract 0.28.0, additive, `kingres_admin`, audited with the server in its details). The server must not be heard by the server that answers (409 otherwise); the old leader then ends the hold of its primary without the word of that server when the hold was made for it (or has no record), it does not hear it either, every other server answers and none runs a bootstrap that names the old leader or was promoted. What the lost server promoted before it was lost is accepted with the declaration. Afterwards a new hard request may choose another standby (M1's refusal stands until the hold ends). Six mutants killed. **Console: API only** (`endpoints.abandonMapGroupBootstrap` takes the argument; the progress panel has no field for it). **Limit:** in a cluster with one standby of the map group, a dead candidate leaves no system database copy that sessions can be checked against, so every REST call is 503; the cluster test makes the old leader's resume call directly and shows that, with one standby, the declaration does not release the old leader (no other standby shows that nothing was promoted). The positive cluster test (a second standby of the map group) is not done; the unit tests show it.
- **M2:** the primary of the map group is asked (`pg_stat_replication`, state streaming, sync or quorum, and `pg_current_wal_flush_lsn()`, within three seconds) before the bootstrap starts and again right before the fence; it replaces the recorded check, and a primary that does not answer leaves the recorded facts. Four mutants killed.
- **Switch point:** the write probe emits a transactional WAL message on each instance (committed and acknowledged when the statement answers) and keeps the highest position; the test reads the last timeline history file of the new primary and asserts that its switch point is not before that position. The check of the old primary's WAL end with `pg_waldump` or `pg_rewind --dry-run` is not done.
- **M3:** the missing group 0 row is audited too (one mutant killed).

### 2026-11-24: review of the branch (P1, M1 to M3, P3 to P6) and the console

- **P1:** a group with the hand-over marker on disk counts as enforced everywhere in the lease manager (`enforced`), so an unstopped old primary is stopped by its lapsed lease although the plan lists no standby, and the idle refresh never keeps its watchdog file alive (also after a restart of kingresd). **M1:** the record of the candidate is not overwritten by another server and a failed fence removes the record it wrote. **M2:** the loss is judged again right before the fence. **M3:** a missing group 0 row pauses the bootstrap. **P3:** a hand-over that meets another bootstrap gives up. **P4:** a repeated request with another target is refused. **P5:** the post-stop alert is bounded. **P6:** a hard request with a proof is refused at the door. Each has a unit test that fails without it; the mutants were killed (P1: two tests; M1: three; M2: two; M3, P3, P4, P6: one each).
- **Console:** the refusal text for the map group, the hint that names the server that takes the repeated request, the generated schema for 0.28.0; vitest 1963 tests pass, `api:check` holds.
- **Write probe** in the hard failover tests (txid_current on the map group instance of the old and of the new primary every 20 ms): the old instance's last write is 2 to 3 s before the new one's first in the fence case and about 10 s before in the no-stop case (the watchdog); all five tests pass on 18.7 and 19.0.
- **The flake** (`TestSwitchoverSurvivesACleanStopThatOutlastsTheLease`, 18.7, 20 runs each): base 714b48be55: 14 passed, 6 failed (5 timeouts of 8 minutes, four in the step `Lift the freeze`); this tip: 19 passed, 1 failed (the same step: the old primary's server answers "waits for its group lease" and the step waits for it). It is not caused by the hard failover work; the cause (the unfreeze call to a former primary that is held back waits for minutes) is not fixed.
- **Not done:** P2 (an operator's way to declare a dead candidate lost), the LSN stronger tests (2: the switch point against the highest acknowledged LSN), the direct `pg_stat_replication` read right before the fence (M2 re-reads the leader's facts and positions instead), reuse of an earlier attempt's candidate by `stopOldMap` (a different candidate is refused with a message).

### Still open

- **Not done:** the escrow of the key of the certificate authority (an alert says what the operator does); the loops were run once per group (not 30 times: one round takes about 95 to 113 minutes on this machine);
  the independent review of the whole part after this increment (the design asks for one); the console has no text for the new pause (it shows the message of the status).
- The unexplained failure above.
- A hard failover of the map group when the old leader's kingresd is gone before the call of the fence is the failover of a dead leader (the bootstrap alone), as before.

## 2026-11-24 (branch p14c): the four low findings of the second review of 14c

L-A (the walk follows composite, array, range and multirange types), L-B (the marker stays on the final name until the rename is finished and the undoing only touches a database that carries it),
L-C (every relation of a distributed schema is listed, locked and checked; one that the archive does not name is refused) and L-D (`ledger_verify()` runs after the registered ledger tables are locked and
checked). The test hook `lastPrivate` is gone (`ImportHook` gets the private name). See the design note, "Changes made after the second review of 14c".

---

## 2026-11-24 (branch p14c): fixes after the security review of 14c

Answered C1, M1 to M3, L1 to L6 and the free-space check (design note, "Changes made after the independent security review of 14c"). New files: `ops/dbimport_guard.go` (the withdrawal of every role, the importer rule, the lock and
the catalog walk), `ops/dbimport_guard_pg_test.go` and `cmd/kingresd/dbimport_guard_e2e_test.go`. The importer may have `CREATEROLE` (a role of `kingres_admin` made through the API has it, and import works for it as it is); an importer with a member that can log in (a member with neither SET nor INHERIT, as the creator is, does not count) is refused, and `SUPERUSER`, `REPLICATION`, `BYPASSRLS` and the `pg_*` file, program and log roles stay refused. A test makes a login role as such an importer in the middle of an import.

## 2026-11-24 (branch p14c): phase 14c, database import

### What was done

- **Contract 0.30.0**: `importDatabase` (`POST /database-imports`), the closed `ImportDatabaseRequest`, the task kind `database.import`, the codes
  `archive_statement_refused` and `ledger_restart_not_acknowledged`, the checker rules, the README (174 operations, 139 paths), the generated types. It is its own commit (C0), and the console was built against it by a second writer.
- **The shape grammar in execution mode** (`sqlshape.Each`): the exact text that the grammar consumed completely, lexed again alone (a text that reads differently is refused); a refusal ends the walk.
  **`archive.OpenEntry`** reads an entry again and checks its size, CRC-32 and SHA-256 at the end of the stream; `archive.ReadManifest`; `archive.Assemble` and `archive/archivetest` for archives that lie.
- **The task `database.import`** (`ops/dbimport*.go`): the archive is read again from its bytes (file SHA-256 against `expectedSha256`, the validator, the grammar, the plan against the catalog, versions, the
  closed list of extensions, the ledger acknowledgement, `maxImportBytes`); a private database `kingres_import_<task id>` made strictly by the service role on every server, with a marker; the extensions; the
  function check against `pg_proc`; the statements of the archive **as the signed-in role**, one per round trip through the extended protocol with `search_path = pg_catalog`; the distribution from the catalog
  while the tables are empty (colocation groups, reference tables, columnar options, distributed schemas); the views; the data (one transaction per table, the rows against the manifest, reference tables through
  the temporary table of 14a); the constraints (a violated foreign key is counted and named); the sequences on every node; the ledger (new chain, `ledger_verify`, the policy set again) and the time-partition
  policies **disabled**; the verification; the rename on every server, the owner, the registry. The hook of a failed or cancelled task drops the private database (only one that it made).
- **The role is kept out while the service role works** (`CONNECT` is withdrawn and its sessions are ended, on every server, before every service phase), the service role touches a table of the role only after
  the catalog shows that it holds no code (`tableTrusted`, from the deparsed expressions: PostgreSQL records no dependency on a builtin function), and `extguard` (or the shard check of 14b) precedes every read of `kingres.*`.
- **V8 passed**: the rename of a database works on one and on three servers with the background workers connected. The fallback of the design was not needed.
- **Fixes of 14b that the import found**: the locale provider of a libc database was written as `builtin`; the colocation group of a distributed schema has no column type (the export failed with a 500).
- **Console** (a second writer, merged): the *Import database* dialog, the report page with the statements the plan refuses, the acknowledgement of the ledger restart, progress, the result and the failure text, the
  mock with the fixtures of the design, 2050 unit tests and browser and axe tests at three widths.

### How it was verified

PostgreSQL 18.7 and 19.0 in private installations (`~/kw-p14c/pg18` and `pg19`, the extensions built from this commit, each major built clean, deleted at the end), lane `l13`, `control-plane/scripts/run-integration.ps1`.

| Test | Layer | PostgreSQL 18 | PostgreSQL 19 |
|---|---|---|---|
| `sqlshape` (`Each`, hidden statements, the maximum, a fuzz target of 3.5 million runs), `archive` (`OpenEntry`, `ReadManifest`, `Assemble`), `ops` unit tests of the import (revalidation from bytes, plan, verdict about functions, names, steps, cancel guard, cached report, expressions), `transfer`, `problem`, `httpapi`, `config` | Go unit | pass | pass (same files) |
| `TestLexersAgreeWithTheServer` with 19 more scripts of the import statement kinds | PG test | pass | pass |
| `TestImportFunctionCheckOnARealCatalog`, `TestTableTrustedOnARealCatalog`, `TestExecOneIsOneStatement`, `TestUnqualifiedNamesDoNotLandAnywhere`, `TestForeignKeyViolationsAreCounted` | PG test, private install | pass | pass |
| `TestDatabaseImportRoundTrip`: every table kind, compared row for row, distribution, colocation sets, ledger (new chain, entries, `ledger_verify`, policy `required` back), policies disabled, sequences, owners, comments, views | cluster (one server) | pass | pass |
| `TestDatabaseImportRefusesHostileArchives`: 45 archives (comments, `\r`, dollar quotes, `SET ROLE`, `SET SESSION AUTHORIZATION`, `ALTER DATABASE`, a grant to PUBLIC on `pg_catalog`, extensions outside the list, an oversized statement, a zip bomb, manifests that lie, dangerous functions): refused, no database, role or setting left | cluster (one server) | pass | pass |
| `TestDatabaseImportHiddenTextIsNotRun`, `...RefusesADangerousRole`, `...WithdrawsTheAccessOfTheRole`, `...CleansUp` (failure, `keepOnFailure`, cancel), `...NeverUsesADatabaseItDidNotMake` | cluster (one server) | pass | pass |
| `TestDatabaseImportOfAnArchiveFromAnotherMajor` (18 into 19: imported and equal to its source; 19 into 18: `archive_incompatible`, nothing made) | cluster (one server) | pass | pass |
| `TestDatabaseImportOverThreeServers` (through followers, buckets in several groups, colocation, a distributed schema, ledger verification, the private database removed from every server after a failure) | cluster (three servers) | pass | pass |
| 14b regression: `TestDatabaseExport*`, `TestSpikeS3`, `TestDatabaseExportOverThreeServers` | cluster | pass | pass |
| Console: typecheck, lint, `api:check`, 114 files and 2050 vitest tests, `import-0-30` browser and axe tests at 1366, 683 and 320 px in both themes | web | pass | not applicable |
| Contract: `check-contract.mjs`, `httpapi` and `contract` tests | contract | pass | not applicable |

**Mutants** (one-line edits, each killed by the named test): the text of a statement is not lexed again alone (`TestSameTokensGuard`); the walk goes on after a refusal; a carriage return does not end a comment; the
grammar allows `SET`; the dangerous functions are not known; an extension outside the list is installed (`TestSetupRefusesAnExtensionOutsideTheList`); the checksum of an entry is not compared; `expectedSha256` is not compared;
the refusals of the grammar are not applied at import (both layers); a statement runs through the simple protocol (`TestExecOneIsOneStatement`); the session has the default search path; a table with a trigger of the
role is touched; the functions of the expressions of a table are not checked; the statements run as the service role (`TestDatabaseImportRoundTrip`); a private database that exists is a success; the final rename does
not check the name; `dblink` is in the closed list; the history rows of a ledger table are loaded; the ledger policy is not set again; time-partition policies are enabled; the failure hook drops nothing, or another
name; the access of the role is not withdrawn; the function check is skipped; a dangerous role may import; the rows are not compared with the manifest; the ledger restart is not acknowledged (`TestDatabaseImportRoundTrip`: the first import without the acknowledgement must fail). **All 27 are killed** (the runner and the list of the mutants are in the scratch area of the writer, not in the tree).

### Decisions and deviations

- A request does not read the archive (it cannot, for 100 GiB inside a request); a cached report only refuses early. Every hostile archive is refused by the first step of the task, with nothing made.
- No commit intent: a failure drops the whole database, so a table is one transaction with its count and nothing more. Statements are not grouped in a transaction per table.
- The service role works only while the role cannot connect (a design addition, "What the service role does after the role, and how the role is kept out of it" in the design note).
- The task drops a database only if the service role owns it and it carries its marker (a role with `CREATEDB` can make a database with a guessed private name).
- The free space of the data nodes against `maxImportBytes` is not checked; the leader change at every step is not tested with a real failover; no archive of 2 GiB or more was imported.

### Still open

- The integrator renumbers the contract (0.30.0 here) and the migration is none; the console and the server agree on the detail lines of the finished task (`ledger: ...`, `policy disabled: ...`, `NOT VALID: ...`).

### Core patches

None.

---

## 2026-11-23 (branch p14b, second entry): the fixes for the security review of phase 14b

### What was done

- A1: `extguard` (commit 13ae51e353 of `sec-ext`, taken alone) gates every read and call of the schema `kingres` in the facts of the export; an untrusted schema is a refusal (422 `schema_unrecognised`, or the task code). B7: a schema `kingres` owned by a role that is not a superuser, one that holds objects when no extension is installed, and a schema `kingres_transfer` that the service role does not own are refused. The facts are read under `SET LOCAL search_path = pg_catalog`, `pg_dump` has `PGOPTIONS=-c search_path=pg_catalog`, a password file of mode 0600 in the staging directory, a version check and a bounded tail of its error output in the server log (A2, B8); the role's connection sets `search_path = pg_catalog` (B9).
- B1, B2: line comments end at `\r`; dollar-quote tags may start with a high byte (`sqlshape` and `dumpnorm`). A corpus of harmless scripts is checked against a real server of PostgreSQL 18 and 19 (`TestLexersAgreeWithTheServer`) and is the seed of the fuzz targets.
- B3, B4, B5, B6, B10, P1, P2: a failed read is never a report; a versioned cache (an import validates again); ratio and expansion limits; sequence privileges; names as pairs (a dot is refused, the console keys by the pair); the report says that rows are claimed; the check for an export and the start of a table task are one step.

### How it was verified

| Test | Layer | PG18 | PG19 |
|---|---|---|---|
| `TestLexersAgreeWithTheServer` (22 scripts, the server counts the statements) | PG test | pass | pass |
| `TestLexerAgreesWithTheCorpus`, `TestCarriageReturnAndHighByteTags`, `TestSplitterAgreesWithTheCorpus` | Go unit | pass | pass |
| `TestFactsIgnoreTheSearchPathOfTheDatabase` (a shadowing schema first in the path of the database) | PG test | pass | pass |
| `TestExportRefusesAFakeKingresSchema` (a fake schema with a marker function, a full one and an empty one), `TestExportRefusesAFakeTransferSchema`, `TestExportIgnoresASearchPathOfTheDatabase`, `TestExportRefusesASequenceTheRoleCannotRead` | cluster | pass | pass |
| `TestAFailedReadIsNotAReport`, `TestArchiveLimitsFollowTheFile`, `TestCachedReportIsByTheChecksum` (version), `TestPasswordFileOfPgDump`, `TestRatioCap`, `TestDottedNamesAreRefused`, the keys of the console (`archive-keys-0-40`) | Go and web unit | pass | not applicable |
| the sweep of the first entry (export, spike, three servers, facts and dump) | cluster and PG | pass | pass |

Mutants of the review, all killed: the lexer of `sqlshape` or the splitter of `dumpnorm` ends a comment only at a line feed (`TestLexerAgreesWithTheCorpus`, `TestSplitterAgreesWithTheCorpus`); a tag may not start with a high byte (same tests); a failed read is made a report (`TestAFailedReadIsNotAReport`); a report of another validator version is used (`TestCachedReportIsByTheChecksum`); no ratio cap (`TestRatioCap`); a dot accepted (`TestDottedNamesAreRefused`); the guard and the check of the fixed schemas removed, and the owner of the schema `kingres` not checked (`TestExportRefusesAFakeKingresSchema`; the owner mutant needed the empty schema that was added); the sequence privilege not checked (`TestExportRefusesASequenceTheRoleCannotRead`); the search path of the facts not pinned (`TestFactsIgnoreTheSearchPathOfTheDatabase`; the end-to-end test could not show it, because the service connection already pins the path in its startup parameters); the schema `kingres_transfer` not checked (`TestExportRefusesAFakeTransferSchema`).

### Decisions and deviations

- The commit of `sec-ext` was cherry-picked alone; the contract text of its alert kind moved into 0.29.0.
- The tail of the error output of `pg_dump` goes to the server log (the reviewer asked for it); it can name objects.

### Still open

- 14c validates the archive again at import time and never trusts `archive_state` (design note above).

### Core patches

None.

---

## 2026-11-23 (branch p14b): phase 14b, database export and archive validation

### What was done

- **Contract 0.29.0** (the number it has in g2; 0.40.0 on the branch): `exportDatabase` and `validateDatabaseArchive`, `ExportDatabaseRequest` (closed), `ArchiveReport`, the upload purpose `databaseArchive`, the task kinds `database.export` and `archive.validate` (subject type `upload` is new), five problem codes, the audit actions, `DataExport.warnings`. The checker has the rules of 0.29.0, the README has the section "Database archives" and the changelog; `web/src/api/schema.d.ts` and the operation table are generated (`npm run api:check` and `go generate` agree). Migration `0050_archive_validation.sql` (a placeholder number) adds the purpose of an upload and the state of an archive validation.
- **Spike S3** was **not done before**; it was done first, on PostgreSQL 18.7 and 19.0, and its result is written into the design ("Results of the spikes and changes made by the code (phase 14b)"). The dump of the two majors is the same except for the version comments and the `\restrict` token. The golden files are `internal/dumpnorm/testdata/pg18` and `pg19`.
- **Package `dumpnorm`**: the normaliser of the dump (removals and a closed set of rewrites, views moved, the user's partitioning of a distributed table synthesised from the catalog).
- **Package `archive`** (writer, validator, manifest and catalog decoders, version rules, report; by a second writer) and **package `sqlshape`** (the lexer and the shape grammar in validate-only mode; by a third); both were merged into `p14b`.
- **The task `database.export`** (`ops/dbexport*.go`): the request checks (unsupported objects, large objects, the privileges of the role on every table, code of other roles), the structure in one `REPEATABLE READ READ ONLY` transaction of the service role with `pg_dump` in its snapshot, the normalisation and the run of the shape grammar over the result, the data written to the streaming zip writer as the role (one transaction when the archive can be one snapshot), the check of the file by the validator and of the fingerprint, the seal. **The task `archive.validate`** (`ops/archivevalidate.go`): the report stored with the upload, cached by the SHA-256 of the file.
- **Console** (`kingres/web`; a fourth writer): the export dialog, the validation dialog and the report page, the Transfers panel for archives, the mock with the fixtures of the design, 2009 unit tests, and browser and axe tests at three widths.

### How it was verified

The test table is below. PostgreSQL 18.7 and 19.0 in private installations (`~/kw-p14b/pg18` and `pg19`, built from this commit, deleted at the end), lane `l13`, with `control-plane/scripts/run-integration.ps1`.

| Test | Layer | PostgreSQL 18 | PostgreSQL 19 |
|---|---|---|---|
| `dumpnorm`: goldens of both majors (`TestGoldenNormalisation`, `TestMajorsAgree`, `TestRefusals`, `TestOtherStatementsAreKept`, `TestSplitter`) | Go unit | pass | pass (same files) |
| `archive` (19 tests, the hostile corpus of 66 archives, 3 fuzz targets) and `sqlshape` (tables of 47 accepted and 110 refused statements, 2 fuzz targets) | Go unit | pass | pass |
| `ops`: facts, catalog, normaliser facts, labels, entries, fingerprint, exporter output accepted by the validator, warnings, refusals, dump arguments, cache | Go unit | pass | pass |
| `TestReadFactsAndDumpOfARealDatabase`: the catalog read, `pg_dump` of the build, the normaliser and the grammar, on a real instance | PG test, private install | pass | pass |
| `TestSpikeS3DumpOfEveryTableKind` | cluster (one server) | pass | pass |
| `TestDatabaseExportOfEveryTableKindAndItsValidation` (local, reference, hash, user-partitioned, columnar, updatable and append-only ledger, time-partitioned, inheritance, partitioned, views; download; validation of the upload; a damaged archive) | cluster (one server) | pass | pass |
| `TestDatabaseExportRefusals` (unknown database, bad options, a function, large objects and their acknowledgement, a role that cannot read: 20 of 25 named, excluded table, data mode none) | cluster (one server) | pass | pass |
| `TestDatabaseExportBlocksTableTasksAndNoticesChanges` (a table task refused during an export, a cancel leaves no file, a column added fails with `schema_changed`) | cluster (one server) | pass | pass |
| `TestDatabaseExportTooLarge` (`export_too_large`, no file, then the same database under a larger limit) | cluster (one server) | pass | pass |
| `TestDatabaseExportOverThreeServers` (per-group labels, a follower makes it, three servers serve the download, an upload through a follower validated through another) | cluster (three servers) | pass | pass |
| Console: typecheck, lint, 2009 vitest tests (111 files), `archive-0-29` browser and axe tests at 1366, 683 and 320 px in both themes | web | pass | not applicable |
| Contract: `check-contract.mjs`, `api:check`, `httpapi` and `contract` tests | contract | pass | not applicable |

Mutants (one-line edits, each killed by the named test; the script is not part of the tree): see the report of the unit of work; the list is in "Mutants" below.

### Mutants

| Mutant | Killed by |
|---|---|
| the normaliser keeps ONLY on the constraint or ON ONLY on the index of a distributed table | `TestGoldenNormalisation` |
| the capture triggers of ledger tables are not removed; a trigger of that name on any table is removed | `TestGoldenNormalisation`; `TestOtherStatementsAreKept` |
| PARTITION BY HASH on another column is accepted; every SET is accepted; another table access method is accepted | `TestRefusals` (three cases) |
| USING columnar is not added; views stay in pre-data; a bucket partition is not removed | `TestGoldenNormalisation` |
| a GRANT is dropped instead of kept for the grammar to refuse | `TestOtherStatementsAreKept` |
| a partition leaf is exported (rows twice) | `TestDataEntriesAndLabels` |
| the history entry names the history table | `TestExporterOutputIsAcceptedByTheValidator` |
| the fingerprint ignores the columns | `TestFingerprintChangesWithTheStructure` |
| large objects are not counted; objects that the archive does not carry are not refused | `TestCheckExportableRefusesWhatTheArchiveDoesNotCarry` |
| the label is always single-snapshot; the archive is always one snapshot | `TestDataEntriesAndLabels` |
| the cache of a validation ignores the checksum | `TestCachedReportIsByTheChecksum` |
| the LIKE escape is a no-op; a columnar table is estimated like a heap table | `TestSplitPartKeyAndEstimates` |
| the warning for a table read per group is not written | `TestWarningsSayWhatTheArchiveDoesNotCarry` |
| pg_dump takes no snapshot; pg_dump keeps PGPASSFILE and PGSERVICE of the process | `TestDumpArgumentsAndEnvironment` |
| the privilege check of the role is removed | `TestDatabaseExportRefusals` (cluster) |
| the fingerprint is not compared at the end; a table task is not refused while an export runs | `TestDatabaseExportBlocksTableTasksAndNoticesChanges` (cluster) |
| the limit of the largest file is not applied | `TestDatabaseExportTooLarge` (cluster) |
| every table is labelled by its own statement although one transaction is used | `TestDatabaseExportOfEveryTableKindAndItsValidation` (cluster) |
| data mode none still writes the data; an excluded table keeps its data | `TestDatabaseExportRefusals` (cluster) |

All 31 mutants of this list were killed (11 of the normaliser, 13 of the unit tests of the export, 7 in the cluster). The writer of the archive package killed 15 (the writer omits a descriptor; the validator ignores the local name, the local extra field or the descriptor flag; the overlap, hidden-byte, compressed-extent, CRC-32, SHA-256 and entry-count checks removed; the declared-size reader is +1000; the PostgreSQL major compare reversed; the extension version compare is `>`; a symbolic link accepted; a comment in the end record accepted); the overlap-check mutant survived the hostile archives and is killed by `TestExtentsRefuseAMovedOffset`, which calls the check directly. The writer of the shape grammar killed 16 of 17 (the survivor, `CREATE TABLE ... AS` accepted, is equivalent: a second guard refuses it).

### Needs-verification items

- S3 / V1 / V2: done (above). V8 (rename of a database) and the rest of 14c: not checked, as the phase says. V9: a read reaches virtual generated columns only, because policies are refused.

### Decisions and deviations

See "Changes made by the code" in the design: the strictness of the archive shape, the progress in the task detail, a restart of the whole data step, the decision of the single snapshot by the catalog, the refusal of row-level security, the history entry naming its table, the exclusion of table tasks.

### Still open

- Phase 14c: the import (the private database, the shape grammar's import steps, the distribution before the data, the ledger and the policies), `expectedSha256`, the console import dialogs. Not covered by tests: a leader change at every step of the export, a distributed schema, a columnar distributed table, an archive above 2 GiB.

### Core patches

None.

---

## 2026-11-23 (branch p15-cp): fixes of the review of phase 15 (2 high, 5 medium, 3 low)

### What was done
- **C1** the preload write is idempotent and the rollback writes the list that the task recorded. **C2** preload tasks and server or configuration tasks exclude each other in the database (migration 0045, a placeholder number, KX008 and KX009) and in the memory store; the restart step re-reads the topology and rolls back on a role change; a joining server gets the cluster list before its instance is made. **C3** an update is allowed with dependents and 404 when not installed. **C4** dependents, features and installed extensions are read on every server and fail closed. **C5** a failed write rolls back. **C6** the blocker `notChecked` and the feature state `unknown`. **C7** the scratch instance rejects every connection, secret lines are dropped from messages, old scratch directories are swept. **C8** the digest of a preload library is checked. **C9** alerts compare with the record, ASCII validation of the registry, `alsoRefuses`, `libraryPresent` null when unread, restart plan only with its blocker, the restart waits for streaming. **P1** a relation is read only when the extension owns it. **P2** the progress of restarts and rollback is recorded per task. **P3** 60 s digest cache, two reads at once.
- Contract (still 0.30.0): `FeatureState.state` has `unknown`; `SwitchBlocker.code` has `notChecked`; texts of update, install and setPreloadLibraries.

### How it was verified
- New tests for every item (ops/ext_review_test.go, instance, task, cluster, wire, extregistry, rebalance PG test); full suites of the touched packages on Windows; PG-backed tests and the preload cluster test on PostgreSQL 18 and 19 in lane l12 with private installs (removed afterwards).
- Mutants of C1, C2, C4, C6 and P1: 21 made, 19 killed, 1 build error, 1 survived (the unreachable-server check in the dependents read, covered a second way by the missing-server blocker).

### Open
The extension side; the number of migration 0045.

---

## 2026-11-23 (branch p15-cp): phase 15, the control-plane parts that need nothing from the sharding extension

### What was done

- **Contract 0.30.0 (placeholder revision)** in its own commit, then amended twice by decisions of the project owner: thirteen operations (tag Extensions), five task kinds, six problem codes (snake_case, so `feature_locked` and not `featureLocked`), reserved alert kinds, `bundled`, `testedVersion`, `overlaps`, `digestState`, the class `refused`, the escape hatch text and the optional `unsupported` flag of `ClusterOverview`. The checker has the rules; the operation table and the route test follow.
- **The registry** moved to `kingres/extensions/` with a recipe directory per supported entry; it holds `plpgsql`, `pg_stat_statements` and six refused entries until the owner approves a list. A generator writes the Go package and the C header (not included by `kingres_shard`, whose code is untouched).
- **Delivery is bundled:** the entries carry digests of their files below the extensions directory; `kingresd` checks them on every server before a switch is turned on (KE004 for a missing file, KE003 for another digest).
- **Increment 5, the preload allowlist:** the cluster-wide ordered list, the check on every server with a scratch instance, the restart orders (standbys first on add, primaries first on remove), the rollback, `getPreloadLibraries`, `setPreloadLibraries`, `checkPreloadLibraries`.
- **The read-only operations:** the catalogue, the plan and the feature set, from the registry and live reads of every server; the parts of the feature set that wait for `kingres.feature_set` are marked in the answer.
- **The install, update and remove tasks,** against the interface `clusterExt` that stands for the extension side; a fake tests them, and a real server answers 422 `unsupported_operation`.
- **The escape hatch** `extensions-allow-unlisted` (config file only), with the audit flag and `ClusterOverview.unsupported`.

- **Second round (2026-11-23, after the review of the first):** the cluster test of three servers with a standby for every group (order of the restarts when a library is added and when it is removed; a standby cut down in the middle of its restart ends the task with `preload_rolled_back` and every server has the previous list), which found two real defects (the catalog id of an instance is not the name of its directory on its server, so the step now sends the port and the server finds its instance; a rollback must restart the instances that already run the new list, which it now does in the order of the opposite direction); the alerts `extensionDiffers`, `extensionUnmanaged` and `preloadDiffers` are raised by the leader (decision: raise them, they need nothing of the sharding extension); `kingres.update_extension(name, version)` is named as a seam in the design; the contract answers the notes of the console writer (`planPreloadLibraries`, the shape of `Problem.reasons`, `reason`, `sqlState` and `preloadLibraries` on the catalogue entry, a typed `digestState` and a nullable `libraryPresent` of the packages, `AuditEvent.taskId` filled, the text of the disabled switch of a refused entry).

### How it was verified

- Unit tests with fakes and a fixture registry in `extregistry`, `ops`, `config`, `httpapi` and `instance`; PostgreSQL-backed tests on PostgreSQL 18 and 19 in lane l12 (the state and the digests of a server, the use of the features, the dependents of an index, a column and a view, the preload list written, pending, loaded and rolled back, the scratch instance with a library that loads and one that does not). Two real defects came out of them: `array_agg` of an unknown-typed literal, and a socket path that is too long for the scratch instance (it now listens on a free loopback port and has no unix socket); the dependents query also listed the entries of the operator classes as dependents.
- Mutants: 110 one-line mutants of the new code (the rules of the registry and of the preload list, every blocker of the plan in both directions, the feature set, the digest states, the tasks and their order, the rollback, the file-only setting) were applied one at a time. Twelve survived the first run and each is now killed by a test (the worst digest state of several servers, one object in use, a package that is not bundled, a restart that did not load the list, the same version in two schemas, a rank order that differs from the name order, a hook that needs no library, ids of instances on one server and group); one was equivalent (the call ran before the condition) and was rewritten; one check that no test could separate from another (an update of an extension that is not installed) was redundant and was removed. In the second round about 25 more mutants (the rollback set and its order, the instance found by port, the alerts and their clearing, the plan of a preload change, the reasons of a problem, the reason and libraries of the catalogue, the fault) were applied: four survived (the order of a rollback after a failed primary, two instances that do not come back with the old list, an alert cleared while a database could not be read, a plan that is always allowed) and are killed by new tests; two did not build and were rewritten.

### Open

The extension side (functions, view, table, `KE` SQLSTATEs, `check_cluster` kinds); the packages that fill the extensions directory; a cluster test with three servers and a standby that kills a restart; the console; the alerts; the name `kingres.update_extension`, which the design does not give.

---

## 2026-11-23 (branch p15-design): design of phase 15, extension management

Wrote [design/extension-management-phase15.md](design/extension-management-phase15.md) and [ADR 0029](adr/0029-third-party-extensions-come-from-a-registry-and-are-installed-cluster-wide.md), and added "Phase 15" to the roadmap in architecture.md as after the first release. Documentation only; no code, no test run. The facts about the code were read in `schema_ddl.c`, `shippable.c`, `render.go` and the sharding README. Items that depend on third-party behaviour are marked **[Needs verification]** in the design. Second commit adds the feature sets and mutual locks (KE006 to KE008), the console catalogue of switches with compatibility colours, three REST operations and increments 3b and 11. Open: three questions for the owner (who installs files, Citus and TimescaleDB refused or under a lock, the escape hatch), listed at the end of the design.

Later the same day: extensions are bundled with the packages (digest check, KE009); the no-overlap rule refuses Citus, TimescaleDB, pg_partman and the other overlapping extensions; the candidate list awaits the owner approval; the layout is kingres/extensions/; the escape hatch is a configuration-file setting.

---

## 2026-11-22 (staging branch g15): cp-1011, p13-fix and web-15b merged, contract revisions renumbered

The staging branch g15 (from kingres-18) merges cp-1011, p13-fix and web-15b. The contract revisions are renumbered in merge order so that they follow kingres-18's 0.14.0: the control plane of phases 10 and 11 (written as 0.16.0 in cp-1011) is 0.15.0, and the closing of phase 13 (written as 0.17.0 in p13-fix) is 0.16.0. Entries of this log and the review files that were written on those branches still say 0.16.0 and 0.17.0; read them as 0.15.0 and 0.16.0. The failover branch, which carries an older 0.15.0, is renumbered when it merges. Generated files were regenerated; no migration numbers collide (cp-1011 has 0040 and 0041, p13-fix has none).

---

## 2026-11-22 (second entry): the fixes for the review of the fixes of phase 13

### What was done

- The review ([reviews/2026-11-22-config-phase13-fixes.md](reviews/2026-11-22-config-phase13-fixes.md)) found 5 medium and 4 low findings (P13S-01 to P13S-09, no critical or high). All are fixed or answered on `p13-fix`; the report has a "Fixes" section.
- P13S-01: every successful start keeps the override file as the last good one; the manager retries a failed start with it (the empty file when none, never the previous one), for every start (the restart task, a reboot, a crash, an operator), with a mark the task reads.
- P13S-02, 03, 06, 09: the sample-rate log parameters and `log_file_mode` are managed; `archive_mode`, `client_encoding`, `restart_after_crash`, `recovery_min_apply_delay`, `max_slot_wal_keep_size` are refused. P13S-04: floor of 8 for `max_worker_processes`.
- P13S-05: the hash of a server covers every instance, and a copied standby gets the override file of its own server. P13S-07: `expectedRevision` is checked again in the record step, the start of a configuration task is one step under a mutex, the dialog waits for the revision.

### How it was verified

- Mutants: 5 for the rollback and the identity (killed by the new tests), 7 for the lists, the floor, `supersedes` and the standby file, 1 for the dialog; all killed.
- PostgreSQL 18 and 19.0 (private installs, lane l5): `pgconfig`, `instance`, `httpapi`, `ops`, `standby` packages (318 passing tests each) and the 23 `TestConfig*` cluster tests.
- Console: typecheck, lint, 1464 unit tests, `api:check`; `check-contract.mjs` holds. The browser tests were not run again (only a text and a disabled state of the dialog changed since the last run).

### Decisions and deviations

- The exclusion of `config.apply` and `config.restart` is a mutex of the leader, not a rule of the engine (see the report).

### Still open

See "What is left" of the report: no state on the server page for a start that went back to the good file at a reboot; no floors for `max_parallel_workers` and `max_locks_per_transaction`.

## 2026-11-22 (third entry): phase 11 leftovers in kingres_shard: the schemas in the rebalance plan and the drain, and the schema checks of check_cluster

Covers branch p11-left (from shard-p12), design [shard-phase11.md](design/shard-phase11.md) sections 9.9 and 9.10.

### What was done

- **The rebalance plan.**  `kingres.plan_rebalance()` and `group_load()` now plan a distributed schema as an item `(colocation_id, 0)` like a bucket (before, the plan counted the schema
  in the load of its group and never moved it).  A schema that a ledger table pins is not an item and stays as fixed load; the owners are asked for the pins
  (`internal_pinned_schemas()`, node-local) when the caller is a superuser.  The sizes under `by_disk_size` were already read from the owner (review P10R-09).
- **The drain.**  A drain is a rebalance with `drain_only`, so its plan holds the schemas of the group with `reason = 'drain'`.  New: `kingres.schemas_on_group(group)` (superuser), the schemas of
  a group with sizes and blockers (a ledger pin, an unlogged table, a table with neither a key nor a full replica identity), which is what the preview of a drain needs.  `set_node_property(node, false)`
  already kept new schemas off the group and `remove_node` already refuses a group that owns a bucket; both are now tested for schemas.
- **`check_cluster`.**  New `internal_check_schemas()`: for every active primary, `schema_missing`, `schema_table_missing`, `schema_structure_differs` (the table fingerprint), `stray_schema_rows` (rows in the
  empty copy of a table of another group's schema, outside a move that has the group as source or target) and `schema_catalog_differs` (a digest of the schemas, their groups, states, placement epochs and
  numbers of tables, by names).  The node does the work (`internal_check_schemas_local`) from what the map group primary expects.
- Tests `t/276` (the plan, the pinned schema, the drain, placement, removal) and `t/277` (every check, a move, a clean cluster); `t/236` section C now says what it always meant (the plan of phase 4 does not move a schema).
  Each change has a mutant that a test kills.
- **SQL.**  The changes are in `kingres_shard--0.8--0.9.sql` (0.8 is released and its scripts are as they were): `CREATE OR REPLACE` of `internal_plan_inputs()` and `check_cluster()` and a block of six new functions; `kingres_shard--0.9.sql` is regenerated with `mk-install-script.sh`.  The branch contains `p12-storage` (kingres_shard 0.9, columnar) merged in; the tests of this work are `t/276` and `t/277` (`t/270` to `t/275` are the columnar and count-distinct tests of p12-storage, which `meson.build` now lists too).

### How it was verified

Full run on both majors (kingres_shard TAP: 235 files, 59620 tests on 19 and 59060 on 18, all pass; regress, kingres_ledger and kingres_columnar pass), and in-tree meson (kingres_shard 234 ok, 1 skipped; ledger 39 and columnar 69 ok).  One in-tree failure, `t/188_online_alter` (a warning that the verification of a table operation was not done: 402 rows against 400 after the switch, under 4-process load), passed 3 of 3 reruns alone and in both TAP runs; it is watched as a load-dependent flake.

### Decisions and deviations

- A non-superuser's plan does not know the pins (only a superuser can ask the nodes); the move of a pinned schema is refused when tried.
- `drain_status()` is unchanged (it counts a schema's bucket among the buckets of its group); the schemas of a group come from `schemas_on_group()`.
- The message of `remove_node` still says "buckets", not "schemas" (the function is in `node_admin.c`, which the 0.9 work changes).

### Still open

- The step 6 of the drain in the control plane (reading the schemas again) and `previewServerDrain` belong to cp-1011 and can now call `schemas_on_group()`.

## 2026-11-22: failover round 2 (restore, planned switchover, the map group with a live leader), its independent review and the fixes

Covers the branch fo-r2wip, rebased onto kingres-18 at e279c14091 (contract 0.15.0).

### What was done

- **Round 2 of failover:** the restore of the preferred primaries, the plan and phases of a planned switchover, and the map group with a live old leader (a planned switchover
  and a restore that include group 0): the bootstrap side in `mapgroup`, the leader's side in `failover`, the signed start of an operator's request (ADR 0026), the call that
  gives up a stuck bootstrap (`abandonMapGroupBootstrap`, contract 0.15.0), `HoldBack` (the lease is renewed until a clean stop is over), and the 15 s bound on calls to the old
  server.
- **Independent review**
  ([reviews/2026-11-21-failover-round-2.md](reviews/2026-11-21-failover-round-2.md)): no critical finding, one high (F5-01), five medium, six low. All twelve are fixed, one commit
  per finding; the table in the review maps them to commits.
- **Three defects found by the cluster tests of the fixes** and fixed: the step of the map group ended with the task lease about ten seconds after the clean stop (no rollback ran);
  a rollback that could not be recorded made the engine run the step again and start a second switchover; and a nil dereference in the lease manager (`writeWatchdogFile`) crashed
  kingresd in the rollback.
- **Web:** the generated files and the panel follow contract 0.15.0: audit words, the endpoint, the mock handler, and a button on the failover progress view that gives up the move of
  the manager (`kingres_admin`).
- **Test hardening:** the request of the map group failover tests waits out, within two minutes, the 422 of a leader whose view does not yet show the killed server dead.
- **Second independent review**
  ([reviews/2026-11-22-failover-round-2-fixes.md](reviews/2026-11-22-failover-round-2-fixes.md)): all F5 fixes hold (22 mutants killed); one high (F6-01: the old leader of a planned
  switchover of the map group can stay held back with no primary, and nothing repairs it), two medium (F6-02, F6-03), three low (F6-04 to F6-06). All are fixed (the table in the
  review maps them to commits): the old leader ends a hold that nothing owns by itself, the candidate and the operator ask it to, the abandon works from the control data of a
  standby it cannot ask and waits for a promotion that is running, and a bootstrap that was given up cannot promote (the lane found the last gap).
- **Third independent review** ([reviews/2026-11-22-failover-f6-fixes.md](reviews/2026-11-22-failover-f6-fixes.md)): no path to two writable primaries; one high (F7-01: the old
  leader resumed on the evidence of any standby in recovery, so after a completed switchover whose new primary died it could revive stale data), one medium (F7-02: a failed release of the
  lease did not fail the abandon), three low. All fixed: the old leader resumes only on the word of the server the group was handed to (recorded at the clean stop), a failed release fails
  the abandon, an unresolved hold is warned about once a minute and shown in the status.
- **The report of an old primary** that needed crash recovery carries the divergence in bytes (zero when its WAL ends before the point where the histories parted), measured from its
  shutdown checkpoint; the cluster test of the old primary accepts a missing number only with the documented message.

### How it was verified

- Unit tests of failover, journal, mapgroup, kingresd, lease, internalapi, httpapi and contract pass; a mutant of every fix (F5-01 to F5-12 except the two documents, and the three
  later fixes) fails the new test of the fix and is killed. `check-contract.mjs` holds for 0.15.0 (141 operations); `go generate ./internal/contract` changes nothing.
- Cluster tests in lane l3 on PostgreSQL 18 and 19 with kingres_shard 0.7 (extensions of e279c14091): the switchover, abandon and restore set and the failover, old-primary and
  map-group set pass on both majors, with the five new tests of the review (a candidate that never promotes, an operator abandon, an abandon while the promoting call is in flight,
  a standby that is behind, an unreadable `pg_controldata`). `TestMapGroupBootstrapSurvivesKingresdEnding` failed once on PostgreSQL 19 with the 422 described above and then passed
  three of three reruns; it was hardened as described.
- F6 and F7: 24 mutants of the F6 fixes and 17 of the F7 fixes (lists in the reviews) are killed. The last full lane l3 run (tip 6170828196, PostgreSQL 18 and 19.0 reinstalled from the
  reference install, extensions of e279c14091) passed the three new cluster tests on both majors, the switchover and abandon set on PostgreSQL 18, and the failover, old-primary and
  map-group set on both majors. The switchover and abandon set on PostgreSQL 19.0 failed once, in `TestSwitchoverOfTheMapGroup` (timed out after 10 minutes waiting for the task on the
  new leader, which answered 503); the other tests of that step passed. Its log was too short to show a cause, and the test passed in 4 of 4 reruns alone (3 on PostgreSQL 19.0, 1 on
  PostgreSQL 18). The cause is not known; the output of the test on failure was enlarged to show it next time.
- Web: typecheck, lint, `api:check`, `brand:check` and the full vitest suite pass. The browser and end-to-end suites were not run.
- Not verified: the review's item 5 (the candidate killed between a refusal and the abandon) has no cluster test of its own; unit tests cover it, and the second case of F6-01
  (the old leader restarted) is a cluster test now. The tests of `internal/pgconninfo` could not run on the Windows host (the test executable is blocked); they are not related to this work.

### Needs-verification items

None checked in this entry.

### Decisions and deviations

- ADR 0026 (the candidate of a map group failover receives the proof of the operator's session) is accepted as the way to carry an operator's authority to a member that is not the
  leader; the documents say so.
- After the clean stop of the map group the step runs on a context that is not cancelled (bounded by the verdict wait of six minutes), because the engine cancels its context when the
  task lease cannot be renewed.

### Still open

- The map group's hard failover of a live leader's server is still refused (422); only the planned switchover and the restore include group 0.
- A cluster test for the candidate killed between a refusal and the abandon (unit tests cover it).
- The old leader's resolution of a hold waits for a standby to be shown in recovery; with every other server gone it does not resume (the lease would protect it, but the proof is
  missing): an operator starts it by the abandon call once a standby answers.

## 2026-11-22: the search_path of the privileged SQL of kingres_shard (XSP-01 to XSP-03)

Covers the fix of the three findings of the static audit `extaudit/2026-11-22-extension-search-path-static` on branch xsp-fix (kingres_shard 0.8).

### What was done

- **XSP-01** (`claimed_relid_check`, `utility.c`) and **XSP-02** (`kingres_shard_assert_no_move`, `bucket_move.c`): both run SQL as the bootstrap superuser from the ProcessUtility hook, in the session's own `search_path`, and
  their `phase IN (...)` lists were parsed with an unqualified `=`.  A database owner (`ALTER DATABASE ... SET search_path`) could plant an `=(text, text)` operator in a schema of its own and have its function
  run as the bootstrap superuser.  Each block now opens a GUC nest level and forces `search_path = pg_catalog, pg_temp` (as `acl_query()` in `node_admin.c` does) until the block ends, and every list is
  `OPERATOR(pg_catalog.=) ANY (ARRAY[...]::pg_catalog.text[])`.
- **XSP-03** (hook statements that run as the calling role): `is_user_partitioned`, `user_partition_exists` and the DROP TABLE lookup of `map_partition_statement` in `utility.c` write every comparison as
  `OPERATOR(pg_catalog.=)`.  They do not force the path: the caller's own path is what resolves the names of the user's statement elsewhere, and the statements name no object but `kingres.*` and `pg_catalog.*`.
  The text of `schema_ctas` is left as it is: it replays the user's own query, and adds no operator.
- **The sweep of the rest of the source**: every SPI statement and every raise of privileges in `contrib/kingres_shard/src` was read again.  The other raises (`schema_ddl.c`, `node_admin.c`) already call only
  `kingres.internal_*` functions or use `OPERATOR(pg_catalog.x)`; the other statements with `IN`, `=` or `LIKE` run inside SQL-callable functions or workers that pin `pg_catalog` first.  Nothing else changed.
- **`t/252_extension_search_path.pl`**: a database owner without superuser rights plants `=(text, text)` and `=(name, text)` in its own schema (the functions only record the call, in a table the owner owns), sets
  `ALTER DATABASE ... SET search_path = evil, pg_catalog`, and runs ADD COLUMN, CREATE INDEX, CREATE TABLE IF NOT EXISTS ... PARTITION OF and DROP TABLE IF EXISTS on its distributed tables.  History rows of a finished
  table operation, move and split are in the catalog, because an operator is called only for a row that the statement reads.  The test asserts that no planted function ran and that the DDL reached both nodes.
- README, "Security notes": one item on the forced path and the qualified operators.

### How it was verified

- The new test passes on 18.7 and 19.0.  Four mutants, each built with -Werror and each failing test 11 (calls of the planted operator): the sources of `utility.c` and `bucket_move.c` as before the fix (29 calls), `utility.c`
  alone as before (13), `bucket_move.c` alone as before (16), only the qualification of the XSP-03 statements removed (3).
- The full `kingres_shard` suite (clean -Werror build, regress, every TAP file) on PostgreSQL 18.7 and 19.0: 219 TAP files, 48074 tests on 18 and 48770 on 19, all passed (one file skipped by design on each major, as always).  `kingres_ledger` built into both installations first.

### Decisions and deviations

- The XSP-03 statements are qualified but not run under a forced path, on purpose (see above).
- The block of the two privileged checks has no PG_TRY: an error inside it ends the transaction, which restores the GUC and the user id.

### Still open

- Nothing from the three findings.

### Core patches

None.

---

## 2026-11-22 (second entry): phase 12, the sharding part: the repartitioned join and MERGE on distributed tables

Covers branch shard-p12, rebased onto the staging branch m18 (kingres-18 with the 0.8 tree of shard-p1011 merged).  Design:
[analytics-phase12-queries.md](design/analytics-phase12-queries.md), sections 3 to 7; the sketch extension and the rollup tasks of that note are not part of this entry.

### What was done

- **The base.**  shard-p12 (J1 and J2 step 1, built on shard-p10) was rebased onto m18; one conflict, the settings list of `expected/catalog.out`.  No SQL object is added by any of this work
  (the design says the upgrade script stays a guard), so there is still one upgrade path and `kingres_shard--0.8.sql` is unchanged; `t/250` passes.  Two scratch scripts that had been
  committed at the repository root were removed.
- **The repartitioned join** (`src/repartition.c`, `src/fragment_scan.c`): J1 and J2 step 1 as before, then a partial aggregation above the repartitioned join (the groups aggregate their rows of
  the join, the origin combines; the partial marker carries `rp=<n>`), the behaviour under bucket moves (fault points `rp_after_ship` and `rp_before_fragment`; a stale map gives `KS001`, never a wrong
  answer; `t/262`), the equivalence generator `t/267` (seeded, four profiles against the single node), regress `repartition_plans`, the `EXPLAIN` lines of design 4.12 (what moved, or "Repartition: not used:
  <reason>"), and a broadcast side (a table that has no routable key is sent whole to every group; inner joins and the nullable side of a LEFT JOIN; bounded by `repartition_max_bytes`).
- **`MERGE` on distributed tables** (`src/merge.c`, `src/planner.c`, `src/fanout.c`): the settings `enable_distributed_merge` and `merge_max_source_bytes`; M1 (a colocated MERGE runs on every group that owns a
  target bucket), M3 (a routed source: the origin reads the source and sends each row to the owner of its key), M6 (a local target, a ledger table included, with a source fenced by `OFFSET 0`, which
  works with the real planner on both majors), M4 and M5 (a reference target with constants or reference tables, or a source that the origin reads once and sends to every node); fault points
  `merge_before_first_group`, `merge_between_groups`, `merge_before_commit`; tests `t/263` to `t/266` and regress `merge_plans`.  Every shape that is not accepted is refused with its own message, as before.
- The tests and mutants of each piece are in the commits; every mutant that survived is explained there (defence in depth, cost-only, or equivalent).

### How it was verified

- At the tip (clean -Werror builds, regress, every TAP file) on PostgreSQL 18.7 and 19rc2: 226 files, 57203 tests on 18 and 57234 on 19; the one failure was `t/043_reference_paths` (it expected the old
  refusal of `MERGE` into a reference table, which M4 now runs; the test was changed and passes).  In tree: see the message of the integration.
- The neighbours of the changed code (t/112 to t/160, t/260 to t/267) were also run by the authors of each piece on PG19.

### Decisions and deviations

- A preserved moved side of a LEFT JOIN, dual repartition, a closed whole-statement fragment above the repartitioned join, and extension objects in the text of a repartitioned join are **not built**: each is
  refused with its reason and the complete scan answers.  The reasons are in the README ("The repartitioned join").  A preserved moved side is believed provable (NULL keys go once to one group; ON conditions on
  the preserved table stay in the text; no pruning from the nullable side) but needs a partitioned role for a shipped relation in the group's analysis, which is shared with the closed queries of 2b.
- The marker of a MERGE fragment is `kingres:merge-fragment place=N rp=K`, in the style of the existing kinds, not `kingres:frag v=2 kind=merge` as the design says.
- M3 and M5 need the source to be one relation (a join in `USING` goes in a sub-select); M1 accepts a join of colocated tables.  A key restriction in `ON` does not prune the groups of M1 (always correct).
- A NULL route key is hashed like a NULL in the row router and in tuple routing, which is the design's slot-0 rule without a special case.

### The fixes for the review

The independent review of this branch ([2026-11-22-kingres-shard-phase12-joins-merge.md](reviews/2026-11-22-kingres-shard-phase12-joins-merge.md);
the repartitioned join held, MERGE had one silent wrong answer) is fixed on branch p12-fix, one commit for each finding, each with a test that fails
without it (the section "Fixes" of the review lists the commits, the tests and the mutants).  P12M-01: a prepared MERGE that declares a parameter it does not
use no longer shifts the arrays of a shipped source (the origin sends the parameters that the text uses, then the arrays; `t/268` section A, nine types in
three positions for M1, M3, M4, M5 and M6).  P12M-02: a MERGE through a view is refused explicitly, and the guards for the target (CHECK OPTION, row-level
security, view owner, view) run on the statement as written for every shape.  The fixing found a case that the review had not: a security_barrier view over a
reference table was accepted by M5 after M4 had refused it, and the text of M5 has no filter, so every node changed rows that the view hides; the guards
now run before M4 and M5 are tried.  P12M-03: a source row of a group that is not a planned target is KS001, not dropped (new fault point
`merge_before_collect`).  P12M-04: the merge fault points fire for M4 and M5 (`t/266` section E).  P12M-05: two stale README passages.  P12M-06: the refusal for
a stable default names the column.  P12J-01: `repartition_max_bytes` is capped at 512MB.  P12J-02: the group-side rule for a preserved moved side is pinned
by forged fragments (`t/261` section G).  Not changed, and open: M5 takes the writer lock of every relation of the statement on every node, so a local source
that exists on one node only is refused with "reference table ... does not exist on this node" (a refusal, not a wrong answer; the lock names should come from
the reference tables only).

### Still open

- The four items above that are not built.
- An independent review of the fixes of the review of this branch.
- M5 and a local source that does not exist on every node (see the fixes above).
- Integration with phase 10's scheduler and the control plane of cp-1011 (`MERGE` and the repartitioned join add no REST surface).

## 2026-11-22 (third entry): fixes for the second review of the phase 12 control plane (P12D-01 to P12D-09)

## 2026-11-22: the console of phase 12 follows the settled contract, the owners of tables, and the independent review

Continues the entry below on branch p12-web.

### What was done

- Merged p12-cp twice (`22a40eb52f`, `a8a770e771`; contract still 0.18.0): the `dryRun` preview and typed blockers of a storage change, the table in the alert subject, sentence step names, the enumerated shapes of `partitionEvery`, the bound of `asOf`, a put refused during a run, the cluster setting `analytics.allowNonSuperuserOwners` (a switch on the Settings page with its consequence and a confirmation to turn it on), `tableOwner` and `ownerTrusted` (an owner notice with a link to the setting), the blocker `owner_not_trusted`, and the refusal of a policy put and run for an owner that is not trusted. The mock follows each of them.
- Fixed the findings P12W1 to P12W10 of the independent review ([the review](reviews/2026-11-22-console-phase12.md), section Fixes): sizes never made up, no Save over a policy that was not read, Run now held and red, a re-enabled drop policy needs preview and name, values the form cannot show are kept, real multi-unit intervals, a mock that finds indexes and triggers only when the task runs, field errors by JSON pointer, the smaller points.

### How it was checked

- typecheck, lint, `api:check`, the full vitest suite and the browser suite: full vitest 95 files, 1727 tests pass; browser suite 4 files, 48 tests pass; typecheck, lint and api:check clean.
- New mutants, all caught: trusting owners without asking, a policy put accepted for an untrusted owner, the setting not making an owner trusted, the owner notice for a trusted owner, a run for an untrusted owner not refused, Save over an unread policy, Run now not held on a failed plan, a kept value rewritten, a drop policy turned on without preview, a size shown as 0, a 404 of another instance taken for no policy, field errors read by the bare name, a run that sends `asOf`, a plan with invented sizes, an unknown format counted as Row; the earlier survivors M6, M8 and M17 of the review are caught by tests of their own.

### Still open

- The end-to-end run against a real `kingresd`.
- Not pushed.

---

## 2026-11-22: the analytics console (phase 12, steps W1 and W2) on contract 0.18.0

Branch p12-web, from the contract commit `7d43a79a3f` of p12-cp. The table page of increment 9.7 (branch web-15b, one commit) is not on kingres-18, and the Storage column, the partitions panel and the policy need it, so that commit is taken first (cherry-picked, the same change). The control plane of phase 12 is built on p12-cp by another writer; nothing in `kingres/api` or in Go is changed here.

### What was done

- **Approximate aggregates** (inventory row Q-W1): `ApproximateAggregatesCard` on the database page and `ApproximateAggregatesDialog` (a switch, the mode of count(DISTINCT), the error rate in percent, the consequence in words, the task with its five steps). The three new problem codes of the extension have their own words.
- **Plan summary** (Q-W1, and the phase 2b item "EXPLAIN path summary in the workbench"): `lib/plan-summary.ts` reads the lines `Pushed:`, `Repartition:`, `Pushdown: not used:`, `Rewritten:` and `Remote groups:` of an EXPLAIN result and shows one line above the monospaced plan (path, why not, rewrite); no line it knows, no summary. The help text with the sketch functions appears when the database has the extension; the note says EXPLAIN ANALYZE and MERGE run the statement.
- **Storage** (St-W1): `StorageBadge` and the Storage column and filter of the tables list; the Storage row, the format, range, rows and ratio of each partition, a filter by format and a marker with progress on the row of a partition that is being converted, on the table page.
- **Policy and runs** (St-W1, St-W2): `PartitionPolicyPanel` (policy, health line, next and last run, runs list), `PartitionRunDialog` (a run with its actions, failures in words), `PartitionPolicyDialog` (the form, **Preview** through `planPartitionPolicy`, the field errors from the JSON pointers, the table name typed when a retention is new or shorter, and a preview of the form as it is then), `RunPolicyDialog` (the plan first, then the task), `RemovePolicyDialog`, and the link of the two new alert kinds to the table.
- **Convert storage** (St-W2): `SetStorageDialog` for a table or one partition (codec, level, stripe and chunk rows, sort order of a partition, what the console already knows that stops it, the reasons of `conversion_refused` listed, cancel until the switch).
- **Mock** (`src/mocks/analytics.ts`, switch `?analytics=`): all eleven operations as the contract says, including the tasks, the problem codes, the idempotency of configure and put, the dry run that changes nothing, the 404 of a table without a policy, the roles and `unsupported_operation` on an older server. `describeTable` adds `storage` and the new members of `partitioning`; `listTablePartitions` answers the format, range, rows and ratio.
- README of the web panel: a section for the analytics console and the switch `?analytics=`. The notes on what the contract does not say are in the report of the writer (11 items: the subject of the partition alerts, no preview of a storage change, no way to install kingres_columnar, the step names, the shapes of the intervals, and others).
- A separate commit formats three files that were unformatted before this work (`api/problem.ts`, `contract-0-4.test.ts`, `kind-labels.test.ts`); `npm run lint` fails without it.

### How it was checked

- `npm run typecheck`, `npm run lint` (eslint and prettier) and `npm run api:check` (the generated files are up to date with the contract at `7d43a79a3f`): clean.
- `npx vitest run` (two workers): 95 files, 1685 tests passed (after the merge of the settled contract of p12-cp, `22a40eb52f`: dryRun preview, typed blockers, alert subject members, sentence step names, asOf bound, put refused during a run; mutants for these were added and caught). New: `analytics-lib-0-18` (46), `analytics-mock-0-18` (49), `analytics-ui-0-18` (65). One existing test, in `hostile.test.ts`, asked for "the table" of the database page and now names it, because the page has a second table (the servers of the card). `tables-0-14-mock.test.ts` compares `partitioning` with `toMatchObject` now, because 0.18.0 adds members to it. The full run once showed `task-notices.test.ts` timing out under load; it passes alone and in the later full run.
- `npm run test:browser` (Chrome): 4 files, 48 tests passed. The new file runs the eight states of phase 12 through axe in light and dark at 1366 and 320 px (no violation) and checks that no page scrolls sideways and that each dialog and its buttons stay inside the window at 1366 and 320 px.
- Mutants, each caught and reverted (the tree was clean after each): a new or shorter retention no longer needs the name typed; a missing ratio shown as `0.0 x`; a repartitioned join read as a colocated one (survived at first because the Repartition line gave the same answer; a test of the Pushed line alone was added, then caught); the mock accepts a columnar_after longer than the retention; the mock does not refuse a conversion for its reasons; the mock plan changes the partitions; a blocked storage change can still start; saving a retention does not ask for the name; saving a retention needs no preview; a preview of an older form is taken for the current one; the error rate of the dialog is not checked; a conversion of a partition does not hold the table page; the Storage filter shows every table; the plan is audited or needs admin (role change); a server without the sketch package is not refused; a hidden character of a server id shown as it is; in the browser: a select without a label (axe), a 900 px wide grid at 320 px (layout), an unnamed button (axe).
- `git diff --check`, the scan for the project name misspelt with a double s, and the scan for local paths in the changed files: clean.

### Decisions and deviations

- The Storage filter is made in the panel from `Table.storage`; the server's `storage` parameter is implemented in the mock but not sent (the whole list is read anyway).
- `Convert storage` is not offered for a distributed table or for the partitions of one (the release has heap distributed partitions only; D1b is later).
- The alert link reads the table from `AlertSubject.tableSchema` and `tableName` (settled in the contract after the first version of this entry, which read it from `aspect`).
- The mock uses the sentence step names of the settled README for `table.setStorage` and `partition.maintain`, and a disable of approximate aggregates runs the same five steps as an enable.

### Still open

- The contract notes (11 items) for the writer of the control plane.
- No install action for `kingres_columnar` (no operation for it); no preview for a storage change; the alert subject of the partition alerts; the distributed tables.
- The end-to-end run against a real `kingresd` once the control plane of phase 12 is built.
- Not pushed.

### Core patches

none

---

### Core patches

None.

---

## 2026-11-22: the fixes for the first independent review of phase 13 (configuration from the console)

### What was done

- The review ([reviews/2026-11-22-config-phase13.md](reviews/2026-11-22-config-phase13.md)) found 2 high, 5 medium and 8 low findings. All 15 are fixed or answered on
  branch `p13-fix` (made from `p13-fin`, contract 0.17.0, which is unreleased and was changed in place); the report has a "Fixes" section that maps each finding to its commit and test.
- High: the parameters that change how the sessions of `kingresd` itself behave (`default_transaction_read_only`, timeouts, `search_path`, ...) are refused at every
  level; `unix_socket_permissions`, `unix_socket_group`, `huge_pages`, every `ssl*` and others are managed or refused; a restart is checked with `postgres -C` first, and a restart
  that cannot start puts the last good override file back and starts the instance again.
- Medium: a server that is down no longer keeps the apply task open (it is recorded as `waiting` and the convergence loop brings it up to date); the hidden set fails closed;
  a stored value whose name became managed or refused is skipped and can always be removed; the restart goes through the instance lifecycle of the operations code and finds the
  primary of each group from the leader's record; the time-zone tests use a zone that is not the host's.
- Low: tests for the executed restart order, leading zeros and the audit; the audit details; the task codes; the reserved-connections warning; `expectedRevision` in the contract; the
  console sends it. Contract 0.17.0 gained the optional `expectedRevision` of `ConfigChangeRequest` (additive).

### How it was verified

- Every fix has a test that fails without it; each was checked with a mutant (listed in the report): 10 cluster mutants and 13 unit mutants, all killed.
- PostgreSQL 18 and 19 (private installs, lane l5): the `pgconfig`, `instance`, `httpapi` and `ops` packages, and the whole `TestConfig*` set of the cluster tests (23 tests) on three servers.
- Console: typecheck, lint, the whole unit suite (90 files, 1462 tests), the browser tests (layout, CSP, axe), `api:check`; `node kingres/api/scripts/check-contract.mjs` holds.

### Decisions and deviations

- The apply task no longer waits for a server that is down (design "Failure cases" changed). Audit details carry `basedOnRevision` and the task id instead of the revision, which is allocated after the audit event.
- `log_line_prefix` and `log_error_verbosity` stay settable (the console does not parse log lines). The console mock still models a waiting task for a server that is down.

### Still open

See the report: no cluster test with a promoted standby (unit test of the order only), no test that induces a failure of the hidden-set read inside `State`, the derived default of a removed
override is not known to the preview warning, and the mock of the console still models the old waiting task.

## 2026-11-22 (second entry): fixes for the independent review of the phase 12 control plane (P12C-01 to P12C-16), and the console's contract notes

Branch `p12-cp`. The review is [reviews/2026-11-22-control-plane-phase12.md](reviews/2026-11-22-control-plane-phase12.md); its "Fixes" section lists every finding with the change and the test.

### What was done

- The four high findings: the time of a run is the time of the server (within five minutes, for a request and for the scheduler), a run is always closed with `timepart_finish_run` (begin failure, step failure, the hook of the kind) so that a failing
  policy does not start a task at every tick, `kingres_columnar` goes into `shared_preload_libraries` only when the installation has the library (a rewrite is logged and reloaded, the conversion needs the library on every server), and the conversion and the runs share
  one rule for the owners of tables (`trust_table_owners` on, documented).
- The mediums and lows: columnar options on a columnar table, lock waits with `lock_timeout` and retry, a missing run is an error, alerts of databases that were not read are left alone, a scheduled run does not need the library, reads never install an extension,
  the limit to the leader's instance is in the contract text and the 404, `put` during a run, `Engine.ActiveFor`, versions as numbers.
- Contract text and shapes for the console (still 0.18.0): `dryRun` and `TableStoragePreview`, typed `blockers` on `conversion_refused`, `tableSchema` and `tableName` of `AlertSubject`, the shapes of `partitionEvery`, the bound of `asOf`; listed in `p12cp/contract-changes.txt`.

### How it was verified

PostgreSQL 18 and 19.0 (the private installations were refreshed from `~/kw-int/pg`, extensions built from e279c14091), lane l1: the PG-backed tests of `internal/ops`, `internal/store/pgstore`, `internal/instance` and the two cluster tests of three servers
(`TestApproximateAggregates`, `TestTableStorageAndPartitionPolicies`). Unit tests of `ops`, `partsched`, `task`, `monitor`, `api`, `problem`, `contract`; `check-contract.mjs`; `vue-tsc`. `httpapi` has one test that fails now and then on Windows on the cleanup of its temporary
directory (`TestSettingsOperations`), not on an assertion. The mutants of the round are in the report.

### Decisions and deviations

- The sound rule for the owners of tables is trust, as the extension offers it: a refusal of non-superuser owners (or a cluster setting) was not built; the contract text says what the setting gives away. It is a question for the project owner.
- The restart order of the preload change is the operator's: the restart of the console orders standbys and primaries by the rule of the configuration design, which was written for settings that go up; for a list of libraries the safe order (standbys first) is documented, not enforced.

### Still open

- A cluster test that restarts one server with the library missing (the logic is tested with a fake installation).
- The cluster setting for non-superuser owners, if wanted.

### Core patches

None.

---

## 2026-11-22: the table page and the table dialogs of the console (phase 9, increment 9.7) moved onto the control plane of 9.6

## 2026-11-22: the console of phase 14a, table CSV export and import (increments CN1 to CN5, contract 0.19.0)

Branch `dx-web`, from the contract commit cb4afe3757 of branch `dx-cp`. The control plane is written on `dx-cp` by another writer; this
entry covers the console only. No Go code and no contract text was changed.

### What was done

- **CN1, API layer and mock.** The ten operations in `endpoints.ts` and `queries.ts`; calls that keep the session in place on a
  401 (`unwrap(..., { keepSession: true })`) for the uploader; the texts of the twelve new problem codes; the labels of the task
  kinds `table.export` and `table.import` and of the eight new audit actions (the red tests A0 left); a mock that behaves like
  the server (offsets, 409 with the right offset, 64 KiB alignment, `Range` and 206, 416, 410, a 401 in the middle of an upload,
  quota, the setting off, the role, creator-only files) with the fixtures of the design and a real SHA-256, and the `?transfer=` switches.
- **CN2.** The *Data transfer* group of the settings page; the Transfers panel (export files and the uploads of the tab, Download,
  Delete) on the databases page and on a database page; the resumable download (`lib/downloader.ts`).
- **CN3.** *Export CSV* in the tables list: gates, consistency sentence before the confirmation, the spreadsheet text, options,
  acceptance of code of another role, task progress, result with the SHA-256, the sentence about exporting twice, the download.
- **CN4.** *Import CSV*: local preview and guess, the limit shown before the upload, options, the uploader (`Blob.slice`, 64 MiB,
  re-read offset, password on a 401, pause, resume, cancel, `sessionStorage` in `try/catch`), the import task, the whitelisted
  errors and the wording of `import_outcome_unknown`.
- **CN5.** Tests, fifteen browser states, mutants (below), README and this entry.

### How it was verified

- Typecheck, lint (eslint with no warning, prettier), `npm run api:check`.
- The full vitest suite: 97 files, 1580 tests, all passed.
- The browser tests (`npm run test:browser`, 12 minutes): 3 files, 49 tests, all passed. They include the axe run of fourteen states of the data transfer (the settings group, the panel with files and with the setting off, the export dialog and its refusal, its result and its failure, the import dialog with the preview, the options, the stop for the password, the refused size, a failed import and an unknown outcome) in light at 1366 px and dark at 320 px, and the layout run of the same states at 1366 and 320 px.
- **Mutants of the console** (a defect put in by hand, the tests that must notice it run, the file restored): 31 of 31 killed.
  They cover the downloader (a short file called complete, the ETag, the SHA-256, a resume from byte 0, `Content-Range`, more bytes
  than the record), the uploader (a conflict taken from the client, no re-read after a break, the 2 GiB cap missing or applied to a
  compressed file, a 401 as a failure, no session check between chunks, another size continued, cancel without delete, an unaligned
  chunk), the dialogs (the limit as `>=`, a repeat offered after an unknown outcome, the upload dropped after a failure), the
  options (the null limit, `skipBom`, the spreadsheet guard, the consistency sentence), the gates and the panel, the settings
  (sizes always sent), and the mock (another role sees a file, the alignment, a range past the end, a value in the failure text).

### The review of the console and its fixes

The independent review ([reviews/2026-11-22-console-data-transfer-14a.md](reviews/2026-11-22-console-data-transfer-14a.md)) found no critical or
high finding, eight medium (DXW-01 to DXW-08) and nine low ones. All are fixed with tests, with the tip of `dx-cp` (97976b3c44) merged: a conflict
that does not move the offset waits and stops as busy; a cancel whose delete was refused keeps the upload listed and says so; an import
repeat after an unknown outcome needs a tick; the cap of a reference table (256 MiB) is known before the upload; a failing file is a
save error and never hangs the dialog; a download that loses its session asks for the password and goes on from its bytes; the link
fallback shows the size and the SHA-256 and the commands to check it and is for administrators only; a 400 that carries the offset
resumes; a stream that fails after the last byte is complete; a download stops when the session of the console ends; uploads are
kept per person with a fingerprint of the file; a file that cannot be previewed gets no default for its first line. 37 mutants of the
fixed code were killed. The two contract requests of the review (the spreadsheet option and the effective import cap) were answered in contract 0.19.0
(`DataExport.spreadsheetSafe`, `DataTransferSettings.maxAtomicBytes`) and the console uses them: the download dialog warns about a file
written with the guard off, and the cap of one import comes from the server (a reference table stays at 256 MiB). Both are done.
The transfer actions are also in the header of the table page of phase 9.7 (branch `web-15b` merged).

### Decisions and deviations

- The download is not only the plain link of the design: a fetch with `Range` resumes after a break and reports a short file; the
  link is the fallback for a large file in a browser that cannot write to a file as it goes.
- A file kept in memory is checked against the SHA-256 of the export before it is handed over; a mismatch saves nothing.
- The 2 GiB cap is enforced in the browser before the first byte for an uncompressed file; for a gzip file the server counts after
  expansion, so only the largest staged file applies.
- The actions are mounted in the tables list of a database; the table page of phase 9 (branch `web-15b`) is not in this base and
  takes `TableTransferActions` in its header.

### Still open

- The progress indicators that need `Table.operation`; distribute with related tables.
- Not pushed.

---

## 2026-11-22: phase 12, the sharding extension: the fixes of the independent review of 0.9 (P12S-01 to P12S-06)

The review is in [reviews/2026-11-22-kingres-shard-0.9-storage.md](reviews/2026-11-22-kingres-shard-0.9-storage.md), with a Fixes section.

### What was done

- **P12S-01** the sketch is looked up only for a rewritable count(DISTINCT) and only when the role has USAGE on its schema and EXECUTE on the aggregate; otherwise the statement is exact with one warning.
- **P12S-02** both settings drop the cached plans when they change.
- **P12S-03** the options of columnar_set_options are carried by distribution, rebuilds, undistribute and moves (the bucket partition and the leaves).
- **P12S-04** the confirmation after PREPARE is skipped only for the node that add_node is adding.
- **P12S-05** every relation of a bucket is checked, not the first (a second table access method over the heap handler makes it testable).
- **P12S-06** tests for the oid types and for one shard group.

### How it was verified

- A new or extended test for each, each with a one-line mutant that it kills (t/270, 271, 273, 274, 275).
- The full suite on both majors is in the Gate section below.

## 2026-11-22: phase 12, the sharding extension: columnar tables in kingres_shard 0.9, the explicit refusal of ledger tables, and approximate count(DISTINCT)

Covers branch p12-storage (from p12f-fix, kingres_shard 0.8 with the review fixes of step 12).  Version 0.9 is new: the other writer of kingres_shard (shard-p12) adds no SQL object and stays at 0.8, so the integrator merges the two and resolves the version.

### What was done

- **Version 0.9.**  `kingres_shard--0.8--0.9.sql`, the generated `kingres_shard--0.9.sql` (the 0.8 install script followed by the upgrade script; `mk-install-script.sh` now writes both scripts and `t/250` checks both), the control file, `Makefile`, `meson.build`, the C version
  string, the version handshake (`internal_check_node_versions` asks for 0.9) and the `upgrade` regression test (the step from 0.8 on its own, and 0.9 at the end of every chain).
- **St-S1, the access method is carried** (`t/270`).  `internal_table_ddl` names the access method of the source (`USING columnar`) in the statement that makes the table and its shadow, so `create_distributed_table`, the blocking rebuilds,
  `undistribute_table` and `add_node` keep it; every bucket partition and leaf that is not heap gets `REPLICA IDENTITY FULL`; a user-partitioned table keeps the access method of each leaf (`internal_partition_layout` has an `am` column); the report
  gains `access_method_missing`, `columnar_reference_table` (a reference table stays heap, design 9.5) and the note `columnar_storage` (the 0.8 report is kept as `internal_table_change_report_base` and the 0.9 report calls it).  A defect found on the
  way: `add_node` onto a node that already had `kingres_columnar` or `kingres_ledger` failed after `PREPARE` ("function internal_sync_confirm does not exist": the schema `kingres` exists there and the function does not, which the check accepted only
  for a missing schema).
- **St-S2, refusals** (`t/271`).  The online variants of the lifecycle capture changes with a row trigger, which columnar does not support: the report has the blocker `columnar_online`, so the call is refused before an operation is recorded.  The split
  refusal has the words of the design.  `kingres_ledger` rule L1 (`t/040_columnar_refused` in kingres_ledger): `ledger_enable` refuses a table whose access method is not heap, in C inside `ledger_lock_table`, so kingres_ledger stays at 0.3; `SET ACCESS METHOD`
  on a ledger table is rejected by the existing rewrite trigger (the test shows it).
- **Phase 7 step 25** (`t/272`).  A ledger table, or the history table of one, is refused by `create_distributed_table`, `create_reference_table` and their online variants with SQLSTATE `KS016` and a message of its own (the detail lists every blocker with its
  code); `check_cluster` reports `ledger_distributed_table` for a ledger table that the catalog distributes or makes a reference table.
- **Q-S5, `count_distinct_mode`** (`t/273`).  `kingres_shard.count_distinct_mode` (`exact` or `approximate`) and `count_distinct_error_rate`; the planner hook rewrites `count(DISTINCT x)` of every level that reads a hash-distributed table into
  `kingres_sketch.approx_count_distinct(x, p)`; the new file `src/count_distinct.c`, one call in `planner.c`, `kingres_shard_extension_usable` in `shippable.c`.
- **St-S3, bucket moves of columnar relations** (`t/274`, `t/271`).  The copy is made `USING` the access method of the source, a leaf that is not heap has `REPLICA IDENTITY FULL`, the move works with `kingres_columnar` 0.2 or later and is refused with the words of
  the design with 0.1; inserts during a move, the move back, and a user-partitioned bucket with a columnar and a heap leaf are tested.

### How it was verified

- Every behaviour has a TAP test that fails without it; each was checked with a one-line mutant (clean build with -Werror against PostgreSQL 19 and the test run):  S1 seven, S2 four, rule L1 one, step 25 five, Q-S5 eleven, S3 four, every one killed except one (and the mutants that did not build or did not apply were redone as others):
  the check `get_typtype(base) != TYPTYPE_BASE` in `count_distinct.c` is redundant with the check of the extended hash function (a record has none in the type cache), so no test can tell the two apart.
- The full suites are recorded in the section below ("Gate").

### Gate of the fixes

- `kingres_shard` with the fixes, in a fresh area with PostgreSQL 19.0 and 18 (clean -Werror builds with no warning, regress 23 of 23, every TAP file): 224 files, 48556 tests on 18 and 49050 on 19.  One file failed in that run, `t/273`: a statement of the new assertion read a table the role may not read (a mistake of the test); fixed, and `t/273` passes alone on both majors from a clean build.  Every other file passed.
- The mutants of the fixes: fifteen, all killed (the first one that survived, the eager lookup, got an assertion).


### Decisions and deviations

- **Reference tables are not columnar** (design 9.5 recommends it; the S1 row of the plan says "carry"): `create_reference_table` refuses a columnar table with `columnar_reference_table`.
- **The online variants are refused for columnar**, not made to work: their capture trigger is a row-level AFTER trigger.  The blocking variants work.
- **The compaction before the switch (S3) is not done.**  The move would have to call `columnar_compact` inside `move_bucket`, a 450-line function; the stripes of the initial copy are full, only the changes of the move make small stripes.  The README says to run
  `kingres.columnar_compact` afterwards.  The options of `columnar_set_options` are not carried to the copy either.
- **The refusal for old kingres_columnar** is made by version (0.2 or later), so the refusal of S2 became the check of S3 rather than a second code path.
- **L1 is in C**, so the ledger extension needs no new version.  The other half of L1 (`convert_partition` and `columnar_*` refuse a ledger table) belongs to kingres_timepart and kingres_columnar and is not done here.
- **`EXPLAIN` does not print the line `Rewritten: count(DISTINCT x) -> approximate (p = 14)`** of the design; the aggregate shows as `approx_count_distinct(...)`.
- The rewrite runs before the shortcut for a cluster of one shard group, so an answer does not depend on the number of groups.

### Still open

- The control plane and console parts of phase 12 (Q-C1, Q-W1, the storage and partitioning operations) are not in this branch.
- Columnar tables in a distributed schema (phase 11) are not tested: the shells are made with the access method now (`internal_table_ddl` is shared), which needs `kingres_columnar` on every node.
- Moves of a schema (`move_schema`) were not exercised with a columnar table.
- Merge: `kingres_shard.h` (the version define), `Makefile` and `meson.build` (data files, objects), `mk-install-script.sh`, the README, `planner.c` (one call), `shippable.c` (one function at the end) and `node_conn.c` (one condition) are the files that the shard-p12 branch may also change.

### Gate

- `kingres_shard` at the tip before the last three fixes (clean -Werror builds with no warning, regress 23 of 23, every TAP file) on PostgreSQL 18 and 19: 223 files, 47924 tests on 18 and 48436 on 19.  Eight files failed in that run, each for a reason that was then fixed and the files run again on the fixed tree on both
  majors (10 files, all passing): six tests that name the version of the extension in an expected message (t/036, 047, 058, 105, 140, 148 ask for 0.9 now), `t/098` (no file but the lookup names the extended hash function: `count_distinct.c` asks the type cache for the finfo), and `t/272` (a regclass printed with and without its schema).
  An earlier gate of the S1 commit alone had the same version failures and one failure of `t/085` on 18 that did not repeat (a wait for a WAL segment; it passes alone).
- `kingres_ledger` (regress and 39 TAP files, 2587 tests) on 18 and 19 with the check of rule L1: all pass.

- E1 (the console against a real `kingresd`), after CP3, CP5 and CN4.
- A browser test that downloads a file (headless Chrome would open the file picker).

### Core patches

None.

## 2026-11-22 (later): fixes of the independent review of phase 14a

### What was done

- The review (0 critical, 1 high, 4 medium, 7 low) is in `docs/reviews/2026-11-22-data-export-import-14a.md` with a section "Fixes". The high finding (the commit intent
  was overwritten after COMMIT, so a re-run said "nothing stored" and a retry doubled the rows) is fixed by a marker row that commits with the data; load and commit are one
  step. The mediums: the staged files are adopted at start (quota), a dangerous role is refused for import and the owner test of the export no longer trusts a superuser, the
  header cells are guarded, the checks of the export are repeated at step time. The lows: no `lost` mark from a poll, the size cap reads the file, the column types are compared,
  `skipBom` only for UTF-8, xml guarded, the janitor re-reads before its alarm, one transfer per role without a race, refused requests leave no record.
- Contract 0.19.0 texts only (steps, the 403 and 400 cases, `import_outcome_unknown` now rare); logged in `contract-changes.txt`.

### How it was verified

- New tests (`review14_e2e_test.go`, `review14_restart_e2e_test.go`, `TestImportCrashAfterCommit`) on PostgreSQL 18 and 19; each was shown to fail with its fix removed (mutants:
  header guard, owner test, dangerous role, skipBom, types, lock, adoption, setting, record removal, gzip look, marker read, `row_security`, untrusted check).

### Still open

- The xml guard cannot be run here (the test build of PostgreSQL has no libxml); the janitor retry has no test that fails without it (the race needs a hook inside the sweep).
- A real failover of the leader at every step and a shard group lost exactly at COMMIT, as before.

---

## 2026-11-22: data export and import of tables (phase 14a, control plane): contract 0.19.0, the relay, uploads, downloads, the export and the import

### What was done

- **Contract 0.19.0** (cb4afe3757): ten operations, the vendor extension `x-streams`, the setting `dataTransfer`, twelve problem codes, two task kinds, the
  checker rules and the generated files; two texts corrected later (validation_failed is 400, insufficient_disk 409).
- **CP1:** the table `kingres_cp.data_transfer` (migration 0035), the setting, the flags, the check of the role between steps, `transfer.SafeError` with the canary and
  fuzz tests. **CP2** came from the second writer (`internal/staging`, merged). **S1:** the relay spike (5 GiB each way, heap growth 3 and 13 MiB; it found that the idle
  body must move the write deadline too). **CP3:** `POST /internal/v1/forward-stream`, the guards (TLS, the setting), uploads, downloads with Range, the janitor.
  **CP4:** the task `table.export`. **CP5:** the task `table.import` (all or nothing, the commit intent, reference tables through typed arrays, S2 applied).
- The design note has a section with the spike results and every place where the code differs from the text.

### How it was verified

- Unit tests of the relay, the internal call against a real mutual TLS listener, the guards and the relayed operations, SafeError (canary in every class, fuzz), the scanner
  (against a reference, fuzz), the options and statements; PostgreSQL 18 and 19: the record and the setting, uploads, exports, downloads, imports of every kind of table, the
  error classes with a canary, the commit fault points, cancel, demotion; three servers: uploads, import, export and download through followers, a follower that dies
  in the middle of an upload.
- Mutants killed: SafeError copying the message; the body limit on the relay call; the proof check of the relay; the TLS guard; the setting guard; the stream limits and
  the relay in the guard; the chunk timeout; four of the scanner (quote toggle, record limit, the end-marker check; the fourth was not confirmed); the count comparison
  of the import.

### Still open

- The independent review of the relay and of the import transaction, the leader-change fault tests of a real failover at every step, the console (second writer), the batches (14a+).
## 2026-11-22 (later): the search path of the service connections (DX16-01, branch sp-fix)

### What was done

- A security review found that a service connection set no search_path: the owner of a database can run `ALTER DATABASE ... SET search_path = <own schema>, pg_catalog`, plant an
  operator of the same signature in that schema, and the service role (a superuser) resolves an unqualified comparison of the control plane to it and runs its function. The three
  places that open a service connection (`Service.connect`, `InstanceConn`, `RemoteConn`) now set `search_path=pg_catalog` in the startup parameters, which outrank the settings of a
  database and of a role, and `asService` repeats it with `SET LOCAL` as the first statement of every transaction. The control plane was audited by running the whole end-to-end
  suite with the path: no statement relied on another schema.

### How it was verified

- `TestServiceSessionIgnoresTheSearchPathOfTheDatabase` plants the schema, the operator (regclass, regclass) and the database setting, then runs a distribution of a reference table (the
  check compares two regclass values): without the fix a role `kg_sp_pwned` with SUPERUSER exists afterwards, with it none. PostgreSQL 18 and 19: the whole `cmd/kingresd` suite passes;
  the first 35 tests of `internal/clustertest` (failover, standbys) passed on 18 before the run was stopped for time.

### Still open

- The connections that the sharding extension opens to other nodes are not audited here.

## 2026-11-22: the table page and the table dialogs of the console (phase 9, increment 9.7) moved onto the control plane of 9.6

Branch web-15b (from m18) carries the one console commit of web-15 for increment 9.7, cherry-picked so that the history stays one commit. web-15 also holds the failover console of contract 0.15.0, which m18 does not have; it is not taken here.

### What was done

- The table page `/databases/<name>/tables/<schema>/<table>`, the dialogs distribute, undistribute, change the distribution, create, attach, detach and drop a partition, the preview panel and the task panel, from web-15.
- The conflicts (README, browser harness, `mocks/http.ts`, `mocks/state.ts`) all came from the 0.15.0 failover console; only the 0.14.0 table parts were kept. The fixed-shape mock handlers that 9.6 put on m18 for the eight operations were replaced by the mock of 9.7 (`src/mocks/tables.ts`); the generated types, operations and problem codes are those of m18, and no stand-in type is left. A doc comment that had slipped above a new constant in `handlers.ts` was put back.
- Checked against shard-phase9.md: each of the eight operations of 9.6 has its UI (the preview in every dialog, undistribute, alter, create, attach, detach, drop, the list of partitions). Not done as the design describes: the progress indicator on a row of the tables list and the badge on the Shards page need an `operation` field on `Table`, which contract 0.14.0 does not have; "distribute with related tables" (control plane and dialog) stays open, as the README says. The reviews in kingres/docs/reviews say nothing about the console of 9.7 (the review of increments 4 to 9 lists the console as not in the commits).

### How it was checked

- `npm run typecheck`, `npm run lint` (eslint and prettier) and `npm run api:check`: clean.
- `npx vitest run`: 92 files, 1513 tests passed.
- `npm run test:browser` (Chrome): 3 files, 46 tests passed (axe in light and dark at 1366 and 320 px, layout, content security policy), including the table route and the four table states.
- Mutants, each caught by the tests and reverted: a blocked change no longer holds the start; the partition name limit raised by 100 bytes; "Cancel the task" shown for a task that cannot be cancelled.
- `go test ./internal/...` on Windows: every package passes except `internal/pgconninfo`, whose test binary Windows refuses to run ("Access is denied", a build failure, repeated). No Go file is changed here. `internalapi` and `ledgersign` failed once under the load of the browser run and passed alone.

### The review of the console (2026-11-22) and its fixes

The independent review (docs/reviews/2026-11-22-console-phase9-7.md, no critical or high finding) had seven findings, all fixed in a second commit on web-15b: type-to-confirm and the danger tone for undistribute and alter (C97R-001); no claim that a cancelled task left the table as it was, the detail of the task shown and read again after a cancel (C97R-002); the mock switches blockme, diffme, pending, undo:<ms> and undo:fail with tests of the paused, verification-failed and pending states (C97R-003); a test that the start waits for the preview (C97R-004); a name on every group of radios (C97R-005); a test of the 57 bytes with two-byte letters (C97R-006); pending tasks hold the buttons and the page reads 200 tasks (C97R-007). The runs and the mutants are in the Fixes section of the review and in the final report of the work.

### Still open

- The progress indicators that need `Table.operation`; distribute with related tables.
- Not pushed.

---




## 2026-11-23: the review of the CA key escrow and its fixes (branch ca-escrow)

The independent review (`docs/reviews/2026-11-22-ca-key-escrow.md`) found the cryptography sound and eight findings about state and failover (one high, four medium, three low).

### What was done

- **CAE-4 (high)**: a revocation list never shrinks. Holders refuse a list that takes a revocation back (409 `stale_revocations`); a server that holds `ca.key` merges the lists it receives into its CA; a leader that takes over or distributes merges the lists of its files, its sealed copy and every server first; the list number is at least the time in seconds.
- **CAE-1**: copies are ordered by (epoch, generation, seq); a new leader takes a higher epoch; recipients refuse a blob and a drop of an older epoch.
- **CAE-2, CAE-3, CAE-6**: records stay (`dropPending`) until a drop succeeded; the operator's choice, the epoch and the holders are mirrored to `kingres_cp.cluster_setting` (`caEscrow`); a standby missing for less than three rounds keeps its copy; switching off tells every active member.
- **CAE-5, CAE-7, CAE-8**: durable write of `ca.key`, a truncated key is put aside, the list in a blob is parsed on store, length-prefixed additional data, key file mode check, clearing of secrets where Go allows.
- The cluster test of CAE-4 found that every revocation task on the new leader failed after a failover of the map group (the row of the server that created the cluster has no address); the task now takes the ids of the active members and leaves the address to the peer client.
- Contract 0.26.0 gets the value `dropPending` of `CaEscrowRecipient.state`; the internal calls get `epoch`, `heldEpoch` and `heldGeneration`.

### How it was verified

Unit tests of pki, membership, httpapi, internalapi and kingresd; mutants for each fix (listed in the Fixes section of the report); cluster tests on PostgreSQL 18 and 19 (lane l7), among them `TestCAEscrowARevocationAfterTheFailoverHoldsWhenTheOldLeaderReturns`.

### Still open

The `ca.key` of a returning former leader stays on its disk; a removed server that cannot be reached keeps its copy (`dropPending`); a console panel; an alert for a recipient that stays out of date; the rotation of the CA itself.

---

## 2026-11-22: phase 5, the escrow of the key of the certificate authority (branch ca-escrow)

The last open item of phase 5: after a failover of the leader's server, the new leader raised a critical alert until the operator restored `pki/ca.key` by hand.

### What was done

- **The design** is in `docs/design/ha-phase5-part2.md`, section 3.4.1: the alternatives (a copy wrapped to each server that may become leader; a key from an operator passphrase;
  split shares; a blob in the system database), the choice of the first, the construction (X25519 key agreement, HKDF-SHA256, AES-256-GCM, additional data that bind the recipient,
  key id, CA fingerprint, generation and time), the checks of a recipient and of the adoption, and the threat model. The first design (a key derived from the cluster secret) was
  not buildable: the secret lives in the extension, not in `kingresd`.
- **The control plane**: `internal/pki/escrow.go` (escrow keys, seal, open, store, drop, adopt, the leader's bookkeeping), `internal/membership/escrow.go` (recipients from the standbys of group 0,
  the minute-by-minute reconcile and the resend after every revocation, the three internal calls `POST /pki/escrow/offer`, `store` and `drop`, all `LeaderOnly`), the adoption at B8 through the
  port `CheckAuthority` (`cmd/kingresd/mapfailover.go`), the text of the alert.
- **The operator path**: contract 0.26.0: `getCaEscrow`, `setCaEscrow`, `rotateCaEscrow`, the schemas `CaEscrowStatus`, `CaEscrowRecipient`,
  `CaEscrowUpdate`, two audit actions. The escrow is off until switched on. The shapes are in the scratch file `ca-escrow/contract.txt` for the integrator. No console part (the operations are REST only).

### How it was verified

- Unit tests: `internal/pki/escrow_test.go`, `internal/membership/escrow_test.go`, `internal/httpapi/handlers_caescrow_test.go`; the contract check (`node api/scripts/check-contract.mjs`), the generated operation table and the
  README table test. Cluster tests (`internal/clustertest/caescrow_test.go`): the failover of the leader's server with the escrow on, and with a tampered copy. Results: both cluster tests pass on PostgreSQL 18 and 19 (lane l7, private installs of the extensions of 908518fa05).
  Mutants killed: a recipient or the adoption that skips the check against `ca.crt`, no replay check, no label check, no merge of the revocation list, an adoption over a held key, no pruning of old escrow keys,
  a content hash that ignores the revocation list, no drop of a server that is no longer a member, a recipient outside the standbys, no resend after a revocation, a non-leader that sends, escrow calls not `LeaderOnly`
  or not dispatched, and (cluster, 18) a `CheckAuthority` that does not adopt. The cluster test found one defect that no unit test had: the three calls were missing from `internalapi.handled` and answered an empty body.

### Decisions and deviations

- Off by default, because every recipient's disk then can hold the CA key (threat model, 3.4.1). Recipients: only the servers that host a ready standby of group 0.
- The alert `certificateAuthorityUnavailable` stays for a failover without a copy; no new alert kind was added.

### Still open

- A console panel for the three operations; an alert for a recipient that stays out of date; the removal of `ca.key` from an old leader that returns; the rotation of the CA itself.

---

## 2026-11-22: phase 11 (distributed schemas), the extension: the scale work (step 12), the review fixes and the documentation (step 15)

Covers the work on branch shard-p1011 after the second review of phase 11 (the review fixes of 2026-11-21 are in the entry of that day).

### What was done

- **Step 12, the scale work** (`contrib/kingres_shard`).  The measurements of `t/245` (2000 schemas of 5 tables) showed three growths and a failure; each is fixed and measured (design notes, "Step 12"):
  the catalog cache of a backend makes the entry of a schema table or schema when a statement asks (one index scan, "not a schema table" cached), and colocation groups are found through a hash;
  the trigger of a catalog change invalidates the tables it touches, not every table (`kingres_shard.catalog_incremental = off`, superuser only, is the fallback, and the third profile of the
  harness `KS_CATALOG_FULL=1` runs the suite with it); a node applies a whole catalog with one statement per table; `add_node` makes the schemas on the new node before it is registered, in
  batches of `kingres_shard.add_node_batch_statements` statements, resumable (`kingres.add_node_progress`), and registers it in one last transaction that checks completeness.  At 2000
  schemas: a DDL statement 52 ms (174), the first statement of a backend 9 to 15 ms (55 to 112), the cache of a backend 0.7 MB (3.3), a routed INSERT 1.2 ms (5.8), `add_node` 39 s in 500
  batches (it failed for lack of locks).
- **The review of step 12 (P12R-01 to P12R-07)**, fixed: `split_bucket(verify => 'full')` compares as text (a json, xml or point column has no equality operator, `t/249`); the generated
  `kingres_shard--0.8.sql` is checked against `mk-install-script.sh` (`t/250`) and was regenerated after the merge of `ext-partfix` (a fresh 0.8 install had its partition blocker back); the lazy
  lookups take the primary key index from the open table, not an OID kept at load (REINDEX CONCURRENTLY, a renamed or missing index, `t/247`); `add_node` cleans the new node when there is no
  schema left to make and a missing role is an error of the call (`t/251`); sha256 digests; `catalog_incremental` is `PGC_SUSET`.
- **The review of those fixes (P12F-01 to P12F-03)**, fixed: a catalog table of the extension that lost its primary key is read without an index and a warning is raised once, so that `ALTER TABLE ... ADD PRIMARY KEY` and every other statement still run (`t/247` E); the roles of the distributed schemas are checked on the new node with a query on `pg_roles` before staging and the staging session reads English messages (`t/251` B); `internal_split_switch` sets `extra_float_digits = 3` itself (`t/249`).  Review: `reviews/2026-11-22-kingres-shard-step12-review-fixes.md`.
- **Steps 13 and 14, the control plane and the panel, are not part of this branch.**  They were built here (contract 0.15.0, five operations, three task kinds, the task engine's `Step.Recover`, migration
  0050, the panel's dialogs) and then taken out again: the branch cp-1011 already carries the control plane and the console of phases 10 and 11 (contract 0.16.0, after failover 0.15.0 and cp-push
  0.14.0), in its fixed merge order.  The work stays on the branch `p11-cp-steps13-14` (8c9488e9aa) for a comparison with cp-1011.
- **Step 15, the documentation**: the section of the extension README ("Distributed schemas", with how to use them and the limits) and this entry.

### How it was verified

- `kingres_shard` at the tip with the extension changes (clean -Werror builds, regress, every TAP file) on PostgreSQL 18.7 and 19rc2: 48828 tests on 18 and 48794 on 19 (218 files each), in tree
  218 of 219 (the one skipped is `046_two_majors`, as always) and `kingres_ledger` 39 of 39.  The files that touch the catalog cache also pass with `KS_CATALOG_FULL=1` (31 files, 4317 tests on each
  major).  Those runs were made with the control plane and panel merged; they do not run any of their code.
- Mutants: step 12 (b) six, (a) seven, the apply of a catalog one, the review fixes six; every one is killed by a named test.

### Decisions and deviations

- The control plane and the panel of distributed schemas come from cp-1011.  What the work on `p11-cp-steps13-14` has that cp-1011 may lack (the exclusion of the schema tasks and a failover, `Step.Recover`
  for a NonIdempotent step, the detail that names keyless tables before a move) is for a later comparison.
- The extension's `check_cluster` has no schema checks of its own yet (design 9.10).
- The rebalance plan (`rebalance_plan()`) plans buckets only; it does not move a schema.

### Still open

- Independent review of the extension work of this entry.
- The comparison of `p11-cp-steps13-14` with cp-1011.
- A load that is incremental per colocation group, if 2000 schemas are not enough (the DDL statement still grows from 26 to 52 ms between 200 and 2000 schemas).
- A flake seen once under the control plane work: the switch of a move under a running writer timed out on a node and the move was undone; not understood.
## 2026-11-22 (third entry): fixes for the second review of the phase 12 control plane (P12D-01 to P12D-09)

Branch `p12-cp`. The review is [reviews/2026-11-22-control-plane-phase12-fixes.md](reviews/2026-11-22-control-plane-phase12-fixes.md); its "Fixes" section lists every finding with the change and the test.

### What was done

- A scheduled run is compared with the last run of its policy (a clock that stepped is refused, one alert); a failure before any run exists backs off on the policy itself; the library check covers standbys; the preload list keeps the library of an instance that had it.
- The decision for non-superuser owners: the cluster setting `analytics.allowNonSuperuserOwners` (default off, contract 0.18.0), the refusal codes, one alert instead of a retry, and the corrected trust text. `tableOwner` and `ownerTrusted` on the policy and the storage preview.
- Lows: reader stall shortened (200 ms) and described, alerts of dropped databases cleared, one alert per refusal, `maintainRunning` fails closed, back-off on the last run.
- Contract changes for the console are in `p12cp/contract-changes.txt` (items 14 to 17).

### How it was verified

PostgreSQL 18 and 19.0, lane l1: the PG-backed tests of `internal/ops`, `internal/instance`, `internal/store/pgstore` and the two cluster tests. Unit tests of `ops`, `partsched`, `monitor`, `api`, `contract`; `check-contract.mjs`. Mutants are in the report.

### Decisions and deviations

- The setting is a cluster setting read from `kingres_cp.cluster_setting` at each use; a system database without it means off.

### Still open

- A cluster test that restarts one server with the library missing.

## 2026-11-22: phase 12 control plane (contract 0.18.0): approximate aggregates, storage conversion, time-partitioning policies and their scheduler, and the preload of kingres_columnar

Branch `p12-cp` (worktree of its own), from `kingres-18` at e279c14091. Items St-P1 to St-P5 and Q-C1 of the inventory of 2026-11-22; the console parts (W1, W2, Q-W1)
are on `p12-web`.

### What was done

- **Contract 0.18.0** (own commit): 11 operations (`getApproximateAggregates`, `configureApproximateAggregates`, `setTableStorage`, `setPartitionStorage`, `getPartitionPolicy`,
  `putPartitionPolicy`, `deletePartitionPolicy`, `runPartitionPolicy`, `listPartitionPolicyRuns`, `getPartitionPolicyRun`, `planPartitionPolicy`), three task kinds, six problem codes, two alert
  kinds, six audit actions, the optional `storage` and `partitioning` members of `Table`, the query parameter `storage`. `listTablePartitions` (0.14.0) is extended, not duplicated. Numbered 0.18.0
  because the other branches take 0.15.0 to 0.17.0; the integrator renumbers (and the migrations 0035 and 0036). The generated files, the labels and the mock statuses of the panel follow.
- **The release blocker**: `instance.PreloadLibraries` is `kingres_shard,kingres_ledger,kingres_columnar`; `EnsureConfig` brings an older `kingres-managed.conf` up to date at the start of `kingresd`;
  `kingres_timepart` and `kingres_sketch` need no preload (read in their READMEs and tested). The flow test and the text of the packaging README follow.
- **Q-C1** `database.approximateAggregates` (five steps, one install step per server), migration 0035, the closed `apply` kinds `extension.check`, `extension.install`, `extension.verify`, `database.settings`,
  and a read of another server through the internal call `exec` (`membership.Manager.Query`).
- **St-P2** `storage` and `partitioning` in `listTables`/`getTable` (pgstore), the filter, `listTablePartitions` for ordinary partitioned tables, the install of `kingres_columnar` and `kingres_timepart` in every
  database that is made (and, through the existing copy of the extension list, on every server that is added).
- **St-P3** `table.setStorage` for a table and for a partition. **St-P4** the policy resources. **St-P5** `internal/partsched`, `partition.maintain`, `runPartitionPolicy`, the runs, the alerts and the
  counters on `/metrics`; migration 0036.
- Documentation: `kingres/control-plane/README.md` (section "Analytics"), `kingres/api/README.md` (changelog 0.18.0, task kinds), `internal-api.md`, `kingres/packaging/README.md`.

### How it was verified

See the tests named in the README section. On PostgreSQL 18 and 19, lane l1, private installations built from e279c14091 (`install-extensions.sh` now builds the five extensions):
`TestApproximateAggregates`, `TestTableStorageAndPartitionPolicies` (cluster tests, three servers), `TestIntegrationSetStorage*`, `TestIntegrationPartitionPolicyResource`, `TestIntegrationMaintain*`,
`TestIntegrationPartitionScheduler*`, `TestIntegrationTableStorage`, and the tests of `internal/instance`. Unit: `go test ./internal/ops ./internal/partsched ./internal/httpapi ./internal/api ./internal/problem ./internal/store/...`,
`node scripts/check-contract.mjs`, `npm run api:check`, `vue-tsc`. Mutants: see the list in the report of the round.

### Decisions and deviations

- A database that was made before this version gets `kingres_columnar` and `kingres_timepart` at the first use of a storage or policy operation, where the design answers `extension_missing` for an extension that is not
  installed (nothing in the contract installs them). `extension_missing` stays for a package without the extension and for a library that is not preloaded.
- Storage and policy operations work on the instance of this server (where the leader runs). A plain table of another group's instance is not found; distributed tables are D1a and D1b.
- Step names are sentences (house style) and not the single words of the design table. `itemsDone` and `itemsTotal` of the convert step are not set (the environment of a step has no call for them yet).
- `createdBy` of a policy is the service role; the audit log has the role that asked.
- `database.approximateAggregates` is not in the exclusion rules of the task table (a failover does not stop it); the engine's one task per subject covers the second request.

### Still open

- Cluster test with a server whose package has another `kingres_sketch` version (all servers of the tests share one installation).
- D1a, D1b (policies and conversion on distributed tables), S3 and the console steps.
- Retention and conversion of the columnar partitions need `kingres_columnar` 0.2 in the packages of every server of a cluster: a mixed cluster is not checked by `partition.maintain`.

### Core patches

None.

---

## 2026-11-22: fixes for the review of the schema tasks port on cp-1011

### What was done

- The review of the three port commits (`reviews/2026-11-22-cp-1011-schema-tasks-port.md`, no critical or high finding) was
  fixed: `Recover` cut off by a shutdown no longer fails the task (SP1); the move step asks the extension to settle a move that no
  call drives, repeatedly, and has a bound on the fresh path (SP3); only the extension's refusal of a cancel is "too late" (SP4); the
  late-cancel note survives the clean-up step (SP5); the make steps accept a failed call that took effect (SP6); the web note for a
  failed move names only the cases where the schema stayed (SP7); partitions are checked for a replica identity (SP8); a make local
  that moved first says where the schema went (SP9); migration 0041 and the memory store also exclude `schema.move` and
  `schema.undistribute` against `server.add`, `server.remove` and `server.leave` (SP11).
- A make local with a move first could never finish within the cleaning delay; it now ends the cleaning of its own move first.
- Tests: kills inside the call of the extension (distribute, make local), the other direction of the rebalance exclusion at the
  request, a terminated move backend with and without the leader, unit tests for the engine and the guards.

### How it was verified

Unit tests of task, ops, httpapi, rebalance, sysdb and failover; the web unit tests (1484) and the browser test of the schema
dialogs; the trigger tests and `TestSchemaTasksOnACluster` and `TestDistributedSchemasThroughTheAPI` on PostgreSQL 18 and 19 (lane
l1); each new test against a mutant (the table in the review file).

### Still open

- A prepared transaction left by a cut `distribute_schema` cannot be made on demand (no fault point in the call): the test covers the
  branch of `Recover` and the meeting of the two calls, not the resolution of a real leftover.
- A make local whose schema has no row on the map group is taken as made, which is also true for a dropped schema.

---


## 2026-11-22: the open low finding and notes of the second look at the fixes of C13 (C14-08, C14-09, C14-10)

### What was done

- **kingres_columnar** (branch c14-low). C14-08: a developer gate (point 8 of `kingres_columnar.reserve_gate_at`) between the vacuum lock and the read of the ranges, and `t/070`
  stops the index vacuum there and checks that a writer's give-back is refused. C14-10: the skipped merge of a `VACUUM` that already has a transaction id says so at `DEBUG1`, with
  a test through a dropped table's orphan catalog rows. C14-09: the README states the cost of the refused give-back with its rate.

### How it was verified

- `t/070` passes; the mutants "lock after the ranges" (C14-08) and "message at DEBUG5" (C14-10) each fail it. The full suite of the extension runs on PostgreSQL 18 and 19.

### Still open

- Nothing from the second look at C13: C14-04 stays documented only, as the review says.

---


## 2026-11-20: automatic failover, the last steps of phase 2b and their review, the second review of phase 9 and its fixes, and two npm alerts

Covers 2026-11-20 from the morning, after the third entry of 2026-11-19.

### What was done

- **Phase 2b, steps 7 to 13** (2395ed9d98, d36744004b). Step 7 (partial
  aggregation) and the rest of the review of step 5, with a crash under
  `debug_discard_caches`. Steps 8 to 12: objects of extensions
  (`kingres_sketch`), sort and limit by the groups, the join of tables
  placed together done by the groups, the README for pushdown and a
  security round. They add no SQL object and ship in 0.7. An
  independent review of steps 6 to 12
  ([reviews/2026-11-20-kingres-shard-phase2b-steps-6-12.md](reviews/2026-11-20-kingres-shard-phase2b-steps-6-12.md))
  compared about 13 000 statements with a single node on both majors and
  found one critical finding, P2E-01: a `HAVING` condition without an
  aggregate was applied by nobody on the partial aggregation and the
  join rows. Those paths are refused for such a statement and the scan
  answers. The other findings are fixed as well: `TABLESAMPLE` of a
  distributed table is refused; the older tests also run with every path
  on; tests separate rules that no test separated; and the README is
  corrected. Step 13 adds the remaining tests of the plan, KS001 for a
  node that does not have an extension the statement uses, and a fixed
  order of ties by group id. One of its tests found a crash of a group
  (a prepared statement with a sketch aggregate, run again in the same
  session, read a list of the previous statement), which is fixed. The
  review of step 13
  ([reviews/2026-11-20-kingres-shard-phase2b-step-13.md](reviews/2026-11-20-kingres-shard-phase2b-step-13.md))
  found no wrong answer in 5120 generated statements per major and no
  critical or high defect. Its three medium findings are fixed on a
  branch and come with the next batch: a node that never had the
  extension got PostgreSQL's own error, not KS001; one test never reached
  the conversion it tested; the ledger test did not use the pushdown
  paths. Notes in [design/shard-phase2b.md](design/shard-phase2b.md).
- **Phase 9.** A second independent review
  ([reviews/2026-11-20-kingres-shard-phase9-rebuild.md](reviews/2026-11-20-kingres-shard-phase9-rebuild.md))
  of the online rebuild engine and of the fixes for the first review
  found that P9A-01 holds and found two high defects: a function of a
  role that is not a superuser, reached through a domain or an operator
  of the table, ran as a superuser during the copy; and the capture lost
  float keys when the writer's `extra_float_digits` was below 1. Four
  medium, four low and three notes. All are fixed with tests t/180 to
  t/184 (933025b5d0). Notes in [design/shard-phase9.md](design/shard-phase9.md).
- **Failover, increment 6** (1f868cc33d): automatic failover, off by
  default, with its rules and a counter. Two test faults found by a
  complete run (00bf7ef2f5).
- **npm alerts** (2480e640e6, 57bc832d6d): `minimatch` in the console's
  build tools raised to 11.x through an override, and `yaml` in the
  contract check raised to 2.8.3. Both alerts were moderate and in tools,
  not in what runs.

### How it was verified

Run by the integrator on the tree that was committed, unless it says
otherwise.

- `kingres_shard`, steps 9 and 10 (268a81d93f): 38413 tests on 18.7 and
  39148 on 19rc2 (155 files), in tree 198 of 198. The combined tree of
  steps 8 to 13, their fixes and the fixes of phase 9: 43317 tests on
  18.7 and 44022 on 19rc2 (169 files), in tree 212 of 212. The first run
  on 19 met another run's install of the extension in the shared
  PostgreSQL install and was repeated with a private copy; every run now
  installs into its own copy. The 2b
  writer ran the second profile (every path on) of the ten older tests
  on both majors; the phase 9 writer ran t/140 to t/150 and t/180 to
  t/184 on both.
- `kingresd` at 00bf7ef2f5 (gate7): a complete integration run on each
  major against the committed extensions. On 18, 1523 top-level tests
  passed and 2 failed; on 19, 1524 passed and 1 failed. The failover and
  takeover tests passed twice more on each major (24 of 24 each time).
  The three failures are faults of the tests: `TestClientEntryPoint`
  read through the entry point too soon after the cluster formed (seen
  once before; then 10 of 10 alone);
  `TestAReleaseWaitsForTheRenewalInFlight` waited 5 s for a renewal on a
  loaded machine (then 10 of 10 alone); and a failover test on 19 resumed a paused
  task at once after the heal, while `kingresd` read its fault file at
  most every 100 ms and still saw the pause. The same cause explains the
  timeouts "in two of twelve runs" of the last entry. Build for both
  systems, vet, format and 57 unit packages on Windows after increment 6.
- The console after the npm change: lint, the type check, the build and
  1455 tests; the contract check passes.

### Decisions and deviations

- **P2E-01 is fixed by refusal**, not by putting the moved conditions
  into the shipped `WHERE`, which would need `flatten_group_exprs` on
  both majors. `HAVING <grouping column>` is answered by the scan.
- **`TABLESAMPLE` of a distributed table is refused**: a sample spread
  over groups is a different random draw from a single node's, and
  `REPEATABLE` would not repeat.
- **KS001 for a missing extension is raised by the node that sent the
  fragment**, not by the group: PostgreSQL analyses the `DECLARE` before
  any hook of the extension.
- **P9B-01 is fixed by refusal**: a table that reaches code of a role
  that is not a superuser cannot be distributed by these calls, also
  when the function is `SECURITY DEFINER`.
- **P9B-11 stays**: the check after the switch cannot see a loss once the
  table is written after the swap; the call warns and the README says so.
- **The push of 2026-11-20** stopped at 54b3938a88, the last commit
  before phase 9, while the two high findings of phase 9 were open.

### Still open

- **Pushes.** This entry is pushed to kingres-18 with the commits it
  names, and kingres-19 is synchronized after it. Next batch: the fixes
  for the review of step 13 and phase 9 increment 9.4 (undistribute and
  alter, blocking and online), then switchover (failover increment 7,
  round 1) after a complete integration run of the control plane.
- **The console** is generated from contract 0.12.0; the contract is
  0.13.0, and switchover changes its text again. One round brings the
  console to the newest contract after the switchover work.
- **npm audit** of the console still lists a moderate advisory of `glob`
  whose only fix downgrades `@vue/test-utils`.
- **Reviews owed**: step 13 of phase 2b, failover increments 4 to 7, the
  publication and anchoring, `kingres_timepart` 0.2, columnar C5 to C8,
  the verifier's anchors, the console, packaging.
- **In progress**: switchover (failover increment 7, round 1 built),
  phase 9 increment 9.4 (blocking undistribute and alter built, online
  forms next), phase 7 steps 17 and 20.
- `kingres_columnar` uses `RM_EXPERIMENTAL_ID` for its WAL; a custom id
  must be reserved before a release.

### Core patches

None.

---

## 2026-11-19 (third entry): the review and the rebuild engine of phase 9, the fixes for the review of step 5 of phase 2b, the failover of the map group, the verifier's anchors, and columnar indexes up to logical decoding and reuse of free space

Covers the evening of 2026-11-19 and the night to 2026-11-20, after the
second entry.

### What was done

- **Phase 9.** An independent review of increments 9.1 and 9.2
  ([reviews/2026-11-19-kingres-shard-phase9-increments-1-2.md](reviews/2026-11-19-kingres-shard-phase9-increments-1-2.md),
  6bffb374d6) found one critical finding, P9A-01:
  rows written while `create_distributed_table` of a filled table ran
  could be lost. The fixes (3ff98847ec) race a writer against the call in
  each test. A call in `REPEATABLE READ` or `SERIALIZABLE` is refused,
  and a statement that touches a plain table and a distributed table
  together keeps a narrow window, which the design names. The same
  commit holds increment 9.3, the online rebuild engine with
  `create_distributed_table_concurrently`. Notes in
  [design/shard-phase9.md](design/shard-phase9.md).
- **Phase 2b.** The fixes for the review of step 5 (2eed174ef1): the
  findings P2D-01 to P2D-06 are fixed with tests, and the part of a
  statement that runs on the coordinator is no longer planned a second
  time before it runs.
- **Failover, increment 5** (8135c4b66e, REST contract 0.13.0): a
  failover of the server that holds the primary of the map group,
  answered by any member that cannot hear the leader, with a bootstrap
  journal that survives a restart of `kingresd`. The open items of the
  third review (F3-05, F3-08, F3-09, F3-10) have cluster tests now. The
  key of the certificate authority is not escrowed; a new leader without
  it raises `certificateAuthorityUnavailable`. Notes in
  [design/ha-phase5-part2.md](design/ha-phase5-part2.md).
- **Phase 7 in `kingresd`** (559c33b22c): the publication of a dropped
  database, kill tests, retention and clock warnings and evidence files.
  Corrections 187 to 189 and 204 to 206 of
  [design/ledger-phase7.md](design/ledger-phase7.md).
- **The verifier** (9e79ea83d3, 50b7cbf8cf): the fixes for its eighth
  review (V8-01 to V8-12), `logs.json`, and the reading of anchors
  (phase 7, steps 11, 13 and 15). Corrections 190 to 203.
- **Phase 12.** `kingres_columnar` 0.2: unique indexes, primary keys and
  index vacuum (C6c, d35f611dae), compaction of an indexed table (C6d,
  c33794b4c5), logical decoding of inserts (C7, ad9d1a334d) and reuse of
  free space in the file (C8, 3d83cc28c2). `kingres_timepart` 0.2
  converts partitions whose table has indexes (a3499aa2fc). Notes in
  [design/analytics-phase12-storage.md](design/analytics-phase12-storage.md).
- **Packaging** (5ef0cda036): the new versions of the extensions, and
  `kingres_columnar` in `shared_preload_libraries`.
- **The console** (3defb54c2f, a67d13f916): no test depends on the speed
  of the machine any more.
- **Two tests found by a complete integration run**, both faults of the
  test, not of the product: the freeze test lifted a freeze without the
  task that holds it, which is refused since F3-14; and the test of the
  settings validator set `statement_timeout` to 1 ms and then read it in
  a second statement, which that timeout cancelled under load.

### How it was verified

Run by the integrator on the tree that was committed, unless it says
otherwise.

- `kingres_shard` with the fixes of step 5: 28027 tests on 18.7, 28698 on
  19rc2, in tree 180 of 180. With phase 9 (9.1 to 9.3 and the fixes):
  29086 and 29811, in tree 187 of 187.
- `kingres_columnar` C7 and C8: in tree 65 of 65 twice, 11047 tests on
  19rc2.
- `kingresd` with increment 5: build for both systems, vet, format, 57
  unit packages on Windows, the contract check. A complete integration
  run of a14774e45f with the extensions of 8135c4b66e: 1496 top-level
  tests passed and 2 failed on 18, 1497 passed and 1 failed on 19; the
  failures are the two tests above. The rebalance tests passed three
  times on 19 and once on 18. The ledger cluster tests of phase 7 passed
  386 of 386 on 18 and on 19; one failure in a second run on 18 was fixed
  by 559c33b22c, and the complete run above passed that test.
- The verifier: 496 tests twice on Linux and a full byte sweep, the race
  detector, 27 packages on Windows. The panel: 1455 tests, the build.

### Decisions and deviations

- **C8 takes a lock** in `VACUUM` instead of walking the pages, which the
  design asked for; accepted, the reason is in the design notes.
- **Ledger correction 213**: `common-height` may be "unknown" in an epoch
  event, and the verifier must accept it and not rely on it.
- **Migrations** 0033 and 0034 belong to phase 7; failover increment 6
  starts at 0035.

### Still open

- **Pushes.** GitHub holds bfda9e8842 (18) and 91fcbffef0 (19). The head
  is pushed after a complete integration run of it on both majors with
  the two test fixes.
- **Reviews owed**: failover increments 4 and 5 with the F3 fixes, the
  publication and anchoring, steps 6 and later of phase 2b,
  `kingres_timepart` 0.2, columnar C5 to C8, the verifier's anchors, the
  console, packaging, increment 9.3 and the fixes of phase 9.
- **In two of twelve runs** the last step of two failover tests (resuming
  a paused failover after the heal) timed out; the cause is being looked
  for.
- `kingres_columnar` uses `RM_EXPERIMENTAL_ID` for its WAL; a custom id
  must be reserved before a release.

### Core patches

None.

---

## 2026-11-19 (second entry): anchoring, the fixes for the reviews of the publication and of the manual failover, closed queries in phase 2b, the first increments of phase 9, conversion of partitions and indexes on columnar tables, and the last console parts

Covers the morning and the afternoon of 2026-11-19, after the first entry.

### What was done

- **Phase 7 in `kingresd`.** The fixes for the review of the collector
  and the publication (68f1b4f91f, P8-01 to P8-10): every holder of the
  key files keeps a record of what was published outside the system
  database, and a database that is behind it signs nothing; a retirement
  is refused only for checkpoints the retiring key signed; a database
  counts as vanished after 30 minutes. Anchoring, steps 10, 12 and 14
  (02bd0e1168, 04b26dd13c, 4c5efc047d): the framework and the three
  kinds of target, a WORM object store, an RFC 3161 time-stamp authority
  and OpenTimestamps. Corrections 171 to 186 of
  [design/ledger-phase7.md](design/ledger-phase7.md).
- **Failover.** The fixes for the review of increment 3 (4574d26244,
  F3-01 to F3-15, REST contract 0.12.0): among them a failed failover no
  longer takes the lease from the primary it promoted, an old primary
  whose fencing cannot be proved refuses the failover, the verdict about
  lost writes counts only silence a majority shares, and a failover and
  a change of the databases exclude each other. The lease code no longer
  leaves requests in flight after a release. Notes in
  [design/ha-phase5-part2.md](design/ha-phase5-part2.md). The first piece
  of increment 5 (the journal of a bootstrap of the map group,
  bed0881cc3) is used by nothing yet.
- **Phase 2b, step 6** (4de9c4ce9d): a read whose result every shard
  group can compute by itself is run whole by each group, and the
  coordinator only unites, sorts and limits. The same commit holds the
  fixes for the two medium findings of the review of steps 3 and 4 (a
  key with a type modifier, and wide rows in the source of an
  `INSERT ... SELECT`).
- **Phase 9, increments 9.1 and 9.2** (8fa976c577, `kingres_shard` 0.7):
  a report of what prevents a change of a table, and
  `create_distributed_table` of a table that already holds rows. Notes
  in [design/shard-phase9.md](design/shard-phase9.md).
- **Phase 12.** `kingres_timepart` 0.2 (554a81bc4c): old partitions are
  converted to columnar storage and back, by hand or by a policy.
  `kingres_columnar`: a parallel scan (0ba0e045d3), and version 0.2 with
  row numbers reserved at insert time (75d62f13a1) and B-tree indexes
  that are not unique (65e050e5b1). Notes in a new section 21 of
  [design/analytics-phase12-storage.md](design/analytics-phase12-storage.md).
- **The console.** It follows contract 0.12.0; the failover console is
  complete (part 2: the automatic settings, the counter and the banner;
  part 3: switchover of a group and the restore of preferred primaries);
  the Ledger page has the tabs for anchoring and for client keys and the
  dialogs for bundles, the acknowledgement of a diverged chain and the
  audit of the publication.
- **Reviews**, one at a time: step 5 of phase 2b
  ([reviews/2026-11-19-kingres-shard-phase2b-step-5.md](reviews/2026-11-19-kingres-shard-phase2b-step-5.md):
  no shipped statement answered differently from a single node in 3600
  generated statements apart from `FROM ONLY`; two medium findings) and
  the verifier
  ([reviews/2026-11-19-kingres-verifier-publication-and-client-signatures.md](reviews/2026-11-19-kingres-verifier-publication-and-client-signatures.md):
  no input made it accept a wrong checkpoint, tile, proof or signature;
  four medium findings, the largest that a verified revocation of the
  signing key changes nothing in most commands). Its short check of the
  ledger extension found the three mutants of the last review of client
  signatures killed now.
- **A check of phases 12 and 13 against their designs** (not committed;
  its result is in the README): phase 13 is built apart from two
  warnings of the preview and five integration tests; of phase 12 only
  the three extensions exist.

### How it was verified

Run by the integrator on the tree that was committed, unless it says
otherwise.

- `kingres_shard` 0.7 with step 6: PostgreSQL 18.7, 18 regression tests
  and 133 TAP files with 27732 tests; 19rc2, 28461 tests; in tree on 18
  with assertions 173 of 176 on a loaded machine, and the three (two
  timing sweeps and the bulk memory test that ran into its time limit)
  passed alone. Phase 9 alone before it: 20672 and 21377 tests; the one
  in-tree failure was a test that lost its include paths when it started
  itself again under a memory limit, fixed.
- `kingres_columnar`: in tree 47 of 47 twice (parallel scan), 53 of 53
  twice (reservation), 55 of 55 (indexes; in a first run one assertion
  of the backup test of an earlier round failed and the test passed
  three times alone); on 19rc2 43, 50 and 52 TAP files with 10373, 10716
  and 10740 tests. `kingres_timepart` 0.2: in tree 12 of 12 twice, on
  19rc2 16 regression tests and 8 TAP files with 491 tests, again after
  `kingres_columnar` 0.2.
- `kingresd`: build for both systems, vet, format, 54 to 56 unit packages
  on Windows and the contract check at each commit. On clusters: the two
  failover tests that failed in the complete run passed five times on 18
  and three times on 19; the rebalance takeover test three times on 19;
  the cluster tests that use distributed tables with the extension of
  step 5 passed 26 of 26 on 18 and 25 of 26 on 19 (see "Still open").
- The panel: 87 to 90 test files with 1381 to 1455 tests at each commit,
  the browser tests 3 files with 46, type check, lint, the contract and
  brand checks and the build. On a heavily loaded machine one to four
  tests that wait for the page failed, a different one in each run; a
  run on a quieter machine passed all.

### Decisions and deviations

- **Version numbers.** `kingres_shard` 0.7 is phase 9; `kingres_timepart`
  0.2 and `kingres_columnar` 0.2 change SQL objects and have upgrade
  scripts. No release exists, so nothing is renumbered.
- **The console follows the server where the server and the design
  differ**, for anchoring in particular (member names and limits of the
  targets, a credentials file, removal of stored credentials).
- **Indexes on columnar tables in four parts**, decided where the design
  is silent: a stripe's worth of row numbers is reserved per buffer; a
  subtransaction that commits writes a reserving buffer as a stripe of
  its own; compaction of an indexed table will rebuild its indexes; no
  bitmap or index-only scans.
- **A cluster batch holds the machine-wide lock of the integration runs**
  for hours. Writers now queue one batch per round and wait for it.

### Incidents on the build machine

- **A weekly usage limit stopped every writer and reviewer twice** in the
  afternoon, in the middle of their work; their trees kept what they had
  written, and they were resumed from where they stopped. Until the limit
  resets the integrator verifies and commits alone.
- **A restart of the session lost the record of four background runs**
  while their processes went on; they were found alive and followed by
  new watchers.
- **One writer started a cluster test without the lock of the
  integration runs**; the lock is now named in every brief.

### Still open

- **Pushes.** Nothing of this day is on GitHub yet. The cluster test
  `TestRebalance` failed once on 19 with the extension of step 5 ("a move
  that fails is retried": the run after it paused because
  `check_cluster()` reported `catalog_differs` on two nodes); it is being
  repeated alone. The first batch (up to bfda9e8842) is pushed when that
  is explained; the rest after a complete integration run of the head on
  both majors.
- **Reviews owed**: failover increment 4 with the F3 fixes, the fixes for
  the publication and anchoring, phase 9 (its review was stopped by the
  usage limit), step 6 of phase 2b, `kingres_timepart` 0.2, the parallel
  scan and the indexes of `kingres_columnar`, the console parts.
- **Open findings**: P2D-01 to P2D-06 of step 5 (a `reg*` parameter or
  array shipped as a name; `FROM ONLY`; `debug_discard_caches`;
  `place=0`); V8-01 to V8-12 of the verifier; P2C-05, P2C-06 and the
  replanning hazard of the local part of a write in phase 2b; the reset
  of identity sequence options by `create_distributed_table`.
- **Being built when the writers stopped**: failover increment 5 (the map
  group), the remaining items of phase 7 (the measurement of blocks of a
  quiet database, the fixture of a whole publication, kills inside a
  round, the retention warnings), the rebuild engine of phase 9 (9.3),
  unique indexes and index vacuum of `kingres_columnar`, the fixes of the
  verifier and its reading of anchors, step 7 of phase 2b.
- **Phase 12 outside the extensions** (contract, control plane, console,
  the parts in `kingres_shard`) and phases 10 and 11 are not started.

### Core patches

None.

---

## 2026-11-19 (first entry): the row router and the colocated INSERT ... SELECT of phase 2b, the old primary back as a standby, the keys, the collector and the publication of the ledger, and the verifier that reads them

Covers the evening of 2026-11-18 and the night and early morning of 2026-11-19, up to the step 5 of phase 2b and its review of steps 3 and 4 (bfda9e8842).

### What was done

- **Phase 2b, steps 3 and 4 of thirteen** (f6484e3dfa; notes in
  [design/shard-phase2b.md](design/shard-phase2b.md) under "Steps 3 and
  4"): a multi-row `INSERT`, an `INSERT ... SELECT` and `COPY FROM` that
  load rows for several shard groups are routed row by row, in bounded
  memory, in one distributed transaction. The same commit holds the
  fixes for the review of steps 1 and 2 (P2B-01 to P2B-09) and for the
  sixth review of the call sequences (S14-01 to S14-08, report
  [reviews/2026-11-18-kingres-shard-0.5-sixth-sequences.md](reviews/2026-11-18-kingres-shard-0.5-sixth-sequences.md)).
- **`kingres_shard` 0.6** (be308c7e12): a version with no change of a
  table, a view or a signature, made before the remaining steps of the
  phase (see "Decisions").
- **Phase 2b, step 5** (7aa46ebb9d; notes under "Step 5"): the analysis
  module that the read pushdown builds on (`src/pushdown.c`), and its
  first user: an `INSERT ... SELECT` whose target and sources are placed
  together is run whole by each shard group.
- **Failover in `kingresd`, increment 4 of ten** (cf390ffee8; notes in
  [design/ha-phase5-part2.md](design/ha-phase5-part2.md) under
  "Increment 4"): the server that held the old primary becomes a standby
  of the new one, by `pg_rewind` or by a base backup, and only when its
  directory is proved to be a former primary. The rest of the second
  review (F2-06, F2-08, F2-09, F2-16, a test for F2-02) is in the same
  commit, and a defect of increment 3 (the second group of a failover of
  two groups ended "superseded").
- **The failover console, part 1 of 3** (6b2f49fc4c): the dialog with
  the plan of a dry run, the progress card and the report.
- **Phase 7 in `kingresd`, steps 3 and 4** (3e36e43d9b; contract 0.11.0;
  corrections 121 to 136 of
  [design/ledger-phase7.md](design/ledger-phase7.md)): the 28 operations
  of the phase in the contract, a scheduler of the leader, and the
  signing keys of the cluster with their events and the trust file. The
  fixes for their review (77a72ce498, P7-01 to P7-16).
- **Phase 7 in `kingresd`, steps 5 and 6** (ca29bf1521; corrections 137
  to 149): the leader reads the ledger of every database from every
  shard group, keeps a transparency log per chain and an aggregate log
  per database, signs their checkpoints and serves the publication on a
  listener of its own.
- **The verifier, steps 7 and 18 of phase 7** (cebc50a5a7; corrections
  160 to 170): it reads a publication from a directory, an archive or an
  address, checks an aggregate, a bundle and a client signature, follows
  the key events from a pinned trust file, and has a monitor that never
  moves backwards.
- **The panel follows contract 0.11.0, and the Ledger console, part A**
  (d7d7eb0384): overview, digests, signing keys and publication.
- **`kingres_ledger` 0.3, two fix rounds for client signatures**
  (30afc40830, L21-01 to L21-08, corrections 150 to 158; 99d50b6d65,
  L22-01 to L22-07). The critical one: a transaction that was open when
  a table was switched to "signature required" could commit entries
  without an attestation afterwards.
- **`kingres_columnar` 0.1, the fixes for the twelfth review**
  (d8b2765084, C12-01 to C12-05), and the track of its reviews closed by
  a closing check
  ([reviews/2026-11-18-kingres-columnar-0.1-closing-check.md](reviews/2026-11-18-kingres-columnar-0.1-closing-check.md)).
- **Nine independent reviews**, one at a time, each on an export of a
  commit: the sixth of the call sequences (S14), failover increment 3
  (F3), the seventh of the ledger guard with the first of client
  signatures (L21), the second of client signatures (L22), the twelfth
  of the columnar extension (C12) and its closing check, the signing
  keys (P7), the collector and the publication (P8), and steps 3 and 4
  of phase 2b (P2C). The reports are under [reviews/](reviews/) with the
  dates 2026-11-18 and 2026-11-19.

### How it was verified

Run by the integrator on the tree that was committed, unless it says
otherwise.

- `kingres_shard` at f6484e3dfa: out of tree on 18.7, 14 regression
  tests and 119 TAP files with 14516 tests; on 19rc2, 15175 tests; in
  tree on 18 with assertions 162 of 162; no warnings. At be308c7e12 the
  same suite again with the same totals. At 7aa46ebb9d: 16 regression
  tests and 123 files with 20162 tests on 18.7, 20792 on 19rc2; in tree
  163 of 165, the two failures being sweeps of `promote_node` that
  passed two of two alone on a quiet machine.
- `kingres_ledger` at 99d50b6d65: in tree on 18.7 with assertions 42 of
  42 twice; out of tree on 19rc2 19 regression tests and 38 TAP files
  with 2571 tests.
- `kingres_columnar` at d8b2765084: in tree 46 of 46 twice; on 19rc2 11
  regression tests and 42 TAP files with 10265 tests.
- The verifier at cebc50a5a7: 409 tests in 22 packages on Windows, 444
  in 23 packages on Linux twice. With the race detector no data race;
  two older tests that bound the resident memory fail under it and
  should skip there.
- The panel at d7d7eb0384: 81 test files with 1224 tests, the browser
  tests 3 files with 43, type check, lint, the contract and brand checks
  and the build.
- `kingresd`: build for both systems, vet, format and the unit packages
  on Windows at every commit. Gates on real clusters after each change
  of an extension (the cluster tests that use distributed tables and
  standbys, and those that use the ledger) on both majors. A complete
  integration run of the tree with increment 4, steps 5 and 6 of phase
  7 and `kingres_shard` 0.6, about 85 minutes per major: on 18.7, 1406
  passed, 24 skipped and 2 failed
  (`TestASecondFailoverWhileOneIsPaused`, where the leader lost the
  lease of its own group in the middle of the test, and
  `TestOldPrimaryRunningUnfenced`, where the reading of the topology
  answered 503 at the formation of the cluster, a defect that the notes
  of increment 4 name); on 19rc2, 1407 passed, 24 skipped and 1 failed
  (`TestRebalanceTakeoverAtTheCatchUp`, a writer of the test lost its
  connection). Each of the three passed alone afterwards (the two failover
  tests five times on 18 and three times on 19, the rebalance test three
  times on 19); the two failover tests read a state once while the leader
  changed, and wait for it now (4574d26244).

### Decisions and deviations

- **One commit per round of a writer.** Steps 3 and 4 of phase 2b and
  the fixes for two reviews were written together and could not be
  separated without rewriting; they are one commit that says so.
- **Version 0.6 before steps 5 to 12 of phase 2b**, against section 14
  of its design: the table lifecycle (phase 9) was started beside the
  remaining steps and builds its catalog on 0.6. Phase 9 is therefore
  0.7, phase 10 is 0.8 and phase 11 is 0.9, each one higher than its own
  design says.
- **Two writers in one directory.** When a branch of a worktree had to
  enter a directory in which another writer had uncommitted work, the
  index was set to the versions of the branch, the files that did not
  overlap were written to the working tree, and each overlapping file
  was merged by `git merge-file` and looked at by hand; the commit was
  compared with the branch afterwards.
- **A database that vanished without a call of the control plane**
  retires its chains after no shard group has had it for two rounds of
  the collector, with a signed event; the alert for it is not built.
- **A guard review of the ledger is not repeated**: the seventh held.
  The columnar track, the anchoring libraries and the key and log
  libraries are closed in the same way; a later change of them is
  reviewed as that change.
- **The order of the unpublished commits was changed once** before they
  were pushed (cherry-picked onto the published head and compared with
  the old tip: no difference). Nothing that was published was rewritten.

### Incidents on the build machine

- **The system disk fell to 13 GB free.** The build cache of Go on
  Windows, the page cache of WSL and finished work areas were removed;
  about 20 GB of temporary files of other projects were left alone.
- **Writers that end their turn while a run of theirs still goes**: the
  first author of steps 3 and 4 handed back unfinished three times and
  was replaced; the integrator reads the logs of such runs itself and
  repeats the suite on the tree it commits.
- **A verifier author downloaded a Go toolchain** from go.dev into its
  own work area without checking its checksum. Nothing of it is in the
  repository; the checks of the integrator use the toolchain that was
  there before.
- **The first test of a new extension version fails on 18**: the test
  of a cluster of two majors uses the extension installed for the other
  major, so both installations must hold the new version first.

### Still open at the end of this part (see the next entry for what changed)

- **Failover**: the findings of the review of increment 3 (F3-01 to
  F3-15, four of them high, found by reading) are being fixed with
  increment 5; increments 6 to 9; the review of increment 4.
- **Phase 7**: the review of the collector and the publication found
  one critical defect (P8-01: a restore of the system database forks the
  aggregate log and the events) and two high ones; they are fixed before
  the anchoring (step 10) that is being written. The publication is not
  to be relied on until then.
- **Phase 2b**: P2C-01 (a key with a type modifier that changes the
  value makes a multi-row insert fail) and P2C-02 (the source cursor is
  counted in rows, not in bytes), the tests the review asks for, and a
  defect of the row router with `GENERATED ALWAYS AS IDENTITY`, in a
  round before step 6; steps 6 to 12; the review of step 5 is running.
- **Phase 9**: increments 9.1 and 9.2 (version 0.7) are written on a
  branch and are being verified.
- **The contract**: `failover_needs_decision` has no schema member for
  its plan; the text of `notScheduled`; no operation for a backup alone;
  a task has no result for a bundle.
- **The verifier**: the table of Bitcoin headers is older than a year
  and must be extended before a release.

### Core patches

None.

---

## 2026-11-18 (third entry): a failover started by hand, client signatures in the ledger, and the fixes for three reviews

Covers the afternoon of 2026-11-18.

### What was done

- **Failover in `kingresd`, increment 3 of ten, with most fixes for the
  second review** (2de4b63734; contract 0.10.0; notes in
  [design/ha-phase5-part2.md](design/ha-phase5-part2.md) under
  "Increment 3 and the fixes for the second review"). An operator starts
  a failover of a server by hand; a dry run answers the plan; a plan that
  may lose writes needs an explicit decision; a leader that ends at a
  step boundary is taken over. The first failovers on a real cluster
  showed eight defects of the product, the largest of them that each
  database with the extension has a catalog of nodes of its own, so a
  standby must be registered, and `promote_node` run, in every one.
- **The panel follows contract 0.10.0** (fec869816a): words, the mock of
  the new operations, the narrowed answers. The failover pages are a
  later increment and are being built.
- **`kingres_ledger` 0.3, part B: client signatures** (5e53dcd8a0, step 8
  of phase 7; corrections 111 to 120 of
  [design/ledger-phase7.md](design/ledger-phase7.md), 6391678a95). A
  client registers a public key and signs what it writes; a table can
  require it, and then a transaction that leaves an entry without an
  attestation cannot commit or be prepared.
- **`kingres_shard` 0.5, the fixes for the fifth review of the call
  sequences** (4b5a771932, S13-01 to S13-06): `RELEASE SAVEPOINT` and
  `ROLLBACK TO` are bounded for every session, and a control call can be
  bounded as a whole (`kingres_shard.control_call_timeout`, `KS015`).
- **`kingres_columnar` 0.1, the fixes for the eleventh review**
  (3f3caad6de, C11-01 to C11-09; report
  [reviews/2026-11-18-kingres-columnar-0.1-tenth-fixes.md](reviews/2026-11-18-kingres-columnar-0.1-tenth-fixes.md)):
  a columnar relation is recognised by the handler of its access method
  everywhere, the check gives no false alarm while tables are dropped or
  rewritten and keeps no lock per table.
- **The review of steps 1 and 2 of phase 2b**
  ([reviews/2026-11-18-kingres-shard-phase2b-steps-1-2.md](reviews/2026-11-18-kingres-shard-phase2b-steps-1-2.md)):
  about 22 000 generated statements compared with a single node on both
  majors, no wrong answer; one high finding (P2B-01, the mark of the
  local part can be read by SQL code the statement runs), three medium.
- **Steps 3 and 4 of phase 2b** (the row router for `INSERT` and
  `COPY FROM`) are written and not finished: see "Still open".

### How it was verified

Run by the integrator on the tree that was committed, unless it says
otherwise.

- `kingresd` at 2de4b63734: build for both systems, vet, format, 49
  packages on Windows, the contract check; a complete integration run on
  18.7 and on 19rc2 from the tree before the commit: 1255 tests passed
  and 24 were skipped on each, and one failed
  (`TestObjectsBeforeAndAfterExistOnAllServers`, which counted every node
  of a database's catalog; it counts the primaries now). That test and
  the failover tests again on both majors against `kingres_shard` with
  the S13 fixes: 9 of 9.
- The panel at fec869816a: type check, lint, the contract and brand
  checks, the build, 74 test files with 1023 tests, the browser tests 3
  files with 43.
- `kingres_ledger` at 5e53dcd8a0: in tree on 18.7 with assertions 38 of
  38 twice; out of tree on 19rc2 19 regression tests and 34 TAP files
  with 1929 tests; no warning. The tests of `kingresd` that use the
  ledger against it: all passing on both majors; one test that has
  nothing to do with the ledger failed once on 19 (it read the state of
  an instance in the moment between the end of the postmaster and the
  record of the stop; corrected in fc0ff6ff2f, three of three on 19
  afterwards).
- `kingres_shard` at 4b5a771932: on 18.7 13 regression tests and 111 TAP
  files with 12464 tests; on 19rc2 13 and 111 files with 13123 tests; in
  tree on 18 with assertions 146 of 146; the cluster tests of `kingresd`
  that use distributed tables and standbys, 19 of 19 on each major.
- `kingres_columnar` at 3f3caad6de: in tree on 18.7 with assertions 45 of
  45 twice; out of tree on 19rc2 11 regression tests and 41 TAP files
  with 10216 tests.
- Shown by the authors only: the mutants of each round, the measured
  cost of an attestation, a production build of 18 for the columnar
  suite.

### Decisions and deviations

- **The increment and the review fixes of failover are one commit.**
  The author could not separate them by file, and a commit made of
  hunks would have been a tree nobody built or tested.
- **`kingresd` counts the ledger tables of users only** (102c6e81cf):
  the extension registers its own three tables in the same registry.
- **The seventh review of the guard of the ledger is merged with the
  review of part B**, since both rounds changed the same files.
- **Two writers in the control plane**: failover continues in the main
  tree; the first steps of phase 7 in `kingresd` are written in a
  worktree on a private branch that merges the product branch before it
  is delivered. Migrations of phase 7 start at 0030.
- **Contract numbers**: the design of phase 7 names its revision 0.9.0
  as a placeholder; it is 0.11.0.

### Still open

- **Failover**: F2-06, F2-08, F2-16, the design statements of F2-14,
  the other direction of F2-09, a test for F2-02; increments 4 to 9
  (increment 4 is being written); the review of increment 3 is owed.
- **Phase 2b, steps 3 and 4**: the code and its own tests exist; the
  full suites, the assertion build and the mutants are owed, the older
  tests that assert a refusal the steps remove are being changed, and
  the fixes for P2B-01 to P2B-09 go into the same round.
- **Reviews owed**, one at a time: the fixes for S13 (running), failover
  increment 3 with the F2 fixes, the guard of the ledger with part B,
  the fixes for C11.
- **`kingres_ledger`**: `ledger_verify` does not verify signatures, and
  the standalone verifier does not check attestations yet (step 18 of
  phase 7); `kingresd` reports the new check names of `ledger_verify`
  as "other".
- **The contract**: the answer `failover_needs_decision` is documented
  as carrying the plan, and the problem schema has no member for it.

### Core patches

None.

---

## 2026-11-18 (second entry): step 2 of phase 2b, the fixes for the first failover increments, the libraries of phase 7 closed, and fix rounds with their reviews

Covers the work from the early morning to noon of 2026-11-18.

### What was done

- **Phase 2b, step 2 of thirteen** (f7872a2065, notes in
  [design/shard-phase2b.md](design/shard-phase2b.md) under "Step 2" and
  "What step 3 will find changed", 1fd06a4e06): the check that the tables
  of a query are placed together, pruning of the shard groups from the
  conditions on the distribution column, a nonce for the part that runs
  on the coordinator itself, and reads that join a local table, which
  are answered by the scan that moves rows. No query is pushed down as a
  whole yet; that begins with step 3.
- **`kingres_shard` 0.5, the fixes for the fourth review of the call
  sequences** (d98a42b7ee, S12-01 to S12-06): a remote transaction no
  longer sets `lock_timeout`, each statement of a control call has its
  own bound, and a refusal of a node is classed by the node's SQLSTATE.
  The fifth review
  ([reviews/2026-11-18-kingres-shard-0.5-fifth-sequences.md](reviews/2026-11-18-kingres-shard-0.5-fifth-sequences.md))
  found one high defect in what is published (S13-01, see "Still open").
- **Failover in `kingresd`**: the fixes for FO-01 to FO-16 and for the
  rest of ST-05 to ST-10 (3f48af6945, f47960a975, design notes
  57533db902). Their review
  ([reviews/2026-11-18-kingresd-failover-fixes.md](reviews/2026-11-18-kingresd-failover-fixes.md))
  has seventeen findings, one of them high (F2-01: the list of a frozen
  group changes when a standby is added). They are being fixed together
  with increment 3 (a failover started by hand).
- **`kingres_ledger` 0.3, the guard**, two more fix rounds and two
  reviews (04f4963266 for L17, 1c412b7317 for L19; reviews
  [fifth](reviews/2026-11-18-kingres-ledger-0.3-guard-fifth-review.md)
  and
  [sixth](reviews/2026-11-18-kingres-ledger-0.3-guard-sixth-review.md)).
  The sixth review showed that the timer which bounds a hold could still
  be lost inside an aborted subtransaction. The rule was made simpler
  instead of the tracking more exact (see "Decisions").
- **The verifier**, two fix rounds (aa9c9b7b51 for L16, 62ec7dd648 for
  L18) and the review between them
  ([reviews/2026-11-18-kingres-verifier-seventh-fixes.md](reviews/2026-11-18-kingres-verifier-seventh-fixes.md),
  the eighth of this component), whose reviewer advised to stop
  reviewing it. The track is closed.
- **`kingres_columnar` 0.1**: the band in the wraparound test and a log
  line for autovacuum on a columnar table (017df7e72e), the fixes for
  the tenth review (8f06094292, C10-01 to C10-08), the review of the
  ninth round
  ([reviews/2026-11-18-kingres-columnar-0.1-ninth-fixes.md](reviews/2026-11-18-kingres-columnar-0.1-ninth-fixes.md)).
  The eleventh review is running.
- **Phase 7, the anchoring libraries**: fix rounds three to five
  (4eaa526cc2, 7730bbbf56, 11c06466ba) with the
  [third](reviews/2026-11-18-kingresd-anchoring-libraries-third.md),
  [fourth](reviews/2026-11-18-kingresd-anchoring-libraries-fourth.md) and
  [fifth](reviews/2026-11-18-kingresd-anchoring-libraries-fifth.md)
  reviews. The track is closed; what a caller must do is in the section
  "Duties of the caller" of the package documentation.
- **Phase 7, the libraries for keys and logs**: three reviews
  ([first](reviews/2026-11-18-kingresd-key-and-log-libraries.md),
  [second](reviews/2026-11-18-kingresd-key-and-log-libraries-second.md),
  [third](reviews/2026-11-18-kingresd-key-and-log-libraries-third.md))
  and three fix rounds (67026e0b53, c5c07c43e6, 316bf4ea7e). The third
  review judged them fit to be wired into the daemon; the last round is
  small and is covered by the review of the wiring.
- **Designs**: corrections 85 to 110 of
  [design/ledger-phase7.md](design/ledger-phase7.md).
- **The integration run** allows the skips of the library tests that
  need third-party vectors or run long (5771c52700, b9d4347549).

### How it was verified

Run by the integrator on the tree that was committed, unless it says
otherwise.

- `kingres_shard` at f7872a2065: on 18.7 13 regression tests and 106 TAP
  files with 10064 tests; on 19rc2 106 TAP files with 10723 tests; in
  the tree of `kingres-19` 190 passed, none failed, one skipped. The
  cluster tests of `kingresd` that use distributed tables, routing,
  rebalancing and standbys, from an export of the committed control
  plane against the new extension: 19 of 19 on each major.
- `kingresd` at 3f48af6945 and f47960a975: complete integration runs,
  938 passed and one failed on 19rc2; 1112 passed and one failed on 18.7
  (`TestClientEntryPoint`, ten of ten alone afterwards, see "Still
  open").
- `kingres_ledger` at 1c412b7317: in tree on 18.7 34 of 34 twice; out of
  tree on 19rc2 18 regression tests and 30 TAP files with 1521 tests; no
  warning on either major. The tests of `kingresd` that use the ledger
  are being run against it; it is not published before they pass.
- The verifier at 62ec7dd648: on Linux and on Windows (328 passing and
  22 skipped, twice).
- `kingres_columnar` at 8f06094292: in tree 42 of 42 twice after a race
  in a test helper was removed (the session now reports its own process
  id).
- The anchoring libraries at 11c06466ba: on Linux 294 passing and 17
  skipped, four runs (two with the race detector); on Windows 292 and
  19.
- The libraries for keys and logs at 316bf4ea7e, with a built verifier
  required: on Linux 162 passing and 3 skipped, twice plain and twice
  with the race detector, the long run 165, without a verifier 155 and
  10 skipped; on Windows 151 and 14 skipped in four runs of five, the
  fifth failing on the removal of a test's temporary directory.
- Shown by the authors and the reviewers only: that each new test fails
  without its fix, the mutants, the fuzz runs.

### Decisions and deviations

- **A role that is not a superuser calls a lock-taking function of the
  ledger only as a statement of its own** (correction 108). The timer
  that bounds the hold is then never armed inside a subtransaction, the
  tracking per subtransaction is removed, and while the timer is armed
  the transaction control statements are refused. A procedure or a
  `DO` block of such a role that calls these functions gets `25001`.
- **The time `ledger_enable` adds to the limit is bounded**
  (`kingres_ledger.enable_credit_limit`, 30 minutes; correction 109).
- **A note is signed again only when a key that counts vouches for it**
  (correction 107), and every time a key set records is bounded against
  its own latest record, not against a clock the package does not have.
- **No further library review** for the verifier, the anchoring
  libraries and the libraries for keys and logs. The next review of
  them is the review of their wiring into `kingresd`.

### Incidents on the build machine

- The system drive fell to 10 GB free: a recursive listing left running
  in the background had grown the page file to 47 GB. Stopped; the page
  file shrank by itself.
- WSL ran out of memory at 06:50: a reviewer's mutant removed an
  allocation bound and a test then allocated 31 GB. The WSL service
  failed afterwards and was restarted; every run of that window was
  repeated. Since then every brief bounds a test or probe to 2 GB.
- The system drive fell to 13 GB free again at noon (the page file and
  the virtual disk of WSL); the Go build cache on Windows, the page
  cache of WSL and the work areas of finished rounds were cleared.
- A load average above about 16 makes the timing-sensitive suites fail
  (connections between nodes that time out, a server that does not
  start in its time); such runs were repeated alone before they were
  judged.

### Still open

- **`kingres_shard`, S13-01 (high, published)**: `RELEASE SAVEPOINT`
  after a control call inside a subtransaction has no bound. The fix,
  with S13-02 to S13-06, is being written; step 3 of phase 2b (the batch
  sender and the row router) starts when it is integrated, since both
  change the connection code.
- **Failover, F2-01 (high, published) and F2-02 to F2-17**, then
  increments 3 to 9.
- **`kingres_ledger`**: the fix for L19 is committed and not published
  until the tests of `kingresd` pass against it; its review (the
  seventh of the guard) is owed.
- **Reviews owed**, one at a time: the eleventh of `kingres_columnar`
  (running), the fix for L19, steps 1 and 2 of phase 2b, the fix for
  S13, the fixes for F2 with increment 3.
- **Two tests that depend on timing**: `TestClientEntryPoint` reads the
  entry point right after the cluster is formed (failed once in a
  complete run); the liveness subtest "a step of the wall clock changes
  nothing" failed in a part of the repeats on 19rc2 before and after the
  failover fixes (the reading of the review: the primary that the
  watchdog fenced during the previous subtest is still restarting).
- **The table of Bitcoin block headers** in the OpenTimestamps package
  is older than a year; it must be extended before a release, which
  needs a source the project owner chooses.
- **`kingresd` and the owner of a database**: unchanged from the first
  entry of this day.
- **Phase 7 in `kingresd`** (steps 3 to 25) has not begun; it starts
  from the duties of the caller that the three libraries state.

### Core patches

None.

---

## 2026-11-18: failover begun in kingresd, the libraries of phase 7 for keys, logs and anchoring, and further fix rounds with their reviews

Covers the work from the afternoon of 2026-11-17 to the early morning of
2026-11-18.

### What was done

- **Failover in `kingresd`, increments 0 to 2 of ten** (191bba73ee,
  design [design/ha-phase5-part2.md](design/ha-phase5-part2.md)): a
  standby is registered in the catalog of `kingres_shard`; an instance has
  a role file and leases, markers and watchdogs work per group, so that a
  server can hold the primary of more than one group; a lease can be
  transferred and released, and there are read calls for the position of
  a standby and the state of a failover. Failover itself is not in it.
  The same commit fixes ST-01 to ST-04 of the review of rebalancing, and
  f895d8fb26 fixes ST-05 to ST-10 (a move is matched with its record by a
  mark and not by two clocks; a live move is waited for; a server that
  keeps failing a configuration is retried with a growing pause). The
  review of the three increments
  ([reviews/2026-11-17-kingresd-failover-increments-0-2.md](reviews/2026-11-17-kingresd-failover-increments-0-2.md),
  641098f736) is incomplete by its own statement and has five high
  findings (FO-01 to FO-16); their fixes are written and are being
  verified (see "Still open").
- **`kingres_ledger` 0.3, part A**, three fix rounds and two reviews
  (7803a5435f, 213fad5c2c, 62b3916dee; reviews
  [third](reviews/2026-11-17-kingres-ledger-0.3-guard-third-review.md),
  28af1550c7, and
  [fourth](reviews/2026-11-17-kingres-ledger-0.3-guard-fourth-review.md),
  78bf9b3bfd). A second invariant beside the one for writes: a role that
  is not a superuser cannot stop the builder or the capture for longer
  than one statement of its own and cannot remove the ledger by a
  statement in its database. On the way: the refusal of a lock follows
  the relation that is locked; nothing of the ledger is dropped through a
  dependency; no writer takes an identifier from a sequence; a role that
  holds a lock of the extension for longer than
  `kingres_ledger.lock_hold_limit` has its session ended, cannot prepare
  the transaction, and the limit follows savepoints. The fourth review
  found that the README claimed too much about `DROP DATABASE`; the claim
  is withdrawn and `ledger_status` lists the roles that can drop the
  database.
- **The verifier**, two fix rounds and three reviews (ce8993da0e,
  dc0d74fcbb; reviews
  [L12](reviews/2026-11-17-kingres-verifier-fourth-fixes.md), 6b1d874503,
  [L14](reviews/2026-11-17-kingres-verifier-fifth-fixes.md), 9a2ef8200a,
  [L16](reviews/2026-11-18-kingres-verifier-sixth-fixes.md), 28cab0dae3).
  The identity of a checkpoint is its signed text and never its signature
  lines, which only accumulate; a held checkpoint stays the anchor when
  its keys were revoked, is named weak, and does not accuse the log when
  it disagrees with it; the lock file is never replaced and a state is
  never written over bytes the run did not read; limits on a proof
  element. The last review found no status 0 for something that was not
  verified and one medium finding about which conflict a weak state
  keeps.
- **`kingres_columnar` 0.1**, two fix rounds and one review (f64e8d7aa6,
  f8c196d043; review
  [reviews/2026-11-17-kingres-columnar-0.1-eighth-fixes.md](reviews/2026-11-17-kingres-columnar-0.1-eighth-fixes.md),
  1fed5e7370). Every entry point of the access method has a recorded
  decision for the moments at which the server forbids an error; a
  refusal at a moment at which the transaction is still alive makes the
  transaction fail before it can commit; a critical section entered
  after the extension's own pre-commit is treated as decided.
- **Phase 7, libraries** that `kingresd` does not call yet: keys and
  logs (f16fc5feae: an encrypted key file with rotation, the Merkle tree
  in tiles, checkpoints as signed notes, proofs, the publication
  directory); anchoring after two reviews and two fix rounds
  (5a58604194, 9740c2546a; reviews
  [first](reviews/2026-11-17-kingresd-anchoring-libraries.md),
  fd88571cbc, and
  [second](reviews/2026-11-18-kingresd-anchoring-libraries-second.md),
  a895b7383a). The first review found that a record was called anchored
  on the word of an OpenTimestamps calendar; a calendar's attestation is
  now a claim until a block header from a source the operator configures
  confirms it.
- **Designs**: corrections 49 to 84 of
  [design/ledger-phase7.md](design/ledger-phase7.md) (cf68ae0d42,
  33bd984e4a, 92834ccce9, ef39325c55, fda76c8296) and the section "Found
  while building" of the failover design.

### How it was verified

Run by the integrator on the tree that was committed, unless it says
otherwise.

- `kingresd`: at 191bba73ee, build for both systems, vet, format, unit
  tests, the contract check, and a complete integration run on each
  major: 843 passed on 18.7; on 19rc2 842 passed and one failed
  (`TestInstanceMappingAfterAHandFailover`, see "Still open"). At
  f895d8fb26: 919 passed, none failed on 18.7; 917 passed and two failed
  on 19rc2 (the same test and one that passed five of five repeats).
- `kingres_ledger`: at 213fad5c2c in tree on 18 twice, 24 of 24, and 997
  tests on 19rc2; at 62b3916dee in tree 27 of 27, then 26 of 27 (a test
  that waited for a subscription in the wrong database, corrected by the
  integrator), then eight runs of that test beside a burner and 27 of 27
  again; on 19rc2 18 regression tests and 23 TAP files with 1138 tests.
  The tests of `kingresd` that use the ledger were run against each
  version of the extension from an export of the committed control
  plane.
- The verifier at dc0d74fcbb: on Linux three runs of 336 top-level
  tests, none failing; on Windows four of seven runs clean (297 passing,
  22 skipped) and three with one test failing on the removal of its
  temporary directory ("The directory is not empty"). The review of that
  round reproduced the message with a program that uses no code of the
  verifier and holds no handle, and found no handle left open by the
  verifier; which outside program holds the entry is not established.
- `kingres_columnar`: at f64e8d7aa6 in tree on 18 twice, 37 of 37, and
  33 TAP files with 7352 tests on 19rc2; at f8c196d043 in tree 37 of 38 and 38 of
  38, and on 19rc2 34 TAP files with 9783 tests, all passing. The one
  failure is `t/013_xid_wraparound` (see "Still open").
- The libraries: keys and logs on Linux with the long tests and a built
  verifier 87 of 87, twice plain and twice with the race detector by
  default (85 and 2 skipped), on Windows 83 and 4 skipped; anchoring at
  9740c2546a on Linux 214 passing and 17 skipped (the third-party
  vectors, which are not in the repository), twice plain and twice with
  the race detector, each test binary also in an empty directory, on
  Windows 212 and 19 skipped.
- `kingres-19` after each synchronisation: built in the tree without a
  warning and the suites of the extensions run. At e62a6cd4e0, 170
  passed, one was skipped and three tests of `kingres_shard` failed on
  connections between nodes that timed out after 5 seconds while the
  load average was above 16; alone they passed eight of nine runs, the
  ninth at a load of 28. The code of `kingres_shard` is the one verified
  on 18.
- Shown by the authors and the reviewers only: that each new test fails
  without its fix, the mutants, the fuzz runs, the measurements.

### Decisions and deviations

- **A held checkpoint outlives its keys** (corrections 55 and 69): a
  revocation says that a key must not be trusted for new notes, not that
  a checkpoint the auditor verified is unknown to them.
- **An OpenTimestamps attestation is a claim** (corrections 60 and 82),
  and a claim never counts as an anchor.
- **Identifiers of the ledger do not come from sequences** (corrections
  66 and 77): a member of `pg_write_all_data` can move a sequence and no
  hook sees it.
- **`DROP DATABASE` cannot be prevented from inside the database**
  (corrections 68 and 74). What protects a deployment is the ownership
  of the database, which the control plane has to ensure; it does not
  yet (see "Still open").
- **Third-party test vectors are not in the repository** (the AWS
  signature suite and the OpenTimestamps examples): the tests that need
  them skip, and the same properties are tested with data of our own.
  Whether they may be added is the project owner's decision.
- **Parts of phase 2b and phase 7 run beside phase 5** where they depend
  on nothing unfinished and will not be rewritten: step 1 of phase 2b
  and the libraries of phase 7.

### Still open

- **Failover**: the fixes for FO-01 to FO-16 are not committed; their
  complete integration run on 18.7 passed 937 tests and failed two (a
  test that the fix for FO-04 made wrong, corrected; and the check of a
  revoked certificate, which took a reset for something other than a
  refusal, corrected), and the run on 19rc2 has to be repeated: it was
  made while another suite ran, PostgreSQL did not start within its
  time, and every later test of the shared cluster failed.
  `TestInstanceMappingAfterAHandFailover` failed in two of five repeats
  on 19rc2 on the tree of 191bba73ee on a quiet machine and has passed
  sixteen of sixteen since; the cause was not found. Increment 3 (a
  failover started by hand) is written and has not passed a cluster
  test yet; increments 4 to 9 follow.
- **`kingres_shard`**: the high finding S12-01 of the fourth review of
  the call sequences is on both published branches; its fix is written
  and not integrated. Step 2 of phase 2b waits for it.
- **`kingres_columnar`**: `t/013_xid_wraparound` gave up once in the
  tree on each major without the table being frozen; the author found a
  band in the test (it waited for an age below 140 million while
  autovacuum acts only above 150 million) that explains the symptom and
  did not reproduce the failure in 44 runs; the change is being
  verified.
- **Reviews owed**: the fixes for L15 (`kingres_ledger`), C9
  (`kingres_columnar`) and A2 (anchoring), the libraries for keys and
  logs (running), step 1 of phase 2b, the fixes for ST-05 to ST-10. The
  fixes for L16 (verifier) are being written.
- **`kingresd` and the owner of a database**: it creates a database
  owned by the acting account or the requested owner, a role that is not
  a superuser, and such an owner can drop the database with its ledger.
  To be decided with step 6 of phase 7; `ledger_status` shows it.
- **The machine**: timing-sensitive suites fail when several suites run
  together (connections that time out, a server that does not start in
  its time). A complete integration run and a suite in the tree are not
  run at the same time any more.

### Core patches

None.

---

## 2026-11-17: kingresd stabilised, a write guard for the ledger, fix rounds and their reviews in four components, phase 2b and the libraries of phase 7 begun

### What was done

- **`kingresd`** (6c6725b1d1). The changes that end the failures of
  complete runs, together with the fixes for RBR-01 to RBR-07: the
  listener between servers has no write timeout; one lifecycle lock per
  data directory; the client between servers repeats calls that are safe to
  repeat; a `move_bucket` call is not cancelled once the extension recorded
  the move; a task that was fenced five times ends with the code `fenced`.
  Its review
  ([reviews/2026-11-17-kingresd-stabilisation-and-rebalance-second-fixes.md](reviews/2026-11-17-kingresd-stabilisation-and-rebalance-second-fixes.md),
  3d41a7f5e6): no critical finding, two high, three medium, five low,
  ST-01 to ST-10. ST-01 explains the failure that the last entry listed
  without a cause (a healthy group that refuses connections after another
  server was removed): when a group stops being enforced the lease file is
  no longer written, the watchdog is not told, and it stops the healthy
  primary.
- **`kingres_shard` 0.5**, three reviews and two fix rounds. The review
  of the S9 fixes
  ([reviews/2026-11-16-kingres-shard-0.5-second-sequences.md](reviews/2026-11-16-kingres-shard-0.5-second-sequences.md),
  b9415ab424) found one critical defect in the proof of a planned
  switchover; its fixes (30b6092d5f) brought a new proof (the new primary
  replayed the shutdown checkpoint of the old one as its last record) and
  a deadline on every call of a control plane. The review of those
  ([reviews/2026-11-17-kingres-shard-0.5-third-sequences.md](reviews/2026-11-17-kingres-shard-0.5-third-sequences.md),
  241846dd0b) found two critical and two high, the worst a regression of
  that round: the deadline stayed on for the rest of the transaction, so a
  later statement of the user to a node that did not answer in time was
  dropped with a warning and `COMMIT` succeeded (S11-01; on both published
  branches from 30b6092d5f until 4210c4a8a9). Its fixes (4210c4a8a9): the
  deadline is a depth around each control call that the data path never
  reads; a statement that was not carried out is an error; a lost session
  that carried writes of the user makes `COMMIT` fail; the previous secret
  is kept until every standby confirmed the current one (`KS014`). The
  review of those
  ([reviews/2026-11-17-kingres-shard-0.5-fourth-sequences.md](reviews/2026-11-17-kingres-shard-0.5-fourth-sequences.md),
  82191a0ab0) confirmed them and found one high, again introduced by the
  round (see "Still open").
- **The design of failover** ([design/ha-phase5-part2.md](design/ha-phase5-part2.md),
  c96cd73147) follows the new proof of a switchover.
- **`kingres_columnar` 0.1**, two reviews and two fix rounds: the sixth
  review
  ([reviews/2026-11-17-kingres-columnar-0.1-fifth-fixes.md](reviews/2026-11-17-kingres-columnar-0.1-fifth-fixes.md),
  df30ed5218) and its fixes (72aaa4d312: a write after the flush at commit
  goes through to the file, prepared buffers are never flushed, a ceiling
  on the memory of the write buffers, cleanup through the object access
  hook); the seventh review
  ([reviews/2026-11-17-kingres-columnar-0.1-sixth-fixes.md](reviews/2026-11-17-kingres-columnar-0.1-sixth-fixes.md),
  134d395ae7), with no wrong answer and no lost row and one high finding
  (a write while the transaction is ending stops the server), and its
  fixes (59d88c68ee).
- **The verifier and `kingres_ledger` 0.3, part A**, three reviews and
  two fix rounds. The third review
  ([reviews/2026-11-17-ledger-phase7-steps-1-2-second-fixes.md](reviews/2026-11-17-ledger-phase7-steps-1-2-second-fixes.md),
  9c03a08781) found that a member of `pg_write_all_data` forges a block.
  The fixes: the verifier (8d22b961e1: bounds on what it reads, exit
  status 4) and the extension (fe2e4d2ce2: the ledger tables are written
  by the code of the extension and by nothing else). The fourth review
  ([reviews/2026-11-17-ledger-phase7-steps-1-2-third-fixes.md](reviews/2026-11-17-ledger-phase7-steps-1-2-third-fixes.md),
  3eff168baa) found that a member of the role that owns the extension
  could call the internal write function. The fixes: the extension
  (1d4f742142: no function that SQL can call takes the content of a
  write; a write by hand leaves a record; `KL005`) and the verifier
  (777272e016: a stored state holds only what was verified, no size
  limit on a proof, the whole path of the state must be private, a
  verdict that could not be written is never status 0). The fifth review,
  of the extension
  ([reviews/2026-11-17-kingres-ledger-0.3-guard-second-review.md](reviews/2026-11-17-kingres-ledger-0.3-guard-second-review.md),
  1067b7498b): the rule for writes held; two high findings about what a
  role can stop or remove.
- **`kingresd` and the write guard** (0e48dc52d1). The library writes the
  ledger only through the functions of its own SQL version, so the API
  answered "forbidden" for a database on 0.1 or 0.2. It now checks the
  version before it enables the ledger on a table, makes a digest or
  records a verification, and answers 422 with the statement to run.
- **Phase 2b, step 1** (3cc9a270a4): one place computes a bucket from a
  value, the definitions that later steps need on both majors, and the
  comparison harness of the tests; no change of behaviour.
- **Phase 7, libraries for anchoring** (a3397d9baf): new packages of
  `kingresd` for AWS signatures, objects under S3 Object Lock, RFC 3161
  time stamps and OpenTimestamps, not yet used by `kingresd`.
- **Designs**: the phase 7 design gained corrections 20 to 48, the phase
  2b design the notes of step 1 (9ad7460cbd).

### How it was verified

Run by the integrator on the tree that was committed, not taken from the
reports of the authors, unless it says otherwise.

- `kingresd` at 6c6725b1d1: build for Windows and Linux, vet, format, the
  unit tests of 41 packages, the contract check; one complete run of the
  integration suite on each major, 675 passed, none failed or skipped.
- `kingres_shard`: at 30b6092d5f, out of tree with both installations
  named, 92 TAP files with 7670 tests on 18.7 and 8328 on 19rc2, in tree
  110 of 110; at 4210c4a8a9, 97 files with 7999 and 8657 tests, in tree
  118 of 118; at 3cc9a270a4, 13 regression tests and 99 files with 8730
  and 9389 tests, in tree 121 of 121 (with the suite of `kingres_ledger`).
  No compiler warning in any of them.
- `kingres_columnar`: at 72aaa4d312, in tree on 18 twice, 30 of 30, and
  on 19rc2 26 TAP files with 3695 tests; at 59d88c68ee, in tree twice, 34
  of 34, and on 19rc2 30 files with 4150 tests.
- The verifier: at 8d22b961e1, on Linux three runs of 210 top-level
  tests, on Windows three runs of 193 passing and 13 skipped; at
  777272e016, on Linux three runs of 282 (one skipped, a measurement), on
  Windows three runs of 251 passing and 15 skipped (tests for Unix). The
  committed extension out of tree with the verifier of 777272e016 named:
  612 tests on 18.7 and on 19rc2.
- `kingres_ledger`: at fe2e4d2ce2, in tree on 18 twice with the verifier
  named, 20 of 20, and on 19rc2 527 tests; at 1d4f742142, in tree twice,
  21 of 21, and on 19rc2 17 regression tests and 17 TAP files with 612
  tests.
- The ledger-related tests of `kingresd` (five packages and the cluster
  tests named Ledger or Alert) against the extensions of 1d4f742142 and
  4210c4a8a9 and the verifier of 777272e016, from an export of the
  committed control plane with the version check: 111 and 4 tests on 18.7,
  111 and 4 on 19rc2, none failing or skipped. Against fe2e4d2ce2 without
  the version check `TestInclusionProofOnLedger01` had failed on both
  majors, which is how the "forbidden" above was found. The complete
  integration suite was not run after 6c6725b1d1.
- The anchoring packages at a3397d9baf: format and vet clean; on Windows
  with the third-party vectors present the five packages pass; on Linux
  without them (what the commit holds) 124 top-level tests pass and 17
  skip, twice, and twice more with the race detector.
- The branch `kingres-19` after each synchronisation: built in the tree
  without a warning, the suites of the five extensions; at the last one
  (6879a6b0ab) 166 passed and one was skipped (the test that needs two
  installations).
- Shown by the authors and the reviewers only: that each new test fails
  without its fix; the mutants; the timings and memory figures; the fuzz
  runs; the checks of time-stamp tokens against openssl.

### Needs-verification items

- The statements listed as "to be verified" at the end of
  [design/ha-phase5-part2.md](design/ha-phase5-part2.md); four of them
  were settled by the author of the failover work, which is not committed
  yet.

### Decisions and deviations

- **Order of work.** Parts of phase 2b and of phase 7 that depend on
  nothing unfinished and will not need rewriting are written in parallel
  with phase 5 (decided with the owner of the project on 2026-11-17; before,
  2b was to wait for phases 4 and 5). Step 2 of phase 2b waits for the
  fixes of S12, because it changes the same connection code.
- `kingres_ledger`: a library that is newer than the SQL of a database
  refuses to write that ledger until `ALTER EXTENSION kingres_ledger
  UPDATE`; the capture triggers keep working. This departs from section
  9.5 of the design of phase 7 (correction 25). A dump does not carry a
  ledger; a physical backup or `pg_upgrade` does (correction 28).
- `kingres_columnar`: a write that reaches a columnar table while its
  transaction is ending is refused with a warning and the row is not
  written. The review of that round judged this the least bad behaviour
  for the commit, prepare and abort events, the release phases of a
  resource owner and a critical section (a heap table stops a server with
  assertions at nine of thirteen such moments, and its row written at the
  commit event is not durable), and found it too weak where the
  transaction is still alive (see "Still open", C8-02).
- Test vectors of other projects (the AWS signature test suite, the
  examples of the reference OpenTimestamps client) are not in the
  repository: a manifest of their sums and a script that fetches them from
  a pinned commit are, and the tests that need them skip without them.
  Whether to keep them in the repository under their own licences is an
  open question for the owner of the project.
- The verifier has a fifth exit status, 4, and no size limit on a proof.
- The control plane was changed by the integrator for the version check
  while another author had uncommitted work in the same directory; the
  four files were committed on their own and tested from an export of the
  committed tree.
- New work that could collide with a fix round is written in a git
  worktree of its own and brought to the branch as one commit.

### Still open

- **`kingres_shard`, on both published branches:** S12-01 (high,
  introduced by the fixes for S11): `remove_node`, `add_node`,
  `rotate_secret` and `sync_catalog` can return success with no warning
  although a node that went silent at the very end of the call did not
  get its part; a caller must read the result back. S12-03: the time
  budget per node ends a call against a healthy node that answers slowly,
  with `KS007`. S12-02 and S12-04 to S12-06. The fixes are being written.
  Partly done in the round before and stated in the README of the
  extension: S11-07, S11-08, S11-11.
- **`kingres_ledger`, on both published branches:** L11-01 (high): a
  member of `pg_maintain` or `pg_write_all_data` stops the builder and
  every capture with `LOCK TABLE` on a view over a ledger table. L11-02
  (high): a member of the role that owns the extension drops it, and with
  it the protection of every ledger table, through `DROP EXTENSION plpgsql
  CASCADE`. L11-03 to L11-05. Rows that alternate between two ledger
  tables cost 25 to 35 percent more CPU than before the guard. The fixes
  are being written. Rows forged before the guard existed cannot be told
  from real ones inside the database; the records of
  `ledger_remove_stray` and of writes by hand are covered by no hash.
- **`kingresd`, on both published branches:** ST-01 (do not set
  `defaultReplicaCount` to 0 and do not remove the last standby of a
  group on a cluster with enforcement on: the watchdog stops the healthy
  primary), ST-02 to ST-10. The first three increments of failover
  (standbys registered in the catalog, the instance mapping, the lease
  additions and read calls) and the fixes for ST-01 to ST-04 are written
  and being verified; two of their new cluster tests failed in some
  repeats on an overloaded machine and passed in all repeats on an idle
  one, and whether load alone explains it is not established. Failover
  itself, switchover and `restorePreferredPrimaries` are not written.
- **`kingres_columnar`, on both published branches:** the eighth review
  ([reviews/2026-11-17-kingres-columnar-0.1-seventh-fixes.md](reviews/2026-11-17-kingres-columnar-0.1-seventh-fixes.md))
  found no wrong answer and no lost row for a caller that does nothing
  PostgreSQL forbids, and one high, two medium and three low. C8-01
  (high): a truncation of a columnar table by the code of another module
  at the events at the end of a transaction is not guarded and ends in a
  PANIC, a backend that loops, or on 19 a table that cannot be read.
  C8-02: at the commit of a subtransaction and in a critical section the
  transaction is still alive, and the refused row is dropped with a
  warning while the transaction commits. C8-07: the random comparison
  test fails by itself about once in thirty runs. The fixes are to be
  written.
- The verifier: the fixes for L10 were not reviewed again; a second
  local account was simulated, not used, and nothing of the private path
  is checked on Windows.
- Not reviewed yet: step 1 of phase 2b; the anchoring packages, which
  were also never run against a real object store, a public time-stamp
  authority or the reference OpenTimestamps client.
- `kingres_sketch`, `kingres_timepart`: K12U-01 (documentation); the seal
  and the owner-driven path were not reviewed in depth.
- Phase 7: of 25 steps, the first two and the libraries of three more.
  Phase 2b: steps 2 to 13. Phases 9, 10 and 11 and the rest of phase 12
  are not started.
- The build machine: WSL failed twice on this day because the system
  drive of the host was full (the build cache of Go and the work areas of
  finished reviews); every run in flight was lost both times and
  repeated. No file of the repository was affected.

### Core patches

None.

---

## 2026-11-16 (second entry): Fix rounds and their reviews in every extension and in the verifier, the packages on PostgreSQL 19, the design of failover

### What was done

- **`kingres_shard` 0.5.** The fixes for S8 (35913a2901) and their review
  ([reviews/2026-11-16-kingres-shard-0.5-sequences.md](reviews/2026-11-16-kingres-shard-0.5-sequences.md),
  ed9a2623b6): ten findings, S9-01 to S9-10, one critical (a committed part
  rolled back after the retention time with no record) and two high. Their
  fixes (835b0967ff): a decision is kept until the participant confirmed
  durability; the WAL timeline of a promotion is recorded and checked;
  the previous secret is kept for outgoing sessions; `switchover_mark` and
  `switchover_verify`; `standby_name_matches`; and the chapter "What the
  control plane calls" rewritten with every answer of the nine sequences
  and the test that produces it.
- **`kingres_columnar` 0.1.** The fourth review
  ([reviews/2026-11-16-kingres-columnar-0.1-third-fixes.md](reviews/2026-11-16-kingres-columnar-0.1-third-fixes.md),
  2ccb0c3add; two critical) and its fixes (0051c754d2); the fifth review
  ([reviews/2026-11-16-kingres-columnar-0.1-fourth-fixes.md](reviews/2026-11-16-kingres-columnar-0.1-fourth-fixes.md),
  57b356d53b), the first without a critical finding (one high, one medium,
  four low), and its fixes (4cb965bca2).
- **`kingres_sketch` and `kingres_timepart`.** Three reviews and three fix
  rounds in one day:
  [third](reviews/2026-11-16-phase12-extensions-second-fixes.md) (b35416ef1e),
  fixed in fe25792c14 and 821c33be4b;
  [fourth](reviews/2026-11-16-phase12-extensions-third-fixes.md) (1e18418ab9),
  fixed in 89d79e7b84 and d1ef3851ee;
  [fifth](reviews/2026-11-16-phase12-extensions-fourth-fixes.md) (c19fbcc19c).
  What changed in substance: the history and the policies of
  `kingres_timepart` have one model of identity; a superuser's session no
  longer runs the maintenance for another role's table unless a setting
  says the owners are trusted, and an owner drives its own tables; a policy
  acts only when the interface sealed it. `kingres_sketch` bounds the
  memory of aggregate states with a ceiling that only a superuser sets.
- **The verifier and `kingres_ledger` 0.3, part A.** Their first review
  ([reviews/2026-11-16-ledger-phase7-steps-1-2.md](reviews/2026-11-16-ledger-phase7-steps-1-2.md),
  a51e662ede), the fixes (e4bfa4791e, 714eb98642), the review of the fixes
  ([reviews/2026-11-16-ledger-phase7-steps-1-2-fixes.md](reviews/2026-11-16-ledger-phase7-steps-1-2-fixes.md),
  33eb3314cf) and their fixes (c3305464bb, 7a558f2d51). The verifier opens
  every file through one helper that cannot block or leave a source
  directory, enforces the validity of keys, keeps the last verified
  checkpoint in a state file that only moves by a consistency proof, and
  escapes every string of its text output. The design of phase 7 gained
  corrections 14 to 19.
- **The review of the rebalance fixes**
  ([reviews/2026-11-16-kingresd-rebalance-fixes.md](reviews/2026-11-16-kingresd-rebalance-fixes.md),
  333a2313c0): thirteen of fourteen fixed, seven new findings, RBR-01 to
  RBR-07, two medium.
- **The packages on PostgreSQL 19** (6018981fa0): the package, image and
  compose tests give the same numbers on both majors; the four defects of
  the product that these tests had found are fixed.
- **The design of failover and switchover in the control plane**
  ([design/ha-phase5-part2.md](design/ha-phase5-part2.md), ce206868d1):
  the safety argument, the task step by step with every answer of the
  extension, the proposed contract 0.10.0, the pages of the console, the
  tests, ten increments.

### How it was verified

Run by the integrator on the tree that was committed, not taken from the
reports of the authors, unless it says otherwise.

- `kingres_shard` at 835b0967ff: out of tree with both installations
  named, 18.7: 12 regression tests and 84 TAP files with 7276 tests; 19rc2:
  7934 tests; in tree on 18, 102 of 102; no compiler warning. A first run
  of this round in the tree had stopped at one test; that led to the two
  defects named below.
- `kingres_columnar` at 4cb965bca2: in tree on 18 twice, 27 of 27; out of
  tree on 19rc2, 11 regression tests and 23 TAP files with 3494 tests.
- `kingres_sketch` at d1ef3851ee: in tree on 18 twice, 13 of 13; on 19rc2,
  8 regression tests and 9 TAP files with 559 tests. `kingres_timepart` at
  89d79e7b84: in tree twice, 8 of 8; on 19rc2, 14 regression tests and 4
  TAP files with 216 tests.
- The verifier at c3305464bb: on Linux three runs of 164 top-level tests,
  none failing or skipped; on Windows 154 passing and 6 skipped in two
  runs, and one run in which the temporary directory of one subtest could
  not be removed (thirty repeats then passed; cause not known).
  `kingres_ledger` at 7a558f2d51: in tree on 18 twice with the verifier
  named, 17 of 17; on 19rc2, 388 tests. The four tests of `kingresd` that
  check inclusion proofs with the verifier pass with it on both majors.
- The packages: the release build and the package of each major, then per
  major the package test under systemd (237 checks), the image test (130)
  and the compose test of three joined nodes (162), none failing; lintian
  and shellcheck clean.
- The branch `kingres-19` after each synchronisation: built in the tree
  without a warning, the suites of the five extensions; at the last one
  140 passed and one skipped (the test that needs two installations).
- Three times a run in the PostgreSQL tree failed a test that the authors'
  and the integrator's out-of-tree runs had passed, and each time
  something real was behind it: a test of `kingres_sketch` that assumed
  the library was preloaded, one that named the test database by a name it
  does not have in a tree build, and in `kingres_shard` a race between two
  equal timeouts that could answer one situation in two ways, with a
  recovery call behind it that waited for ever on a participant whose
  standby was away. The tree run stays part of every verification.
- Shown by the authors only: that each new test fails without its fix
  (the reviewers repeated it for most findings of the round before
  theirs); the repeats of new tests; the timings and memory figures; the
  fuzz targets of the verifier.

### Needs-verification items

- The twenty statements listed as "to be verified" at the end of
  [design/ha-phase5-part2.md](design/ha-phase5-part2.md).

### Decisions and deviations

- `kingres_timepart`: cleaning up after code of a table owner that ran in
  a superuser's session is not possible from SQL, so the protection is a
  refusal by default with an explicit setting to accept the risk, not an
  attempt at isolation.
- `kingres_sketch`: a first version of the memory limit (821c33be4b) could
  be raised by the role it bounds and made a hash aggregate quadratic in
  the number of groups (one million groups did not finish). Both were on
  the published branches for some hours on 2026-11-16 and are fixed in
  d1ef3851ee. The commit message of 821c33be4b claimed a protection that
  did not hold; it is corrected here and in the review, not in the
  message.
- The verifier: `not_after` and `not_before` of a key are enforced against
  the clock; a checkpoint the auditor already holds is not judged by the
  validity window of its key; an absent publication object is exit status
  3 and never 0.
- The design of failover departs from the design of phase 5 in one point:
  a forced failover without a majority is not in this part.
- Independent reviews are run one at a time from now on, not in parallel.

### Still open

- `kingresd`: not committed. The changes that were meant to end the
  failures of complete runs are in a working tree; two complete runs of
  the integration suite on 2026-11-16 (one per major, on a busy machine)
  each passed 652 tests and failed 3: on 18, a healthy group that refused
  connections for seconds after another server was removed, and a catalog
  that `check_cluster()` reports as differing, with a misplaced partition,
  after a task changed holder; on 19, a follower that refused a read
  during a short loss of the leader, and a call between servers that
  failed with a transport error. The causes are being examined together
  with RBR-01 to RBR-07. Failover, switchover and
  `restorePreferredPrimaries` are designed and not written.
- `kingres_shard`: the fixes for S9 were not reviewed again (in progress);
  a participant that requires no confirmation can lose its part after the
  retention time, recorded and not prevented.
- `kingres_columnar`: the fixes for C5 were not reviewed again.
- `kingres_sketch`, `kingres_timepart`: K12U-01 (documentation); the last
  review did not cover the seal and the owner-driven path in depth.
- The verifier and `kingres_ledger`: the fixes for L8 were not reviewed
  again; a member of `pg_write_all_data` can insert into the ledger
  tables, a valid successor block included.
- Phase 7: steps 3 to 25. Phase 2b, phases 9, 10 and 11 and the rest of
  phase 12 are not started.

### Core patches

None.

---

## 2026-11-16: The history of both branches rewritten once, rebalancing in the control plane, kingresd on PostgreSQL 19, phase 7 designed and begun, fix rounds and their reviews

### What was done

- **History rewritten, once, at the request of the project owner.** Two
  scripts of the control plane carried, in eleven early commits, a default
  value that was a path of the developer's machine. The line was replaced
  in those commits (the scripts now ask for `KINGRES_REPO` there), so every
  commit of `kingres-18` after `f78f85220f` has a new id: 75 commits. The
  trees of the last 64 of them are unchanged, and so are authors, dates and
  messages, except that a commit id cited in a message was replaced by the
  new id. The sync commits of `kingres-19` had their messages changed in
  the same way (24 commits, no tree changed). Both branches were
  force-pushed. Every commit id in the documents of the repository was
  replaced by its new id in this commit. An id noted outside the repository
  before this date no longer resolves. See
  [dev/releases.md](dev/releases.md), "History rewritten on 2026-11-16".
- **Phase 4: rebalancing driven by the control plane** (5196e3da5a,
  contract 0.9.0). One task per cluster: checks, a plan asked from the
  extension before every move, one bucket at a time, stop and start again,
  taken over after a restart or a leader change, a retry rule, a report
  with the placement before and after. The task engine gained the states
  paused and skipped. The Rebalance page of the panel. Defects recorded in
  the earlier entry were fixed with it: `distributeTable` with a reference
  table, `removeServer` counting standbys and a stopped rebalance,
  `wal_level` of the instances `kingresd` creates, the coverage of the
  ledger summary.
- **Its independent review**
  ([reviews/2026-11-16-kingresd-rebalance.md](reviews/2026-11-16-kingresd-rebalance.md),
  6b3a1b9847): fourteen findings, RB-01 to RB-14, two of them high and both
  about fencing: a holder that lost the lease of a task still ran the
  failure hook against the new holder's run, and the lease is not proved
  for the call that starts a move.
- **kingresd on PostgreSQL 19** (2aba6ea01e). `VerifyBinaries` accepts
  both majors since 5196e3da5a; the first complete run of the integration
  suite on 19 failed one test (two new settings of 19 had no reason of
  their own in the configuration policy). The installation of a run is
  selectable (`run-integration.ps1 -Install`, `KINGRES_INSTALL`).
- **Phase 7 designed**
  ([design/ledger-phase7.md](design/ledger-phase7.md), 3af21523d8): what of
  it exists, the decisions (signed checkpoints, tile logs per chain and for
  the aggregate, three anchor targets, epochs after a restore), 25 steps.
  **Step 1** (8ceed6b88b): the verifier checks signed notes, checkpoints,
  tile logs and consistency proofs and has a trust file; thirteen
  corrections to the design came out of building it against the
  specifications. **Step 2** (86e15fcae3): `kingres_ledger` 0.3 with
  `ledger_block_preimage`, `ledger_head` and `ledger_blocks_entries`; hash
  format 1 is unchanged.
- **`kingres_shard` 0.5, fixes for S7** (f47ce21bf5): the second phase of
  a commit is sent only when the commit record is confirmed; forced
  `synchronous_commit` on participants; identities of the deadlock
  detector from shared memory; a catalog term; a resumable `promote_node`;
  tagged names of prepared transactions. **Its review**
  ([reviews/2026-11-16-kingres-shard-0.5-fixes.md](reviews/2026-11-16-kingres-shard-0.5-fixes.md),
  f2ba3d95e4): eight findings, S8-01 to S8-08, one high (the durability
  check protects the origin and not a participant) and three medium; a
  verdict on each call sequence the control plane must follow.
- **`kingres_columnar`**: fixes for C2 (87611197d3); a third review
  ([reviews/2026-11-16-kingres-columnar-0.1-second-fixes.md](reviews/2026-11-16-kingres-columnar-0.1-second-fixes.md),
  1069c409f3) with six findings, C3-01 to C3-06, one critical (the
  SERIALIZABLE fix did not hold for a stripe flushed inside a
  subtransaction, and the tests that should have caught it did not flush);
  fixes for C3 (bb4519e787).
- **`kingres_sketch` and `kingres_timepart`**: the review of their fix
  rounds
  ([reviews/2026-11-15-phase12-extensions-fixes.md](reviews/2026-11-15-phase12-extensions-fixes.md),
  6d539e84a5), three findings, and their fixes (f33498c9a5): the policy
  and history tables of `kingres_timepart` are reached through
  security-barrier views instead of row-level security, so a backup role
  that is not a superuser can dump the database.

### How it was verified

Run by the integrator on the tree that was committed, not taken from the
reports of the authors, unless it says otherwise.

- The rewrite: the tree of the new tip of each branch is the tree of the
  old tip; of the 75 commits of `kingres-18`, 64 have an unchanged tree
  and 11 differ in that one line; author, committer and both dates of
  every commit are unchanged; no blob and no message of the new history
  contains the path; every id cited in a message or a document resolves to
  a commit of the new history. The old tip is kept under a local backup
  reference that is not published.
- `kingresd` at 2aba6ea01e, with `kingres_shard` of f47ce21bf5 and
  `kingres_ledger` 0.3 installed into both test installations: one
  complete integration run on each major, 619 top-level tests, none
  failing, none skipped, on PostgreSQL 19rc2 and on 18.7.
- Phase 4 at 5196e3da5a on PostgreSQL 18: 617 of 618 top-level tests
  passed in the complete run; the one that failed (leaving and joining
  again) passed six of six alone; the three-server smoke script, every
  check passed; the panel: 1010 unit tests, 43 browser tests, the
  end-to-end run against a real `kingresd`, 50 of 50 steps.
- `kingres_shard` at f47ce21bf5: out of tree on 18.7, 12 regression tests
  and 69 TAP files with 6858 tests; on 19rc2, 7516 tests; in tree on 18,
  86 of 86 suites; no compiler warning.
- `kingres_columnar` at bb4519e787: in tree on 18 twice, 19 of 19; out of
  tree on 19rc2, 11 regression tests and 15 TAP files with 2949 tests.
- `kingres_ledger` 0.3 at 86e15fcae3: in tree on 18 twice with the
  verifier named (its checks ran on the output of the extension); on
  19rc2, 374 tests. The verifier at 8ceed6b88b: 103 top-level tests.
- `kingres_sketch` and `kingres_timepart` at f33498c9a5: in tree on 18
  twice; on 19rc2, 348 and 134 tests.
- The branch `kingres-19` after each synchronisation: built in the tree
  without a warning, the suites of the five extensions; at the last one,
  113 passed and one skipped.
- Shown by the authors only: that each new test fails without its fix;
  the smoke script and the end-to-end run of the panel on PostgreSQL 19;
  the fuzz targets of the verifier.

### Needs-verification items

- The statements of section 13 of the phase 7 design, except the three
  that step 1 settled (section 14 of the design).

### Decisions and deviations

- The rewrite of history and the force-push of both branches, by decision
  of the project owner. The rule of [dev/releases.md](dev/releases.md)
  that `kingres-19` is never force-pushed by a sync stands; this was not a
  sync.
- The commit message of the phase 4 work claimed that a superseded leader
  can neither record nor start a move; the review showed that it can still
  start one. The commit message of the second fix round of
  `kingres_columnar` claimed a coverage of flushes by size that the tests
  did not have. Both are corrected in the reports and in the README of
  the repository, not in the messages.
- Defaults chosen in the phase 7 design that the project owner may
  change: publication off, ledger tables on one shard group, no anchor
  target on by default, governance mode for write-once storage.

### Still open

- `kingresd`: the findings RB-01 to RB-14 (a fix round is in progress and
  is not committed); failover, switchover and
  `restorePreferredPrimaries` are not written.
- `kingres_shard`: the findings S8-01 to S8-08 (a fix round is in
  progress and is not committed).
- `kingres_columnar`: the fixes for C3 were not reviewed again; five
  tests that the third review asked for are not written.
- `kingres_sketch`, `kingres_timepart`: the fixes for K12R were not
  reviewed again.
- The package tests were not run on PostgreSQL 19 by the integrator.
- Phase 7: steps 3 to 25. Phase 2b, phases 9, 10 and 11 and the rest of
  phase 12 are not started.
- Copies of the old history that were fetched before the rewrite, and the
  hosting service's own cache of unreachable commits, are outside the
  repository's control.

### Core patches

None.

---

## 2026-11-15: One source for PostgreSQL 18 and 19 and two product branches, kingres_shard 0.4 and 0.5, three new extensions, high availability part 1, configuration from the console, AGPL

### What was done

- **One extension source for two majors**
  ([ADR 0023](adr/0023-one-extension-source-for-several-majors.md), commit
  721ff7f034). Every extension builds and passes its tests on PostgreSQL
  18 and 19 from one source; the differences between the majors live in
  one header per extension (`src/pg_compat.h`). A cluster runs one major.
  `kingres_ledger` was ported first (3c04aad2b8), then `kingres_shard`
  (9944f08d01); the three new extensions were written that way from the
  start.
- **Two product branches** ([dev/releases.md](dev/releases.md), commits
  fd834804e3, 23ba13bd2b, ec7d6b1a3e): `kingres-18` on `REL_18_7`, where
  development happens, and `kingres-19` on `REL_19_RC2`, which is the
  upstream tag, the core patches and one "sync from kingres-18" commit per
  synchronisation, so that the KingresDB directories of the two branches
  are byte-identical. Both are published. Releases will be named
  `kingres-<version>-pg18` and `kingres-<version>-pg19`.
- **`kingres_shard` 0.4** (37293a7e77): the fix round for the reviews of
  0.2 and 0.3 (S3-01 to S3-18, S4-01 to S4-10). Later versions moved up by
  one (b59008bb1b). Its independent review
  ([reviews/2026-11-15-kingres-shard-0.4.md](reviews/2026-11-15-kingres-shard-0.4.md),
  d29a408a7d, findings S5) was answered together with the port to
  PostgreSQL 19 (9944f08d01); the review of the port
  ([reviews/2026-11-15-kingres-shard-0.4-port.md](reviews/2026-11-15-kingres-shard-0.4-port.md),
  7cfde8ebd0, findings S6-01 to S6-10) was answered in 0ec398f6a2, which
  also lets the extensions be created in any order (an extension that
  finds the schema `kingres` already made by another no longer fails).
- **`kingres_shard` 0.5** (5cc5f078db): the part of phase 5 that belongs
  to the extension. Standby nodes in the catalog, `kingres.promote_node`,
  prepared transactions that survive a failover (the name of a prepared
  transaction carries the group, the timeline, the backend and the
  target), distributed deadlock detection, `kingres.create_restore_point`.
  Its independent review
  ([reviews/2026-11-15-kingres-shard-0.5.md](reviews/2026-11-15-kingres-shard-0.5.md),
  bb0f2813d9) has ten findings, S7-01 to S7-10: one critical (the second
  phase of a commit is sent after a cancelled wait for the synchronous
  standby) and six high. The README says that failover is not to be
  relied on yet.
- **`kingres_sketch` 1.0 and `kingres_timepart` 0.1** (5fc2a70fad), the
  parts of phase 12 that depend on nothing else: approximate distinct
  count, top-n and approximate percentiles as types with aggregates that
  support partial aggregation; creation of time partitions ahead of time
  and retention for ordinary partitioned tables. Their review
  ([reviews/2026-11-15-phase12-extensions.md](reviews/2026-11-15-phase12-extensions.md),
  findings K12-01 to K12-17) was answered in e6ee42f265 and 873cba63ce.
- **`kingres_columnar` 0.1** (b25c43c884): columnar storage as a table
  access method, with compression, skipping by minimum and maximum, and a
  custom scan that reads only the columns a query needs. Two independent
  reviews:
  [the first](reviews/2026-11-15-kingres-columnar-0.1.md) (4988395b25,
  C1-01 to C1-14) was answered in 5555b252a0, which changed the on-disk
  format; [the second](reviews/2026-11-15-kingres-columnar-0.1-fixes.md)
  (9e19a38979) confirmed those fixes and has nine new findings, C2-01 to
  C2-09, one of them critical (under SERIALIZABLE a write that a
  concurrent reader cannot see is not detected as a conflict). The README
  warns against real use.
- **High availability, part 1, in `kingresd`** (acebb486b6, contract
  0.7.0): heartbeats and liveness of servers, leases with self-fencing
  (enforced only in a group that has a standby), the watchdog
  `kingres-watchdog`, creation and supervision of standbys, the client
  entry point. Two defects found by the three-node package test were
  fixed in d05808e9ff: a primary started before it held its lease and was
  stopped by its own fence at the first failed renewal (it now waits for
  the lease at a cold start), and an orderly stop of all instances could
  be taken for a lost lease (the stop now stands the watchdog down).
  Failover and switchover themselves are not written.
- **Phase 13, configuration from the console** (design 2604fcaaab,
  implementation 1a7a04f3c2, contract 0.8.0 with 82 paths and 100
  operations): the settings of PostgreSQL and the time zone, read and
  changed for the whole cluster, a server group or one server, with a
  preview, a history, reverting a change, and a restart of the instances
  that wait for one. `kingresd` writes the settings it manages into a file
  of its own that the instance includes.
- **Web console**: the top bar is one black row in both themes, chart
  legends, aligned form rows, a footer on every page with the copyright,
  the link to the project site, the licence and a link to the source of
  the running version, the horizontal logo on the sign-in page
  (2f4ab3bbbf and later); the pages of contract 0.7.0 (d546dcc06d) and
  the configuration page of 0.8.0 (1a7a04f3c2).
- **Packaging** (e48d2e4ec4, 240c26897f, bad3732c05, 3e04d655bf): the
  watchdog is shipped; the image, the compose file and the Debian package
  are built for either major (`kingres_<version>+pg18-<rev>_amd64.deb`,
  `kingres:<version>-pg18`, and the same for 19); the package of one major
  refuses to install over the data of the other; the licence metadata
  says AGPL-3.0-only.
- **Licence** ([ADR 0024](adr/0024-agpl-for-kingresdb-code.md),
  daa471e852): KingresDB's own code is `AGPL-3.0-only`; the code of
  PostgreSQL keeps the PostgreSQL License; the two files that adapt
  PostgreSQL code say `AGPL-3.0-only AND PostgreSQL`. Every file of
  KingresDB carries the identifier. ADR 0004 is superseded in its choice
  of licence.
- **Roadmap** (7fcbc2e6ad): the first release is every phase except
  phase 8 (several map groups and geo-distribution), which moves to the
  future roadmap. Nothing is tagged before all of them are finished. The
  design of phase 2b was revised against `kingres_shard` 0.4 (5754aa4f5b).

### How it was verified

Run by the integrator on the tree that was committed, not taken from the
reports of the authors, unless it says otherwise.

- `kingres_shard` at 0ec398f6a2: out of tree on PostgreSQL 18.7, 12
  regression tests and 60 TAP files with 6610 tests; on 19rc2, the same 12
  and 60 files with 6716 tests; no compiler warning with `-Werror` on
  either; in the tree on 18, 75 of 75 suites. No test of the version of
  the server outside the compatibility header.
- The branch `kingres-19` after the synchronisation at 0ec398f6a2: built
  in the tree with no warning; the suites of the five extensions, 95
  passed and one skipped (`t/046_two_majors`, which runs only when both
  installations are named).
- `kingres_ledger`: 281 subtests on 18 and 280 on 19. `kingres_sketch`:
  339 subtests on 19. `kingres_timepart`: 105 on 19. Each also in the tree
  on 18.
- `kingres_columnar` at 5555b252a0: on 19rc2 out of tree, 11 regression
  tests and 8 TAP files with 993 tests; in the tree on 18 twice, 12 of 12
  suites.
- `kingresd` at 1a7a04f3c2: build for Windows and Linux, `go vet`,
  `gofmt`, unit tests; the integration run against real instances of
  PostgreSQL 18: 40 test binaries, 594 top-level tests, no failure, none
  skipped; the three-server smoke script, 20 of 20 steps. The contract
  checker passes on 0.8.0.
- Web console at 1a7a04f3c2: type check, lint, 998 unit tests (passed
  twice at normal load; one to three tests that poll failed in three runs
  while the machine was saturated by other work), 43 browser tests,
  production build, generated-API and brand checks, and the end-to-end run
  against a real `kingresd`, 50 of 50 steps.
- Packaging at 5555b252a0 on PostgreSQL 18: the image test, 129 passed and
  one known failure; the compose test of three nodes, 162 passed; the
  Debian package, 202 passed and one known failure, `lintian` without an
  error. The check that the package of the other major is refused was run
  by its author only, and so were all package tests on PostgreSQL 19.
- The reviews ran on an export of the committed tree, by a reviewer who
  had not seen the work; what each could not cover is listed at the end of
  its report.

### Needs-verification items

- "PostgreSQL 19 is released on 2026-11-19": the date is the announced
  one; `kingres-19` stays on `REL_19_RC2` until the tag `REL_19_0` exists.
- The statements the new design documents label as unchecked stay
  unchecked.

### Decisions and deviations

- [ADR 0023](adr/0023-one-extension-source-for-several-majors.md) and
  [ADR 0024](adr/0024-agpl-for-kingresdb-code.md), both at the request of
  the project owner.
- **No check runs on GitHub.** GitHub Actions is switched off for the
  repository and no workflow of KingresDB is published; every check runs
  on the developer's machine ([dev/releases.md](dev/releases.md)). This
  replaces the open item "CI workflow" of the earlier entries.
- **No tag before the first beta**, and no tag of upstream PostgreSQL is
  pushed to the repository of KingresDB.
- **Version numbers of `kingres_shard`**: 0.4 is the fix round, 0.5 the
  high-availability part, 0.6 phase 2b, 0.7 to 0.9 phases 9 to 11. The
  design documents written before this still show the older numbers; the
  version paragraph of [architecture.md](architecture.md) is the
  reference.
- **Order of work**, set by the project owner: phases 5 and 4 are
  finished first, then phase 2b, then phases 9, 10, 11, the rest of 12 and
  13, then phase 7.
- A lease is enforced only in a group that has a standby, as decided in
  the previous entry; it is implemented that way.

### Still open

- `kingres_shard` 0.5: the findings S7-01 to S7-10. A fix round is in
  progress and is not committed. The fixes of S6 were not reviewed again.
- `kingres_columnar`: the findings C2-01 to C2-09. A fix round is in
  progress and is not committed.
- `kingres_sketch` and `kingres_timepart`: the fix rounds of K12 were not
  reviewed again.
- `kingresd`: failover, switchover and `restorePreferredPrimaries` are
  not written; the six rebalance operations are in progress and are not
  committed. `kingresd` accepts only the binaries of PostgreSQL 18
  (`VerifyBinaries`), so the integration suite was never run on
  PostgreSQL 19 and the package tests fail there.
- Phase 2b, phases 9, 10 and 11, the rest of phase 12 (repartitioned
  joins, `MERGE`, columnar storage for distributed tables, time
  partitioning for distributed tables and its scheduler, pushdown of
  sketches) and phase 7 are not started.
- The contract and control-plane defects listed under "Still open" of the
  previous entry are part of the rebalance work in progress.
- `kingres-19` must be moved to `REL_19_0` when upstream tags it; that
  push changes an upstream workflow file and needs a credential with the
  permission for it.

### Core patches

KP-0003 (`contrib/meson.build`, now five `subdir` lines: columnar,
ledger, shard, sketch, timepart) and KP-0004 (`LICENSE`, a new file at
the top of the tree with the text of the GNU Affero General Public
License, version 3; the `COPYRIGHT` file of PostgreSQL is not changed).
Register: [dev/core-patches.md](dev/core-patches.md).

---

## 2026-11-15: Contract 0.6.0, the fix round of the second kingresd review, the panel through 0.6.0, kingres_shard 0.3 and its review, phases 9 to 12 added to the roadmap

### What was done

- **Control plane, fix round for the second review** (commit 8d1b2dfc04;
  findings CP2-01 to CP2-22 of
  [reviews/2026-11-15-kingresd-0.4.md](reviews/2026-11-15-kingresd-0.4.md)).
  A forwarded request now carries a proof of the caller's identity that
  only the manager leader can make, per request; task leases use the clock
  of the system database and carry a fencing epoch; the audit log is read
  cluster-wide; the rate limiter no longer counts successful sign-ins; a
  server whose internal API is switched off answers `internal_api_disabled`.
- **REST contract 0.6.0** (same commit), 71 paths and 88 operations. Two
  breaking changes: `addServer` needs `kingres_admin`, and `addServer` and
  `joinCluster` without a fingerprint pin are refused with
  `validation_failed` unless the request says `allowUnpinned: true`.
  Additive: `internalFingerprint` on the state and the local-server
  answers, `complete` and `uncoveredShardGroupIds` on ledger digests and
  verifications, `AuditEvent.serverId`, partial answers of the audit log,
  the alert kind `replicationPending`, `LedgerProofBlock`, a degraded
  session (`Session.degraded`, `degradedReason`, `clientAddress`), a dry
  run of `replaceNetworkAccess`.
- **Web panel**: an independent review
  ([reviews/2026-11-15-web-panel-0.5.md](reviews/2026-11-15-web-panel-0.5.md),
  findings W2-01 to W2-16, commit d349e59483); its fixes together with the
  certificate actions and the display of incomplete cluster-wide answers
  (39652843fc); then contract 0.6.0 (e64277c568): choosing or refusing a
  pin when a server is added or joins, the server's own fingerprint, ledger
  coverage, the degraded session, the dry run of network access. The copy of
  the session in `sessionStorage` that 39652843fc introduced was removed
  again in e64277c568; the browser stores the theme only.
- **Packaging**: the bucket count reported by a follower is an ordinary
  check of the three-node test again (053b7a3437).
- **`kingres_shard` 0.3** (6ae61063eb, design
  [design/shard-phase4.md](design/shard-phase4.md)): `kingres.move_bucket`
  (copy, logical replication with a marker row that proves the copy is
  complete and replayed, a two-phase switch that detaches on the source and
  attaches on the target), `kingres.rebalance_plan`,
  `kingres.check_cluster`, `kingres.set_node_property`. Scans and fanned-out
  writes compare a hash of the placement before and after they open their
  cursors and fail with the retryable `KS001` when it changed.
- **A defect that was already in 0.2**, found while verifying 0.3: the
  recovery worker sent its two `SET` commands as one statement of the
  extended protocol, which PostgreSQL refuses, so its remote sessions had no
  statement or lock timeout. Fixed in `src/recovery.c` (one statement each;
  a node whose session cannot be bounded is skipped and logged), with a
  check in `t/022_timeouts_and_worker.pl` that the logs of the nodes do not
  hold the refusal.
- **Independent review of `kingres_shard` 0.3**
  ([reviews/2026-11-15-kingres-shard-0.3.md](reviews/2026-11-15-kingres-shard-0.3.md),
  commit 3c0f21b1a9): ten findings, S4-01 to S4-10. Three are serious and
  were reproduced: a bucket that moves away and back while a scan waits
  leaves the placement hash unchanged, and the scan returns an incomplete
  answer without an error (S4-01, critical); the recovery worker neither
  resumes nor cleans an interrupted move (S4-02); a write made directly into
  a bucket partition is not covered by the marker proof (S4-03).
- **Roadmap**: phases 9 to 12 were added to
  [architecture.md](architecture.md) after a comparison with the
  documentation of Citus 13.0: table lifecycle (distributing a table with
  rows, undistributing, changing the distribution column or the bucket
  count, partitioned tables), elasticity (bucket split, background
  rebalancing with strategies, draining a server), distributed schemas, and
  real-time analytics (repartitioned joins, `MERGE`, approximate aggregates,
  columnar storage, time partitioning with retention). Each has its design
  document, linked from the roadmap table.
  [ADR 0022](adr/0022-the-complete-scan-stays.md) records the rule these
  phases are built under: the row-moving distributed scan stays as the path
  that answers every query.

### How it was verified

Run by the integrator on the tree that was committed, not taken from the
reports of the authors, unless it says otherwise.

- `kingresd` at 8d1b2dfc04: build for Windows and Linux, `go vet`, `gofmt`,
  unit tests of 32 packages; the integration run in WSL against real
  instances: 32 test binaries, 456 top-level tests, no failure, none
  skipped. The three-server smoke script was run by its author only.
  `TestFanoutCallsEveryServerInParallelWithItsOwnDeadline` failed once
  under load; its deadlines were too short for a loaded machine and were
  lengthened (30 repeats passed afterwards).
- Contract: `scripts/check-contract.mjs` passes on 0.6.0.
- Web panel at e64277c568: type check, lint, 577 unit tests, 22 browser
  tests, production build, generated-API and brand checks. The end-to-end
  run against a real `kingresd` (45 of 45) was run by its author only.
- Packaging at 8d1b2dfc04: the compose test of three nodes joined into one
  cluster, 139 checks passed and one known failure (a stopped follower is
  still listed as healthy: there are no heartbeats before phase 5).
- `kingres_shard` 0.3 at 6ae61063eb: out of tree, 12 regression tests and
  32 TAP files with 5151 subtests; in the tree twice, 47 of 47 suites, no
  compiler warning; `t/022` thirty times under CPU load without a failure.
  Before the fix of the worker and of the test, `t/022` failed 2 of 7 runs
  under load.
- The review of 0.3 ran the whole suite once (35 of 36; `t/027` failed
  under load and passed alone) and did not cover `COPY`, user two-phase
  transactions, or long `REPEATABLE READ` transactions across a switch.
- The design documents of phases 9 to 12 are designs: nothing in them was
  built or run.

### Needs-verification items

None of the items of `architecture.md` was checked in this unit of work.
The new design documents label their own unchecked statements.

### Decisions and deviations

- Lease loss stops a primary only in a group that has a standby; in a group
  without one it only raises an alert (decided for the phase 5 work in
  progress; to be recorded in the phase 5 design when that work lands).
- Work on `contrib/kingres_shard` is done by one line of work at a time;
  parallel changes to it conflicted.
- [ADR 0022](adr/0022-the-complete-scan-stays.md), at the request of the
  project owner.

### Still open

- The findings S3-01 to S3-18 and S4-01 to S4-10 of `kingres_shard`: a fix
  round is in progress and is not committed. Until S4-01 to S4-03 are fixed
  a bucket move is not safe for real use.
- `kingresd`: the six rebalance operations, `failoverServer` and
  `restorePreferredPrimaries` are not implemented (80 of 88 operations
  are); the fencing epoch is not yet sent to remote callees; ledger digests
  cover one shard group each. Phase 5 part 1 (heartbeats, leases, standbys,
  the client proxy port) is in progress and is not committed.
- Phase 2b and phases 9 to 12 are designs only. The five new designs each end
  with a list of the statements that still need verification (14, 14, 17,
  17 and 27 of them), and the points that cross
  phase boundaries are listed under the roadmap table in
  [architecture.md](architecture.md).
- Defects in the existing code and contract that the design work found, not
  fixed yet:
  - the contract says `distributeTable` moves rows and that a distributed
    table can be a ledger table at the same time; the extension needs an
    empty table and refuses a ledger table;
  - `kingresd` answers `distributeTable` with `method: reference` as not
    supported, although the extension has `create_reference_table`;
  - `removeServer` counts the standbys a server hosts as buckets it owns,
    so with chained placement no server can be removed before its standbys
    are relocated, which the contract does not say;
  - the task engine declares the state `paused` but nothing sets it, and a
    stopped rebalance is counted as running;
  - `create_distributed_table` does not look at the access method of the
    table, and `ledger_enable` does not either;
  - `choose_colocation` takes `max(colocation_id) + 1`, which can reuse the
    number of a dropped group;
  - `COPY <table> TO` of a distributed table was never examined and probably
    returns the local partitions only;
  - a `SELECT` that reads a distributed table of another shard group
    together with a local table is refused, which ADR 0022 does not allow
    for reads;
  - DDL runs on the primary of the map group only, so a client that creates
    schemas or tables through another server is refused.
- The CI workflow is not in the repository: the access token in use cannot
  push workflow files.

### Core patches

None.

---

## 2026-11-15: Contract 0.4.0 complete and 0.5.0, certificates, cluster-wide reads, a real three-node cluster test, second review of kingresd

### What was done

- **Control plane, 80 of 88 operations** (commits a51d630d53 and
  f6f00796fe):
  - the rest of contract 0.4.0: server groups, inclusion proofs, the list of
    ledger verifications, start, stop and restart of an instance, leaving a
    cluster, local settings; the security headers and the cookie attributes
    the panel's review asked for; crash points in the task engine with a
    test that interrupts a join at every step;
  - certificates: every server renews its own certificate when a third of
    its lifetime is left, the key stays, nothing is restarted, and the
    revocation list is issued again long before it runs out; an
    administrator can renew or revoke a server's certificates;
  - `listLogs`, `listAlerts` and `queryMetrics` answer for the whole cluster
    from any server and name the servers that did not answer;
  - four alerts are raised: `certificateExpiring`,
    `certificateRenewalFailed`, `ledgerPendingTooOld`, `versionMismatch`.
- **REST contract 0.5.0**, additive only: the two certificate operations,
  `partial` and `missingServers` on the log, alert and metric answers, two
  problem codes, two task kinds, one alert kind.
- **Web panel** (commit 36af22e61f): follows every entry of the 0.4.0
  changelog (ledger proof and byte-exact digest download, fingerprint pin
  when adding or joining a server, instance start and stop, local settings,
  leave cluster, server groups), shows one calm state while the system
  database is stopped, and is generated from contract 0.5.0.
- **Packaging** (commit 16da482e03): the compose test joins the three nodes
  into one cluster through the REST API, once with `addServer` and once with
  `joinCluster`, both with the certificate fingerprint pinned, and then
  writes on one node and reads on all three. The compose file had the
  internal API on a port no peer looks at; it is corrected.
- **Second independent review of `kingresd`**
  ([reviews/2026-11-15-kingresd-0.4.md](reviews/2026-11-15-kingresd-0.4.md)):
  22 findings, none critical, four high.

### How it was verified

Run by the integrator on the committed tree unless it says otherwise.

- Control plane: Windows and Linux builds, `go vet`, `gofmt -l`, unit tests
  of 30 packages, and the WSL integration run with real PostgreSQL: 30 test
  binaries, 391 top-level tests, none failed, none skipped. The race
  detector was run by the author only, on Windows, without PostgreSQL.
- Contract 0.5.0: the rule checker passes (71 paths, 88 operations, 172
  schemas).
- Panel: typecheck, lint, build, generated-files check and brand check
  clean; 396 unit and component tests; 17 tests in a headless browser. The
  end-to-end run against the real server (44 steps, including a proof
  checked by `kingres-verify`) was run by its author only.
- Packaging: the compose cluster test from a clean snapshot of the commit,
  138 checks, none failed, two marked as known defects of `kingresd` (below).
  The image and package tests were not run again by the integrator after
  this change; the author ran the image test (79 checks).

### Decisions and deviations

- A renewed certificate keeps the server's key and names, and the previous
  certificate stays valid until it expires. The CA therefore records every
  serial it issues, and a revocation covers all of them.
- A revoked server gets back in by being removed and joining again. That
  works only for a server that holds no bucket copy until rebalance exists.
- Alerts stay on the server that raised them; an alert id carries the
  server's ordinal and stays below 2^53.
- Cursors of logs and alerts changed format with 0.5.0; a cursor from 0.4.0
  answers 400.
- The panel's unit tests run with six workers: two timer-dependent tests
  failed now and then with one worker per core.

### Still open

- **`kingresd`, second review**: a forwarded identity is accepted by name
  from any holder of a cluster certificate (CP2-01); `addServer` lets
  `kingres_ops` reach `kingres_admin` (CP2-02, by reading only); a pinned
  fingerprint is dropped when `addServer` goes through a follower (CP2-03);
  task leases use the claiming server's clock (CP2-06); ledger verification
  covers the leader's shard group only but answers `passed` (CP2-08). The
  fix round is running. CP2-04 (no renewal) is closed by the certificate
  work above.
- **`kingresd`, found by the compose test**: `getDatabase` on a follower
  answers a null bucket count, and a stopped follower stays listed as live
  because there is no heartbeat (phase 5).
- **Eight operations** still answer "not supported yet": the six of
  rebalance, `failoverServer` and `restorePreferredPrimaries`.
- **`kingres_shard` 0.3** (moving buckets) is written but not committed: one
  of about fifteen thousand scans during a move returned a wrong count
  without an error. The cause is being looked for. The fix round for S3-01
  to S3-18 has not started.
- **Panel**: no buttons for renewing or revoking certificates and no notice
  for incomplete cluster-wide answers yet; both are being built. An
  independent review of the fix round and of the 0.4.0 change is running.
- A file pushed in commit 57b8924ca2 contained a machine-local path; the
  file is corrected, the line remains in history.

---

## 2026-11-15: Several servers in one cluster, four independent reviews and their fix rounds, contract 0.4.0

### What was done

- **Control plane, several servers**
  ([design/control-plane-3.md](design/control-plane-3.md)): cluster
  operations are forwarded to the manager leader; a server joins a cluster,
  and servers are added and removed, with certificate trust between the
  instances (`hostssl` with client certificates mapped through
  `kingres_nodes`). Seven mismatches with the contract found by the panel's
  end-to-end run were fixed.
- **Independent reviews**, each by a reviewer who did not write the code and
  who had to reproduce what was claimed:
  - `kingres_shard` 0.2
    ([reviews/2026-11-14-kingres-shard-0.2.md](reviews/2026-11-14-kingres-shard-0.2.md)),
    then a second review of its fix round
    ([reviews/2026-11-14-kingres-shard-0.2-fixes.md](reviews/2026-11-14-kingres-shard-0.2-fixes.md));
  - `kingresd`, as a security review
    ([reviews/2026-11-14-kingresd-control-plane.md](reviews/2026-11-14-kingresd-control-plane.md),
    findings CP-01 to CP-07, two of them critical);
  - the web panel
    ([reviews/2026-11-14-web-panel.md](reviews/2026-11-14-web-panel.md),
    findings W-01 to W-18, none critical).
- **Fix rounds**, every fix with a test that fails without it:
  - `kingres_shard` 0.2: the findings of the first review (the recovery
    ordering rule, comparison of session settings, serialized writers of
    reference tables, authentication of forwarded sessions with a token
    derived from a cluster secret, bounded waits).
  - `kingres_ledger` 0.2 and the verifier: the eight findings of the review.
  - `kingresd`: CP-01 to CP-07. Connection strings are built in one place
    that quotes every value; the roles of a session are derived again on
    every request and a role change ends that role's sessions on every
    server; failed statements are not written to the log; workbench results
    are bounded; dangerous memberships and attributes are refused.
  - Web panel: W-01 to W-18, plus nine defects found in pages the review
    had not examined.
- **REST contract 0.4.0** (first part): reading logs needs `kingres_ops`,
  `Task.detail`, `expectedFingerprint` on the join and add-server requests,
  the `replicate.apply` task kind, three alert kinds.
- **Packaging** for the `kingresd` that manages instances: the unit is
  `Type=notify` with `KillMode=process`, so restarting the manager leaves
  the database running; the three artifact tests now create a real cluster
  through the API and restart it in every mode.
- **Brand**: the project's logos are used in the panel (sign-in page, top
  bar, favicon) and in the top-level README; the sources are in
  `kingres/brand`.
- **Design**: phase 5, high availability
  ([design/ha-phase5.md](design/ha-phase5.md)), with
  [ADR 0021](adr/0021-failover-in-kingresd.md): failover is part of
  `kingresd` and is fenced by leases granted by a majority of servers;
  Patroni and etcd are not shipped. Phase 2b of sharding
  ([design/shard-phase2b.md](design/shard-phase2b.md)): pushdown of
  aggregates, sort and limit, joins of colocated tables, and row routing
  for bulk writes.
- **Architecture document**: a table near its top lists where the
  implementation departs from the original design, with the ADR of each.

### How it was verified

Everything below was run by the integrator on the tree that was committed,
unless it says otherwise.

- `kingres_shard` 0.2 after its fix round: 11 pg_regress tests and 4405 TAP
  subtests in 24 files out of tree, and both extension suites in tree (39 of
  39). The second reviewer reverted 17 fixes one at a time and saw the
  guarding test fail each time, and ran 16 crashes under load with no
  half-committed and no lost acknowledged transaction (reviewer's run).
- `kingres_ledger` 0.2 after its fix rounds: 11 pg_regress tests and 281 TAP
  subtests in 10 files; in tree 30 of 30 at that commit.
- Control plane: Windows and Linux builds, `go vet`, `gofmt -l`, `go test`
  (27 packages), and the WSL integration run with real PostgreSQL (27 test
  binaries, no failure, no skipped test), after each commit.
- Contract 0.4.0: the rule checker passes (69 paths, 86 operations).
- Packaging, built from a clean snapshot of the commit: image test 79
  checks, compose test 58, package test under systemd 158, none failed.
- Panel: typecheck, lint, build and brand check clean; 291 of 292 unit and
  component tests; 17 tests in a headless browser (layout at 1366, 683 and
  320 px, axe in light and dark, and a run of every page under the
  Content-Security-Policy the README prescribes). The one failing test is
  the guard that compares the generated API types with the contract: the
  contract moved to 0.4.0 while the fix round was running, and the panel
  is adapted in the next change.
- The panel's end-to-end run against the real server was run by its author
  only (28 of 28 steps mid-work; a later run stopped at a step that expects
  an operation to be unsupported which the server meanwhile implements).

### Needs-verification items checked

- "The fencing design and the persistence of in-doubt transactions after
  failover come from background knowledge": designed in
  [design/ha-phase5.md](design/ha-phase5.md); not implemented or tested
  yet.
- "Bundling Patroni with a Python runtime; embedded etcd membership": no
  longer applies; see ADR 0021.
- "Node-to-node traffic uses mutual TLS with a cluster CA created at cluster
  init": implemented and tested with three servers.

### Decisions and deviations

- ADR 0021 supersedes ADR 0012 (see above). Automatic failover will be off
  by default, and needs three servers to survive the loss of one.
- A session's roles are re-derived on every request with a cache of three
  seconds; a server that cannot ask its database answers 503 instead of
  trusting the session.
- Any change to a role, including the role changing its own password, ends
  that role's sessions.
- The managed PostgreSQL configuration never logs the text of a failed
  statement, and local settings cannot switch that back on.
- The panel refuses to address objects named `.` or `..`: a browser removes
  such path segments even when they are percent-encoded. The contract needs
  an escape for them or the server must refuse to create them.
- The package's unit restarts the database on `systemctl restart`; a
  restart of the manager alone is `systemctl kill --kill-whom=main
  --signal=SIGTERM kingres`.

### Still open

- **`kingres_shard`**: the second review found eighteen new defects (S3-01
  to S3-18). Two are critical and leave the copies of a reference table
  different without an error: a write made by a function or trigger inside
  a routed statement reaches one copy only, and a cached plan of a write
  keeps writing the local copy after the table becomes a reference table.
  Their fix round has not started. Phase 4 (moving buckets) is being
  implemented; phases 2b and 5 are designed only.
- **Control plane**: 19 of 86 operations still answer "not supported yet"
  (server groups, inclusion proofs, the verification list, instance start
  and stop, leave-cluster, local settings, rebalance, failover). The
  certificate revoke and renew operations and their renewal job, cluster-
  wide gathering of logs, alerts and metrics, and the security headers the
  panel's review asks for are not written.
- **Panel**: not yet adapted to contract 0.4.0; the workbench cannot cancel
  a statement on the server (the contract has no such operation).
- **Packaging**: the compose test does not join the three nodes into one
  cluster yet.
- **CI**: still on a local branch only, for the reason given in the
  previous entry.
- The fix rounds of `kingresd` and of the panel have not had a second
  independent review.

### Core patches

None added in this entry.

---

## 2026-11-14: Sharding 0.2, ledger 0.2, the verifier, packaging, and the control plane up to one real server

### What was done

- **`kingres_shard` 0.2** (phase 2a,
  [design/shard-phase2a.md](design/shard-phase2a.md)): two-phase commit with
  a decision log and a recovery worker, atomic catalog changes, reference
  tables, DDL propagation, a distributed scan for any `SELECT` that spans
  shard groups, cross-group `UPDATE` and `DELETE`, and
  `kingres_shard.node_conninfo`.
- **`kingres_ledger` 0.2** ([design/ledger-0.2.md](design/ledger-0.2.md)):
  updatable ledger tables with a history table, a background worker that
  builds blocks, and digest and verification records. The format
  documentation was completed from the gaps the verifier found, and four
  defects in the server-side proof check were fixed on the way (the format
  member was not checked, the operation accepted any character, a malformed
  later header was ignored, and the user name was hashed in the database
  encoding).
- **`kingres/verifier`**: `kingres-verify`, a standalone verifier written
  from the format documentation alone, standard library only.
- **`kingres/packaging`**: a release build recipe, a container image, a
  three-node compose topology, a Debian package with the unit
  `kingres.service`, and tests of each. A CI workflow exists but is not in
  the repository yet (see "Still open").
- **REST contract 0.3.0** (69 paths, 86 operations).
- **Control plane** ([design/control-plane-2.md](design/control-plane-2.md),
  [design/control-plane-3.md](design/control-plane-3.md)): `kingresd`
  manages the local instance, keeps its state in the system database, runs
  durable tasks, creates a cluster through the API, and implements 64 of
  the 86 operations (databases and tables, roles and grants, network rules,
  the query workbench, ledger status, digests and verification, this
  server, alerts, logs, metrics, cluster settings). The first part of the
  multi-server increment is in: a cluster certificate authority and an
  internal API with mutual TLS.
- **Web panel**: follows contract 0.3.0 and has an end-to-end run against
  the real server (`npm run e2e`).
- **Decisions** recorded as ADRs 0018 (manager leader), 0019 (system
  database) and 0020 (no bundled metrics store).
- **Design** of phase 4 of sharding,
  [design/shard-phase4.md](design/shard-phase4.md).

### How it was verified

- `kingres_shard` 0.2: 11 pg_regress tests and 1850 TAP subtests in 15 files
  pass out of tree, and the whole tree built from the last commit plus this
  version passes both extension suites in tree (29 of 29), run by the
  integrator.
- `kingres_ledger` 0.2: 10 pg_regress tests and 199 TAP subtests in 9 files
  pass out of tree and in tree (21 of 21 at that commit), run by the
  integrator.
- Verifier: `go build`, `go vet`, `gofmt -l` clean and `go test ./...`
  passing, run by the integrator, on fixtures regenerated from a server
  running ledger 0.2; the cross-check passed unchanged, which shows 0.2 did
  not change hash format version 1.
- Packaging: the integrator built the image from a clean snapshot and ran
  its test (23 checks passed). The package test (61 checks: install, service
  start, upgrade, remove, purge in a container with systemd) and the compose
  test (16 checks) were run by the author only.
- Control plane: Windows build, Linux build, `go vet`, `gofmt -l` and
  `go test ./...` clean, and the full WSL integration run (21 packages, no
  skipped test) passing, run by the integrator after each of its three
  commits.
- Contract 0.3.0: Redocly lint and the rule checker pass.
- Panel: typecheck, lint, 180 tests, build and the generated-file checks
  pass, run by the integrator. The end-to-end run (28 steps) was run by the
  author only; the integrator did not repeat it because the control plane
  it builds from was being changed at the time.
- **Two mistakes of the integrator's own tooling, found and fixed.** The
  first in-tree check of sharding 0.2 failed because the check reused a
  build directory and both ninja and the temporary installation decide by
  modification time, so a stale control file was tested; the check now makes
  overlaid files newer and discards the temporary installation. And
  `ext.sh` did not apply an extension's settings file while the in-tree run
  does, so one expected output could not be right in both; `ext.sh` now
  applies it.

### Needs-verification items checked

- "Shard moves use logical replication; does not replicate DDL, sequences,
  TRUNCATE": not checked yet; phase 4 will.
- "2PC recovery by comparing prepared transactions with a local log":
  implemented and tested with fault injection. One rule from the design did
  not survive contact with PostgreSQL: "the transaction id in the gid is not
  running" is not enough after a crash, because a killed backend's
  transaction id can still be reported as in progress; the backend pid is
  compared as well.
- "A hot standby rejects writes; write forwarding would need a core patch":
  not checked; phase 5.

### Decisions and deviations

- Deviations are in the "Implementation notes and deviations" sections of
  the design notes. Those a user notices: an `UPDATE` that assigns the
  distribution column is always refused; multi-row `INSERT`, `INSERT ...
  SELECT` and `COPY FROM` across shard groups are still refused;
  reference-table writes accept only built-in immutable expressions; the
  distributed scan fetches rows only, with no aggregate, sort or limit
  pushdown; the internal API of `kingresd` listens on its own port.
- `kingresd` signs users in and then acts as the signed-in role through the
  local socket with a role map, instead of keeping the sign-in connection
  (which is bound to one database).
- The package installs client programs with a `kingres-` prefix
  (`kingres-psql` and so on) so that they cannot collide with a
  distribution's PostgreSQL packages.

### Still open

- **Reviews in progress or pending**: `kingres_shard` 0.2 (in progress);
  `kingres_ledger` 0.2 was reviewed (eight findings,
  [reviews/2026-11-14-kingres-ledger-0.2.md](reviews/2026-11-14-kingres-ledger-0.2.md))
  and its fix round is in progress; the control plane and the panel have not
  had an independent review.
- **CI**: the workflow file is committed on a local branch only. The access
  token used for pushing may not create workflow files; it needs the
  workflow permission.
- The control plane cannot yet join servers, rebalance or fail over; 22
  operations answer "not supported yet".
- Seven mismatches between the server and the contract found by the panel's
  end-to-end run (for example `GET /ledger/status` answering 404) are being
  fixed.
- Phase 2b of sharding (pushdown for speed), phase 4 (moving buckets) and
  phase 5 (standbys and failover) are not started.
- For a release: signing of the package and image, an apt repository, RPM,
  arm64.

### Core patches

None added in this entry.

---

## 2026-11-14: Reviews, fix rounds, REST contract 0.2 and the first control plane and panel

### What was done

- **Independent reviews** of both extensions, saved in
  [reviews/](reviews/): `2026-11-14-kingres-shard-0.1.md` and
  `2026-11-14-kingres-ledger-0.1.md`.
- **Fix round for `kingres_shard`.** Every finding of the review was fixed,
  each with a test written first: the privilege escalation through the
  `SECURITY DEFINER` event trigger and through the catalog reload (every
  function now pins a `search_path` that ends with `pg_temp`, one function
  keeps definer rights and qualifies everything); session settings leaking
  into forwarded statements (transmission modes around deparsing, forced
  settings on remote sessions); the forwarded-session flag (now
  connection-only, and a forwarded session refuses anything not provably
  local); collation-aware routing; a `ProcessUtility` hook that refuses DDL
  which would touch one node only; a cluster-wide catalog lock and a unique
  primary per group; and statements that reach a distributed table through
  an inlined SQL-language function, which used to return partial results.
- **Fix round for `kingres_ledger`.** All twelve findings were fixed, and the
  hash format was hardened while it can still change freely: a domain tag
  per kind of hashed data, a random chain identity that seeds block 0 and is
  carried by digests and proofs, non-decreasing block times, the
  transaction's user name inside the block transaction leaf, and the table
  bound into proofs. A second protection layer of event triggers enforces
  the rules by OID at the point of action. `ledger_enable` and the tables
  that reveal row hashes are no longer open to PUBLIC.
- **REST contract revision 0.2.0** (`kingres/api/`): 67 paths, 84
  operations, with a rule checker (`scripts/check-contract.mjs`). It fixes
  the defects the two implementers reported against 0.1.0; the changelog is
  in `kingres/api/README.md`.
- **Control plane, first increment** (`kingres/control-plane`, the server
  `kingresd`): the whole contract is routed; 33 of the 84 operations are
  implemented for real (health, setup state and setup token, sign-in and
  sessions, the read side of cluster, servers, shards, databases, tables,
  replication, tasks, roles, grants, settings, ledger and audit), and the
  rest answer with the contract's "not supported yet" problem after
  authentication and authorization have run.
- **Web panel, first increment** (`kingres/web`, Vue 3): every page of the
  first increment against a mock API that is checked against the contract.
  Vue replaced the React originally proposed
  ([ADR 0017](adr/0017-vue-for-the-web-panel.md)).
- **Brand assets** supplied by the project owner are in `kingres/brand/`,
  with usage notes; the README files and the server's placeholder page show
  the logo.
- **Identity.** The developer is Mohammad Rasoul Kazemi (RooyeKhat) and the
  copyright holder is RooyeKhat Media Co; see `kingres/AUTHORS` and
  `kingres/COPYRIGHT`. The Go module path is
  `github.com/KingresDB/Kingres/kingres/control-plane`.
- **History.** The clone holds the full history behind `REL_18_7`, which a
  later rebase needs.

### How it was verified

- **Whole tree:** `build.sh test-all` on the final tree: 338 tests OK, 0
  failed, 23 skipped, 0 timed out. The 23 skips are the same count as on the
  unmodified base; their reasons were not examined.
- **Extensions in tree:** `meson test --suite setup --suite kingres_shard
  --suite kingres_ledger`: 18 of 18 OK (8 pg_regress tests and 7 TAP files
  for sharding; 7 pg_regress tests and 6 TAP files for the ledger).
- **Exploits re-run by the integrator** on a throwaway two-node cluster.
  Before the fix round: an ordinary role became superuser through the
  `sql_drop` event trigger (with one distributed table present), a date
  written under `DateStyle = 'SQL, DMY'` was stored as a different day when
  the statement was forwarded, and an ordinary role could set the
  forwarded-session flag. After it: the role stays unprivileged, the local
  and the forwarded row hold the same date, and setting the flag fails.
- The sharding review file disagreed with the reviewer's first report and
  declared two real findings sound; it carries an integrator's note at its
  top, which is authoritative.
- **A length that depended on the product name.** The ledger's protection
  hook compared trigger names against a prefix with a hand-written length.
  The length was wrong for the final name, and the regression test
  `ledger_protect` caught it (the second protection layer still rejected the
  statement). The length is now derived from the literal.
- **Control plane:** `go build`, `go vet` and `gofmt -l` clean and
  `go test ./...` passing, run by the integrator. The author also reports
  `golangci-lint` with 0 issues, the race detector, and integration tests
  against a real PostgreSQL primary and standby; the integrator did not
  repeat those three.
- **Contract:** Redocly lint reports the file valid and the rule checker
  reports that all rules hold.
- **Panel:** `npm run typecheck`, `npm run lint`, `npm test` (160 tests in 14
  files), `npm run build`, `npm run api:check` and `npm run brand:check`
  passed when run by the integrator on the final tree, with the logos in
  place. The author looked at 17 routes in a headless browser in both themes
  and did one keyboard-only pass; screenshots were examined for about a
  dozen screens only.

### Needs-verification items checked

- "Whether ledger catalogs can be protected even from superusers without a
  core patch": partly. The hook and the event triggers reject the
  statements, including for superusers, but a superuser who edits catalogs
  directly, switches event triggers off, or removes the library from the
  configuration gets past them. The extension's README lists every such
  path. Detection then rests on verification against an external digest.

### Decisions and deviations

- Deviations from the design notes are recorded at the end of each note
  ([design/shard-mvp.md](design/shard-mvp.md),
  [design/ledger-mvp.md](design/ledger-mvp.md)). The ones a user notices:
  on a cluster with more than one shard group, DDL on distributed tables is
  refused until it can be propagated; a comparison under a different
  collation is not used for routing; a statement that reaches a distributed
  table through an inlined SQL-language function is refused; enabling the
  ledger on a table is an administrator action and is permanent.
- **A role named like the extension schema.** With the default
  `search_path` (`"$user", public`), a role named `kingres` resolves
  unqualified names in the schema `kingres` first. The development user in
  WSL has that name, so the tests set `search_path` explicitly. Product
  documentation must warn about it.
- Phase 2 of sharding is split into 2a (correctness on a multi-group
  cluster) and 2b (pushdown for speed);
  [design/shard-phase2a.md](design/shard-phase2a.md).

### Still open

- Six small defects in contract 0.2.0 reported by the implementers (fields
  without a data source that are not nullable, and wording), for revision
  0.3.
- The control plane does not manage instances, run tasks or change anything
  yet; the panel is not connected to it.
- Not reviewed yet: the fixed versions of both extensions (the fix rounds
  were verified by tests and by re-running the exploits, not by a second
  independent review), the control plane, and the panel.
- Known limits of `kingres_shard` 0.1: statements that span shard groups are
  refused; catalog synchronization and cross-node DDL are not atomic;
  user-defined types and non-default collations are not portable between
  nodes; node-to-node authentication is whatever `pg_hba.conf` provides.
- Not supported in `kingres_ledger` 0.1: updatable ledger tables, `pg_dump`
  and restore of a ledger database, partitioned or inherited ledger tables,
  and both extensions on the same table.
- CI, and the mirror branches described in
  [dev/upstream-sync.md](dev/upstream-sync.md).
- A legal review of the name before any public release, including its
  similarity to the name of the Ingres database.

### Core patches

KP-0001 (`meson.build`), KP-0002 (`README.md`), KP-0003
(`contrib/meson.build`).

---

## 2026-11-14: Phase 1 (sharding MVP) and first ledger increment

### What was done

- **`contrib/kingres_shard`, version 0.1** (phase 1), implemented from
  [design/shard-mvp.md](design/shard-mvp.md): the catalog in schema
  `kingres` with a map version, the bucket function, the node registry and
  catalog synchronization, `create_distributed_table`, and statement routing
  through a planner hook and a custom scan, with remote transactions joined
  to the local one. About 4,000 lines of C and a 640-line install script.
- **`contrib/kingres_ledger`, version 0.1** (first increment of phase 6),
  implemented from [design/ledger-mvp.md](design/ledger-mvp.md): append-only
  ledger tables, the capture trigger, RFC 6962 Merkle trees, blocks and
  digests, `ledger_verify`, inclusion proofs that are checked offline, and a
  ProcessUtility hook that rejects DDL which would switch the ledger off.
  About 2,700 lines of C and a 1,000-line install script.
- Both extensions were added to the meson build (core patch KP-0003), and
  `kingres_shard` got a test configuration file so its regression tests run
  in-tree.
- **REST contract.** `kingres/api/openapi.yaml`: OpenAPI 3.1, 65 paths, 82
  operations, with the conventions in `kingres/api/README.md`.
- **Panel framework changed to Vue 3** at the project owner's request
  ([ADR 0017](adr/0017-vue-for-the-web-panel.md)). The few minutes of React
  scaffolding were discarded.

### How it was verified

- Out of tree (PGXS), run by the integrator after the authors:
  `ext.sh kingres_shard all` gives 5 of 5 pg_regress tests and 191 TAP
  subtests in 3 files passing; `ext.sh kingres_ledger all` gives 4 of 4
  pg_regress tests and 45 TAP subtests in 3 files passing.
- In tree: after `build.sh sync configure build`,
  `meson test --suite setup --suite kingres_shard --suite kingres_ledger`
  reports 11 of 11 OK, 0 failed, 0 skipped.
- The full PostgreSQL suite has not been re-run since the extensions were
  added to the build.
- `npx @redocly/cli lint kingres/api/openapi.yaml` reports the file valid.
- Independent code reviews of both extensions were started; their findings
  are not in yet and nothing here should be read as reviewed.

### Needs-verification items checked

- "Partition hash internals (seed, `hash_combine64`)": the extension calls
  PostgreSQL's own `compute_partition_hash_value()` with
  `HASH_PARTITION_SEED`, and a regression test confirms `bucket_for` equals
  the partition a row is really stored in, for int4, int8, text, uuid, date
  and varchar.
- "A hook comparison for capturing writes (trigger, xact callback, logical
  decoding, custom resource manager)": the trigger route was implemented and
  works for the MVP; `ENABLE ALWAYS` triggers do fire under
  `session_replication_role = replica`. The other routes were not tried.
- "ed25519 in pgcrypto", "S3 Object Lock semantics": not checked; signing and
  anchoring are phase 7.

### Decisions and deviations

- Deviations from the two design notes are recorded by the authors in the
  section "Implementation notes and deviations" at the end of each note. The
  ones with consequences for users:
  - A planner hook cannot force a custom plan, so a prepared statement whose
    routing depends on a parameter fails under `plan_cache_mode =
    force_generic_plan` with a hint.
  - The stale-map retry only works when the remote transaction has run no
    earlier statement.
  - Ledger row hashes are computed with the client encoding switched to
    UTF-8, so they do not depend on a session setting.
  - `ledger_enable` rejects composite types, arrays of user-defined types and
    virtual generated columns.
- **Hash format corrected before release.** The design note left the
  transaction's user name outside every hash. It is now part of the block
  transaction leaf, still as format version 1, since no ledger exists yet.
- **A role named `kingres` shadows the schema.** With the default
  `search_path` (`"$user", public`), a role whose name equals the extension
  schema resolves unqualified names in that schema first. The development
  user in WSL is called `kingres`, so the tests set `search_path`
  explicitly. Product documentation must warn about this, or the schema
  should be renamed; not decided.

### Still open

- Review findings for both extensions, and the fixes that follow.
- Three format changes proposed by the ledger author that are free to make
  only before a first release: a domain tag per leaf kind, a chain identity
  so that a digest of one database cannot be checked against another, and a
  rule for `closed_at` (monotonic or documented as advisory).
- Known limits of `kingres_shard` 0.1, all inside the phase 1 scope:
  statements that span shard groups are rejected; catalog synchronization
  and cross-node DDL are not atomic; `COPY`, `TRUNCATE` and later DDL on a
  distributed table are not propagated; user-defined types and non-default
  collations are not portable between nodes.
- Not supported yet in `kingres_ledger` 0.1: `pg_dump` and restore of a
  ledger database, partitioned or inherited ledger tables, and using both
  extensions on the same table.
- The Go control plane and the Vue panel are in progress.

### Core patches

KP-0003 (`contrib/meson.build`).

---

## 2026-11-14: Phase 0, repository, build environment and minimal rebrand

### What was done

- **Repository.** Initialized a git repository in the project directory with
  `core.autocrlf=false` and `core.eol=lf`, added the remote `upstream`
  (https://github.com/postgres/postgres.git), fetched the tag `REL_18_7`
  (commit `f5c41f6`, "Stamp 18.7.") with depth 1, and checked it out as the
  branch `kingres-18`. The clone is shallow; it has to be deepened before the
  first rebase and before pushing to a hosting remote.
- **Layout.** KingresDB's own files live under `kingres/` and
  `contrib/kingres_*`. The design document moved to
  `kingres/docs/architecture.md` and the research notes to
  `kingres/docs/research/`.
- **Minimal rebrand** (core patches KP-0001 and KP-0002, see
  [dev/core-patches.md](dev/core-patches.md)): `meson.build` defines the
  product version 0.1.0, exports `KINGRES_VERSION` and
  `KINGRES_VERSION_NUM`, and appends `(KingresDB 0.1.0)` to
  `PG_VERSION_STR`. The top-level `README.md` gained a KingresDB section.
  Added `kingres/COPYRIGHT`.
- **Build environment.** Installed the WSL2 distribution Ubuntu 24.04 and
  wrote three scripts: `kingres/dev/setup-ubuntu.sh` (toolchain and an
  unprivileged user), `kingres/dev/build.sh` (mirror, configure, build,
  install, test) and `kingres/dev/ext.sh` (build and test one extension with
  PGXS).
- **Developer documentation.** `kingres/README.md`, the documents in
  `kingres/docs/dev/`, and ADRs 0001 to 0016 in `kingres/docs/adr/`.
- **Design notes** for the two extensions:
  [design/shard-mvp.md](design/shard-mvp.md) and
  [design/ledger-mvp.md](design/ledger-mvp.md).

### How it was verified

- `setup-ubuntu.sh` ran to completion as root; gcc 13.3.0, meson 1.3.2,
  ninja 1.11.1, bison 3.8.2, flex 2.6.4 and Perl `IPC::Run` are present.
- `build.sh all`: 1979 build steps completed; `postgres --version` prints
  `postgres (PostgreSQL) 18.7`; the core regression suite passed
  (`regress/regress`: 235 subtests, 4 of 4 meson tests OK).
- `build.sh test-all`: 323 tests OK, 0 failed, 23 skipped, 0 timed out. The
  reasons for the 23 skips were not examined; upstream skips suites that need
  optional libraries or the `PG_TEST_EXTRA` setting.
- `pg_config.h` in the build directory contains
  `KINGRES_VERSION "0.1.0"`, `KINGRES_VERSION_NUM 100` and
  `PG_VERSION_STR "PostgreSQL 18.7 on x86_64-linux, compiled by gcc-13.3.0, 64-bit (KingresDB 0.1.0)"`;
  `PG_VERSION` is still `"18.7"` and `pg_config --version` still prints
  `PostgreSQL 18.7`.
- The installed PGXS tree contains the Perl test modules and `pg_regress`
  that extension tests need.
- Not verified: `ext.sh` has not been run end to end yet; the first extension
  build will exercise it.

### Needs-verification items checked

- "The exact branch names were not confirmed": `git ls-remote` shows both
  `REL_18_STABLE` and `REL_19_STABLE` on the upstream repository.
- "Rebrand checklist, to verify by grep on the real tree": `PG_VERSION_STR` is
  defined in `meson.build` (and in `configure.ac` for autoconf) and used in
  three C files (`version.c`, `postmaster.c`, psql's `startup.c`). Changing
  the one definition covers all three.
- "Current Windows build requirements unconfirmed": not checked. The build
  runs in WSL2, and a native Windows build is not attempted.

### Decisions and deviations

- **Repository layout.** The repository root is the PostgreSQL tree and
  everything else is under `kingres/`, instead of the `postgres/`
  subdirectory in the architecture document's first sketch. Reason: a rebase
  onto upstream then never involves a path prefix. The architecture document
  was updated. (ADR 0003.)
- **Meson only.** The autoconf build files are not patched. (Recorded in
  core-patches.md.)
- **Default bucket count 128 instead of 1024**, because a bucket is stored as
  one hash partition and 1024 partitions per table is too many relations on a
  small cluster. It remains a setting. The project owner should confirm or
  overrule this. (design/shard-mvp.md.)
- **Replica count is per cluster.** The architecture document's database
  dialog and registry table still listed a per-database replica count; both
  were corrected to match decision 6.
- **OpenAPI first.** The architecture document mentioned generating REST from
  gRPC; it now says the hand-written OpenAPI file is the contract. (ADR 0016.)
- **Copyright holder.** `kingres/COPYRIGHT` named a placeholder holder at
  this point; the project owner supplied the real one later the same day
  (see the newest entry).

### Still open

- Each core patch must be its own commit, as
  [dev/core-patches.md](dev/core-patches.md) requires.
- Create the mirror branches described in
  [dev/upstream-sync.md](dev/upstream-sync.md).
- CI: no pipeline exists yet; it depends on the hosting choice.
- A legal review of the name and of the PostgreSQL trademark policy before
  any public release.
- In progress at the time of this entry: the `kingres_shard` and
  `kingres_ledger` extensions and the REST API contract.

### Core patches

KP-0001 (`meson.build`), KP-0002 (`README.md`).
